package doc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/opengits/worker-sidecar/internal/platform/db"
	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockLlmsTxtStore struct {
	repoInfo *LlmsTxtRepoInfo
	docs     []LlmsTxtDoc
	err      error
}

func (m *mockLlmsTxtStore) GetLlmsTxtData(_ context.Context, _ string, _ *string) (*LlmsTxtRepoInfo, []LlmsTxtDoc, error) {
	if m.err != nil {
		return nil, nil, m.err
	}
	return m.repoInfo, m.docs, nil
}

func intPtr(i int) *int {
	return &i
}

func TestLlmsTxtHandler(t *testing.T) {
	const validToken = "test-secret-token"

	cat := "Web Framework"
	semVer := "v2.0.0"
	sampleNavTree := `[
		{"title": "Getting Started", "path": "docs/intro.md"},
		{"title": "Advanced Topics", "path": "docs/advanced.md", "children": [
			{"title": "API Reference", "path": "docs/api.md"},
			{"title": "Migration Guide", "path": "docs/migration.md"}
		]}
	]`

	defaultRepoInfo := &LlmsTxtRepoInfo{
		Owner:       "test-owner",
		Repo:        "test-repo",
		Branch:      "main",
		Category:    &cat,
		SemVerLabel: &semVer,
		NavTree:     []byte(sampleNavTree),
	}

	defaultDocs := []LlmsTxtDoc{
		{
			ID:      "doc-1",
			Title:   strPtr("Getting Started"),
			Path:    "docs/intro.md",
			Summary: strPtr("Introduction to the framework."),
			Content: "# Getting Started\nWelcome to the framework.",
		},
		{
			ID:      "doc-2",
			Title:   strPtr("API Reference"),
			Path:    "docs/api.md",
			Summary: strPtr("Full API specifications."),
			Content: "# API Reference\nComprehensive API details.\n```typescript\nfunction start(): void {}\n```",
		},
		{
			ID:      "doc-3",
			Title:   strPtr("Migration Guide"),
			Path:    "docs/migration.md",
			Summary: strPtr("Upgrading from v1 to v2."),
			Content: "# Migration Guide\nStep by step migration instructions.",
		},
		{
			ID:      "doc-4",
			Title:   strPtr("Unlisted Guide"),
			Path:    "docs/unlisted.md",
			Summary: strPtr("Guide not present in nav tree."),
			Content: "# Unlisted Guide\nDetails not in nav.",
		},
	}

	tests := []struct {
		name           string
		token          string
		store          LlmsTxtStore
		body           any
		expectedStatus int
		verifyResponse func(t *testing.T, resp LlmsTxtResponse)
	}{
		{
			name:           "unauthorized request without token",
			token:          "",
			store:          &mockLlmsTxtStore{repoInfo: defaultRepoInfo, docs: defaultDocs},
			body:           LlmsTxtRequest{RepositoryID: "r1", Owner: "test-owner", Repo: "test-repo", BaseURL: "https://example.com"},
			expectedStatus: http.StatusUnauthorized,
		},
		{
			name:           "invalid token rejected",
			token:          "wrong-token",
			store:          &mockLlmsTxtStore{repoInfo: defaultRepoInfo, docs: defaultDocs},
			body:           LlmsTxtRequest{RepositoryID: "r1", Owner: "test-owner", Repo: "test-repo", BaseURL: "https://example.com"},
			expectedStatus: http.StatusUnauthorized,
		},
		{
			name:           "invalid json body returns 400",
			token:          validToken,
			store:          &mockLlmsTxtStore{repoInfo: defaultRepoInfo, docs: defaultDocs},
			body:           "not a valid json object",
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "missing repositoryId returns 400",
			token:          validToken,
			store:          &mockLlmsTxtStore{repoInfo: defaultRepoInfo, docs: defaultDocs},
			body:           LlmsTxtRequest{Owner: "test-owner", Repo: "test-repo"},
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "store unavailable returns 503",
			token:          validToken,
			store:          nil,
			body:           LlmsTxtRequest{RepositoryID: "r1", Owner: "test-owner", Repo: "test-repo", BaseURL: "https://example.com"},
			expectedStatus: http.StatusServiceUnavailable,
		},
		{
			name:           "repository not found returns 404",
			token:          validToken,
			store:          &mockLlmsTxtStore{err: errors.New("repository not found: r1")},
			body:           LlmsTxtRequest{RepositoryID: "r1", Owner: "test-owner", Repo: "test-repo", BaseURL: "https://example.com"},
			expectedStatus: http.StatusNotFound,
		},
		{
			name:  "basic mode full=false generates index only",
			token: validToken,
			store: &mockLlmsTxtStore{repoInfo: defaultRepoInfo, docs: defaultDocs},
			body: LlmsTxtRequest{
				RepositoryID: "r1",
				Owner:        "test-owner",
				Repo:         "test-repo",
				BaseURL:      "https://example.com",
				Full:         false,
			},
			expectedStatus: http.StatusOK,
			verifyResponse: func(t *testing.T, resp LlmsTxtResponse) {
				t.Helper()
				assert.Contains(t, resp.Content, "# test-owner/test-repo (v2.0.0) Documentation")
				assert.Contains(t, resp.Content, "(Web Framework)")
				assert.Contains(t, resp.Content, "## Docs")
				assert.Contains(t, resp.Content, "- [Getting Started](https://example.com/api/docs-content/test-owner/test-repo/docs/intro.md): Introduction to the framework.")
				assert.Contains(t, resp.Content, "- [Migration Guide](https://example.com/api/docs-content/test-owner/test-repo/docs/migration.md): Upgrading from v1 to v2.")
				assert.Contains(t, resp.Content, "- [Unlisted Guide](https://example.com/api/docs-content/test-owner/test-repo/docs/unlisted.md): Guide not present in nav tree.")
				assert.NotContains(t, resp.Content, "## Full Documentation Content")
				assert.Equal(t, 0, resp.DowngradedCount)
				assert.Equal(t, "v2.0.0", resp.TargetVersion)
				assert.Positive(t, resp.EstimatedTokens)
			},
		},
		{
			name:  "full mode full=true includes document bodies",
			token: validToken,
			store: &mockLlmsTxtStore{repoInfo: defaultRepoInfo, docs: defaultDocs},
			body: LlmsTxtRequest{
				RepositoryID: "r1",
				Owner:        "test-owner",
				Repo:         "test-repo",
				BaseURL:      "https://example.com",
				Full:         true,
			},
			expectedStatus: http.StatusOK,
			verifyResponse: func(t *testing.T, resp LlmsTxtResponse) {
				t.Helper()
				assert.Contains(t, resp.Content, "## Full Documentation Content")
				assert.Contains(t, resp.Content, "# Getting Started\n> Source Path: docs/intro.md")
				assert.Contains(t, resp.Content, "Welcome to the framework.")
				assert.Contains(t, resp.Content, "# Migration Guide\n> Source Path: docs/migration.md")
				assert.Equal(t, 0, resp.DowngradedCount)
				assert.Positive(t, resp.EstimatedTokens)
			},
		},
		{
			name:  "curriculum order preserves NavTree order without English magic keyword hijacking",
			token: validToken,
			store: &mockLlmsTxtStore{repoInfo: defaultRepoInfo, docs: defaultDocs},
			body: LlmsTxtRequest{
				RepositoryID: "r1",
				Owner:        "test-owner",
				Repo:         "test-repo",
				BaseURL:      "https://example.com",
				Full:         true,
			},
			expectedStatus: http.StatusOK,
			verifyResponse: func(t *testing.T, resp LlmsTxtResponse) {
				t.Helper()
				fullSectionIndex := strings.Index(resp.Content, "## Full Documentation Content")
				require.True(t, fullSectionIndex > 0)
				fullContent := resp.Content[fullSectionIndex:]

				introIdx := strings.Index(fullContent, "# Getting Started")
				apiIdx := strings.Index(fullContent, "# API Reference")
				migrationIdx := strings.Index(fullContent, "# Migration Guide")
				unlistedIdx := strings.Index(fullContent, "# Unlisted Guide")

				assert.True(t, introIdx < apiIdx, "NavTree curriculum chapter 1 (intro) must precede api")
				assert.True(t, apiIdx < migrationIdx, "NavTree curriculum order must not be hijacked by 'migration' keyword")
				assert.True(t, migrationIdx < unlistedIdx, "Curriculum docs must precede unlisted docs")
			},
		},
		{
			name:  "topic boosting prioritizes matching document within same tier",
			token: validToken,
			store: &mockLlmsTxtStore{repoInfo: defaultRepoInfo, docs: defaultDocs},
			body: LlmsTxtRequest{
				RepositoryID: "r1",
				Owner:        "test-owner",
				Repo:         "test-repo",
				BaseURL:      "https://example.com",
				Full:         false,
				Topic:        strPtr("unlisted"),
			},
			expectedStatus: http.StatusOK,
			verifyResponse: func(t *testing.T, resp LlmsTxtResponse) {
				t.Helper()
				docsIndex := strings.Index(resp.Content, "## Docs")
				require.True(t, docsIndex > 0)
				docsSection := resp.Content[docsIndex:]

				unlistedIdx := strings.Index(docsSection, "[Unlisted Guide]")
				introIdx := strings.Index(docsSection, "[Getting Started]")
				assert.True(t, unlistedIdx < introIdx, "Topic matching document should precede non-matching document in same tier")
			},
		},
		{
			name:  "strict mode budget truncation with notice",
			token: validToken,
			store: &mockLlmsTxtStore{repoInfo: defaultRepoInfo, docs: defaultDocs},
			body: LlmsTxtRequest{
				RepositoryID: "r1",
				Owner:        "test-owner",
				Repo:         "test-repo",
				BaseURL:      "https://example.com",
				Full:         true,
				Budget:       intPtr(180),
				Mode:         strPtr("strict"),
			},
			expectedStatus: http.StatusOK,
			verifyResponse: func(t *testing.T, resp LlmsTxtResponse) {
				t.Helper()
				assert.Contains(t, resp.Content, "> ⚠️ [Budget Strict Mode] Token budget of 180 reached.")
			},
		},
		{
			name:  "balanced mode auto-downgrade to summary",
			token: validToken,
			store: &mockLlmsTxtStore{
				repoInfo: defaultRepoInfo,
				docs: []LlmsTxtDoc{
					{
						ID:      "doc-1",
						Title:   strPtr("Huge Migration Guide"),
						Path:    "docs/migration.md",
						Summary: strPtr("Upgrading to v2."),
						Content: "# Huge Migration Guide\n" + strings.Repeat("Long detailed paragraph explaining migration breaking changes in depth. ", 10),
					},
					{
						ID:      "doc-2",
						Title:   strPtr("Next Steps"),
						Path:    "docs/next.md",
						Summary: strPtr("Next steps."),
						Content: "# Next Steps\nFollow up reading.",
					},
				},
			},
			body: LlmsTxtRequest{
				RepositoryID: "r1",
				Owner:        "test-owner",
				Repo:         "test-repo",
				BaseURL:      "https://example.com",
				Full:         true,
				Budget:       intPtr(180),
				Mode:         strPtr("balanced"),
			},
			expectedStatus: http.StatusOK,
			verifyResponse: func(t *testing.T, resp LlmsTxtResponse) {
				t.Helper()
				assert.Contains(t, resp.Content, "[Auto-Downgraded to Summary]")
				assert.Positive(t, resp.DowngradedCount)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewHandler(Config{}, nil, nil).WithLlmsStore(tt.store)
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/llms-txt/generate", func(w http.ResponseWriter, r *http.Request) {
				token := r.Header.Get("x-internal-token")
				if token != validToken {
					w.WriteHeader(http.StatusUnauthorized)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
					return
				}
				h.HandleLlmsTxtGenerate(w, r)
			})

			var bodyBytes []byte
			switch v := tt.body.(type) {
			case string:
				bodyBytes = []byte(v)
			default:
				var err error
				bodyBytes, err = json.Marshal(v)
				require.NoError(t, err)
			}

			req := httptest.NewRequest(http.MethodPost, "/v1/llms-txt/generate", bytes.NewReader(bodyBytes))
			req.Header.Set("Content-Type", "application/json")
			if tt.token != "" {
				req.Header.Set("x-internal-token", tt.token)
			}

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			assert.Equal(t, tt.expectedStatus, rec.Code)

			if tt.expectedStatus == http.StatusOK && tt.verifyResponse != nil {
				var resp LlmsTxtResponse
				err := json.Unmarshal(rec.Body.Bytes(), &resp)
				require.NoError(t, err)
				tt.verifyResponse(t, resp)
			}
		})
	}
}

