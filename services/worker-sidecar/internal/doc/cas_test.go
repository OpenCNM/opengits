package doc

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/opengits/worker-sidecar/internal/chunker"
	"github.com/opengits/worker-sidecar/internal/platform/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeCasStore struct {
	fakeDocStore
	upsertId        string
	upsertErr       error
	gcScanned       int
	gcRemoved       int
	gcErr           error
	attachCount     int
	attachErr       error
	storeChunksN    int
	storeChunksErr  error
	deleteChunksErr error
}

func (f *fakeCasStore) UpsertContent(ctx context.Context, input UpsertContentInput) (string, error) {
	if f.upsertErr != nil {
		return "", f.upsertErr
	}
	if f.upsertId != "" {
		return f.upsertId, nil
	}
	return "content-uuid-1", nil
}

func (f *fakeCasStore) OrphanContentGC(ctx context.Context, input OrphanContentGCInput) (OrphanContentGCResult, error) {
	if f.gcErr != nil {
		return OrphanContentGCResult{}, f.gcErr
	}
	return OrphanContentGCResult{
		Scanned: f.gcScanned,
		Removed: f.gcRemoved,
		DryRun:  input.DryRun,
	}, nil
}

func (f *fakeCasStore) AttachChunks(ctx context.Context, contentId, documentId string) (int, error) {
	if f.attachErr != nil {
		return 0, f.attachErr
	}
	return f.attachCount, nil
}

func (f *fakeCasStore) StoreDocumentChunks(ctx context.Context, input StoreChunksInput) (int, error) {
	if f.storeChunksErr != nil {
		return 0, f.storeChunksErr
	}
	return len(input.Chunks), nil
}

func TestHandleUpsertContent(t *testing.T) {
	t.Helper()
	store := &fakeCasStore{upsertId: "cnt-123"}
	h := NewHandler(Config{}, store, nil)

	payload := UpsertContentInput{
		ContentHash: "hash-abc",
		Content:     "hello world",
		Lang:        "zh",
	}
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/v1/cas/content/upsert", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.HandleUpsertContent(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var res map[string]any
	err := json.Unmarshal(rec.Body.Bytes(), &res)
	require.NoError(t, err)
	assert.True(t, res["ok"].(bool))
	assert.Equal(t, "cnt-123", res["contentId"])
}

func TestHandleOrphanContentGC(t *testing.T) {
	t.Helper()
	store := &fakeCasStore{gcScanned: 10, gcRemoved: 5}
	h := NewHandler(Config{}, store, nil)

	payload := OrphanContentGCInput{
		GraceDays: 7,
		DryRun:    false,
		MaxPerRun: 100,
	}
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/v1/cas/content/orphan-gc", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.HandleOrphanContentGC(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var res map[string]any
	err := json.Unmarshal(rec.Body.Bytes(), &res)
	require.NoError(t, err)
	assert.True(t, res["ok"].(bool))
	assert.Equal(t, float64(10), res["scanned"])
	assert.Equal(t, float64(5), res["removed"])
}

func TestHandleAttachChunks(t *testing.T) {
	t.Helper()
	store := &fakeCasStore{attachCount: 4}
	h := NewHandler(Config{}, store, nil)

	payload := AttachChunksRequest{
		ContentID:  "cnt-1",
		DocumentID: "doc-1",
	}
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/v1/cas/chunks/attach", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.HandleAttachChunks(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var res map[string]any
	err := json.Unmarshal(rec.Body.Bytes(), &res)
	require.NoError(t, err)
	assert.True(t, res["ok"].(bool))
	assert.Equal(t, float64(4), res["count"])
}

func TestHandleStoreChunksAPI(t *testing.T) {
	t.Helper()
	store := &fakeCasStore{}
	h := NewHandler(Config{}, store, nil)

	payload := StoreChunksInput{
		DocumentID: "doc-1",
		Chunks: []chunker.MarkdownChunk{
			{Heading: "H1", Content: "Body 1"},
			{Heading: "H2", Content: "Body 2"},
		},
	}
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/v1/chunks/store", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	h.HandleStoreChunksAPI(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var res map[string]any
	err := json.Unmarshal(rec.Body.Bytes(), &res)
	require.NoError(t, err)
	assert.True(t, res["ok"].(bool))
	assert.Equal(t, float64(2), res["count"])
}

func TestCommitCASProcessedTx_Validation(t *testing.T) {
	t.Helper()
	tests := []struct {
		name            string
		params          CommitCASProcessedParams
		wantErrContains string
	}{
		{
			name:            "nil pool rejected fail-closed",
			params:          CommitCASProcessedParams{DocumentID: "doc-1"},
			wantErrContains: "db pool not configured",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stamped, err := CommitCASProcessedTx(context.Background(), nil, tt.params)
			require.Error(t, err)
			assert.False(t, stamped)
			assert.Contains(t, err.Error(), tt.wantErrContains)
		})
	}
}

