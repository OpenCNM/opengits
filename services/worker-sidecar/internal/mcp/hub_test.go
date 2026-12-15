package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupHubTestFixture(t *testing.T) (*readFakeStore, *httptest.Server) {
	t.Helper()
	store := newReadFakeStore()
	seedAuth(t, store)

	now := time.Now()

	kitRepo := &ResolvedRepo{
		Repository: RepoRow{
			ID: "repo-kit", Owner: "octo", Repo: "kit", Branch: "main", McpStatus: "ACTIVE",
			Category: "Framework", IsPublic: true, Edition: "",
			RepoProfile: json.RawMessage(`{"description":"Modern UI Toolkit"}`),
		},
		Documents: []DocMeta{
			{ID: "doc-kit-1", Path: "README.md", Title: "Kit Overview"},
			{ID: "doc-kit-2", Path: "docs/components.md", Title: "Components Guide"},
		},
	}

	dbRepo := &ResolvedRepo{
		Repository: RepoRow{
			ID: "repo-db", Owner: "acme", Repo: "db", Branch: "main", McpStatus: "ACTIVE",
			Category: "Database", IsPublic: true, Edition: "v2",
			RepoProfile: json.RawMessage(`{"description":"High performance database"}`),
		},
		Documents: []DocMeta{
			{ID: "doc-db-1", Path: "README.md", Title: "DB Quickstart"},
			{ID: "doc-db-2", Path: "docs/migration.md", Title: "v2 Migration Breaking Changes"},
		},
	}

	store.bookshelfResolved["u1|octo/kit"] = kitRepo
	store.bookshelfResolved["u1|acme/db"] = dbRepo
	store.bookshelfResolved["u1|acme/db@v2"] = dbRepo

	store.bookshelfRepos["u1"] = []BookshelfRepoRow{
		{
			RepoRow:    kitRepo.Repository,
			LastReadAt: now,
			UpdatedAt:  now,
		},
		{
			RepoRow:   dbRepo.Repository,
			UpdatedAt: now,
		},
	}

	store.docContent["doc-kit-1"] = str("# Kit Overview\n\nWelcome to Kit framework.")
	store.docContent["doc-kit-2"] = str("# Components Guide\n\nButton, Modal, and Card components.")
	store.docContent["doc-db-1"] = str("# DB Quickstart\n\nSetup DB cluster easily.")
	store.docContent["doc-db-2"] = str("# Migration\n\n## Breaking Changes in v2\nDrop legacy v1 connection pool API.")

	store.chunks["doc-kit-1"] = []Chunk{
		{Heading: str("Kit Overview"), Content: "Welcome to Kit framework."},
	}
	store.chunks["doc-db-1"] = []Chunk{
		{Heading: str("DB Quickstart"), Content: "Setup DB cluster easily."},
	}
	store.chunks["doc-db-2"] = []Chunk{
		{Heading: str("Breaking Changes in v2"), Content: "Drop legacy v1 connection pool API."},
	}

	store.chunksIndex = []rawChunkRow{
		{
			ChunkID: "chk-kit-1", DocID: "doc-kit-1", Heading: str("Kit Overview"),
			HeadingPath: str("README.md#Kit Overview"), Content: str("Welcome to Kit framework."),
			Title: str("Kit Overview"), Path: str("README.md"),
		},
		{
			ChunkID: "chk-kit-2", DocID: "doc-kit-2", Heading: str("Components Guide"),
			HeadingPath: str("docs/components.md#Components"), Content: str("Button, Modal, and Card components."),
			Title: str("Components Guide"), Path: str("docs/components.md"),
		},
		{
			ChunkID: "chk-db-1", DocID: "doc-db-1", Heading: str("DB Quickstart"),
			HeadingPath: str("README.md#DB Quickstart"), Content: str("Setup DB cluster easily."),
			Title: str("DB Quickstart"), Path: str("README.md"),
		},
		{
			ChunkID: "chk-db-2", DocID: "doc-db-2", Heading: str("Breaking Changes in v2"),
			HeadingPath: str("docs/migration.md#Breaking Changes in v2"), Content: str("Drop legacy v1 connection pool API in v2 migration."),
			Title: str("v2 Migration Breaking Changes"), Path: str("docs/migration.md"),
		},
	}

	ts := readTestServer(t, store, nil)
	return store, ts
}

func callHubResource(t *testing.T, ts *httptest.Server, path, uri string) (*http.Response, string) {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":10,"method":"resources/read","params":{"uri":"` + uri + `"}}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+goodToken)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	return resp, readAll(t, resp.Body)
}

func parseResourceText(t *testing.T, body string) (text string, isError bool) {
	t.Helper()
	var parsed struct {
		Result struct {
			Contents []struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"contents"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	err := json.Unmarshal([]byte(body), &parsed)
	require.NoError(t, err, "invalid JSON-RPC resource response:\n%s", body)
	if parsed.Error != nil {
		return parsed.Error.Message, true
	}
	require.NotEmpty(t, parsed.Result.Contents, "empty resource contents in %s", body)
	return parsed.Result.Contents[0].Text, false
}

func TestHubManifestsAvailableTools(t *testing.T) {
	store, _ := setupHubTestFixture(t)
	svc := &readService{store: store}
	manifests := svc.buildHubManifests(context.Background(), "u1")
	require.NotEmpty(t, manifests)
	for _, m := range manifests {
		endpoint, ok := m["mcpEndpoint"].(map[string]any)
		require.True(t, ok)
		tools, ok := endpoint["availableTools"].([]string)
		require.True(t, ok)
		assert.Equal(t, NativeAllToolNames, tools)
	}
}

func TestHubOverviewResource(t *testing.T) {
	_, ts := setupHubTestFixture(t)

	tests := []struct {
		name        string
		uri         string
		expectError bool
		assertText  func(t *testing.T, text string)
	}{
		{
			name:        "valid hub overview resource",
			uri:         "hub://overview",
			expectError: false,
			assertText: func(t *testing.T, text string) {
				assert.Contains(t, text, "OpenGits Hub Capability Manifest Overview")
				assert.Contains(t, text, "octo/kit")
				assert.Contains(t, text, "acme/db")
				assert.Contains(t, text, "Framework")
				assert.Contains(t, text, "Database")
			},
		},
		{
			name:        "unknown resource uri",
			uri:         "hub://unknown-resource",
			expectError: true,
			assertText: func(t *testing.T, text string) {
				assert.Contains(t, text, "Resource not found")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := callHubResource(t, ts, "/api/mcp/hub", tt.uri)
			defer resp.Body.Close()
			text, isErr := parseResourceText(t, body)
			assert.Equal(t, tt.expectError, isErr)
			tt.assertText(t, text)
		})
	}
}

func TestHubListResources(t *testing.T) {
	store, ts := setupHubTestFixture(t)

	tests := []struct {
		name       string
		args       string
		setupStore func(s *readFakeStore)
		assertText func(t *testing.T, text string, isErr bool)
	}{
		{
			name: "list all bookshelf repos",
			args: `{}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "OpenGits Hub Bookshelf")
				assert.Contains(t, text, "octo/kit")
				assert.Contains(t, text, "acme/db")
				assert.Contains(t, text, "Framework")
				assert.Contains(t, text, "Database")
			},
		},
		{
			name: "filter by category",
			args: `{"category":"Database"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "acme/db")
				assert.NotContains(t, text, "octo/kit")
			},
		},
		{
			name: "filter by query keyword",
			args: `{"query":"Toolkit"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "octo/kit")
				assert.NotContains(t, text, "acme/db")
			},
		},
		{
			name: "empty bookshelf returns guidance",
			args: `{}`,
			setupStore: func(s *readFakeStore) {
				s.bookshelfRepos["u1"] = nil
			},
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "0 tutorials found")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.setupStore != nil {
				tt.setupStore(store)
			}
			resp, body := callRead(t, ts, "/api/mcp/hub", "list_resources", tt.args)
			defer resp.Body.Close()
			text, isErr := parseResultText(t, body)
			tt.assertText(t, text, isErr)
		})
	}
}

func TestHubSearch(t *testing.T) {
	store, ts := setupHubTestFixture(t)

	tests := []struct {
		name       string
		args       string
		setupStore func(s *readFakeStore)
		assertText func(t *testing.T, text string, isErr bool)
	}{
		{
			name: "scoped search into single repo",
			args: `{"repository":"octo/kit","query":"Components"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "Components")
				assert.Contains(t, text, "components.md")
			},
		},
		{
			name: "scoped search repo not found on bookshelf",
			args: `{"repository":"unknown/missing","query":"Components"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.True(t, isErr)
				assert.Contains(t, text, "unknown/missing")
				assert.Contains(t, text, "not found in your OpenGits Hub")
			},
		},
		{
			name: "fan-out search across bookshelf without repository",
			args: `{"query":"cluster"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "cluster")
				assert.Contains(t, text, "acme/db")
			},
		},
		{
			name: "fan-out concept search across bookshelf",
			args: `{"query":"Transaction","filter":"concept"}`,
			setupStore: func(s *readFakeStore) {
				gcID := "gc-tx"
				s.crossConceptHits = []CrossRepoConceptHit{
					{
						ConceptID:       "c-tx",
						ConceptName:     "Transaction",
						Category:        "Database",
						GlobalConceptID: &gcID,
						RepoID:          "repo-db",
						RepoOwner:       "acme",
						RepoName:        "db",
						DocPath:         str("docs/tx.md"),
						HeadingPath:     str("Transactions"),
						Address:         "acme/db#docs/tx.md#Transactions",
					},
				}
				s.globalConcepts["gc-tx"] = GlobalConceptMeta{
					CanonicalName: "Transaction",
					Aliases:       []string{"ACID Tx", "事务"},
				}
			},
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "跨仓概念检索")
				assert.Contains(t, text, "Transaction")
				assert.Contains(t, text, "acme/db")
				assert.Contains(t, text, "ACID Tx")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.setupStore != nil {
				tt.setupStore(store)
			}
			resp, body := callRead(t, ts, "/api/mcp/hub", "search", tt.args)
			defer resp.Body.Close()
			text, isErr := parseResultText(t, body)
			tt.assertText(t, text, isErr)
		})
	}
}