func TestLlmsTxtFreezeDeduplication(t *testing.T) {
	sharedDoc := LlmsTxtDoc{
		ID:          "shared-1",
		Title:       strPtr("Shared Doc"),
		Path:        "docs/guide.md",
		Summary:     strPtr("Shared summary"),
		Content:     "Shared content",
		OwnerUserID: nil,
	}
	userDoc := LlmsTxtDoc{
		ID:          "user-1",
		Title:       strPtr("User Customized Doc"),
		Path:        "docs/guide.md",
		Summary:     strPtr("User customized summary"),
		Content:     "User customized content",
		OwnerUserID: strPtr("user-123"),
	}

	tests := []struct {
		name    string
		navTree string
		docs    []LlmsTxtDoc
	}{
		{
			name:    "shared then user doc without navTree",
			navTree: "",
			docs:    []LlmsTxtDoc{sharedDoc, userDoc},
		},
		{
			name:    "user then shared doc without navTree",
			navTree: "",
			docs:    []LlmsTxtDoc{userDoc, sharedDoc},
		},
		{
			name:    "shared then user doc with navTree",
			navTree: `[{"title":"Guide","path":"docs/guide.md"}]`,
			docs:    []LlmsTxtDoc{sharedDoc, userDoc},
		},
		{
			name:    "user then shared doc with navTree",
			navTree: `[{"title":"Guide","path":"docs/guide.md"}]`,
			docs:    []LlmsTxtDoc{userDoc, sharedDoc},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repoInfo := &LlmsTxtRepoInfo{
				Owner:   "test-owner",
				Repo:    "test-repo",
				Branch:  "main",
				NavTree: []byte(tt.navTree),
			}

			resp, err := GenerateLlmsTxt(LlmsTxtRequest{
				RepositoryID: "r1",
				Owner:        "test-owner",
				Repo:         "test-repo",
				BaseURL:      "https://example.com",
				Full:         true,
			}, repoInfo, tt.docs)

			require.NoError(t, err)
			assert.Contains(t, resp.Content, "User Customized Doc")
			assert.Contains(t, resp.Content, "User customized content")
			assert.NotContains(t, resp.Content, "Shared Doc")
			assert.NotContains(t, resp.Content, "Shared content")
			assert.Equal(t, 2, strings.Count(resp.Content, "docs/guide.md"))
		})
	}
}