func TestDocCASOrphanGCAtomicSQLInvariant(t *testing.T) {
	sqlBytes, err := os.ReadFile("../../queries/doc_cas.sql")
	require.NoError(t, err)
	sql := string(sqlBytes)

	assert.Contains(t, sql, "-- name: DeleteOrphanContentBatch :execrows")
	assert.Contains(t, sql, "FOR UPDATE OF dc SKIP LOCKED")
	assert.Contains(t, sql, `NOT EXISTS (SELECT 1 FROM "ChapterUpdateJob" cuj WHERE cuj."stagedContentId" = dc."id")`)
	assert.Contains(t, sql, `LEFT JOIN "ChapterUpdateJob" cuj ON cuj."stagedContentId" = dc."id"`)
	assert.NotContains(t, sql, "-- name: DeleteOrphanContent :")
}

func TestResetDocumentClearsContentIdChunksAndConceptsIntegration(t *testing.T) {
	pool := pgtest.Pool(t)
	store := NewPgxStore(pool)
	ctx := context.Background()

	_, err := pool.Exec(ctx, `
		INSERT INTO "Repository" (id, owner, repo, branch, edition, "isPublic", "createdAt", "updatedAt")
		VALUES ('repo-reset-int', 'reset-owner', 'reset-repo', 'main', '', true, now(), now())
		ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO "DocumentContent" (id, "contentHash", content, lang, "createdAt", "updatedAt")
		VALUES ('content-reset-1', 'hash-reset-1', 'body 1', 'zh', now(), now()),
		       ('content-reset-2', 'hash-reset-2', 'body 2', 'zh', now(), now())
		ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO "Document" (id, "repositoryId", path, "contentId", content, status, "createdAt", "updatedAt")
		VALUES ('doc-reset-1', 'repo-reset-int', 'a.md', 'content-reset-1', 'body 1', 'PROCESSED', now(), now()),
		       ('doc-reset-2', 'repo-reset-int', 'b.md', 'content-reset-2', 'body 2', 'PROCESSED', now(), now())
		ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO "DocumentChunk" (id, "documentId", heading, content, "contentType", "order")
		VALUES ('chunk-reset-1', 'doc-reset-1', 'h1', 'c1', 'prose', 0),
		       ('chunk-reset-2', 'doc-reset-2', 'h2', 'c2', 'prose', 0)
		ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO "TutorialConceptNode" (id, "repositoryId", "documentId", "conceptName", slug, category, "createdAt", "updatedAt")
		VALUES ('node-reset-1', 'repo-reset-int', 'doc-reset-1', 'ConceptOne', 'concept-one', 'architecture', now(), now()),
		       ('node-reset-2', 'repo-reset-int', 'doc-reset-2', 'ConceptTwo', 'concept-two', 'architecture', now(), now())
		ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO "TutorialConceptEdge" (id, "repositoryId", "sourceId", "targetId", type, weight, source, "createdAt", "updatedAt")
		VALUES ('edge-reset-1', 'repo-reset-int', 'node-reset-1', 'node-reset-2', 'related', 0.8, 'test', now(), now())
		ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err)

	res, code, err := store.ResetDocument(ctx, ResetDocInput{DocumentID: "doc-reset-1", Force: true})
	require.NoError(t, err)
	assert.Equal(t, 200, code)
	assert.Equal(t, "UNPROCESSED", res.Status)

	var contentID1 *string
	var status1 string
	require.NoError(t, pool.QueryRow(ctx, `SELECT "contentId", status::text FROM "Document" WHERE id = 'doc-reset-1'`).Scan(&contentID1, &status1))
	assert.Nil(t, contentID1)
	assert.Equal(t, "UNPROCESSED", status1)

	var chunks1, nodes1, edges1 int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM "DocumentChunk" WHERE "documentId" = 'doc-reset-1'`).Scan(&chunks1))
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM "TutorialConceptNode" WHERE "documentId" = 'doc-reset-1'`).Scan(&nodes1))
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM "TutorialConceptEdge" WHERE id = 'edge-reset-1'`).Scan(&edges1))
	assert.Equal(t, 0, chunks1)
	assert.Equal(t, 0, nodes1)
	assert.Equal(t, 0, edges1, "概念边应在节点删除时级联清空")

	mutRes, err := store.ApplyDocumentMutations(ctx, ApplyDocMutationsInput{
		RepositoryID: "repo-reset-int",
		Updates:      []string{"b.md"},
	})
	require.NoError(t, err)
	assert.Equal(t, 1, mutRes.Updated)

	var contentID2 *string
	var status2 string
	var chunks2, nodes2 int
	require.NoError(t, pool.QueryRow(ctx, `SELECT "contentId", status::text FROM "Document" WHERE id = 'doc-reset-2'`).Scan(&contentID2, &status2))
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM "DocumentChunk" WHERE "documentId" = 'doc-reset-2'`).Scan(&chunks2))
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM "TutorialConceptNode" WHERE "documentId" = 'doc-reset-2'`).Scan(&nodes2))
	assert.Nil(t, contentID2)
	assert.Equal(t, "UNPROCESSED", status2)
	assert.Equal(t, 0, chunks2)
	assert.Equal(t, 0, nodes2)
}
