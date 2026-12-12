package transcription

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/platform/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveConceptLocaleForHeadingFallback(t *testing.T) {
	tests := []struct {
		name              string
		candidates        []string
		content           string
		docPath           string
		wantLocale        string
		wantSubTopicLabel string
		wantTagLabel      string
		forbidLabels      []string
	}{
		{
			name:              "explicit English targetLanguage from DB yields English concept labels",
			candidates:        []string{"en-US", "", "", ""},
			content:           "# Routing Engine\n\nDispatches incoming requests to subsystem handlers.",
			docPath:           "docs/routing.md",
			wantLocale:        "en-US",
			wantSubTopicLabel: "Mentor Guide",
			wantTagLabel:      "Field Experience",
			forbidLabels:      []string{"导师指引", "实战经验", "概述设计"},
		},
		{
			name:              "skips none sentinel and falls back to repo targetLanguage",
			candidates:        []string{"none", "en", "", ""},
			content:           "# State Machine\n\nMaintains strict invariants across transitions.",
			docPath:           "docs/state.md",
			wantLocale:        "en",
			wantSubTopicLabel: "Mentor Guide",
			wantTagLabel:      "Field Experience",
			forbidLabels:      []string{"导师指引", "实战经验"},
		},
		{
			name:              "uses DocumentContent lang when repoProfile targetLanguage is unset",
			candidates:        []string{"", "", "", "en"},
			content:           "# Web Hooks\n\nValidates webhook signatures with constant-time compare.",
			docPath:           "docs/webhooks.md",
			wantLocale:        "en",
			wantSubTopicLabel: "Mentor Guide",
			wantTagLabel:      "Field Experience",
			forbidLabels:      []string{"导师指引", "实战经验"},
		},
		{
			name:              "headingless English prose infers en locale instead of Chinese untitled concept",
			candidates:        []string{"", "none", "", ""},
			content:           "This tutorial explains how the event scheduler batches concurrent writes without blocking.",
			docPath:           "docs/scheduler.md",
			wantLocale:        "en",
			wantSubTopicLabel: "Mentor Guide",
			wantTagLabel:      "Field Experience",
			forbidLabels:      []string{"概述设计", "导师指引", "实战经验"},
		},
		{
			name:              "English prose mentioning a short CJK sample string stays English",
			candidates:        []string{"", "", "", ""},
			content:           "# UTF-8 Slicer\n\nThe slicer ensures strings such as \"你好\" are never cut mid-character across byte boundaries.",
			docPath:           "docs/utf8.md",
			wantLocale:        "en",
			wantSubTopicLabel: "Mentor Guide",
			wantTagLabel:      "Field Experience",
			forbidLabels:      []string{"导师指引", "实战经验"},
		},
		{
			name:              "Chinese tutorial preserves Chinese labels",
			candidates:        []string{"", "zh-CN", "", ""},
			content:           "# 调度引擎设计\n\n通过并发任务队列实现高吞吐调度。",
			docPath:           "docs/scheduler.md",
			wantLocale:        "zh-CN",
			wantSubTopicLabel: "导师指引",
			wantTagLabel:      "实战经验",
			forbidLabels:      []string{"Mentor Guide", "Field Experience"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			locale := resolveConceptLocaleFromCandidates(tt.candidates, tt.content)
			assert.Equal(t, tt.wantLocale, locale)

			concepts := concept.ExtractConceptsFromHeadings(tt.content, tt.docPath, locale)
			require.NotEmpty(t, concepts)
			assert.Contains(t, concepts[0].SubTopics, tt.wantSubTopicLabel)
			assert.Contains(t, concepts[0].Tags, tt.wantTagLabel)
			for _, bad := range tt.forbidLabels {
				assert.NotContains(t, concepts[0].SubTopics, bad)
				assert.NotContains(t, concepts[0].Tags, bad)
				assert.NotEqual(t, bad, concepts[0].ConceptName)
			}
		})
	}

	t.Run("PgxStore without pool falls back cleanly to content locale inference", func(t *testing.T) {
		ctx := context.Background()
		var nilStore *PgxStore
		emptyStore := &PgxStore{}

		enLocale := nilStore.resolveDocumentConceptLocale(ctx, "repo-1", "doc-1", "# Router\n\nRoutes incoming HTTP requests.")
		assert.Equal(t, "en", enLocale)

		zhLocale := emptyStore.resolveDocumentConceptLocale(ctx, "repo-1", "doc-1", "# 路由引擎\n\n分发请求到对应处理器。")
		assert.Equal(t, "zh-CN", zhLocale)
	})
}

func TestSaveDocumentConcepts_EnglishLocaleIntegration(t *testing.T) {
	pool := pgtest.Pool(t)
	ctx := context.Background()
	store := NewPgxStore(pool)

	repoID := "repo-en-concepts-test"
	docID := "doc-en-concepts-test"
	profileJSON, err := json.Marshal(map[string]any{"targetLanguage": "en"})
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO "Repository" (id, owner, repo, branch, edition, "repoProfile", "isPublic", "createdAt", "updatedAt")
		VALUES ($1, 'acme', 'en-guide', 'main', '', $2::jsonb, true, now(), now())
		ON CONFLICT (id) DO UPDATE SET "repoProfile" = EXCLUDED."repoProfile"`,
		repoID, string(profileJSON))
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO "Document" (id, "repositoryId", path, status, "createdAt", "updatedAt")
		VALUES ($1, $2, 'docs/hooks.md', 'PROCESSED', now(), now())
		ON CONFLICT (id) DO NOTHING`,
		docID, repoID)
	require.NoError(t, err)

	content := "# Lifecycle Hooks\n\nHooks execute before and after state persistence."
	saved, err := store.SaveDocumentConcepts(ctx, repoID, docID, "docs/hooks.md", content, ExtractedManifestResult{})
	require.NoError(t, err)
	require.NotEmpty(t, saved)

	var subTopics, tags []string
	err = pool.QueryRow(ctx, `
		SELECT "subTopics", tags
		FROM "TutorialConceptNode"
		WHERE id = $1`, saved[0].ID).Scan(&subTopics, &tags)
	require.NoError(t, err)
	assert.Contains(t, subTopics, "Mentor Guide")
	assert.Contains(t, tags, "Field Experience")
	assert.NotContains(t, subTopics, "导师指引")
	assert.NotContains(t, tags, "实战经验")
}
