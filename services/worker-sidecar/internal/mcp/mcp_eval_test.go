package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMcpToolSchemas_ZeroRedundantLegacyAliases(t *testing.T) {
	lists := map[string][]ToolDefinition{
		"single": NativeToolsList,
		"hub":    NativeHubToolsList,
		"bundle": NativeBundleToolsList,
	}
	forbiddenByTool := map[string][]string{
		"search":    {"mode", "dimension"},
		"read":      {"path"},
		"read_code": {"file"},
	}

	for scope, tools := range lists {
		t.Run(scope, func(t *testing.T) {
			assert.Len(t, tools, 4)
			for _, td := range tools {
				var schema struct {
					Properties map[string]json.RawMessage `json:"properties"`
				}
				require.NoError(t, json.Unmarshal(td.InputSchema, &schema))
				for _, legacy := range forbiddenByTool[td.Name] {
					_, exists := schema.Properties[legacy]
					assert.False(t, exists, "%s.%s schema must not advertise legacy alias %q", scope, td.Name, legacy)
				}
			}
		})
	}
}

func TestCapFullDocText_ClosesCodeFencesOnTruncation(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("# Giant Chapter\n\nIntro paragraph.\n\n```rust\n")
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&sb, "let step_%03d = compute_next_state(ctx, %d);\n", i, i)
	}
	sb.WriteString("```\n")

	capped := capFullDocText(sb.String())
	assert.Contains(t, capped, "Truncated for context limit")
	// Count ``` markers before the truncation divider; must be even (properly closed).
	bodyBeforeNotice, _, ok := strings.Cut(capped, "\n\n---\n\n... [Truncated")
	require.True(t, ok)
	assert.Equal(t, 0, strings.Count(bodyBeforeNotice, "```")%2, "truncated markdown must not leave an unclosed code fence")
}