func TestGenerateLlmsTxtWithOutlineProjectedNavTree(t *testing.T) {
	doc1 := LlmsTxtDoc{
		ID:      "d-1",
		Title:   strPtr("Intro Chapter"),
		Path:    "docs/intro.md",
		Summary: strPtr("Intro summary"),
		Content: "Content of intro",
	}
	doc2 := LlmsTxtDoc{
		ID:      "d-2",
		Title:   strPtr("Advanced Chapter"),
		Path:    "docs/advanced.md",
		Summary: strPtr("Advanced summary"),
		Content: "Content of advanced",
	}
	doc3 := LlmsTxtDoc{
		ID:      "d-3",
		Title:   strPtr("Unlisted Appendix"),
		Path:    "docs/appendix.md",
		Summary: strPtr("Appendix summary"),
		Content: "Content of appendix",
	}

	tests := []struct {
		name          string
		projectedTree string
		docs          []LlmsTxtDoc
		wantOrder     []string
	}{
		{
			name: "projected outline puts advanced before intro",
			projectedTree: `[
				{"name": "advanced.md", "title": "Advanced Chapter", "type": "file", "path": "docs/advanced.md"},
				{"name": "intro.md", "title": "Intro Chapter", "type": "file", "path": "docs/intro.md"}
			]`,
			docs:      []LlmsTxtDoc{doc1, doc2, doc3},
			wantOrder: []string{"docs/advanced.md", "docs/intro.md", "docs/appendix.md"},
		},
		{
			name: "nested part and chapter projected tree maintains teaching order",
			projectedTree: `[
				{
					"name": "Part 1",
					"title": "Part 1",
					"type": "directory",
					"children": [
						{"name": "intro.md", "title": "Intro Chapter", "type": "file", "path": "docs/intro.md"}
					]
				},
				{
					"name": "Part 2",
					"title": "Part 2",
					"type": "directory",
					"children": [
						{"name": "advanced.md", "title": "Advanced Chapter", "type": "file", "path": "docs/advanced.md"}
					]
				}
			]`,
			docs:      []LlmsTxtDoc{doc2, doc1},
			wantOrder: []string{"docs/intro.md", "docs/advanced.md"},
		},
		{
			name:          "null or empty projected tree preserves documents gracefully",
			projectedTree: `null`,
			docs:          []LlmsTxtDoc{doc1, doc2},
			wantOrder:     []string{"docs/intro.md", "docs/advanced.md"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repoInfo := &LlmsTxtRepoInfo{
				Owner:   "acme",
				Repo:    "projector-app",
				Branch:  "main",
				NavTree: []byte(tt.projectedTree),
			}

			resp, err := GenerateLlmsTxt(LlmsTxtRequest{
				RepositoryID: "r-project",
				Owner:        "acme",
				Repo:         "projector-app",
				BaseURL:      "https://docs.acme.com",
				Full:         false,
			}, repoInfo, tt.docs)

			require.NoError(t, err)
			var lastIdx int
			for _, expectedPath := range tt.wantOrder {
				idx := strings.Index(resp.Content, expectedPath)
				require.True(t, idx >= 0, "path %s must be present in llms.txt", expectedPath)
				assert.True(t, idx >= lastIdx, "path %s should appear after previous element", expectedPath)
				lastIdx = idx
			}
		})
	}
}