func TestFoldScopeRowsAndEditionHint(t *testing.T) {
	t.Run("foldScopeRows prioritizes recently read and base edition", func(t *testing.T) {
		now := time.Now()
		rows := []BookshelfRepoRow{
			{
				RepoRow:    RepoRow{ID: "r1", Owner: "octo", Repo: "kit", Branch: "main", Edition: "v1"},
				LastReadAt: now.Add(-2 * time.Hour),
			},
			{
				RepoRow:    RepoRow{ID: "r2", Owner: "octo", Repo: "kit", Branch: "main", Edition: ""},
				LastReadAt: now.Add(-1 * time.Hour),
			},
			{
				RepoRow:    RepoRow{ID: "r3", Owner: "octo", Repo: "kit", Branch: "main", Edition: "v2"},
				LastReadAt: now,
			},
		}

		groups := foldScopeRows(rows)
		require.Len(t, groups, 1)
		assert.Equal(t, "octo/kit@main", groups[0].Key)
		assert.Equal(t, "r3", groups[0].Preferred.ID, "most recently read edition must be preferred")
		assert.Len(t, groups[0].Rows, 3)
	})

	t.Run("multi-edition repos inject edition hint in fanout search", func(t *testing.T) {
		store, ts := setupHubTestFixture(t)

		store.bookshelfRepos["u1"][1].LastReadAt = time.Now()
		store.bookshelfRepos["u1"] = append(store.bookshelfRepos["u1"], BookshelfRepoRow{
			RepoRow: RepoRow{
				ID: "repo-db-v1", Owner: "acme", Repo: "db", Branch: "main", McpStatus: "ACTIVE",
				Category: "Database", IsPublic: true, Edition: "v1",
			},
			LastReadAt: time.Now().Add(-10 * time.Hour),
		})

		resp, body := callRead(t, ts, "/api/mcp/hub", "search", `{"query":"cluster"}`)
		defer resp.Body.Close()
		text, isErr := parseResultText(t, body)
		assert.False(t, isErr)
		assert.Contains(t, text, "部分仓库存在多种转录讲法，已按你在读的讲法检索")
	})
}

