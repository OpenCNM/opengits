package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResourceLinksWireFormatAndBounds(t *testing.T) {
	repo := RepoRow{Owner: "openai", Repo: "codex", Edition: "ed_fq_73392c9b"}

	t.Run("buildSymbolResourceLinks deduplicates, escapes URIs, and caps at 5", func(t *testing.T) {
		syms := []*rsg.SymbolLookupDetail{
			{Name: "SessionTask", File: "codex-rs/core/src/tasks/mod.rs", StartLine: 209, EndLine: 249},
			{Name: "SessionTask", File: "codex-rs/core/src/tasks/mod.rs", StartLine: 209, EndLine: 249}, // dup
			{Name: "Op::Interrupt", File: "codex-rs/protocol/src/protocol.rs", StartLine: 40, EndLine: 55},
			{Name: "run_turn", File: "codex-rs/core/src/session/turn.rs", StartLine: 10, EndLine: 80},
			{Name: "interrupt_task", File: "codex-rs/core/src/tasks/mod.rs", StartLine: 100, EndLine: 150},
			{Name: "handle_task_abort", File: "codex-rs/core/src/tasks/mod.rs", StartLine: 160, EndLine: 200},
			{Name: "extra_overflow", File: "codex-rs/core/src/tasks/mod.rs", StartLine: 210, EndLine: 220},
		}
		links := buildSymbolResourceLinks(repo, syms, true, 5)
		require.Len(t, links, 5)
		assert.Equal(t, "opengits://openai/codex@ed_fq_73392c9b/gotchas", links[0].URI)
		assert.Equal(t, "opengits://openai/codex@ed_fq_73392c9b/symbol/SessionTask", links[1].URI)
		assert.Equal(t, "opengits://openai/codex@ed_fq_73392c9b/symbol/Op::Interrupt", links[2].URI)
		assert.Equal(t, "codex-rs/core/src/tasks/mod.rs (L209-L249)", links[1].Description)
	})

	t.Run("writeCallToolResult emits PR #603 resource_link blocks and stays identical when empty", func(t *testing.T) {
		cases := []struct {
			name          string
			result        readResult
			expectedCount int
		}{
			{
				name:          "no resource links keeps single text block",
				result:        readResult{Text: "plain answer"},
				expectedCount: 1,
			},
			{
				name: "appends resource_link blocks for non-error results",
				result: readResult{
					Text: "symbol summary",
					ResourceLinks: []ResourceLink{
						{URI: "opengits://openai/codex/symbol/SessionTask", Name: "SessionTask", Description: "tasks/mod.rs (L209-L249)"},
					},
				},
				expectedCount: 2,
			},
			{
				name: "omits resource_link blocks when IsError is true",
				result: readResult{
					Text:    "Error: not found",
					IsError: true,
					ResourceLinks: []ResourceLink{
						{URI: "opengits://openai/codex/symbol/SessionTask", Name: "SessionTask"},
					},
				},
				expectedCount: 1,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				writeCallToolResult(rec, json.RawMessage(`1`), tc.result, eraInfo{})
				require.Equal(t, http.StatusOK, rec.Code)

				var decoded struct {
					Result struct {
						Content []map[string]any `json:"content"`
						IsError bool             `json:"isError"`
					} `json:"result"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &decoded))
				require.Len(t, decoded.Result.Content, tc.expectedCount)
				assert.Equal(t, "text", decoded.Result.Content[0]["type"])
				if tc.expectedCount == 2 {
					assert.Equal(t, "resource_link", decoded.Result.Content[1]["type"])
					assert.Equal(t, "opengits://openai/codex/symbol/SessionTask", decoded.Result.Content[1]["uri"])
					assert.Equal(t, "SessionTask", decoded.Result.Content[1]["name"])
					assert.Equal(t, "text/markdown", decoded.Result.Content[1]["mimeType"])
				}
			})
		}
	})
}

type completionTestStore struct {
	*readFakeStore
	artifact *rsg.SemanticGraphArtifact
}

func (c *completionTestStore) LoadSemanticGraph(_ context.Context, _, _, _ string) (*rsg.SemanticGraphArtifact, error) {
	return c.artifact, nil
}

func TestCompletionComplete_TableDriven(t *testing.T) {
	t.Setenv("SEMANTIC_GRAPH_DIR", t.TempDir())
	base := newReadFakeStore()
	base.tokens[sha256Hex("tok_comp")] = &TokenRecord{TokenID: "t1", UserID: "u1"}
	base.bookshelfRepos["u1"] = []BookshelfRepoRow{
		{RepoRow: RepoRow{ID: "r1", Owner: "openai", Repo: "codex", Edition: "ed_fq_73392c9b", IsPublic: true}},
		{RepoRow: RepoRow{ID: "r2", Owner: "openai", Repo: "whisper", IsPublic: true}},
		{RepoRow: RepoRow{ID: "r3", Owner: "zai-org", Repo: "zcode", IsPublic: true}},
	}
	base.bookshelfResolved["u1|openai/codex"] = &ResolvedRepo{
		Repository: RepoRow{ID: "r1", Owner: "openai", Repo: "codex", Edition: "ed_fq_73392c9b", GitSha: "06aeb39000000000000000000000000000000000", IsPublic: true},
	}
	store := &completionTestStore{
		readFakeStore: base,
		artifact: &rsg.SemanticGraphArtifact{
			Nodes: []rsg.SemanticGraphArtifactNode{
				{Path: "codex-rs/core/src/tasks/mod.rs", PageRank: 0.2, Role: rsg.RoleCoreContract},
			},
			SymbolsByFile: map[string][]rsg.SymbolEntry{
				"codex-rs/core/src/tasks/mod.rs": {
					{Name: "SessionTask", Kind: "trait", StartLine: 209, EndLine: 249, Exported: true},
					{Name: "SessionManager", Kind: "struct", StartLine: 10, EndLine: 50, Exported: true},
					{Name: "interrupt_task", Kind: "function", StartLine: 100, EndLine: 140, Exported: true},
				},
			},
		},
	}

	srv := newServer(Config{Addr: ":0", UpstreamURL: "http://127.0.0.1:1"}, store)
	handler := srv.routes(http.HandlerFunc(srv.handleRoot))

	cases := []struct {
		name     string
		params   map[string]any
		expected []string
	}{
		{
			name: "prompt repository completion matches prefix",
			params: map[string]any{
				"ref":      map[string]any{"type": "ref/prompt", "name": "deep_dive"},
				"argument": map[string]any{"name": "repository", "value": "openai/"},
			},
			expected: []string{"openai/codex@ed_fq_73392c9b", "openai/whisper"},
		},
		{
			name: "prompt detail completion",
			params: map[string]any{
				"ref":      map[string]any{"type": "ref/prompt", "name": "deep_dive"},
				"argument": map[string]any{"name": "detail", "value": "br"},
			},
			expected: []string{"brief"},
		},
		{
			name: "resource owner completion",
			params: map[string]any{
				"ref":      map[string]any{"type": "ref/resource", "uri": "opengits://{owner}/{repo}/toc"},
				"argument": map[string]any{"name": "owner", "value": "z"},
			},
			expected: []string{"zai-org"},
		},
		{
			name: "context-aware resource repo completion filtered by owner",
			params: map[string]any{
				"ref":      map[string]any{"type": "ref/resource", "uri": "opengits://{owner}/{repo}/toc"},
				"argument": map[string]any{"name": "repo", "value": ""},
				"context":  map[string]any{"arguments": map[string]string{"owner": "openai"}},
			},
			expected: []string{"codex@ed_fq_73392c9b", "whisper"},
		},
		{
			name: "context-aware symbol completion backed by RSG",
			params: map[string]any{
				"ref":      map[string]any{"type": "ref/resource", "uri": "opengits://{owner}/{repo}/symbol/{symbol}"},
				"argument": map[string]any{"name": "symbol", "value": "Session"},
				"context":  map[string]any{"arguments": map[string]string{"owner": "openai", "repo": "codex"}},
			},
			expected: []string{"SessionManager", "SessionTask"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      42,
				"method":  "completion/complete",
				"params":  tc.params,
			})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/api/mcp/hub", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer tok_comp")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			var resp struct {
				Result completionCompleteResult `json:"result"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			assert.ElementsMatch(t, tc.expected, resp.Result.Completion.Values)
			assert.Equal(t, len(tc.expected), resp.Result.Completion.Total)
			assert.False(t, resp.Result.Completion.HasMore)
		})
	}

	t.Run("initialize advertises completions capability", func(t *testing.T) {
		body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`
		req := httptest.NewRequest(http.MethodPost, "/api/mcp/hub", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer tok_comp")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		require.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), `"completions":{}`)
	})
}

func TestLearningPathBidirectionalAndPostBudgetTelemetry(t *testing.T) {
	t.Run("bidirectional learning path handles successor and depends_on edges", func(t *testing.T) {
		store := newReadFakeStore()
		doc1 := "chapters/01.mdx"
		doc2 := "chapters/02.mdx"
		doc3 := "chapters/03.mdx"
		store.conceptRich = []ConceptRichNode{
			{ID: "n1", ConceptName: "Session 基础", Category: "architecture", DocumentPath: &doc1},
			{ID: "n2", ConceptName: "Turn 调度", Category: "workflow", DocumentPath: &doc2},
			{ID: "n3", ConceptName: "审批沙箱", Category: "principle", DocumentPath: &doc3},
		}
		store.nodesByID["n1"] = ConceptNodeLite{ID: "n1", ConceptName: "Session 基础", Category: "architecture", DocumentPath: &doc1}
		store.nodesByID["n2"] = ConceptNodeLite{ID: "n2", ConceptName: "Turn 调度", Category: "workflow", DocumentPath: &doc2}
		store.nodesByID["n3"] = ConceptNodeLite{ID: "n3", ConceptName: "审批沙箱", Category: "principle", DocumentPath: &doc3}
		store.prereqEdgesAll = []EdgeRef{
			{SourceID: "n1", TargetID: "n2", Type: "successor", Weight: 0.9},
			{SourceID: "n3", TargetID: "n2", Type: "depends_on", Weight: 0.8},
		}

		reader := newReadService(store)
		repo := RepoRow{ID: "r1", Owner: "openai", Repo: "codex"}

		// Foundation node (n1) has no prerequisites but must surface its Next Steps (n2 -> n3).
		resRoot := reader.runLearningPath(context.Background(), repo, "u1", "Codex", "Session 基础")
		assert.False(t, resRoot.IsError)
		assert.Contains(t, resRoot.Text, "后续进阶")
		assert.Contains(t, resRoot.Text, "Turn 调度")
		assert.Contains(t, resRoot.Text, "审批沙箱")

		// Dependent node (n3) connected via depends_on must surface n1 -> n2 as prerequisites.
		resLeaf := reader.runLearningPath(context.Background(), repo, "u1", "Codex", "审批沙箱")
		assert.False(t, resLeaf.IsError)
		assert.Contains(t, resLeaf.Text, "Session 基础")
		assert.Contains(t, resLeaf.Text, "Turn 调度")
		assert.Contains(t, resLeaf.Text, "🎯 审批沙箱")
	})

	t.Run("finalizeToolCall stamps post-budget Truncated=true and FinalTokens onto CallLogEntry", func(t *testing.T) {
		store := newReadFakeStore()
		srv := newServer(Config{Addr: ":0", UpstreamURL: "http://127.0.0.1:1"}, store)

		ctx, slot := withDeferredTelemetry(context.Background())
		srv.reader.recordTelemetry(ctx, CallLogEntry{
			ToolName: "search", UserID: "u1", ClientName: "Codex", RepositoryID: "r1",
			Status: "SUCCESS", ResultCount: 5, ResponseTokens: 5000, Truncated: false, QuerySnippet: "session",
		})
		// Before flush, nothing is written to store.
		assert.Empty(t, store.callLogs)

		budget := 300.0
		call := &preparedToolCall{
			Canonical: "search",
			Args:      readCallArgs{TokenBudget: &budget},
		}
		longText := ""
		for i := 0; i < 400; i++ {
			longText += "Result line with architectural explanation and code reference.\n"
		}
		rec := httptest.NewRecorder()
		srv.finalizeToolCall(ctx, rec, json.RawMessage(`1`), call, readResult{Text: longText}, UserQuota{Role: "USER", TokenCap: 4000}, eraInfo{}, slot)

		require.Len(t, store.callLogs, 1)
		assert.True(t, store.callLogs[0].Truncated, "truncated flag must reflect cognitive budget clipping")
		assert.LessOrEqual(t, store.callLogs[0].ResponseTokens, 320)
		assert.Greater(t, store.callLogs[0].ResponseTokens, 0)
	})
}

var _ = context.Background