type fakeOutlineLlmsQuerier struct {
	db.Querier
	outline  db.GetActiveOutlineByRepoIDRow
	hasOut   bool
	parts    []db.GetOutlinePartsByOutlineIDRow
	chapters []db.GetOutlineChaptersByOutlineIDRow
	nodes    []db.GetOutlineNodesByChapterIDsRow
}

func (f *fakeOutlineLlmsQuerier) GetActiveOutlineByRepoID(_ context.Context, _ string) (db.GetActiveOutlineByRepoIDRow, error) {
	if !f.hasOut {
		return db.GetActiveOutlineByRepoIDRow{}, pgx.ErrNoRows
	}
	return f.outline, nil
}

func (f *fakeOutlineLlmsQuerier) GetOutlinePartsByOutlineID(_ context.Context, _ string) ([]db.GetOutlinePartsByOutlineIDRow, error) {
	return f.parts, nil
}

func (f *fakeOutlineLlmsQuerier) GetOutlineChaptersByOutlineID(_ context.Context, _ string) ([]db.GetOutlineChaptersByOutlineIDRow, error) {
	return f.chapters, nil
}

func (f *fakeOutlineLlmsQuerier) GetOutlineNodesByChapterIDs(_ context.Context, _ []string) ([]db.GetOutlineNodesByChapterIDsRow, error) {
	return f.nodes, nil
}

