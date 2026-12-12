package ingest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengits/worker-sidecar/internal/platform/pgtest"
)

func TestResolveTranslatedEditionPublishState(t *testing.T) {
	tests := []struct {
		name         string
		isPublic     bool
		reviewStatus string
		reviewLlm    json.RawMessage
		wantPublic   bool
		wantStatus   string
		wantAutoApp  bool
	}{
		{
			name:         "approved clean public inherits public APPROVED",
			isPublic:     true,
			reviewStatus: "APPROVED",
			reviewLlm:    json.RawMessage(`{"safetyFlag":false,"overallScore":90}`),
			wantPublic:   true,
			wantStatus:   "APPROVED",
			wantAutoApp:  true,
		},
		{
			name:         "safety flagged source blocks public inheritance",
			isPublic:     true,
			reviewStatus: "APPROVED",
			reviewLlm:    json.RawMessage(`{"safetyFlag":true}`),
			wantPublic:   false,
			wantStatus:   "NONE",
			wantAutoApp:  false,
		},
		{
			name:         "pending source remains non-public PENDING",
			isPublic:     true,
			reviewStatus: "PENDING",
			wantPublic:   false,
			wantStatus:   "PENDING",
			wantAutoApp:  false,
		},
		{
			name:         "rejected source remains non-public REJECTED",
			isPublic:     false,
			reviewStatus: "REJECTED",
			wantPublic:   false,
			wantStatus:   "REJECTED",
			wantAutoApp:  false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotPub, gotStatus, gotAuto := resolveTranslatedEditionPublishState(tc.isPublic, tc.reviewStatus, tc.reviewLlm)
			assert.Equal(t, tc.wantPublic, gotPub)
			assert.Equal(t, tc.wantStatus, gotStatus)
			assert.Equal(t, tc.wantAutoApp, gotAuto)
		})
	}
}

func TestTranslateEditionDedupReviewInheritanceAndHealScopeIntegration(t *testing.T) {
	pool := pgtest.Pool(t)
	store := NewPgxStore(pool)
	ctx := context.Background()

	_, err := pool.Exec(ctx, `
		INSERT INTO "User" (id, email, "createdAt", "updatedAt")
		VALUES ('trans-user-1', 'trans-user-1@example.test', now(), now())
		ON CONFLICT (id) DO NOTHING`)
	require.NoError(t, err)

	seedSource := func(id, owner, edition string, isPublic bool, status, llmJSON string) {
		t.Helper()
		_, err := pool.Exec(ctx, `
			INSERT INTO "Repository"
			  (id, owner, repo, branch, edition, "isPublic", "reviewStatus", "reviewLlm", "createdAt", "updatedAt")
			VALUES ($1, $2, 'trans-repo', 'main', $3, $4, $5, NULLIF($6, '')::jsonb, now(), now())`,
			id, owner, edition, isPublic, status, llmJSON)
		require.NoError(t, err)
	}

	t.Run("advisory dedup reuses first variant and inherits real DB review state", func(t *testing.T) {
		seedSource("src-unapproved", "tr-owner", "", false, "PENDING", `{"safetyFlag":false}`)

		// Even if client claims APPROVED/public, DB authoritative lookup forces non-public PENDING.
		res1, err := store.CreateTranslatedEdition(ctx, TranslateEditionRequest{
			UserID:             "trans-user-1",
			SourceRepositoryID: "src-unapproved",
			TranslationRootID:  "src-unapproved",
			Owner:              "tr-owner",
			Repo:               "trans-repo",
			Branch:             "main",
			Edition:            "ed_en_1",
			IsPublic:           true,
			ReviewStatus:       "APPROVED",
			TargetLanguage:     "en",
			Documents:          []TranslateEditionDocInput{{Path: "ch1.md", Title: "Ch1"}},
			OutlineDraft:       OutlineDraft{Chapters: []StoredOutlineChapter{{Title: "Ch1", ChapterType: "ESSENTIAL", Nodes: []OutlineNode{{Title: "Ch1", NodeType: "DOC", SourcePath: "ch1.md"}}}}},
		})
		require.NoError(t, err)
		assert.False(t, res1.ReusedExisting)

		var gotPublic bool
		var gotStatus, gotRoot, gotLang string
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT "isPublic", "reviewStatus", "translationRootId", "targetLanguage" FROM "Repository" WHERE id = $1`,
			res1.RepositoryID).Scan(&gotPublic, &gotStatus, &gotRoot, &gotLang))
		assert.False(t, gotPublic)
		assert.Equal(t, "PENDING", gotStatus)
		assert.Equal(t, "src-unapproved", gotRoot)
		assert.Equal(t, "en", gotLang)

		// Second creation with same translationRootId + targetLanguage reuses the existing row.
		res2, err := store.CreateTranslatedEdition(ctx, TranslateEditionRequest{
			UserID:             "trans-user-1",
			SourceRepositoryID: "src-unapproved",
			TranslationRootID:  "src-unapproved",
			Owner:              "tr-owner",
			Repo:               "trans-repo",
			Branch:             "main",
			Edition:            "ed_en_2",
			IsPublic:           false,
			ReviewStatus:       "PENDING",
			TargetLanguage:     "en",
			Documents:          []TranslateEditionDocInput{{Path: "ch1.md", Title: "Ch1"}},
			OutlineDraft:       OutlineDraft{Chapters: []StoredOutlineChapter{{Title: "Ch1", ChapterType: "ESSENTIAL", Nodes: []OutlineNode{{Title: "Ch1", NodeType: "DOC", SourcePath: "ch1.md"}}}}},
		})
		require.NoError(t, err)
		assert.True(t, res2.ReusedExisting)
		assert.Equal(t, res1.RepositoryID, res2.RepositoryID)
	})

	t.Run("heal metadata scopes updates strictly to target repository", func(t *testing.T) {
		seedSource("heal-target", "heal-owner", "ed_h1", false, "NONE", "")
		seedSource("heal-victim", "heal-owner", "ed_h2", false, "NONE", "")

		_, err := pool.Exec(ctx, `
			INSERT INTO "TutorialOutline" (id, "repositoryId", version, "isActive", "createdAt", "updatedAt")
			VALUES ('out-victim', 'heal-victim', 1, true, now(), now())`)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `
			INSERT INTO "OutlineChapter" (id, "outlineId", "teachingOrder", title)
			VALUES ('chap-victim', 'out-victim', 0, 'Original Victim Title')`)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `
			INSERT INTO "OutlineNode" (id, "chapterId", "teachingOrder", title)
			VALUES ('node-victim', 'chap-victim', 0, 'Original Victim Node')`)
		require.NoError(t, err)

		require.NoError(t, store.HealTranslatedEditionMetadata(ctx, HealEditionMetadataRequest{
			RepositoryID: "heal-target",
			Chapters:     []HealOutlineItemUpdate{{ID: "chap-victim", Title: "Hijacked"}},
			Nodes:        []HealNodeItemUpdate{{ID: "node-victim", Title: "Hijacked Node"}},
		}))

		var chapTitle, nodeTitle string
		require.NoError(t, pool.QueryRow(ctx, `SELECT title FROM "OutlineChapter" WHERE id = 'chap-victim'`).Scan(&chapTitle))
		require.NoError(t, pool.QueryRow(ctx, `SELECT title FROM "OutlineNode" WHERE id = 'node-victim'`).Scan(&nodeTitle))
		assert.Equal(t, "Original Victim Title", chapTitle)
		assert.Equal(t, "Original Victim Node", nodeTitle)
	})
}