func TestHubReadAndOutlineGate(t *testing.T) {
	_, ts := setupHubTestFixture(t)

	tests := []struct {
		name       string
		tool       string
		args       string
		assertText func(t *testing.T, text string, isErr bool)
	}{
		{
			name: "read missing repository returns scope required error",
			tool: "read",
			args: `{"target":"README.md"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.True(t, isErr)
				assert.Contains(t, text, "repository")
				assert.Contains(t, text, "required")
			},
		},
		{
			name: "read with repository succeeds",
			tool: "read",
			args: `{"repository":"octo/kit","target":"README.md"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "Kit Overview")
				assert.Contains(t, text, "Welcome to Kit framework")
			},
		},
		{
			name: "read nonexistent repo returns not found",
			tool: "read",
			args: `{"repository":"ghost/repo","target":"README.md"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.True(t, isErr)
				assert.Contains(t, text, "ghost/repo")
			},
		},
		{
			name: "browse without repository lists Hub bookshelf",
			tool: "browse",
			args: `{}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "OpenGits Hub Bookshelf")
				assert.Contains(t, text, "octo/kit")
			},
		},
		{
			name: "outline with repository succeeds",
			tool: "outline",
			args: `{"repository":"octo/kit"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "README.md")
				assert.Contains(t, text, "components.md")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := callRead(t, ts, "/api/mcp/hub", tt.tool, tt.args)
			defer resp.Body.Close()
			text, isErr := parseResultText(t, body)
			tt.assertText(t, text, isErr)
		})
	}
}

func TestHubBreakingChanges(t *testing.T) {
	_, ts := setupHubTestFixture(t)

	tests := []struct {
		name       string
		args       string
		assertText func(t *testing.T, text string, isErr bool)
	}{
		{
			name: "scoped breaking changes",
			args: `{"repository":"acme/db","query":"migration"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "acme/db")
				assert.Contains(t, text, "migration.md")
			},
		},
		{
			name: "fan-out breaking changes across bookshelf",
			args: `{"query":"migration"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "acme/db")
				assert.Contains(t, text, "migration.md")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := callRead(t, ts, "/api/mcp/hub", "check_breaking_changes", tt.args)
			defer resp.Body.Close()
			text, isErr := parseResultText(t, body)
			tt.assertText(t, text, isErr)
		})
	}
}

func TestHubExploreConcept(t *testing.T) {
	_, ts := setupHubTestFixture(t)

	tests := []struct {
		name       string
		args       string
		assertText func(t *testing.T, text string, isErr bool)
	}{
		{
			name: "coverage action prompts for concept when empty",
			args: `{"action":"coverage"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.False(t, isErr)
				assert.Contains(t, text, "技能覆盖：请指定要检索的技能或概念名称")
			},
		},
		{
			name: "recommend action requires project description in concept",
			args: `{"action":"recommend"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.True(t, isErr)
				assert.Contains(t, text, "pass a short project description")
			},
		},
		{
			name: "details action requires repository",
			args: `{"action":"details","concept":"Button"}`,
			assertText: func(t *testing.T, text string, isErr bool) {
				assert.True(t, isErr)
				assert.Contains(t, text, "repository")
				assert.Contains(t, text, "required")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := callRead(t, ts, "/api/mcp/hub", "explore_concept", tt.args)
			defer resp.Body.Close()
			text, isErr := parseResultText(t, body)
			tt.assertText(t, text, isErr)
		})
	}
}

func seedManyBookshelfRepos(t *testing.T, store *readFakeStore, count int) {
	t.Helper()
	now := time.Now()
	categories := []string{"AI", "Web", "Systems", "Database"}
	rows := make([]BookshelfRepoRow, 0, count)
	chunks := make([]rawChunkRow, 0, count)
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("repo-bulk-%03d", i)
		owner := fmt.Sprintf("org%d", i%10)
		repoName := fmt.Sprintf("pkg-%03d", i)
		cat := categories[i%len(categories)]
		rows = append(rows, BookshelfRepoRow{
			RepoRow: RepoRow{
				ID: id, Owner: owner, Repo: repoName, Branch: "main", McpStatus: "ACTIVE",
				Category: cat, IsPublic: true,
				RepoProfile: json.RawMessage(`{"description":"General engineering library for services and routing"}`),
				NavTree: json.RawMessage(`[
					{"title":"Chapter 1","summary":"Basics"},
					{"title":"Chapter 2","summary":"Advanced"}
				]`),
			},
			Tags:       []string{cat, "toolkit"},
			LastReadAt: now.Add(-time.Duration(i) * time.Minute),
			UpdatedAt:  now.Add(-time.Duration(i) * time.Hour),
		})
		chunks = append(chunks, rawChunkRow{
			ChunkID:      fmt.Sprintf("chk-bulk-%03d", i),
			DocID:        fmt.Sprintf("doc-bulk-%03d", i),
			RepositoryID: id,
			Owner:        owner,
			Repo:         repoName,
			Heading:      str("Middleware Pipeline"),
			HeadingPath:  str("docs/middleware.md#Middleware Pipeline"),
			Content:      str("Standard middleware pipeline handler and request lifecycle."),
			Title:        str("Middleware Guide"),
			Path:         str("docs/middleware.md"),
		})
	}
	store.bookshelfRepos["u1"] = rows
	store.chunksIndex = chunks
}

func TestHubScaleInvariance(t *testing.T) {
	t.Run("200-repo bookshelf search executes in single O(1) store call", func(t *testing.T) {
		store, ts := setupHubTestFixture(t)
		seedManyBookshelfRepos(t, store, 200)
		store.chunksIndex = append(store.chunksIndex, rawChunkRow{
			ChunkID:      "chk-target-unique",
			DocID:        "doc-target-unique",
			RepositoryID: "repo-bulk-173",
			Owner:        "org3",
			Repo:         "pkg-173",
			Heading:      str("Quantum Router"),
			HeadingPath:  str("docs/quantum.md#Quantum Router"),
			Content:      str("Unique quantum-router-token algorithm for high throughput."),
			Title:        str("Quantum Router"),
			Path:         str("docs/quantum.md"),
		})
		store.searchCallCount = 0

		resp, body := callRead(t, ts, "/api/mcp/hub", "search", `{"query":"quantum-router-token"}`)
		defer resp.Body.Close()
		text, isErr := parseResultText(t, body)
		assert.False(t, isErr)
		assert.Equal(t, 1, store.searchCallCount, "200-repo hub search must invoke SearchChunks exactly once (O(1))")
		assert.Len(t, store.lastSearchReq.RepositoryIDs, 200)
		assert.Contains(t, text, "org3/pkg-173")
		assert.Contains(t, text, "docs/quantum.md")
	})

	t.Run("repo affinity prior boosts matching repository on generic keyword and caps per-repo hits", func(t *testing.T) {
		store, ts := setupHubTestFixture(t)
		seedManyBookshelfRepos(t, store, 20)

		nextRepo := BookshelfRepoRow{
			RepoRow: RepoRow{
				ID: "repo-nextjs", Owner: "vercel", Repo: "next.js", Branch: "main", McpStatus: "ACTIVE",
				Category: "Web", IsPublic: true,
				RepoProfile: json.RawMessage(`{"description":"React Framework","codebaseProfile":{"primaryLanguages":["TypeScript"],"framework":"Next.js"}}`),
			},
			Tags:       []string{"nextjs", "middleware", "react"},
			LastReadAt: time.Now(),
			UpdatedAt:  time.Now(),
		}
		store.bookshelfRepos["u1"] = append(store.bookshelfRepos["u1"], nextRepo)

		for i := 0; i < 5; i++ {
			store.chunksIndex = append(store.chunksIndex, rawChunkRow{
				ChunkID:      fmt.Sprintf("chk-next-%d", i),
				DocID:        fmt.Sprintf("doc-next-%d", i),
				RepositoryID: "repo-nextjs",
				Owner:        "vercel",
				Repo:         "next.js",
				Heading:      str(fmt.Sprintf("Middleware Pattern %d", i)),
				HeadingPath:  str(fmt.Sprintf("docs/mw-%d.md#Middleware", i)),
				Content:      str("Next.js middleware runs before a request is completed."),
				Title:        str("Middleware Guide"),
				Path:         str(fmt.Sprintf("docs/mw-%d.md", i)),
			})
		}

		resp, body := callRead(t, ts, "/api/mcp/hub", "search", `{"query":"nextjs middleware"}`)
		defer resp.Body.Close()
		text, isErr := parseResultText(t, body)
		assert.False(t, isErr)
		assert.Contains(t, text, "--- Result 1")

		firstResultEnd := strings.Index(text, "--- Result 2")
		if firstResultEnd > 0 {
			assert.Contains(t, text[:firstResultEnd], "[Source: vercel/next.js]")
		}

		assert.LessOrEqual(t, strings.Count(text, "[Source: vercel/next.js]"), hubSearchMaxHitsPerRepo)
	})

	t.Run("hub://overview adapts across 10, 50, and 250 repos within bounded size", func(t *testing.T) {
		tests := []struct {
			name      string
			repoCount int
			assertFn  func(t *testing.T, text string)
		}{
			{
				name:      "10 repos full mode",
				repoCount: 10,
				assertFn: func(t *testing.T, text string) {
					assert.Contains(t, text, "Total Tutorials on Hub: 10")
					assert.Contains(t, text, "Teaching Chapters")
				},
			},
			{
				name:      "50 repos compact mode",
				repoCount: 50,
				assertFn: func(t *testing.T, text string) {
					assert.Contains(t, text, "Total Tutorials on Hub: 50")
					assert.NotContains(t, text, "Teaching Chapters")
					assert.Contains(t, text, "Compact mode")
					assert.Contains(t, text, "## AI (")
					assert.Less(t, len(text), 16000)
				},
			},
			{
				name:      "250 repos summary mode",
				repoCount: 250,
				assertFn: func(t *testing.T, text string) {
					assert.Contains(t, text, "Total Tutorials on Hub: 250")
					assert.NotContains(t, text, "Teaching Chapters")
					assert.Contains(t, text, "## Categories")
					assert.Contains(t, text, "Recently Active Tutorials (Top 20)")
					assert.Contains(t, text, "Use search(query=...)")
					assert.Less(t, len(text), 12000)
				},
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				hubOverviewCache = newTTLCache(60*time.Second, 256)
				store, ts := setupHubTestFixture(t)
				seedManyBookshelfRepos(t, store, tt.repoCount)
				resp, body := callHubResource(t, ts, "/api/mcp/hub", "hub://overview")
				defer resp.Body.Close()
				text, isErr := parseResourceText(t, body)
				assert.False(t, isErr)
				tt.assertFn(t, text)
			})
		}
	})

	t.Run("list_resources caps output cleanly on 250-repo bookshelf", func(t *testing.T) {
		store, ts := setupHubTestFixture(t)
		seedManyBookshelfRepos(t, store, 250)

		resp, body := callRead(t, ts, "/api/mcp/hub", "list_resources", `{}`)
		defer resp.Body.Close()
		text, isErr := parseResultText(t, body)
		assert.False(t, isErr)
		assert.Contains(t, text, "250 tutorials found")
		assert.Contains(t, text, "Showing 60 of 250 tutorials")
		assert.Less(t, len(text), 16000)
	})
}

func TestFourPrimitiveConsolidationAndSoftDeprecation(t *testing.T) {
	t.Run("advertised tool lists expose strictly 4 primitives and exclude offlined tools", func(t *testing.T) {
		wantNames := []string{"browse", "search", "read", "read_code"}
		assert.Equal(t, wantNames, NativeAllToolNames)

		for label, list := range map[string][]ToolDefinition{
			"single": NativeToolsList,
			"hub":    NativeHubToolsList,
			"bundle": NativeBundleToolsList,
		} {
			got := make([]string, len(list))
			for i, td := range list {
				got[i] = td.Name
			}
			assert.Equal(t, wantNames, got, "mismatch on %s", label)
		}

		for _, offlined := range []string{"list_chapter_versions", "dissect_code", "verify_claim"} {
			_, inCanon := toolCanonicalName[offlined]
			assert.False(t, inCanon, "offlined tool %s must not be in toolCanonicalName", offlined)
		}
	})

	store, ts := setupHubTestFixture(t)
	store.docContent["doc-1"] = str("# Kit Overview\n\nWelcome to Kit framework")
	store.conceptRich = []ConceptRichNode{
		{ID: "c1", ConceptName: "Router", Category: "architecture", DocumentPath: str("README.md")},
	}

	tests := []struct {
		name     string
		route    string
		toolName string
		args     string
		wantErr  bool
		contains []string
	}{
		{
			name:     "canonical browse on Hub without repository lists tutorials",
			route:    "/api/mcp/hub",
			toolName: "browse",
			args:     `{}`,
			contains: []string{"OpenGits Hub Bookshelf", "octo/kit"},
		},
		{
			name:     "canonical browse on Hub with repository returns repo outline",
			route:    "/api/mcp/hub",
			toolName: "browse",
			args:     `{"repository":"octo/kit"}`,
			contains: []string{"README.md", "components.md"},
		},
		{
			name:     "canonical search(filter=gotchas) runs breaking changes fanout",
			route:    "/api/mcp/hub",
			toolName: "search",
			args:     `{"query":"migration","filter":"gotchas"}`,
			contains: []string{"acme/db", "migration.md"},
		},
		{
			name:     "canonical read with target reads document",
			route:    "/api/mcp/hub",
			toolName: "read",
			args:     `{"repository":"octo/kit","target":"README.md"}`,
			contains: []string{"Kit Overview", "Welcome to Kit framework"},
		},
		{
			name:     "canonical read with concept explores knowledge graph",
			route:    "/api/mcp/hub",
			toolName: "read",
			args:     `{"repository":"octo/kit","concept":"Router","action":"details"}`,
			contains: []string{"Router"},
		},
		{
			name:     "canonical read_code without symbol or path returns guidance error",
			route:    "/api/mcp/octo/kit",
			toolName: "read_code",
			args:     `{}`,
			wantErr:  true,
			contains: []string{`search(filter="symbols")`},
		},
		{
			name:     "soft-deprecated list_resources routes to browse",
			route:    "/api/mcp/octo/kit",
			toolName: "list_resources",
			args:     `{}`,
			contains: []string{"Repository: octo/kit"},
		},
		{
			name:     "soft-deprecated check_breaking_changes routes to search(filter=gotchas)",
			route:    "/api/mcp/hub",
			toolName: "check_breaking_changes",
			args:     `{"query":"migration"}`,
			contains: []string{"acme/db", "migration.md"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := callRead(t, ts, tt.route, tt.toolName, tt.args)
			defer resp.Body.Close()
			text, isErr := parseResultText(t, body)
			assert.Equal(t, tt.wantErr, isErr, "body: %s", text)
			for _, sub := range tt.contains {
				assert.Contains(t, text, sub)
			}
		})
	}
}

func TestHubExcludesTranslatedEditionsWhilePreservingExplicitAccess(t *testing.T) {
	hubOverviewCache = newTTLCache(60*time.Second, 256)
	hubManifestsCache = newTTLCache(60*time.Second, 256)
	store := newReadFakeStore()
	seedAuth(t, store)

	now := time.Now()
	makeRepo := func(id, edition, profileJSON, reviewJSON string) RepoRow {
		return RepoRow{
			ID:          id,
			Owner:       "zai-org",
			Repo:        "zcode",
			Branch:      "main",
			Edition:     edition,
			McpStatus:   "ACTIVE",
			Category:    "AI",
			IsPublic:    true,
			RepoProfile: json.RawMessage(profileJSON),
			ReviewLlm:   json.RawMessage(reviewJSON),
		}
	}

	comp := makeRepo("r-comp", "ed_comp", `{"editionLabel":"深度剖析讲法"}`, `{"archetype":"BALANCED"}`)
	deep := makeRepo("r-deep", "ed_deep", `{"editionLabel":"深度剖析讲法"}`, `{"archetype":"CODE_DIVER"}`)
	macro := makeRepo("r-macro", "ed_macro", `{"editionLabel":"深度剖析讲法"}`, `{"archetype":"SYSTEM_ARCHITECT"}`)
	deepEN := makeRepo("r-deep-en", "ed_deep_en", `{"translationOfRepositoryId":"r-deep","editionLabel":"深度剖析讲法"}`, `{"archetype":"CODE_DIVER"}`)
	deepJA := makeRepo("r-deep-ja", "ed_deep_ja", `{"translationOfRepositoryId":"r-deep","editionLabel":"深度剖析讲法"}`, `{"archetype":"CODE_DIVER"}`)

	store.bookshelfRepos["u1"] = []BookshelfRepoRow{
		{RepoRow: comp, UpdatedAt: now},
		{RepoRow: deep, UpdatedAt: now},
		{RepoRow: macro, UpdatedAt: now},
		{RepoRow: deepEN, UpdatedAt: now},
		{RepoRow: deepJA, UpdatedAt: now},
	}

	store.bookshelfResolved["u1|zai-org/zcode@ed_deep_en"] = &ResolvedRepo{
		Repository: deepEN,
		Documents:  []DocMeta{{ID: "doc-en-1", Path: "README.md", Title: "Overview EN"}},
	}
	store.docContent["doc-en-1"] = str("# Overview EN\n\nTranslated chapter content.")

	ts := readTestServer(t, store, nil)

	svc := &readService{store: store}
	manifests := svc.buildHubManifestsUncached(context.Background(), "u1")
	require.Len(t, manifests, 3)
	var labels []string
	for _, m := range manifests {
		identity := m["identity"].(map[string]any)
		assert.NotEqual(t, "r-deep-en", identity["id"])
		assert.NotEqual(t, "r-deep-ja", identity["id"])
		labels = append(labels, fmt.Sprint(identity["editionLabel"]))
	}
	assert.ElementsMatch(t, []string{"深度剖析讲法 · 全能综合", "深度剖析讲法 · 深度源码", "深度剖析讲法 · 宏观架构"}, labels)

	tests := []struct {
		name        string
		kind        string
		uriOrTool   string
		args        string
		contains    []string
		notContains []string
	}{
		{
			name:        "hub overview lists only 3 pedagogical editions with distinct archetype labels",
			kind:        "resource",
			uriOrTool:   "hub://overview",
			contains:    []string{"Total Tutorials on Hub: 3", "深度剖析讲法 · 全能综合", "深度剖析讲法 · 深度源码", "深度剖析讲法 · 宏观架构", "zai-org/zcode@ed_deep"},
			notContains: []string{"ed_deep_en", "ed_deep_ja"},
		},
		{
			name:        "list_resources lists only 3 pedagogical editions with distinct archetype labels",
			kind:        "tool",
			uriOrTool:   "list_resources",
			args:        `{}`,
			contains:    []string{"3 tutorials found", "深度剖析讲法 · 全能综合", "深度剖析讲法 · 深度源码", "深度剖析讲法 · 宏观架构", "zai-org/zcode@ed_deep"},
			notContains: []string{"ed_deep_en", "ed_deep_ja"},
		},
		{
			name:      "explicit @edition read still reaches translated edition",
			kind:      "tool",
			uriOrTool: "read",
			args:      `{"repository":"zai-org/zcode@ed_deep_en","target":"README.md"}`,
			contains:  []string{"Overview EN", "Translated chapter content"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				resp  *http.Response
				body  string
				text  string
				isErr bool
			)
			if tt.kind == "resource" {
				resp, body = callHubResource(t, ts, "/api/mcp/hub", tt.uriOrTool)
				text, isErr = parseResourceText(t, body)
			} else {
				resp, body = callRead(t, ts, "/api/mcp/hub", tt.uriOrTool, tt.args)
				text, isErr = parseResultText(t, body)
			}
			defer resp.Body.Close()
			assert.False(t, isErr, "body: %s", text)
			for _, sub := range tt.contains {
				assert.Contains(t, text, sub)
			}
			for _, sub := range tt.notContains {
				assert.NotContains(t, text, sub)
			}
		})
	}
}

type contentTypeAwareFakeStore struct {
	*readFakeStore
	chunkTypes map[string]string
}

func hubTestServer(t *testing.T, store Store) *httptest.Server {
	t.Helper()
	cfg := Config{
		Addr: "127.0.0.1:0", InternalToken: "test-internal-token",
		UpstreamSkipHeader: "x-mcp-quota-checked", ProxyTimeoutMs: 2000, PoolMax: 2,
	}
	srv := newServer(cfg, store)
	ts := httptest.NewServer(srv.routes(http.HandlerFunc(srv.handleRoot)))
	t.Cleanup(ts.Close)
	return ts
}

func (f *contentTypeAwareFakeStore) SearchChunks(ctx context.Context, req SearchChunksRequest) ([]SearchChunkHit, error) {
	innerReq := req
	innerReq.GotchasOnly = false
	hits, err := f.readFakeStore.SearchChunks(ctx, innerReq)
	f.mu.Lock()
	f.lastSearchReq = req
	f.mu.Unlock()
	if err != nil {
		return hits, err
	}

	if req.GotchasOnly {
		rawByID := make(map[string]rawChunkRow, len(f.chunksIndex))
		for _, row := range f.chunksIndex {
			rawByID[row.ChunkID] = row
		}
		gotchaFiltered := make([]SearchChunkHit, 0, len(hits))
		for _, h := range hits {
			if f.chunkTypes[h.ChunkID] == "warning" {
				gotchaFiltered = append(gotchaFiltered, h)
				continue
			}
			row := rawByID[h.ChunkID]
			if hasGotchaSignal(h.Title, deref(h.Heading), deref(row.Content)) || hasGotchaSignal("", deref(h.HeadingPath), h.Path) {
				gotchaFiltered = append(gotchaFiltered, h)
			}
		}
		hits = gotchaFiltered
	}

	if len(req.ContentTypes) == 0 {
		return hits, nil
	}
	allowed := make(map[string]bool, len(req.ContentTypes))
	for _, ct := range req.ContentTypes {
		allowed[ct] = true
	}
	filtered := make([]SearchChunkHit, 0, len(hits))
	for _, h := range hits {
		if allowed[f.chunkTypes[h.ChunkID]] {
			filtered = append(filtered, h)
		}
	}
	return filtered, nil
}

func TestThematicSliceScopeAndFanout(t *testing.T) {
	t.Run("foldScopeRows keeps thematic slices uncollapsed while collapsing full_repo editions", func(t *testing.T) {
		now := time.Now()
		tests := []struct {
			name         string
			rows         []BookshelfRepoRow
			wantGroups   int
			wantKeys     []string
			wantGroupLen map[string]int
		}{
			{
				name: "ed_fq_ prefix slices stay uncollapsed",
				rows: []BookshelfRepoRow{
					{RepoRow: RepoRow{ID: "r1", Owner: "Octo", Repo: "Argo", Branch: "main", Edition: "ed_fq_rollout"}, LastReadAt: now},
					{RepoRow: RepoRow{ID: "r2", Owner: "octo", Repo: "argo", Branch: "main", Edition: "ed_fq_workflow"}, LastReadAt: now.Add(-time.Hour)},
				},
				wantGroups: 2,
				wantKeys:   []string{"octo/argo@main#ed_fq_rollout", "octo/argo@main#ed_fq_workflow"},
			},
			{
				name: "intentMode thematic_slice stays uncollapsed without ed_fq_ prefix",
				rows: []BookshelfRepoRow{
					{RepoRow: RepoRow{ID: "r1", Owner: "octo", Repo: "argo", Branch: "main", Edition: "ed_custom_a", RepoProfile: json.RawMessage(`{"intentMode":"thematic_slice"}`)}},
					{RepoRow: RepoRow{ID: "r2", Owner: "octo", Repo: "argo", Branch: "main", Edition: "ed_custom_b", RepoProfile: json.RawMessage(`{"intentMode":"thematic_slice"}`)}},
				},
				wantGroups: 2,
				wantKeys:   []string{"octo/argo@main#ed_custom_a", "octo/argo@main#ed_custom_b"},
			},
			{
				name: "full_repo multi-editions collapse separately from thematic slice",
				rows: []BookshelfRepoRow{
					{RepoRow: RepoRow{ID: "base", Owner: "octo", Repo: "argo", Branch: "main", Edition: "", RepoProfile: json.RawMessage(`{"intentMode":"full_repo"}`)}},
					{RepoRow: RepoRow{ID: "deep", Owner: "octo", Repo: "argo", Branch: "main", Edition: "ed_deep", RepoProfile: json.RawMessage(`{"intentMode":"full_repo"}`)}},
					{RepoRow: RepoRow{ID: "slice", Owner: "octo", Repo: "argo", Branch: "main", Edition: "ed_fq_rollout"}},
				},
				wantGroups:   2,
				wantKeys:     []string{"octo/argo@main", "octo/argo@main#ed_fq_rollout"},
				wantGroupLen: map[string]int{"octo/argo@main": 2, "octo/argo@main#ed_fq_rollout": 1},
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				groups := foldScopeRows(tt.rows)
				require.Len(t, groups, tt.wantGroups)
				gotKeys := make([]string, len(groups))
				for i, g := range groups {
					gotKeys[i] = g.Key
					if wantLen, ok := tt.wantGroupLen[g.Key]; ok {
						assert.Len(t, g.Rows, wantLen)
					}
				}
				assert.Equal(t, tt.wantKeys, gotKeys)
			})
		}
	})

	t.Run("fanout search and selectDiverseTopHits isolate orthogonal @edition slices", func(t *testing.T) {
		store := newReadFakeStore()
		seedAuth(t, store)
		now := time.Now()
		store.bookshelfRepos["u1"] = []BookshelfRepoRow{
			{
				RepoRow: RepoRow{
					ID: "repo-rollout", Owner: "octo", Repo: "argo", Branch: "main",
					Edition: "ed_fq_rollout", McpStatus: "ACTIVE", IsPublic: true,
					RepoProfile: json.RawMessage(`{"editionLabel":"Rollout 专题","intentMode":"thematic_slice"}`),
				},
				UpdatedAt: now,
			},
			{
				RepoRow: RepoRow{
					ID: "repo-workflows", Owner: "octo", Repo: "argo", Branch: "main",
					Edition: "ed_fq_workflows", McpStatus: "ACTIVE", IsPublic: true,
					RepoProfile: json.RawMessage(`{"editionLabel":"Workflow 专题","intentMode":"thematic_slice"}`),
				},
				UpdatedAt: now,
			},
		}
		store.chunksIndex = []rawChunkRow{
			{ChunkID: "c-r1", DocID: "d-r1", RepositoryID: "repo-rollout", Owner: "octo", Repo: "argo", Heading: str("Canary"), HeadingPath: str("rollout.md#Canary"), Content: str("argo canary analysis"), Title: str("Rollout"), Path: str("rollout.md")},
			{ChunkID: "c-w1", DocID: "d-w1", RepositoryID: "repo-workflows", Owner: "octo", Repo: "argo", Heading: str("DAG"), HeadingPath: str("workflow.md#DAG"), Content: str("argo dag analysis"), Title: str("Workflow"), Path: str("workflow.md")},
		}

		ts := readTestServer(t, store, nil)
		resp, body := callRead(t, ts, "/api/mcp/hub", "search", `{"query":"analysis"}`)
		defer resp.Body.Close()
		text, isErr := parseResultText(t, body)
		require.False(t, isErr)
		assert.ElementsMatch(t, []string{"repo-rollout", "repo-workflows"}, store.lastSearchReq.RepositoryIDs)
		assert.Contains(t, text, "[Source: octo/argo@ed_fq_rollout · 讲法: Rollout 专题]")
		assert.Contains(t, text, "[Source: octo/argo@ed_fq_workflows · 讲法: Workflow 专题]")

		var synthetic []FanoutLocatorHit
		for i := 0; i < 5; i++ {
			synthetic = append(synthetic, FanoutLocatorHit{
				LocatorHit: LocatorHit{ID: fmt.Sprintf("r-%d", i), Path: fmt.Sprintf("r%d.md", i), Similarity: 0.9 - float64(i)*0.01},
				Owner:      "octo", Repo: "argo", Edition: "ed_fq_rollout",
			})
		}
		for i := 0; i < 2; i++ {
			synthetic = append(synthetic, FanoutLocatorHit{
				LocatorHit: LocatorHit{ID: fmt.Sprintf("w-%d", i), Path: fmt.Sprintf("w%d.md", i), Similarity: 0.7 - float64(i)*0.01},
				Owner:      "octo", Repo: "argo", Edition: "ed_fq_workflows",
			})
		}
		diverse := selectDiverseTopHits(synthetic, 5, hubSearchMaxHitsPerRepo)
		require.Len(t, diverse, 5)
		edCounts := map[string]int{}
		for _, h := range diverse {
			edCounts[h.Edition]++
		}
		assert.Equal(t, 3, edCounts["ed_fq_rollout"])
		assert.Equal(t, 2, edCounts["ed_fq_workflows"])
	})
}

func TestHubBookshelfDiscriminativeProjection(t *testing.T) {
	now := time.Now()
	navSixChapters := json.RawMessage(`[
		{"title":"Intro Architecture","summary":"s1"},
		{"title":"Rollout Controller","summary":"s2"},
		{"title":"Canary Analysis","summary":"s3"},
		{"title":"Traffic Routing","summary":"s4"},
		{"title":"Metrics Verification","summary":"s5"},
		{"title":"BlueGreen Appendix","summary":"s6"}
	]`)

	tests := []struct {
		name        string
		repos       []BookshelfRepoRow
		args        string
		contains    []string
		notContains []string
	}{
		{
			name: "projects Focus and top 5 Topics while suppressing generic Best Used For",
			repos: []BookshelfRepoRow{
				{
					RepoRow: RepoRow{
						ID: "r1", Owner: "octo", Repo: "argo", Branch: "main", Edition: "ed_fq_rollout",
						McpStatus: "ACTIVE", Category: "Infra", IsPublic: true,
						RepoProfile: json.RawMessage(`{"intentMode":"thematic_slice"}`),
						ReviewLlm:   json.RawMessage(`{"focusSummary":"Progressive canary rollout controller internals"}`),
						NavTree:     navSixChapters,
					},
					UpdatedAt: now,
				},
			},
			args: `{}`,
			contains: []string{
				"- Focus: Progressive canary rollout controller internals",
				"- Topics: Intro Architecture | Rollout Controller | Canary Analysis | Traffic Routing | Metrics Verification",
			},
			notContains: []string{"BlueGreen Appendix", "Best Used For", "architectural patterns and concepts"},
		},
		{
			name: "suppresses DB-persisted generic BestUsedFor when Topics exist",
			repos: []BookshelfRepoRow{
				{
					RepoRow: RepoRow{
						ID: "r2", Owner: "octo", Repo: "kit", Branch: "main",
						McpStatus: "ACTIVE", Category: "Framework", IsPublic: true,
						NavTree: json.RawMessage(`[{"title":"State Store","summary":"s1"}]`),
					},
					BestUsedFor: defaultBestUsedFor("octo/kit", "octo", "kit", false),
					UpdatedAt:   now,
				},
			},
			args:        `{}`,
			contains:    []string{"- Topics: State Store"},
			notContains: []string{"Best Used For", "Learn octo/kit architectural patterns"},
		},
		{
			name: "keeps non-generic custom BestUsedFor alongside Focus",
			repos: []BookshelfRepoRow{
				{
					RepoRow: RepoRow{
						ID: "r3", Owner: "octo", Repo: "kit", Branch: "main",
						McpStatus: "ACTIVE", Category: "Framework", IsPublic: true,
						RepoProfile: json.RawMessage(`{"focusSummary":"Reactive rendering engine"}`),
					},
					BestUsedFor: []string{"Custom UI compiler tuning"},
					UpdatedAt:   now,
				},
			},
			args:     `{}`,
			contains: []string{"- Focus: Reactive rendering engine", "- Best Used For:", "Custom UI compiler tuning"},
		},
		{
			name: "falls back to defaultBestUsedFor when both Focus and Topics are empty",
			repos: []BookshelfRepoRow{
				{
					RepoRow: RepoRow{
						ID: "r4", Owner: "octo", Repo: "kit", Branch: "main",
						McpStatus: "ACTIVE", Category: "Framework", IsPublic: true,
					},
					UpdatedAt: now,
				},
			},
			args:     `{}`,
			contains: []string{"- Best Used For:", "Learn octo/kit architectural patterns and concepts"},
		},
		{
			name: "query filter matches focusSummary and chapter titles across custom topics",
			repos: []BookshelfRepoRow{
				{
					RepoRow: RepoRow{
						ID: "r-rollout", Owner: "octo", Repo: "argo", Branch: "main", Edition: "ed_fq_rollout",
						McpStatus: "ACTIVE", Category: "Infra", IsPublic: true,
						ReviewLlm: json.RawMessage(`{"focusSummary":"Canary rollout analysis"}`),
						NavTree:   navSixChapters,
					},
					UpdatedAt: now,
				},
				{
					RepoRow: RepoRow{
						ID: "r-other", Owner: "octo", Repo: "argo", Branch: "main", Edition: "ed_fq_events",
						McpStatus: "ACTIVE", Category: "Infra", IsPublic: true,
						ReviewLlm: json.RawMessage(`{"focusSummary":"Event bus triggers"}`),
						NavTree:   json.RawMessage(`[{"title":"EventSource","summary":"s"}]`),
					},
					UpdatedAt: now,
				},
			},
			args:        `{"query":"Rollout"}`,
			contains:    []string{"octo/argo@ed_fq_rollout"},
			notContains: []string{"octo/argo@ed_fq_events"},
		},
		{
			name: "query filter matches later chapter title in NavTree",
			repos: []BookshelfRepoRow{
				{
					RepoRow: RepoRow{
						ID: "r-rollout", Owner: "octo", Repo: "argo", Branch: "main", Edition: "ed_fq_rollout",
						McpStatus: "ACTIVE", Category: "Infra", IsPublic: true,
						NavTree: navSixChapters,
					},
					UpdatedAt: now,
				},
			},
			args:     `{"query":"BlueGreen"}`,
			contains: []string{"octo/argo@ed_fq_rollout"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newReadFakeStore()
			seedAuth(t, store)
			store.bookshelfRepos["u1"] = tt.repos
			ts := readTestServer(t, store, nil)

			resp, body := callRead(t, ts, "/api/mcp/hub", "browse", tt.args)
			defer resp.Body.Close()
			text, isErr := parseResultText(t, body)
			require.False(t, isErr)
			for _, sub := range tt.contains {
				assert.Contains(t, text, sub)
			}
			for _, sub := range tt.notContains {
				assert.NotContains(t, text, sub)
			}
		})
	}

	t.Run("formatCompactRepoLine prefers ExtractRepositorySummary over description and BestUsedFor", func(t *testing.T) {
		row := BookshelfRepoRow{
			RepoRow: RepoRow{
				ID: "r-compact", Owner: "octo", Repo: "argo", Branch: "main", Edition: "ed_fq_rollout",
				RepoProfile: json.RawMessage(`{"description":"Fallback profile desc"}`),
				ReviewLlm:   json.RawMessage(`{"focusSummary":"Focused canary rollout summary"}`),
			},
			BestUsedFor: []string{"Fallback best used"},
		}
		line := formatCompactRepoLine(row)
		assert.Contains(t, line, "Focused canary rollout summary")
		assert.NotContains(t, line, "Fallback profile desc")
	})
}

func TestHubMultiKeywordSkillCoverage(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name        string
		query       string
		setup       func(s *readFakeStore)
		contains    []string
		notContains []string
	}{
		{
			name:  "single-term fast path uses ResolveConceptNode and canonical read path hint",
			query: "Router",
			setup: func(s *readFakeStore) {
				s.bookshelfRepos["u1"] = []BookshelfRepoRow{
					{RepoRow: RepoRow{ID: "repo-kit", Owner: "octo", Repo: "kit", Branch: "main", McpStatus: "ACTIVE", IsPublic: true}, UpdatedAt: now},
				}
				s.conceptRich = []ConceptRichNode{
					{ID: "c-router", ConceptName: "Router", Category: "architecture", DocumentPath: str("docs/router.md"), HeadingPath: str("Router")},
				}
				s.depEdges = []EdgeRef{{SourceID: "c-base", TargetID: "c-router"}}
			},
			contains: []string{
				"📊 技能覆盖「Router」（1 仓覆盖）",
				"octo/kit: Router (architecture) — 深度: 1 个前置概念 [Address: docs/router.md#Router]",
				`read(concept=..., action="path")`,
			},
			notContains: []string{"explore_concept"},
		},
		{
			name:  "multi-keyword matrix evaluates TaxonomyNodes per @edition with covered and gap sections",
			query: "Rollout, Canary, eBPF",
			setup: func(s *readFakeStore) {
				s.bookshelfRepos["u1"] = []BookshelfRepoRow{
					{
						RepoRow: RepoRow{
							ID: "repo-rollout", Owner: "octo", Repo: "argo", Branch: "main",
							Edition: "ed_fq_rollout", McpStatus: "ACTIVE", IsPublic: true,
							RepoProfile: json.RawMessage(`{"editionLabel":"Rollout 专题"}`),
						},
						UpdatedAt: now,
					},
					{
						RepoRow: RepoRow{
							ID: "repo-workflows", Owner: "octo", Repo: "argo", Branch: "main",
							Edition: "ed_fq_workflows", McpStatus: "ACTIVE", IsPublic: true,
							RepoProfile: json.RawMessage(`{"editionLabel":"Workflow 专题"}`),
						},
						UpdatedAt: now,
					},
				}
				s.taxonomy["repo-rollout"] = []TaxonomyNode{
					{ID: "t-rollout", ConceptName: "Rollout Strategy", CanonicalKey: str("rollout"), Category: "workflow", DocumentPath: str("rollout.md"), HeadingPath: str("Strategy")},
					{ID: "t-rollout-2", ConceptName: "Rollout Hooks", Category: "workflow"},
					{ID: "t-canary", ConceptName: "Canary Analysis", Category: "principle", DocumentPath: str("canary.md"), HeadingPath: str("Canary")},
				}
				s.taxonomy["repo-workflows"] = []TaxonomyNode{
					{ID: "t-wf-rollout", ConceptName: "Rollout Trigger", Category: "workflow"},
				}
				s.depEdges = []EdgeRef{{SourceID: "p1", TargetID: "t-rollout"}}
			},
			contains: []string{
				"覆盖 2/3 项技能",
				"已覆盖技能 (2)",
				"octo/argo@ed_fq_rollout (Rollout 专题): Rollout Strategy (workflow)",
				"octo/argo@ed_fq_workflows (Workflow 专题): Rollout Trigger (workflow)",
				"Canary Analysis (principle)",
				"⚠️ 书架盲区 (1)",
				"**ebpf**",
				`read(concept=..., action="path")`,
			},
			notContains: []string{"Rollout Hooks", "explore_concept", "list_resources"},
		},
		{
			name:  "single-term miss in ResolveConceptNode falls back to TaxonomyNodes substring match",
			query: "Strategy",
			setup: func(s *readFakeStore) {
				s.bookshelfRepos["u1"] = []BookshelfRepoRow{
					{RepoRow: RepoRow{ID: "repo-rollout", Owner: "octo", Repo: "argo", Branch: "main", Edition: "ed_fq_rollout", McpStatus: "ACTIVE", IsPublic: true}, UpdatedAt: now},
				}
				s.taxonomy["repo-rollout"] = []TaxonomyNode{
					{ID: "t-rollout", ConceptName: "Rollout Strategy", Category: "workflow"},
				}
			},
			contains: []string{
				"octo/argo@ed_fq_rollout: Rollout Strategy (workflow)",
				"入门级（无前置）",
			},
			notContains: []string{"书架盲区"},
		},
		{
			name:  "multi-keyword completely uncovered renders gaps cleanly instead of empty",
			query: "eBPF WebAssembly",
			setup: func(s *readFakeStore) {
				s.bookshelfRepos["u1"] = []BookshelfRepoRow{
					{RepoRow: RepoRow{ID: "repo-kit", Owner: "octo", Repo: "kit", Branch: "main", McpStatus: "ACTIVE", IsPublic: true}, UpdatedAt: now},
				}
			},
			contains: []string{
				"覆盖 0/2 项技能",
				"⚠️ 书架盲区 (2)",
				"**ebpf**",
				"**webassembly**",
				`search(filter="concept"`,
				"browse",
			},
			notContains: []string{"list_resources", "explore_concept"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newReadFakeStore()
			seedAuth(t, store)
			tt.setup(store)
			ts := hubTestServer(t, store)

			argsJSON, err := json.Marshal(map[string]string{"view": "coverage", "query": tt.query})
			require.NoError(t, err)
			resp, body := callRead(t, ts, "/api/mcp/hub", "browse", string(argsJSON))
			defer resp.Body.Close()
			text, isErr := parseResultText(t, body)
			require.False(t, isErr)
			for _, sub := range tt.contains {
				assert.Contains(t, text, sub)
			}
			for _, sub := range tt.notContains {
				assert.NotContains(t, text, sub)
			}
		})
	}
}

func TestHubBreakingChangesStructuredGate(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name            string
		query           string
		setup           func(s *contentTypeAwareFakeStore)
		contains        []string
		notContains     []string
		wantTypes       []string
		wantGotchasOnly bool
	}{
		{
			name:  "passes GotchasOnly=true with clean query and includes legacy warning chunks",
			query: "timeout",
			setup: func(s *contentTypeAwareFakeStore) {
				s.bookshelfRepos["u1"] = []BookshelfRepoRow{
					{RepoRow: RepoRow{ID: "repo-rollout", Owner: "octo", Repo: "argo", Branch: "main", Edition: "ed_fq_rollout", McpStatus: "ACTIVE", IsPublic: true}, UpdatedAt: now},
				}
				s.chunksIndex = []rawChunkRow{
					{ChunkID: "chk-intro", DocID: "d1", RepositoryID: "repo-rollout", Owner: "octo", Repo: "argo", Heading: str("Overview"), HeadingPath: str("intro.md#Overview"), Content: str("Configure timeout in YAML."), Title: str("Overview"), Path: str("intro.md")},
					{ChunkID: "chk-warn", DocID: "d2", RepositoryID: "repo-rollout", Owner: "octo", Repo: "argo", Heading: str("Timeout Changes"), HeadingPath: str("upgrade.md#Timeout"), Content: str("Default timeout reduced to 5s in v2."), Title: str("Upgrade Notes"), Path: str("upgrade.md")},
				}
				s.chunkTypes["chk-warn"] = "warning"
			},
			contains:        []string{"[Source: octo/argo@ed_fq_rollout]", "upgrade.md"},
			notContains:     []string{"intro.md"},
			wantTypes:       nil,
			wantGotchasOnly: true,
		},
		{
			name:  "GotchasOnly matches structural function_impl chunks carrying admonition signals in single pass",
			query: "timeout",
			setup: func(s *contentTypeAwareFakeStore) {
				s.bookshelfRepos["u1"] = []BookshelfRepoRow{
					{RepoRow: RepoRow{ID: "repo-kit", Owner: "octo", Repo: "kit", Branch: "main", McpStatus: "ACTIVE", IsPublic: true}, UpdatedAt: now},
				}
				s.chunksIndex = []rawChunkRow{
					{ChunkID: "chk-intro", DocID: "d1", RepositoryID: "repo-kit", Owner: "octo", Repo: "kit", Heading: str("Kit Overview"), HeadingPath: str("README.md#Overview"), Content: str("Welcome to Kit timeout defaults."), Title: str("Kit Overview"), Path: str("README.md")},
					{ChunkID: "chk-pitfall", DocID: "d2", RepositoryID: "repo-kit", Owner: "octo", Repo: "kit", Heading: str("Pitfalls"), HeadingPath: str("docs/pitfalls.md#Pitfalls"), Content: str("[!WARNING] Timeout behavior changed."), Title: str("Pitfalls"), Path: str("docs/pitfalls.md")},
				}
				s.chunkTypes["chk-pitfall"] = "function_impl"
			},
			contains:        []string{"docs/pitfalls.md", "[Source: octo/kit]"},
			notContains:     []string{"README.md", "Kit Overview"},
			wantTypes:       nil,
			wantGotchasOnly: true,
		},
		{
			name:  "fails closed when neither warning chunks nor gotcha signals match",
			query: "timeout",
			setup: func(s *contentTypeAwareFakeStore) {
				s.bookshelfRepos["u1"] = []BookshelfRepoRow{
					{RepoRow: RepoRow{ID: "repo-kit", Owner: "octo", Repo: "kit", Branch: "main", McpStatus: "ACTIVE", IsPublic: true}, UpdatedAt: now},
				}
				s.chunksIndex = []rawChunkRow{
					{ChunkID: "chk-intro", DocID: "d1", RepositoryID: "repo-kit", Owner: "octo", Repo: "kit", Heading: str("Kit Overview"), HeadingPath: str("README.md#Overview"), Content: str("Welcome to Kit timeout defaults."), Title: str("Kit Overview"), Path: str("README.md")},
				}
			},
			contains:        []string{"No explicit breaking changes or gotchas found", "Try search(query="},
			notContains:     []string{"README.md", "Kit Overview"},
			wantTypes:       nil,
			wantGotchasOnly: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := newReadFakeStore()
			seedAuth(t, base)
			store := &contentTypeAwareFakeStore{
				readFakeStore: base,
				chunkTypes:    map[string]string{},
			}
			tt.setup(store)
			ts := hubTestServer(t, store)

			argsJSON, err := json.Marshal(map[string]string{"query": tt.query, "filter": "gotchas"})
			require.NoError(t, err)
			resp, body := callRead(t, ts, "/api/mcp/hub", "search", string(argsJSON))
			defer resp.Body.Close()
			text, isErr := parseResultText(t, body)
			require.False(t, isErr)
			assert.Equal(t, tt.query, store.lastSearchReq.Query)
			assert.Equal(t, tt.wantTypes, store.lastSearchReq.ContentTypes)
			assert.Equal(t, tt.wantGotchasOnly, store.lastSearchReq.GotchasOnly)
			for _, sub := range tt.contains {
				assert.Contains(t, text, sub)
			}
			for _, sub := range tt.notContains {
				assert.NotContains(t, text, sub)
			}
		})
	}
}

func TestHubZeroMaterializationOutlineAndBestUsedFor(t *testing.T) {
	prevOverview := hubOverviewCache
	prevManifests := hubManifestsCache
	hubOverviewCache = newTTLCache(60*time.Second, 256)
	hubManifestsCache = newTTLCache(60*time.Second, 256)
	t.Cleanup(func() {
		hubOverviewCache = prevOverview
		hubManifestsCache = prevManifests
	})

	now := time.Now()
	zhDefaultBoilerplate := defaultBestUsedForForLang("openai/codex", "openai", "codex", false, "zh-CN")

	t.Run("hydrates NULL Repository.NavTree via ListActiveOutlinesByRepoIDs and suppresses Chinese boilerplate", func(t *testing.T) {
		store := newReadFakeStore()
		seedAuth(t, store)
		store.bookshelfRepos["u1"] = []BookshelfRepoRow{
			{
				RepoRow: RepoRow{
					ID: "r-sandbox", Owner: "openai", Repo: "codex", Branch: "main", Edition: "ed_fq_sandbox",
					McpStatus: "ACTIVE", Category: "CLI", IsPublic: true,
					NavTree:     nil,
					RepoProfile: json.RawMessage(`{"intentMode":"thematic_slice","targetLanguage":"zh-CN","descriptionEn":"Generic OpenAI Codex CLI repo bio","transcriptionPrompt":"拆解 Codex 沙箱隔离策略与审批边界"}`),
				},
				BestUsedFor: zhDefaultBoilerplate,
				UpdatedAt:   now,
			},
			{
				RepoRow: RepoRow{
					ID: "r-unreviewed-zh", Owner: "octo", Repo: "empty-zh", Branch: "main",
					McpStatus: "ACTIVE", Category: "Tools", IsPublic: true,
					NavTree:     nil,
					RepoProfile: json.RawMessage(`{"targetLanguage":"zh-CN"}`),
				},
				UpdatedAt: now,
			},
		}
		store.activeOutlinesByRepo["r-sandbox"] = &ActiveOutlineInfo{
			OutlineID: "ol-sb",
			Version:   1,
			NavTree: json.RawMessage(`[
				{"type":"directory","kind":"part","title":"核心部分","children":[
					{"type":"file","kind":"chapter","title":"Seatbelt 沙箱实现","summary":"macOS sandbox-exec 策略生成","path":"ch1.md"},
					{"type":"file","kind":"chapter","title":"Landlock 隔离与审批流","summary":"Linux 内核规则与审批拦截","path":"ch2.md"}
				]}
			]`),
		}

		ts := readTestServer(t, store, nil)

		respList, bodyList := callRead(t, ts, "/api/mcp/hub", "browse", `{}`)
		defer respList.Body.Close()
		textList, isErr := parseResultText(t, bodyList)
		require.False(t, isErr)
		assert.Contains(t, textList, "- Focus: 拆解 Codex 沙箱隔离策略与审批边界")
		assert.Contains(t, textList, "- Topics: Seatbelt 沙箱实现 | Landlock 隔离与审批流")
		assert.NotContains(t, textList, "核心部分", "Part wrapper must unfold into chapters without polluting Topics")
		assert.NotContains(t, textList, "学习 openai/codex 的核心架构设计与基本概念", "Chinese boilerplate must be suppressed for reviewed/outlined repos")
		assert.Contains(t, textList, "学习 octo/empty-zh 的核心架构设计与基本概念", "unreviewed zh-CN repo with no outline uses targetLanguage default")

		respFilter, bodyFilter := callRead(t, ts, "/api/mcp/hub", "browse", `{"query":"Landlock"}`)
		defer respFilter.Body.Close()
		textFilter, isErr := parseResultText(t, bodyFilter)
		require.False(t, isErr)
		assert.Contains(t, textFilter, "openai/codex@ed_fq_sandbox")
		assert.NotContains(t, textFilter, "octo/empty-zh")

		respOverview, bodyOverview := callHubResource(t, ts, "/api/mcp/hub", "hub://overview")
		defer respOverview.Body.Close()
		textOverview, isErr := parseResourceText(t, bodyOverview)
		require.False(t, isErr)
		assert.Contains(t, textOverview, "**Teaching Chapters (2 chapters):**")
		assert.Contains(t, textOverview, "**Seatbelt 沙箱实现**: macOS sandbox-exec 策略生成")
		assert.NotContains(t, textOverview, "学习 openai/codex 的核心架构设计与基本概念")
		assert.Contains(t, textOverview, "拆解 Codex 沙箱隔离策略与审批边界")

		svc := &readService{store: store}
		manifests := svc.buildHubManifestsUncached(context.Background(), "u1")
		require.Len(t, manifests, 2)
		sbManifest := manifests[0]
		bestUsed, ok := sbManifest["bestUsedFor"].([]string)
		require.True(t, ok)
		assert.NotContains(t, strings.Join(bestUsed, "\n"), "核心架构设计与基本概念")
		assert.Contains(t, strings.Join(bestUsed, "\n"), "核心章节涵盖：Seatbelt 沙箱实现、Landlock 隔离与审批流")
		tc := sbManifest["teachingCapabilities"].(map[string]any)
		chs := tc["chapters"].([]chapterLite)
		require.Len(t, chs, 2)
		assert.Equal(t, "Seatbelt 沙箱实现", chs[0].Title)
	})

	t.Run("isGenericBestUsedFor detects Chinese and English templates while keeping custom bullets", func(t *testing.T) {
		tests := []struct {
			name  string
			items []string
			want  bool
		}{
			{name: "empty slice is generic", items: nil, want: true},
			{name: "english default template", items: defaultBestUsedFor("octo/kit", "octo", "kit", false), want: true},
			{name: "english web-docs default template", items: defaultBestUsedFor("React", "web-docs", "web-react", true), want: true},
			{name: "chinese default template", items: defaultBestUsedForForLang("octo/kit", "octo", "kit", false, "zh-CN"), want: true},
			{name: "chinese web-docs default template", items: defaultBestUsedForForLang("React", "web-docs", "web-react", true, "zh-CN"), want: true},
			{name: "custom authored bullet preserved", items: []string{"Deep dive into Landlock seccomp sandbox rules"}, want: false},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				assert.Equal(t, tt.want, isGenericBestUsedFor(tt.items, "octo/kit", "octo", "kit", false))
			})
		}
	})
}