func TestLlmsTxt_ActiveOutlineHydrationAndCentrality(t *testing.T) {
	t.Run("hydrates curriculum order from active TutorialOutline excluding pending docs", func(t *testing.T) {
		q := &fakeOutlineLlmsQuerier{
			hasOut:  true,
			outline: db.GetActiveOutlineByRepoIDRow{ID: "ol-1", Version: 2, Mode: "hybrid"},
			chapters: []db.GetOutlineChaptersByOutlineIDRow{
				{ID: "ch-1", Title: "认证体系", TeachingOrder: 1},
				{ID: "ch-2", Title: "请求流水线", TeachingOrder: 2},
			},
			nodes: []db.GetOutlineNodesByChapterIDsRow{
				{ID: "n-1", ChapterId: "ch-1", Title: "鉴权核心", DocPath: pgtype.Text{String: "docs/auth.md", Valid: true}, DocStatus: db.NullDocumentStatus{DocumentStatus: db.DocumentStatusPROCESSED, Valid: true}},
				{ID: "n-pending", ChapterId: "ch-1", Title: "Pending Draft", DocPath: pgtype.Text{String: "docs/pending.md", Valid: true}, DocStatus: db.NullDocumentStatus{DocumentStatus: db.DocumentStatusERROR, Valid: true}},
				{ID: "n-2", ChapterId: "ch-2", Title: "路由执行", DocPath: pgtype.Text{String: "docs/router.md", Valid: true}, DocStatus: db.NullDocumentStatus{DocumentStatus: db.DocumentStatusPROCESSED, Valid: true}},
			},
		}
		navNodes, err := loadActiveOutlineNavNodes(context.Background(), q, "repo-1")
		require.NoError(t, err)
		navJSON, err := json.Marshal(navNodes)
		require.NoError(t, err)

		repoInfo := &LlmsTxtRepoInfo{
			Owner:   "acme",
			Repo:    "gateway",
			Branch:  "main",
			NavTree: navJSON,
		}
		docs := []LlmsTxtDoc{
			{ID: "d-mig", Title: strPtr("v15 Migration History"), Path: "docs/migration.md", Content: "upgrade guide"},
			{ID: "d-router", Title: strPtr("路由执行"), Path: "docs/router.md", Content: "router"},
			{ID: "d-auth", Title: strPtr("鉴权核心"), Path: "docs/auth.md", Content: "auth"},
		}
		resp, err := GenerateLlmsTxt(LlmsTxtRequest{RepositoryID: "repo-1", Owner: "acme", Repo: "gateway", BaseURL: "https://ex.com"}, repoInfo, docs)
		require.NoError(t, err)
		authIdx := strings.Index(resp.Content, "docs/auth.md")
		routerIdx := strings.Index(resp.Content, "docs/router.md")
		migIdx := strings.Index(resp.Content, "docs/migration.md")
		assert.True(t, authIdx >= 0 && routerIdx > authIdx && migIdx > routerIdx,
			"active TutorialOutline curriculum order (auth -> router) must precede unlisted v15 migration doc")
		assert.NotContains(t, resp.Content, "docs/pending.md")
	})

	t.Run("ranks by graph centrality when NavTree is null including CJK docs", func(t *testing.T) {
		repoInfo := &LlmsTxtRepoInfo{
			Owner:   "acme",
			Repo:    "engine",
			Branch:  "main",
			NavTree: nil,
			CentralityScores: map[string]float64{
				"docs/core-zh.md": 0.92,
				"docs/v15.md":     0.10,
			},
		}
		docs := []LlmsTxtDoc{
			{ID: "d-v15", Title: strPtr("v15 Upgrade Breaking History"), Path: "docs/v15.md", Content: "notes"},
			{ID: "d-core", Title: strPtr("核心状态机"), Path: "docs/core-zh.md", Content: "core state machine"},
		}
		resp, err := GenerateLlmsTxt(LlmsTxtRequest{RepositoryID: "repo-1", Owner: "acme", Repo: "engine", BaseURL: "https://ex.com"}, repoInfo, docs)
		require.NoError(t, err)
		coreIdx := strings.Index(resp.Content, "docs/core-zh.md")
		v15Idx := strings.Index(resp.Content, "docs/v15.md")
		assert.True(t, coreIdx >= 0 && coreIdx < v15Idx, "higher graph centrality doc must outrank 'v15 Upgrade Breaking' without NavTree")
	})

	t.Run("projects RSG file centrality onto chapter docs via codeClusters mapping", func(t *testing.T) {
		docs := []LlmsTxtDoc{
			{ID: "d-1", Title: strPtr("Chapter 1: Core Engine"), Path: "chapters/01-core.md", Content: "core"},
			{ID: "d-2", Title: strPtr("Chapter 2: Helper Utils"), Path: "chapters/02-util.md", Content: "util"},
		}
		repoProfileJSON := []byte(`{
			"codeClusters": [
				{"chapterNo": 1, "title": "Core Engine", "files": ["src/core/engine.ts"]},
				{"chapterNo": 2, "title": "Helper Utils", "files": ["src/util/format.ts"]}
			]
		}`)
		artifact := &rsg.SemanticGraphArtifact{
			Nodes: []rsg.SemanticGraphArtifactNode{
				{Path: "src/core/engine.ts", PageRank: 0.75, InDegree: 10, IsBackbone: true, IsEntryPoint: true},
				{Path: "src/util/format.ts", PageRank: 0.05, InDegree: 1},
			},
		}
		scores := projectLlmsDocCentralityScores(docs, repoProfileJSON, map[string]float64{"chapters/01-core.md": 0.1}, artifact)
		assert.Greater(t, scores["chapters/01-core.md"], scores["chapters/02-util.md"])
		assert.Greater(t, scores["chapters/01-core.md"], 1.0)
	})
}
