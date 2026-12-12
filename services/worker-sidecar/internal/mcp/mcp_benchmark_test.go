package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMcpPhases1To4_QuantitativeBenchmarks(t *testing.T) {
	t.Run("Phase 1: all 4 tools declare readOnlyHint annotations and Hub schema stays compact", func(t *testing.T) {
		for scope, list := range map[string][]ToolDefinition{
			"single": NativeToolsList,
			"hub":    NativeHubToolsList,
			"bundle": NativeBundleToolsList,
		} {
			require.Len(t, list, 4, scope)
			for _, td := range list {
				require.NotNil(t, td.Annotations, "%s.%s must declare MCP annotations", scope, td.Name)
				assert.True(t, td.Annotations.ReadOnlyHint, "%s.%s must set readOnlyHint=true", scope, td.Name)
				assert.False(t, td.Annotations.DestructiveHint)
				assert.True(t, td.Annotations.IdempotentHint)
				assert.False(t, td.Annotations.OpenWorldHint)
			}
		}

		rawHub, err := json.Marshal(NativeHubToolsList)
		require.NoError(t, err)
		hubSchemaTokens := EstimateTokens(string(rawHub))
		assert.Less(t, hubSchemaTokens, 1550, "Hub 4-tool schema static tax should stay compact (<1550 tokens), got %d", hubSchemaTokens)
	})

	t.Run("Phase 1: progressive digest cuts oversized chapter first-turn tokens by >70%", func(t *testing.T) {
		var giant strings.Builder
		giant.WriteString("# Chapter 2: Session Lifecycle\n\nThis chapter explains the session state machine and abort invariants.\n\n")
		giant.WriteString("## 1. State Machine\n\n")
		giant.WriteString(strings.Repeat("Detailed architectural narrative about event loop scheduling and state transitions. ", 65))
		giant.WriteString("\n\n> [!WARNING] Never drop the abort channel before emit_abort_event completes.\n\n")
		giant.WriteString("```rust\n// codex-rs/core/src/session.rs#handle_task_abort (L10-L95)\npub fn handle_task_abort(&self) {}\n```\n\n")
		giant.WriteString("## 2. Recovery Protocol\n\n")
		giant.WriteString(strings.Repeat("Recovery protocol walkthrough covering retries, timeouts, and shutdown hooks. ", 65))
		fullDoc := giant.String()
		require.Greater(t, len([]rune(fullDoc)), 8000)

		docID := "doc-giant"
		docPath := "chapters/02-session.mdx"
		fake := newReadFakeStore()
		fake.docContent[docID] = &fullDoc
		svc := newReadService(fake)

		resolved := &ResolvedRepo{
			Repository: RepoRow{
				ID:                "repo-1",
				Owner:             "openai",
				Repo:              "codex",
				Branch:            "main",
				GitSha:            "deadbeef1234567",
				HasUpstreamUpdate: true,
				UpdatedAt:         time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
			},
			Documents: []DocMeta{{ID: docID, Path: docPath, Title: "Session Lifecycle"}},
		}

		// Omitted aspect triggers progressive digest automatically.
		digestRes := svc.runRead(context.Background(), resolved, "u1", "codex", docPath, "", UserQuota{})
		assert.False(t, digestRes.IsError)
		assert.Contains(t, digestRes.Text, "[Pinned: openai/codex@deadbee · synced 2026-12-07 · ⚠ upstream ahead]")
		assert.Contains(t, digestRes.Text, "Progressive Digest")
		assert.Contains(t, digestRes.Text, "`chapters/02-session.mdx#1. State Machine`")
		assert.Contains(t, digestRes.Text, "Never drop the abort channel")
		assert.Contains(t, digestRes.Text, "`handle_task_abort`")

		fullRes := svc.runRead(context.Background(), resolved, "u1", "codex", docPath, "full", UserQuota{})
		digestTokens := EstimateTokens(digestRes.Text)
		fullTokens := EstimateTokens(fullRes.Text)
		assert.Less(t, digestTokens*3, fullTokens, "progressive digest (%d tok) should be <1/3 of full read (%d tok)", digestTokens, fullTokens)
	})

	t.Run("Phase 2: read_code traces 4-hop cross-file call path in 1 tool call", func(t *testing.T) {
		tmpGraph := t.TempDir()
		t.Setenv("SEMANTIC_GRAPH_DIR", tmpGraph)
		owner, repo, sha := "openai", "codex-trace", "abcdef1234"

		artifact := &rsg.SemanticGraphArtifact{
			Version: 2,
			Nodes: []rsg.SemanticGraphArtifactNode{
				{Path: "cli/main.rs", Role: rsg.RoleEntryPoint, PageRank: 0.4, IsBackbone: true},
				{Path: "core/loop.rs", Role: rsg.RolePipelineFlow, PageRank: 0.6, IsBackbone: true},
				{Path: "core/session.rs", Role: rsg.RoleCoreContract, PageRank: 0.9, IsBackbone: true},
				{Path: "core/events.rs", Role: rsg.RoleLeafUtility, PageRank: 0.3},
			},
			SymbolsByFile: map[string][]rsg.SymbolEntry{
				"cli/main.rs":     {{Name: "run_cli", Kind: "function", StartLine: 1, EndLine: 20}},
				"core/loop.rs":    {{Name: "submission_loop", Kind: "function", StartLine: 10, EndLine: 50}},
				"core/session.rs": {{Name: "handle_task_abort", Kind: "function", StartLine: 15, EndLine: 60}, {Name: "emit_abort_event", Kind: "function", StartLine: 65, EndLine: 80}},
				"core/events.rs":  {{Name: "flush_channel", Kind: "function", StartLine: 5, EndLine: 18}},
			},
			CallEdges: []rsg.CallEdge{
				{CallerFile: "cli/main.rs", CallerSymbol: "run_cli", CalleeFile: "core/loop.rs", CalleeSymbol: "submission_loop"},
				{CallerFile: "core/loop.rs", CallerSymbol: "submission_loop", CalleeFile: "core/session.rs", CalleeSymbol: "handle_task_abort"},
				{CallerFile: "core/session.rs", CallerSymbol: "handle_task_abort", CalleeFile: "core/session.rs", CalleeSymbol: "emit_abort_event"},
				{CallerFile: "core/session.rs", CallerSymbol: "emit_abort_event", CalleeFile: "core/events.rs", CalleeSymbol: "flush_channel"},
			},
		}
		_, err := rsg.SaveSemanticGraphArtifact(tmpGraph, owner, repo, sha, artifact)
		require.NoError(t, err)

		fake := newReadFakeStore()
		fake.repoGitSha.owner = owner
		fake.repoGitSha.repo = repo
		fake.repoGitSha.sha = sha
		fake.repoGitSha.ok = true
		svc := newReadService(fake)
		resolved := &ResolvedRepo{
			Repository: RepoRow{ID: "r-trace", Owner: owner, Repo: repo, Branch: "main", GitSha: sha},
		}

		fromSym := "run_cli"
		toSym := "flush_channel"
		res := svc.runReadSymbol(context.Background(), resolved, "u1", "codex", readSymbolArgs{
			Symbol:   &fromSym,
			ToSymbol: &toSym,
		})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "Call Path Trace: `run_cli` → `flush_channel`")
		assert.Contains(t, res.Text, "**Hops**: 4")
		assert.Contains(t, res.Text, "`cli/main.rs#run_cli (L1)` → `core/loop.rs#submission_loop (L10)` [cross-file]")
		assert.Contains(t, res.Text, "`core/session.rs#emit_abort_event (L65)` → `core/events.rs#flush_channel (L5)` [cross-file]")
	})

	t.Run("Phase 2: Hub multi-repo comma scoping isolates workspace dependencies and fuses RSG symbols", func(t *testing.T) {
		tmpGraph := t.TempDir()
		t.Setenv("SEMANTIC_GRAPH_DIR", tmpGraph)
		sha := "beefcafe99"
		artifact := &rsg.SemanticGraphArtifact{
			Version: 2,
			Nodes:   []rsg.SemanticGraphArtifactNode{{Path: "src/auth.go", Role: rsg.RoleCoreContract, PageRank: 0.9, IsBackbone: true}},
			SymbolsByFile: map[string][]rsg.SymbolEntry{
				"src/auth.go": {{Name: "VerifyJwtToken", Kind: "function", StartLine: 10, EndLine: 40, Exported: true}},
			},
		}
		_, err := rsg.SaveSemanticGraphArtifact(tmpGraph, "acme", "auth-kit", sha, artifact)
		require.NoError(t, err)

		fake := newReadFakeStore()
		fake.bookshelfRepos["u1"] = []BookshelfRepoRow{
			{RepoRow: RepoRow{ID: "r1", Owner: "acme", Repo: "auth-kit", Branch: "main", GitSha: sha, RepoProfile: json.RawMessage(`{"gitSha":"` + sha + `"}`), IsPublic: true}},
			{RepoRow: RepoRow{ID: "r2", Owner: "other", Repo: "noise-lib", Branch: "main", IsPublic: true}},
		}
		titleA, pathA, contentA := "Auth Guide", "docs/auth.md", "VerifyJwtToken validates bearer tokens."
		titleB, pathB, contentB := "Noise Guide", "docs/noise.md", "VerifyJwtToken mentioned in unrelated repo."
		rank := 0.9
		fake.chunksIndex = []rawChunkRow{
			{ChunkID: "c1", DocID: "d1", RepositoryID: "r1", Owner: "acme", Repo: "auth-kit", Title: &titleA, Path: &pathA, Content: &contentA, FtsRank: &rank},
			{ChunkID: "c2", DocID: "d2", RepositoryID: "r2", Owner: "other", Repo: "noise-lib", Title: &titleB, Path: &pathB, Content: &contentB, FtsRank: &rank},
		}

		svc := newReadService(fake)
		q := "VerifyJwtToken"
		reposScope := "acme/auth-kit,nonexistent/dep"
		res := svc.runHubSearch(context.Background(), "u1", "codex", searchCallArgs{
			Query:      &q,
			Repository: &reposScope,
		})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "acme/auth-kit")
		assert.NotContains(t, res.Text, "other/noise-lib")
		assert.Contains(t, res.Text, "Matching AST Code Symbols Across Hub")
		assert.Contains(t, res.Text, "`VerifyJwtToken`")
	})

	t.Run("Phase 2: resources/templates/list and opengits:// resources/read work over JSON-RPC", func(t *testing.T) {
		fake := newReadFakeStore()
		fake.tokens[sha256Hex(goodToken)] = &TokenRecord{TokenID: "t1", UserID: "u1"}
		resolved := &ResolvedRepo{
			Repository: RepoRow{
				ID:       "r-res",
				Owner:    "octo",
				Repo:     "kit",
				Branch:   "main",
				IsPublic: true,
			},
			Documents: []DocMeta{{ID: "d1", Path: "README.md", Title: "Overview"}},
		}
		fake.resolved["octo/kit"] = resolved

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		defer upstream.Close()

		srv := newServer(Config{UpstreamURL: upstream.URL}, fake)
		ts := httptest.NewServer(srv.routes(http.HandlerFunc(srv.handleRoot)))
		defer ts.Close()

		postRPC := func(path, payload string) map[string]any {
			req, err := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewBufferString(payload))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+goodToken)
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			var out map[string]any
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
			return out
		}

		tplResp := postRPC("/api/mcp/hub", `{"jsonrpc":"2.0","id":1,"method":"resources/templates/list"}`)
		tplResult, ok := tplResp["result"].(map[string]any)
		require.True(t, ok)
		templates, ok := tplResult["resourceTemplates"].([]any)
		require.True(t, ok)
		assert.GreaterOrEqual(t, len(templates), 4)

		readResp := postRPC("/api/mcp/hub", `{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"opengits://octo/kit/toc"}}`)
		readResultMap, ok := readResp["result"].(map[string]any)
		require.True(t, ok, "expected result, got %v", readResp)
		contents, ok := readResultMap["contents"].([]any)
		require.True(t, ok)
		require.Len(t, contents, 1)
		first := contents[0].(map[string]any)
		assert.Contains(t, first["text"].(string), "Available Documentation in octo/kit")
	})

	t.Run("Phase 4: TelemetryFlywheelSummary aggregates token budgets, truncation rate, and blindspot clusters", func(t *testing.T) {
		entries := []CallLogEntry{
			{ToolName: "search", Status: "SUCCESS", ResponseTokens: 420, Truncated: false, QuerySnippet: "session abort"},
			{ToolName: "search", Status: "BLIND_SPOT", ResponseTokens: 60, Truncated: false, QuerySnippet: "  Missing   Feature  "},
			{ToolName: "search", Status: "BLIND_SPOT", ResponseTokens: 55, Truncated: false, QuerySnippet: "missing feature"},
			{ToolName: "read", Status: "SUCCESS", ResponseTokens: 2800, Truncated: true, QuerySnippet: "chapters/02.mdx"},
		}
		report := ComputeTelemetryFlywheelSummary(entries, 5)
		assert.Equal(t, 4, report.TotalCalls)
		assert.Equal(t, (420+60+55+2800)/4, report.AvgTokens)
		assert.InDelta(t, 0.25, report.TruncationRate, 0.001)
		assert.InDelta(t, 0.50, report.BlindSpotRate, 0.001)
		require.Len(t, report.TopBlindSpots, 1)
		assert.Equal(t, "missing feature", report.TopBlindSpots[0].Query)
		assert.Equal(t, 2, report.TopBlindSpots[0].Count)
		assert.Equal(t, fmt.Sprintf("%d", report.PerTool[0].Calls), "3")
	})
}