// End-to-end real-codebase MCP evaluation covering Loops 1-4:
// - Loop 1: Unified RSG loading + bidirectional Symbol <-> Tutorial/Gotcha anchoring
// - Loop 2: Qualified symbol lookup, Callees, 2-hop blast radius, inline #[test] contracts, Tree-sitter AST folding
// - Loop 3: Unified search(filter="all") fusing docs + RSG AST symbols + Gotcha signal & zero-doc AST fallback
// - Loop 4: browse(view="architecture") emitting cross-file ExecutionSpine
func TestMcpEndToEndEval_RealRustCodebaseLoops1To4(t *testing.T) {
	tmpArchive := t.TempDir()
	tmpGraph := t.TempDir()
	t.Setenv("ARCHIVE_ROOT", tmpArchive)
	t.Setenv("SEMANTIC_GRAPH_DIR", tmpGraph)

	owner, repo, sha := "openai", "codex-eval", "abc12345"

	// Build a realistic multi-file Rust workspace with an oversized 95-line function + inline #[cfg(test)] block.
	var oversizedFn strings.Builder
	oversizedFn.WriteString("pub struct Session {\n    pub id: String,\n}\n\n")
	oversizedFn.WriteString("impl Session {\n")
	oversizedFn.WriteString("    pub fn handle_task_abort(&self, reason: TurnAbortReason) -> bool {\n")
	for i := 0; i < 85; i++ {
		fmt.Fprintf(&oversizedFn, "        let metric_%02d = %d;\n", i, i)
	}
	oversizedFn.WriteString("        if reason == TurnAbortReason::Interrupted {\n")
	oversizedFn.WriteString("            self.emit_abort_event();\n")
	oversizedFn.WriteString("            return true;\n")
	oversizedFn.WriteString("        }\n")
	oversizedFn.WriteString("        self.cleanup_state();\n")
	oversizedFn.WriteString("        false\n")
	oversizedFn.WriteString("    }\n\n")
	oversizedFn.WriteString("    pub fn emit_abort_event(&self) {}\n")
	oversizedFn.WriteString("    pub fn cleanup_state(&self) {}\n")
	oversizedFn.WriteString("}\n\n")
	oversizedFn.WriteString("#[cfg(test)]\nmod tests {\n    #[test]\n    fn abort_interrupted_emits_event() {\n        let s = Session { id: \"s1\".into() };\n        assert!(s.handle_task_abort(TurnAbortReason::Interrupted));\n    }\n}\n")

	sessionPath := "codex-rs/core/src/session.rs"
	fullSessionFile := filepath.Join(tmpArchive, owner, repo, sha, filepath.FromSlash(sessionPath))
	require.NoError(t, os.MkdirAll(filepath.Dir(fullSessionFile), 0755))
	require.NoError(t, os.WriteFile(fullSessionFile, []byte(oversizedFn.String()), 0644))

	// Extract exact line bounds via real Tree-sitter WASM singleton.
	defs := getMcpLanguageDefs()
	require.NotNil(t, defs)
	ast := defs.ExtractFileAst(oversizedFn.String(), sessionPath)
	require.NotEmpty(t, ast.Symbols)

	var abortSym rsg.SymbolEntry
	for _, s := range ast.Symbols {
		if s.Name == "handle_task_abort" {
			abortSym = s
			break
		}
	}
	require.Equal(t, "handle_task_abort", abortSym.Name)
	require.Greater(t, abortSym.EndLine-abortSym.StartLine, 80, "fixture must exceed 80 lines to exercise AST semantic folding")

	artifact := &rsg.SemanticGraphArtifact{
		Version: 2,
		Nodes: []rsg.SemanticGraphArtifactNode{
			{Path: "codex-rs/cli/src/main.rs", Role: rsg.RoleEntryPoint, PageRank: 0.40, IsBackbone: true},
			{Path: "codex-rs/core/src/loop.rs", Role: rsg.RolePipelineFlow, PageRank: 0.65, IsBackbone: true},
			{Path: sessionPath, Role: rsg.RoleCoreContract, PageRank: 0.92, IsBackbone: true},
			{Path: "codex-rs/core/src/events.rs", Role: rsg.RoleLeafUtility, PageRank: 0.30},
		},
		SymbolsByFile: map[string][]rsg.SymbolEntry{
			"codex-rs/cli/src/main.rs":    {{Name: "run_cli", Kind: "function", StartLine: 1, EndLine: 20, Exported: true}},
			"codex-rs/core/src/loop.rs":   {{Name: "submission_loop", Kind: "function", StartLine: 1, EndLine: 40, Exported: true}},
			sessionPath:                   ast.Symbols,
			"codex-rs/core/src/events.rs": {{Name: "flush_channel", Kind: "function", StartLine: 1, EndLine: 15, Exported: true}},
		},
		GoldenSymbols: []rsg.GoldenSymbol{
			{Name: "handle_task_abort", Kind: "function", File: sessionPath, Score: 0.92, Importers: 4},
			{Name: "submission_loop", Kind: "function", File: "codex-rs/core/src/loop.rs", Score: 0.65, Importers: 2},
		},
		CallEdges: []rsg.CallEdge{
			{CallerFile: "codex-rs/cli/src/main.rs", CallerSymbol: "run_cli", CalleeFile: "codex-rs/core/src/loop.rs", CalleeSymbol: "submission_loop"},
			{CallerFile: "codex-rs/core/src/loop.rs", CallerSymbol: "submission_loop", CalleeFile: sessionPath, CalleeSymbol: "handle_task_abort"},
			{CallerFile: sessionPath, CallerSymbol: "handle_task_abort", CalleeFile: sessionPath, CalleeSymbol: "emit_abort_event"},
			{CallerFile: sessionPath, CallerSymbol: "emit_abort_event", CalleeFile: "codex-rs/core/src/events.rs", CalleeSymbol: "flush_channel"},
		},
	}
	_, err := rsg.SaveSemanticGraphArtifact(tmpGraph, owner, repo, sha, artifact)
	require.NoError(t, err)

	chapterMD := fmt.Sprintf(`# 任务中止与优雅退出

本节剖析 `+"`handle_task_abort`"+` 如何在中断发生时保持状态一致。

> [!WARNING] 禁止在未触发 emit_abort_event 前直接 drop 任务句柄，否则客户端会丢失 TurnAbortReason::Interrupted 信号。

`+"```rust\n// %s#handle_task_abort (L%d-L%d)\npub fn handle_task_abort(&self, reason: TurnAbortReason) -> bool {\n    // ...\n}\n```"+`
`, sessionPath, abortSym.StartLine, abortSym.EndLine)

	profileBytes, err := json.Marshal(map[string]any{
		"gitSha": sha,
		"codeClusters": []map[string]any{
			{
				"teachingOrder": 2,
				"title":         "Session & Abort Lifecycle",
				"directories":   []string{"codex-rs/core/src"},
				"files":         []string{"codex-rs/core/src/loop.rs", sessionPath, "codex-rs/core/src/events.rs"},
				"cognitive": map[string]any{
					"phase": "core",
					"goldenSymbols": []cognitive.ModuleGoldenSymbol{
						{Name: "handle_task_abort", File: sessionPath, Kind: "function"},
					},
				},
			},
		},
	})
	require.NoError(t, err)

	docID := "doc-ch02"
	docPath := "chapters/02-abort.mdx"
	heading := "任务中止与优雅退出"
	headingPath := "任务中止与优雅退出"

	fake := newReadFakeStore()
	fake.repoGitSha.owner = owner
	fake.repoGitSha.repo = repo
	fake.repoGitSha.sha = sha
	fake.repoGitSha.ok = true
	fake.docContent[docID] = &chapterMD
	fake.chunks[docID] = []Chunk{
		{Heading: &heading, HeadingPath: &headingPath, Content: chapterMD},
	}
	docTitle := "Session & Abort Lifecycle"
	rank := 0.94
	fake.chunksIndex = []rawChunkRow{
		{
			ChunkID:      "ch-1",
			DocID:        docID,
			RepositoryID: "repo-codex",
			Owner:        owner,
			Repo:         repo,
			Title:        &docTitle,
			Path:         &docPath,
			Heading:      &heading,
			HeadingPath:  &headingPath,
			Content:      &chapterMD,
			FtsRank:      &rank,
		},
	}

	resolved := &ResolvedRepo{
		Repository: RepoRow{
			ID:          "repo-codex",
			Owner:       owner,
			Repo:        repo,
			Branch:      "main",
			RepoProfile: profileBytes,
		},
		Documents: []DocMeta{
			{ID: docID, Path: docPath, Title: "Session & Abort Lifecycle"},
		},
	}
	svc := newReadService(fake)
	ctx := context.Background()

	t.Run("Loop 1+2: read_code supports qualified name, callees, test contracts, and doc/gotcha grounding", func(t *testing.T) {
		sym := "Session::handle_task_abort"
		aspect := "contract"
		res := svc.runReadSymbol(ctx, resolved, "u1", "cursor", readSymbolArgs{Symbol: &sym, Aspect: &aspect})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "Code Symbol: `handle_task_abort`")
		assert.Contains(t, res.Text, "Cross-Module Callers**: codex-rs/core/src/loop.rs")
		assert.Contains(t, res.Text, "Outgoing Callees**: emit_abort_event")
		assert.Contains(t, res.Text, "Behavioral Test Contracts")
		assert.Contains(t, res.Text, "abort_interrupted_emits_event")
		assert.Contains(t, res.Text, "Grounded Tutorial & Design Sections")
		assert.Contains(t, res.Text, docPath+"#"+headingPath)
		assert.Contains(t, res.Text, "Related Gotchas & Invariants")
		assert.Contains(t, res.Text, "emit_abort_event")
	})

	t.Run("Loop 2: read_code architecture mode renders 2-hop causal blast radius", func(t *testing.T) {
		sym := "handle_task_abort"
		aspect := "architecture"
		res := svc.runReadSymbol(ctx, resolved, "u1", "cursor", readSymbolArgs{Symbol: &sym, Aspect: &aspect})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "2-Hop Causal Blast Radius")
		assert.Contains(t, res.Text, "codex-rs/cli/src/main.rs#run_cli")
		assert.Contains(t, res.Text, "codex-rs/core/src/events.rs#flush_channel")
	})

	t.Run("Loop 2: read_code implementation mode AST-folds oversized function without syntax errors", func(t *testing.T) {
		sym := "handle_task_abort"
		aspect := "implementation"
		res := svc.runReadSymbol(ctx, resolved, "u1", "cursor", readSymbolArgs{Symbol: &sym, Aspect: &aspect})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "AST-folded view")
		assert.Contains(t, res.Text, "omitted")
		assert.Contains(t, res.Text, "TurnAbortReason::Interrupted")
	})

	t.Run("Loop 1: read appends zero-materialization anchored code symbols bridge", func(t *testing.T) {
		res := svc.runRead(ctx, resolved, "u1", "cursor", docPath, "full", UserQuota{})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "Anchored Code Symbols")
		assert.Contains(t, res.Text, fmt.Sprintf("`handle_task_abort` in `%s` (L%d-L%d)", sessionPath, abortSym.StartLine, abortSym.EndLine))
	})

	t.Run("Loop 3: search(filter=all) fuses docs + AST symbols + gotcha signal in one call", func(t *testing.T) {
		q := "task abort"
		res := svc.runSearch(ctx, resolved, "u1", "cursor", searchCallArgs{Query: &q})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, docPath)
		assert.Contains(t, res.Text, "Matching AST Code Symbols")
		assert.Contains(t, res.Text, "`handle_task_abort`")
		assert.Contains(t, res.Text, "Gotcha Signal Detected")
	})

	t.Run("Loop 3: search(filter=all) succeeds via RSG AST symbols even when doc FTS has 0 hits", func(t *testing.T) {
		fakeEmpty := newReadFakeStore()
		fakeEmpty.repoGitSha.owner = owner
		fakeEmpty.repoGitSha.repo = repo
		fakeEmpty.repoGitSha.sha = sha
		fakeEmpty.repoGitSha.ok = true
		svcEmpty := newReadService(fakeEmpty)
		q := "flush_channel"
		res := svcEmpty.runSearch(ctx, resolved, "u1", "cursor", searchCallArgs{Query: &q})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "Matching AST Code Symbols")
		assert.Contains(t, res.Text, "`flush_channel`")
	})

	t.Run("Loop 4: browse(view=architecture) emits cross-file ExecutionSpine", func(t *testing.T) {
		res := svc.runConceptArchitecture(ctx, resolved.Repository, "u1", "cursor", "Session")
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "Verified Cross-File Execution Spine")
		assert.Contains(t, res.Text, "submission_loop")
		assert.Contains(t, res.Text, "handle_task_abort")
		assert.Contains(t, res.Text, "emit_abort_event")
	})
}
