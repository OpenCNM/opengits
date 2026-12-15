package ingest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengits/worker-sidecar/internal/chunker"
	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/platform/pgtest"
	"github.com/opengits/worker-sidecar/internal/webdoc"
)

func seedRepositoryRow(t *testing.T, pool *pgxpool.Pool, id, owner, repo string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO "Repository" (id, owner, repo, branch, edition, "isPublic", "updatedAt")
		VALUES ($1, $2, $3, 'main', '', true, now()) ON CONFLICT (id) DO NOTHING`, id, owner, repo)
	require.NoError(t, err)
}

type docStateRow struct {
	ID     string
	Title  string
	Status string
	ContID *string
}

func fetchDocState(t *testing.T, pool *pgxpool.Pool, repoID string) map[string]docStateRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
		SELECT path, id, COALESCE(title,''), status::text, "contentId"
		FROM "Document" WHERE "repositoryId"=$1 ORDER BY path`, repoID)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]docStateRow{}
	for rows.Next() {
		var p string
		var r docStateRow
		require.NoError(t, rows.Scan(&p, &r.ID, &r.Title, &r.Status, &r.ContID))
		out[p] = r
	}
	require.NoError(t, rows.Err())
	return out
}

func writeArchiveFile(t *testing.T, root, owner, repo, sha, rel, content string) {
	t.Helper()
	full := filepath.Join(root, owner, repo, sha, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
}

func TestCreateDocsForChaptersBatchIntegration(t *testing.T) {
	pool := pgtest.Pool(t)
	store := NewPgxStore(pool)
	ctx := context.Background()

	owner, repo, sha := "it-owner", "it-repo", "1111111111111111111111111111111111111111"
	repoID := "repo-it-batch"
	seedRepositoryRow(t, pool, repoID, owner, repo)

	archiveRoot := t.TempDir()
	codeBody := "package main\n\nfunc main() {}\n"
	writeArchiveFile(t, archiveRoot, owner, repo, sha, "src/demo/main.go", codeBody)
	writeArchiveFile(t, archiveRoot, owner, repo, sha, "src/demo/util.go", codeBody)

	chapters := []ChapterInput{
		{Title: "Ch1", Files: []ChapterFile{
			{Path: "docs/intro.md", ShortTitle: "简介"},
			{Path: "src/demo/main.go"},
			{Path: "src/demo/util.go"},
		}},
		{Title: "Ch2", Files: []ChapterFile{
			{Path: "docs/advanced.md"},
		}},
	}

	created, assets, err := store.CreateDocsForChapters(ctx, repoID, nil,
		owner, repo, "main", &sha, chapters, archiveRoot, nil)
	require.NoError(t, err)
	assert.Equal(t, 4, created, "4 个新路径全部真实插入")
	require.Len(t, assets, 2, "两个代码资产返回供图谱补齐")

	state := fetchDocState(t, pool, repoID)
	require.Len(t, state, 4)
	assert.Equal(t, "简介", state["docs/intro.md"].Title)
	assert.Equal(t, "main.go", state["src/demo/main.go"].Title)
	assert.Equal(t, "UNPROCESSED", state["docs/intro.md"].Status)

	require.NotNil(t, state["src/demo/main.go"].ContID, "代码资产必须挂内容寻址层")
	assert.Equal(t, state["src/demo/main.go"].ContID, state["src/demo/util.go"].ContID,
		"同内容文件应命中同一 contentHash")
	var layered string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT content FROM "DocumentContent" WHERE id=$1`, *state["src/demo/main.go"].ContID).Scan(&layered))
	assert.Equal(t, codeBody, layered)
	assert.Nil(t, state["docs/intro.md"].ContID, "空正文 md 不得挂内容层")

	created2, assets2, err := store.CreateDocsForChapters(ctx, repoID, nil,
		owner, repo, "main", &sha, []ChapterInput{
			{Title: "Ch1v2", Files: []ChapterFile{{Path: "docs/intro.md", ShortTitle: "简介（修订）"}}},
		}, archiveRoot, nil)
	require.NoError(t, err)
	assert.Equal(t, 0, created2, "重复导入不得重复插入")
	assert.Empty(t, assets2)
	state2 := fetchDocState(t, pool, repoID)
	assert.Equal(t, "简介（修订）", state2["docs/intro.md"].Title, "已存在行标题应批量刷新")
	assert.Equal(t, state["docs/intro.md"].ID, state2["docs/intro.md"].ID, "重复导入保持同一文档 id")
}

func TestBatchVsPerFileEquivalence(t *testing.T) {
	pool := pgtest.Pool(t)
	store := NewPgxStore(pool)
	ctx := context.Background()

	owner, sha := "eq-owner", "2222222222222222222222222222222222222222"
	archiveRoot := t.TempDir()
	body := "export const x = 1;\n"
	writeArchiveFile(t, archiveRoot, owner, "repoA", sha, "a.ts", body)
	writeArchiveFile(t, archiveRoot, owner, "repoB", sha, "a.ts", body)

	makeBatch := func() []pendingChapterDoc {
		return []pendingChapterDoc{
			{args: UpsertOwnedDocumentArgs{RepositoryId: "", Path: "a.ts", Title: "a.ts", Content: body, Status: "UNPROCESSED"}, isAsset: true},
			{args: UpsertOwnedDocumentArgs{RepositoryId: "", Path: "note.md", Title: "note", Status: "UNPROCESSED"}},
		}
	}

	seedRepositoryRow(t, pool, "repo-eq-a", owner, "repoA")
	batchA := makeBatch()
	for i := range batchA {
		batchA[i].args.RepositoryId = "repo-eq-a"
	}
	_, insertedA, err := store.upsertOwnedDocsBatch(ctx, "repo-eq-a", nil, batchA)
	require.NoError(t, err)
	assert.Len(t, insertedA, 2)

	seedRepositoryRow(t, pool, "repo-eq-b", owner, "repoB")
	for _, d := range makeBatch() {
		d.args.RepositoryId = "repo-eq-b"
		_, _, err := store.upsertOwnedDocumentStatePool(ctx, d.args)
		require.NoError(t, err)
	}

	stateA := fetchDocState(t, pool, "repo-eq-a")
	stateB := fetchDocState(t, pool, "repo-eq-b")
	require.Len(t, stateA, 2)
	for path, ra := range stateA {
		rb, ok := stateB[path]
		require.True(t, ok, "路径 %s 应在两条路径下都存在", path)
		assert.Equal(t, rb.Title, ra.Title, "路径 %s 标题等价", path)
		assert.Equal(t, rb.Status, ra.Status, "路径 %s 状态等价", path)
		if rb.ContID == nil {
			assert.Nil(t, ra.ContID, "路径 %s 内容层挂载等价", path)
		} else {
			require.NotNil(t, ra.ContID, "路径 %s 批量路径也应挂内容层", path)
			var ca, cb string
			require.NoError(t, pool.QueryRow(ctx, `SELECT content FROM "DocumentContent" WHERE id=$1`, *ra.ContID).Scan(&ca))
			require.NoError(t, pool.QueryRow(ctx, `SELECT content FROM "DocumentContent" WHERE id=$1`, *rb.ContID).Scan(&cb))
			assert.Equal(t, cb, ca, "路径 %s 内容层正文等价（同 hash 命同行）", path)
		}
	}
}

func TestCommitWebIngestTxAndWebSyncTxIntegration(t *testing.T) {
	pool := pgtest.Pool(t)
	ctx := context.Background()

	userID := "user-web-sync-int"
	_, err := pool.Exec(ctx, `INSERT INTO "User" (id, email) VALUES ($1, 'websync-int@test.local') ON CONFLICT (id) DO NOTHING`, userID)
	require.NoError(t, err)

	owner, repo, branch := "web-int-owner", "web-int-repo", "main"
	store := NewPgxStore(pool)
	syncCalls := 0
	failSync := true
	store.SetKnowledgeSyncTxHandler(func(ctx context.Context, tx pgx.Tx, repositoryID, documentID, docPath, content string, _ []chunker.MarkdownChunk, _ concept.ExtractedManifestResult, _ string) error {
		syncCalls++
		if failSync {
			return errors.New("injected knowledge failure")
		}
		_, execErr := tx.Exec(ctx, `DELETE FROM "DocumentChunk" WHERE "documentId" = $1`, documentID)
		if execErr != nil {
			return execErr
		}
		if content == "" {
			return nil
		}
		_, execErr = tx.Exec(ctx, `
			INSERT INTO "DocumentChunk" (id, "documentId", heading, content, "contentType", "order")
			VALUES (gen_random_uuid()::text, $1, $2, $3, 'prose', 0)`,
			documentID, docPath, content)
		return execErr
	})

	params := CommitWebIngestTxParams{
		Repo: UpsertRepositoryRowParams{
			Owner:        owner,
			Repo:         repo,
			Branch:       branch,
			Edition:      "",
			Skeleton:     "{}",
			SkeletonHash: "hash-web-1",
			NavTreeJSON:  []byte(`[]`),
			ProfileJSON:  []byte(`{"sourceType":"web"}`),
			IsPublic:     true,
		},
		Docs: []WebIngestPreparedDoc{
			{
				Args: UpsertOwnedDocumentArgs{
					Path:    "docs/intro.md",
					Title:   "Intro",
					Content: "# Intro\nHello",
					Status:  "PROCESSED",
				},
			},
			{
				Args: UpsertOwnedDocumentArgs{
					Path:    "docs/removed.md",
					Title:   "Removed",
					Content: "# Removed\nGone soon",
					Status:  "PROCESSED",
				},
			},
		},
		Snapshot: RegisterSnapshotParams{
			UserId: userID,
			Owner:  owner,
			Repo:   repo,
			Branch: branch,
			Sha:    "sha-web-1",
		},
		Draft: webdoc.OutlineDraft{
			Chapters: []webdoc.StoredOutlineChapter{
				{
					Title:         "Intro Chapter",
					ChapterType:   "doc",
					TeachingOrder: 0,
					Nodes:         []webdoc.OutlineNode{{Title: "Intro", NodeType: "doc", SourcePath: "docs/intro.md"}},
				},
				{
					Title:         "Removed Chapter",
					ChapterType:   "doc",
					TeachingOrder: 1,
					Nodes:         []webdoc.OutlineNode{{Title: "Removed", NodeType: "doc", SourcePath: "docs/removed.md"}},
				},
			},
		},
	}

	_, err = store.CommitWebIngestTx(ctx, params)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "injected knowledge failure")

	var repoCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM "Repository" WHERE owner = $1 AND repo = $2`, owner, repo).Scan(&repoCount))
	assert.Equal(t, 0, repoCount, "knowledgeSyncTx 失败应回滚整个首次导入事务")

	failSync = false
	repoID, err := store.CommitWebIngestTx(ctx, params)
	require.NoError(t, err)
	require.NotEmpty(t, repoID)
	assert.Equal(t, 3, syncCalls)

	var introDocID string
	require.NoError(t, pool.QueryRow(ctx, `SELECT id FROM "Document" WHERE "repositoryId" = $1 AND path = 'docs/intro.md'`, repoID).Scan(&introDocID))
	var introChunksBefore int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM "DocumentChunk" WHERE "documentId" = $1`, introDocID).Scan(&introChunksBefore))
	assert.Equal(t, 1, introChunksBefore)

	saved, err := store.ExecuteWebSyncTx(ctx, WebSyncTxParams{
		RepositoryID: repoID,
		UpdatedDocs: []webdoc.FirecrawlDoc{
			{Path: "docs/intro.md", Title: "Intro Empty", Markdown: ""},
			{Path: "docs/new-guide.md", Title: "New Guide", Markdown: "# New Guide\nFresh content"},
		},
		RemovedPaths:      []string{"docs/removed.md"},
		ETag:              `"etag-2"`,
		SitemapLastModMap: map[string]string{"docs/new-guide.md": "2026-12-08"},
		AggregateSha:      "sha-web-2",
		UserID:            userID,
		Owner:             owner,
		Repo:              repo,
		Branch:            branch,
	})
	require.NoError(t, err)
	require.Len(t, saved, 2)
	assert.True(t, saved[0].ChunksHandledInTx)

	var introChunksAfter int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM "DocumentChunk" WHERE "documentId" = $1`, introDocID).Scan(&introChunksAfter))
	assert.Equal(t, 0, introChunksAfter, "清空正文的文档应在同事务中清理旧 chunks")

	var removedDocCount int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM "Document" WHERE "repositoryId" = $1 AND path = 'docs/removed.md'`, repoID).Scan(&removedDocCount))
	assert.Equal(t, 0, removedDocCount)

	var danglingNodes int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM "OutlineNode" on2
		JOIN "OutlineChapter" oc ON oc.id = on2."chapterId"
		JOIN "TutorialOutline" to2 ON to2.id = oc."outlineId"
		WHERE to2."repositoryId" = $1 AND on2."documentId" IS NULL`, repoID).Scan(&danglingNodes))
	assert.Equal(t, 0, danglingNodes, "删除移除文档前必须先清理 OutlineNode，避免 SetNull 留下悬空节")

	var chapterTitles []string
	rows, err := pool.Query(ctx, `
		SELECT oc.title FROM "OutlineChapter" oc
		JOIN "TutorialOutline" to2 ON to2.id = oc."outlineId"
		WHERE to2."repositoryId" = $1 AND to2."isActive" = true
		ORDER BY oc."teachingOrder"`, repoID)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var title string
		require.NoError(t, rows.Scan(&title))
		chapterTitles = append(chapterTitles, title)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"Intro Chapter", "New Guide"}, chapterTitles, "空章应被裁剪且新增文档应同步进入激活大纲")
}
