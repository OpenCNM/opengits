package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunReadSymbol_MissingSymbol(t *testing.T) {
	reader := &readService{}
	resolved := &ResolvedRepo{
		Repository: RepoRow{
			ID:    "repo-1",
			Owner: "test-owner",
			Repo:  "test-repo",
		},
	}

	res := reader.runReadSymbol(context.Background(), resolved, "user-1", "cursor", readSymbolArgs{
		Symbol: nil,
	})
	assert.True(t, res.IsError)
	assert.Contains(t, res.Text, `"symbol" is required`)
}

func TestRunReadSymbol_FromCodeClusters(t *testing.T) {
	profile := map[string]any{
		"codeClusters": []map[string]any{
			{
				"teachingOrder": 1,
				"title":         "Core Engine",
				"directories":   []string{"internal/engine"},
				"files":         []string{"internal/engine/engine.go"},
				"cognitive": map[string]any{
					"phase": "FOUNDATION",
					"goldenSymbols": []cognitive.ModuleGoldenSymbol{
						{Name: "NewEngine", File: "internal/engine/engine.go", Kind: "function"},
						{Name: "Engine", File: "internal/engine/types.go", Kind: "type"},
					},
					"callFlow": []cognitive.ModuleCallStep{
						{Caller: "main", Callee: "NewEngine", CalleeFile: "internal/engine/engine.go"},
						{Caller: "server", Callee: "NewEngine", CalleeFile: "internal/engine/engine.go"},
					},
				},
			},
		},
	}
	profileBytes, err := json.Marshal(profile)
	require.NoError(t, err)

	reader := &readService{}
	resolved := &ResolvedRepo{
		Repository: RepoRow{
			ID:          "repo-1",
			Owner:       "test-owner",
			Repo:        "test-repo",
			Branch:      "main",
			RepoProfile: profileBytes,
		},
	}

	t.Run("命中黄金符号直出元数据与调用方", func(t *testing.T) {
		sym := "NewEngine"
		res := reader.runReadSymbol(context.Background(), resolved, "user-1", "cursor", readSymbolArgs{
			Symbol: &sym,
		})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "Code Symbol: `NewEngine` (function)")
		assert.Contains(t, res.Text, "internal/engine/engine.go")
		assert.Contains(t, res.Text, "main, server")
		assert.Contains(t, res.Text, "Chapter 1: Core Engine")
	})

	t.Run("大小写不敏感匹配", func(t *testing.T) {
		sym := "newengine"
		res := reader.runReadSymbol(context.Background(), resolved, "user-1", "cursor", readSymbolArgs{
			Symbol: &sym,
		})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "NewEngine")
	})

	t.Run("未命中时返回错误与可用候选列表", func(t *testing.T) {
		sym := "UnknownFunc"
		res := reader.runReadSymbol(context.Background(), resolved, "user-1", "cursor", readSymbolArgs{
			Symbol: &sym,
		})
		assert.True(t, res.IsError)
		assert.Contains(t, res.Text, `Symbol "UnknownFunc" not found`)
		assert.Contains(t, res.Text, "Available golden symbols")
		assert.Contains(t, res.Text, "NewEngine (internal/engine/engine.go)")
	})
}

func TestRunReadSymbol_SourceCodeExtraction(t *testing.T) {
	tmpArchive := t.TempDir()
	t.Setenv("ARCHIVE_ROOT", tmpArchive)

	owner := "acme"
	repo := "widget"
	sha := "c0ffee1234"

	targetDir := filepath.Join(tmpArchive, owner, repo, sha, "pkg", "calc")
	require.NoError(t, os.MkdirAll(targetDir, 0755))

	sourceCode := `package calc

// Add two numbers
func Add(a, b int) int {
	return a + b
}

// Multiply two numbers
func Multiply(a, b int) int {
	return a * b
}
`
	filePath := filepath.Join(targetDir, "calc.go")
	require.NoError(t, os.WriteFile(filePath, []byte(sourceCode), 0644))

	profile := map[string]any{
		"gitSha": sha,
		"codeClusters": []map[string]any{
			{
				"teachingOrder": 1,
				"title":         "Calculator Package",
				"directories":   []string{"pkg/calc"},
				"files":         []string{"pkg/calc/calc.go"},
				"cognitive": map[string]any{
					"phase": "FOUNDATION",
					"goldenSymbols": []cognitive.ModuleGoldenSymbol{
						{Name: "Add", File: "pkg/calc/calc.go", Kind: "function"},
					},
				},
			},
		},
	}
	profileBytes, err := json.Marshal(profile)
	require.NoError(t, err)

	reader := &readService{}
	resolved := &ResolvedRepo{
		Repository: RepoRow{
			ID:          "repo-calc",
			Owner:       owner,
			Repo:        repo,
			Branch:      "main",
			RepoProfile: profileBytes,
		},
	}

	sym := "Add"

	resContract := reader.runReadSymbol(context.Background(), resolved, "user-1", "cursor", readSymbolArgs{
		Symbol: &sym,
	})
	assert.False(t, resContract.IsError)
	assert.Contains(t, resContract.Text, "Code Symbol: `Add` (function)")
	assert.Contains(t, resContract.Text, "Type & Interface Contract")
	assert.Contains(t, resContract.Text, "func Add(a, b int) int")
	assert.NotContains(t, resContract.Text, "return a + b")

	aspectImpl := "implementation"
	resImpl := reader.runReadSymbol(context.Background(), resolved, "user-1", "cursor", readSymbolArgs{
		Symbol: &sym,
		Aspect: &aspectImpl,
	})
	assert.False(t, resImpl.IsError)
	assert.Contains(t, resImpl.Text, "Source Implementation")
	assert.Contains(t, resImpl.Text, "func Add(a, b int) int {")
	assert.Contains(t, resImpl.Text, "return a + b")

	aspectArch := "architecture"
	resArch := reader.runReadSymbol(context.Background(), resolved, "user-1", "cursor", readSymbolArgs{
		Symbol: &sym,
		Aspect: &aspectArch,
	})
	assert.False(t, resArch.IsError)
	assert.Contains(t, resArch.Text, "Architecture Role: `Add` (function)")
	assert.Contains(t, resArch.Text, "Architecture mode: implementation code omitted")
	assert.NotContains(t, resArch.Text, "```go")
}

func TestRunHubReadSymbol(t *testing.T) {
	fakeStore := newReadFakeStore()
	reader := &readService{store: fakeStore}

	t.Run("缺少 repository 时提示指引", func(t *testing.T) {
		sym := "Init"
		res := reader.runHubReadSymbol(context.Background(), "user-1", "cursor", "", readSymbolArgs{
			Symbol: &sym,
		})
		assert.True(t, res.IsError)
		assert.Contains(t, res.Text, `pass "repository"`)
	})

	t.Run("未在书架或不存在的 repository 返回错误", func(t *testing.T) {
		sym := "Init"
		res := reader.runHubReadSymbol(context.Background(), "user-1", "cursor", "invalid-repo-format", readSymbolArgs{
			Symbol: &sym,
		})
		assert.True(t, res.IsError)
		assert.Contains(t, res.Text, "not found in your OpenGits Hub")
	})

	t.Run("私有仓无权限返回 Forbidden", func(t *testing.T) {
		fakeStore.bookshelfResolved["user-1|private/repo"] = &ResolvedRepo{
			Repository: RepoRow{ID: "priv-1", Owner: "private", Repo: "repo", IsPublic: false},
		}
		sym := "Init"
		res := reader.runHubReadSymbol(context.Background(), "user-1", "cursor", "private/repo", readSymbolArgs{
			Symbol: &sym,
		})
		assert.True(t, res.IsError)
		assert.Contains(t, res.Text, "Forbidden: Repository")
	})

	t.Run("私有仓拥有 SavedRepoAccess 允许访问", func(t *testing.T) {
		fakeStore.bookshelfResolved["user-1|private/allowed"] = &ResolvedRepo{
			Repository: RepoRow{ID: "priv-2", Owner: "private", Repo: "allowed", IsPublic: false},
		}
		fakeStore.savedRepos["priv-2|user-1"] = true
		sym := "MissingSymbol"
		res := reader.runHubReadSymbol(context.Background(), "user-1", "cursor", "private/allowed", readSymbolArgs{
			Symbol: &sym,
		})

		assert.True(t, res.IsError)
		assert.NotContains(t, res.Text, "Forbidden")
		assert.Contains(t, res.Text, "not found")
	})
}

func TestRunSearchSymbols_FromCodeClusters(t *testing.T) {
	profile := map[string]any{
		"codeClusters": []map[string]any{
			{
				"teachingOrder": 1,
				"title":         "Core Engine",
				"directories":   []string{"internal/engine"},
				"files":         []string{"internal/engine/engine.go"},
				"cognitive": map[string]any{
					"phase": "FOUNDATION",
					"goldenSymbols": []cognitive.ModuleGoldenSymbol{
						{Name: "NewEngine", File: "internal/engine/engine.go", Kind: "function"},
						{Name: "Engine", File: "internal/engine/types.go", Kind: "type"},
					},
					"callFlow": []cognitive.ModuleCallStep{
						{Caller: "main", Callee: "NewEngine", CalleeFile: "internal/engine/engine.go"},
						{Caller: "server", Callee: "NewEngine", CalleeFile: "internal/engine/engine.go"},
					},
				},
			},
		},
	}
	profileBytes, err := json.Marshal(profile)
	require.NoError(t, err)

	reader := &readService{}
	resolved := &ResolvedRepo{
		Repository: RepoRow{
			ID:          "repo-1",
			Owner:       "test-owner",
			Repo:        "test-repo",
			Branch:      "main",
			RepoProfile: profileBytes,
		},
	}

	t.Run("命中关键字返回拓扑排序与read_code引导", func(t *testing.T) {
		query := "NewEngine"
		res := reader.runSearchSymbols(context.Background(), resolved, "user-1", "cursor", searchSymbolsArgs{
			Query: &query,
		})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, `Symbol Search: "NewEngine" in test-owner/test-repo`)
		assert.Contains(t, res.Text, "NewEngine` (function)")
		assert.Contains(t, res.Text, "internal/engine/engine.go")
		assert.Contains(t, res.Text, "main, server")
		assert.Contains(t, res.Text, `read_code(symbol="NewEngine", aspect="contract")`)
	})

	t.Run("空query返回全量黄金符号作架构备忘清单", func(t *testing.T) {
		res := reader.runSearchSymbols(context.Background(), resolved, "user-1", "cursor", searchSymbolsArgs{})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "Top Architectural Symbols in test-owner/test-repo")
		assert.Contains(t, res.Text, "NewEngine")
		assert.Contains(t, res.Text, "Engine")
	})

	t.Run("未命中时返回友好提示", func(t *testing.T) {
		query := "NonExistent"
		res := reader.runSearchSymbols(context.Background(), resolved, "user-1", "cursor", searchSymbolsArgs{
			Query: &query,
		})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, `No symbols found matching query "NonExistent"`)
	})

	t.Run("文件过滤生效", func(t *testing.T) {
		query := "Engine"
		file := "types.go"
		res := reader.runSearchSymbols(context.Background(), resolved, "user-1", "cursor", searchSymbolsArgs{
			Query: &query,
			File:  &file,
		})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "Engine` (type)")
		assert.NotContains(t, res.Text, "NewEngine` (function)")
	})
}

func TestRunHubSearchSymbols(t *testing.T) {
	fakeStore := newReadFakeStore()
	reader := &readService{store: fakeStore}

	t.Run("缺少 repository 时提示指引", func(t *testing.T) {
		q := "Init"
		res := reader.runHubSearchSymbols(context.Background(), "user-1", "cursor", "", searchSymbolsArgs{
			Query: &q,
		})
		assert.True(t, res.IsError)
		assert.Contains(t, res.Text, `pass "repository"`)
	})

	t.Run("未在书架或不存在的 repository 返回错误", func(t *testing.T) {
		q := "Init"
		res := reader.runHubSearchSymbols(context.Background(), "user-1", "cursor", "invalid-repo-format", searchSymbolsArgs{
			Query: &q,
		})
		assert.True(t, res.IsError)
		assert.Contains(t, res.Text, "not found in your OpenGits Hub")
	})

	t.Run("私有仓无权限返回 Forbidden", func(t *testing.T) {
		fakeStore.bookshelfResolved["user-1|private/repo"] = &ResolvedRepo{
			Repository: RepoRow{ID: "priv-1", Owner: "private", Repo: "repo", IsPublic: false},
		}
		q := "Init"
		res := reader.runHubSearchSymbols(context.Background(), "user-1", "cursor", "private/repo", searchSymbolsArgs{
			Query: &q,
		})
		assert.True(t, res.IsError)
		assert.Contains(t, res.Text, "Forbidden: Repository")
	})

	t.Run("私有仓拥有 SavedRepoAccess 允许访问", func(t *testing.T) {
		fakeStore.bookshelfResolved["user-1|private/allowed"] = &ResolvedRepo{
			Repository: RepoRow{ID: "priv-2", Owner: "private", Repo: "allowed", IsPublic: false},
		}
		fakeStore.savedRepos["priv-2|user-1"] = true
		q := "Init"
		res := reader.runHubSearchSymbols(context.Background(), "user-1", "cursor", "private/allowed", searchSymbolsArgs{
			Query: &q,
		})

		assert.False(t, res.IsError)
		assert.NotContains(t, res.Text, "Forbidden")
	})
}

func TestReadSymbolSourceCode(t *testing.T) {
	root := t.TempDir()
	owner, repo, ref := "test-owner", "test-repo", "sha-sym"
	base := filepath.Join(root, owner, repo, ref)
	require.NoError(t, os.MkdirAll(filepath.Join(base, "pkg"), 0755))

	goCode := `package pkg

func Helper() int {
	return 42
}

type Engine struct {
	ID string
}
`
	filePath := filepath.Join(base, "pkg", "engine.go")
	require.NoError(t, os.WriteFile(filePath, []byte(goCode), 0644))

	tests := []struct {
		name      string
		relPath   string
		symName   string
		startLine int
		endLine   int
		wantSub   string
		wantEmpty bool
	}{
		{
			name:      "exact line slice",
			relPath:   "pkg/engine.go",
			startLine: 3,
			endLine:   5,
			wantSub:   "func Helper() int {\n\treturn 42\n}",
		},
		{
			name:      "scan by symbol name fallback",
			relPath:   "pkg/engine.go",
			symName:   "Engine",
			startLine: 0,
			endLine:   0,
			wantSub:   "type Engine struct {",
		},
		{
			name:      "path traversal rejected",
			relPath:   "../../secret.go",
			wantEmpty: true,
		},
		{
			name:      "nonexistent file returns empty",
			relPath:   "pkg/missing.go",
			wantEmpty: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := readSymbolSourceCode(root, owner, repo, ref, tt.relPath, tt.symName, tt.startLine, tt.endLine)
			if tt.wantEmpty {
				assert.Empty(t, got)
			} else {
				assert.Contains(t, got, tt.wantSub)
			}
		})
	}

	t.Run("oversized file (>2MB) is rejected", func(t *testing.T) {
		largePath := filepath.Join(base, "pkg", "huge.go")
		require.NoError(t, os.WriteFile(largePath, make([]byte, maxSourceFileReadBytes+10*1024), 0644))
		assert.Empty(t, readSymbolSourceCode(root, owner, repo, ref, "pkg/huge.go", "Huge", 1, 10))
	})

	t.Run("read from compact archive .tar.gz when expanded dir missing", func(t *testing.T) {
		cOwner, cRepo, cSha := "acme", "tools", "c54a111222333444555666777888999000aaabbb"
		cDir := filepath.Join(root, cOwner, cRepo, cSha, "pkg")
		require.NoError(t, os.MkdirAll(cDir, 0o755))
		code := "package pkg\n\n// Add adds numbers\nfunc Add(a, b int) int {\n\treturn a + b\n}\n"
		require.NoError(t, os.WriteFile(filepath.Join(cDir, "math.go"), []byte(code), 0o644))
		_, err := archive.CompactArchive(context.Background(), root, cOwner, cRepo, cSha)
		require.NoError(t, err)

		got := readSymbolSourceCode(root, cOwner, cRepo, cSha, "pkg/math.go", "Add", 4, 6)
		assert.Contains(t, got, "func Add(a, b int) int {")
		assert.Contains(t, got, "return a + b")

		gotScan := readSymbolSourceCode(root, cOwner, cRepo, cSha, "pkg/math.go", "Add", 0, 0)
		assert.Contains(t, gotScan, "func Add(a, b int) int {")
	})

	t.Run("read from compact archive rejects oversized file", func(t *testing.T) {
		cOwner, cRepo, cSha := "acme", "tools", "c54a999888777666555444333222111000eeefff"
		cDir := filepath.Join(root, cOwner, cRepo, cSha, "pkg")
		require.NoError(t, os.MkdirAll(cDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(cDir, "huge.go"), make([]byte, maxSourceFileReadBytes+10*1024), 0o644))
		_, err := archive.CompactArchive(context.Background(), root, cOwner, cRepo, cSha)
		require.NoError(t, err)

		got := readSymbolSourceCode(root, cOwner, cRepo, cSha, "pkg/huge.go", "Huge", 1, 10)
		assert.Empty(t, got, "oversized file in compact archive must return empty")
	})
}

type fakeLatestGraphStore struct {
	*readFakeStore
	exactGraphs map[string]*rsg.SemanticGraphArtifact
	latestGraph *rsg.SemanticGraphArtifact
	latestCalls int
}

func (f *fakeLatestGraphStore) LoadSemanticGraph(_ context.Context, owner, repo, sha string) (*rsg.SemanticGraphArtifact, error) {
	if f.exactGraphs == nil {
		return nil, nil
	}
	return f.exactGraphs[owner+"/"+repo+"@"+sha], nil
}

func (f *fakeLatestGraphStore) LoadLatestSemanticGraph(_ context.Context, _, _ string) (*rsg.SemanticGraphArtifact, error) {
	f.latestCalls++
	return f.latestGraph, nil
}

func TestLoadSemanticGraphForMCP_LatestFallback(t *testing.T) {
	exactArt := &rsg.SemanticGraphArtifact{Version: 2, GitSha: "exact-sha"}
	latestArt := &rsg.SemanticGraphArtifact{Version: 2, GitSha: "older-indexed-sha"}

	tests := []struct {
		name            string
		exactHit        bool
		latestArt       *rsg.SemanticGraphArtifact
		wantSha         string
		wantLatestCalls int
	}{
		{
			name:            "exact sha match wins without calling latest fallback",
			exactHit:        true,
			latestArt:       latestArt,
			wantSha:         "exact-sha",
			wantLatestCalls: 0,
		},
		{
			name:            "falls back to LatestSemanticGraphLoader when exact sha and branch miss",
			exactHit:        false,
			latestArt:       latestArt,
			wantSha:         "older-indexed-sha",
			wantLatestCalls: 1,
		},
		{
			name:            "returns nil when both exact lookup and latest loader return nil",
			exactHit:        false,
			latestArt:       nil,
			wantSha:         "",
			wantLatestCalls: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			graphDir := t.TempDir()
			graphBackfillCache = newTTLCache(5*time.Minute, 256)
			store := &fakeLatestGraphStore{
				readFakeStore: newReadFakeStore(),
				exactGraphs:   map[string]*rsg.SemanticGraphArtifact{},
				latestGraph:   tt.latestArt,
			}
			if tt.exactHit {
				store.exactGraphs["acme/policy@exact-sha"] = exactArt
			}
			rs := &readService{store: store}

			got := rs.loadSemanticGraphForMCP(context.Background(), graphDir, "acme", "policy", "exact-sha", "main")
			assert.Equal(t, tt.wantLatestCalls, store.latestCalls)
			if tt.wantSha == "" {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, tt.wantSha, got.GitSha)
		})
	}
}

func TestRunReadSymbol_RustContractsCompactSuffixAndAttribution(t *testing.T) {
	tmpArchive := t.TempDir()
	t.Setenv("ARCHIVE_ROOT", tmpArchive)
	graphDir := t.TempDir()
	t.Setenv("SEMANTIC_GRAPH_DIR", graphDir)

	owner, repo, sha := "acme", "policy-rs", "abc123def456abc123def456abc123def456abc1"
	srcDir := filepath.Join(tmpArchive, owner, repo, sha, "crates", "policy", "src")
	require.NoError(t, os.MkdirAll(srcDir, 0o755))

	rustCode := `pub struct PolicyParser {
    pub strict: bool,
    pub max_depth: usize,
}

pub enum PolicyDecision {
    Allow,
    Deny(String),
}

pub trait PolicyEvaluator {
    fn evaluate(&self, input: &str) -> bool;
}

pub fn parse_policy(raw: &str) -> bool {
    let trimmed = raw.trim();
    !trimmed.is_empty()
}
`
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "parser.rs"), []byte(rustCode), 0o644))
	_, err := archive.CompactArchive(context.Background(), tmpArchive, owner, repo, sha)
	require.NoError(t, err)

	profileBytes, err := json.Marshal(map[string]any{"gitSha": sha})
	require.NoError(t, err)

	reader := &readService{}
	resolved := &ResolvedRepo{
		Repository: RepoRow{
			ID:          "repo-rs",
			Owner:       owner,
			Repo:        repo,
			Branch:      "main",
			RepoProfile: profileBytes,
		},
		Documents: []DocMeta{
			{Path: "chapters/chapter-01-overview.md", Title: "Getting Started"},
			{Path: "chapters/chapter-04-runtime.md", Title: "Runtime Execution"},
		},
	}

	shortFile := "parser.rs"
	tests := []struct {
		name           string
		symbol         string
		wantContains   []string
		wantNotContain []string
	}{
		{
			name:   "Rust pub struct via short filename keeps fields, unindexed role, no fake chapter",
			symbol: "PolicyParser",
			wantContains: []string{
				"crates/policy/src/parser.rs",
				"Unindexed (未计算图拓扑)",
				"pub struct PolicyParser {",
				"pub strict: bool,",
				"pub max_depth: usize,",
			},
			wantNotContain: []string{
				"Leaf Utility",
				"Curriculum Chapter",
				"Getting Started",
			},
		},
		{
			name:   "Rust pub enum keeps variants in contract mode",
			symbol: "PolicyDecision",
			wantContains: []string{
				"pub enum PolicyDecision {",
				"Allow,",
				"Deny(String),",
			},
			wantNotContain: []string{
				"Leaf Utility",
				"Curriculum Chapter",
			},
		},
		{
			name:   "Rust pub trait keeps signatures in contract mode",
			symbol: "PolicyEvaluator",
			wantContains: []string{
				"pub trait PolicyEvaluator {",
				"fn evaluate(&self, input: &str) -> bool;",
			},
		},
		{
			name:   "Rust pub fn folds body to { ... }",
			symbol: "parse_policy",
			wantContains: []string{
				"pub fn parse_policy(raw: &str) -> bool { ... }",
			},
			wantNotContain: []string{
				"let trimmed = raw.trim();",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sym := tt.symbol
			res := reader.runReadSymbol(context.Background(), resolved, "user-1", "cursor", readSymbolArgs{
				Symbol: &sym,
				File:   &shortFile,
			})
			assert.False(t, res.IsError)
			for _, w := range tt.wantContains {
				assert.Contains(t, res.Text, w)
			}
			for _, forbid := range tt.wantNotContain {
				assert.NotContains(t, res.Text, forbid)
			}
		})
	}

	t.Run("search_symbols resolves short filename via compact archive suffix with unindexed role", func(t *testing.T) {
		q := "Policy"
		res := reader.runSearchSymbols(context.Background(), resolved, "user-1", "cursor", searchSymbolsArgs{
			Query: &q,
			File:  &shortFile,
		})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "crates/policy/src/parser.rs")
		assert.Contains(t, res.Text, "Unindexed (未计算图拓扑)")
		assert.Contains(t, res.Text, `read_code(symbol="Policy`)
		assert.NotContains(t, res.Text, "Leaf Utility")
	})

	t.Run("document fallback matches stem >= 4 chars when clusters absent", func(t *testing.T) {
		docResolved := &ResolvedRepo{
			Repository: resolved.Repository,
			Documents: []DocMeta{
				{Path: "chapters/chapter-01-overview.md", Title: "Overview"},
				{Path: "docs/policy-parser-architecture.md", Title: "Policy Parser Architecture"},
			},
		}
		sym := "PolicyParser"
		res := reader.runReadSymbol(context.Background(), docResolved, "user-1", "cursor", readSymbolArgs{
			Symbol: &sym,
			File:   &shortFile,
		})
		assert.False(t, res.IsError)
		assert.Contains(t, res.Text, "**Curriculum Chapter**: Policy Parser Architecture")
	})

	t.Run("document fallback ignores stem < 4 chars", func(t *testing.T) {
		tinyDir := filepath.Join(tmpArchive, owner, repo, sha, "src")
		require.NoError(t, os.MkdirAll(tinyDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(tinyDir, "ab.go"), []byte("package src\nfunc TinyFn() {}\n"), 0o644))
		tinyResolved := &ResolvedRepo{
			Repository: resolved.Repository,
			Documents: []DocMeta{
				{Path: "docs/ab-guide.md", Title: "AB Guide"},
			},
		}
		sym := "TinyFn"
		tinyFile := "src/ab.go"
		res := reader.runReadSymbol(context.Background(), tinyResolved, "user-1", "cursor", readSymbolArgs{
			Symbol: &sym,
			File:   &tinyFile,
		})
		assert.False(t, res.IsError)
		assert.NotContains(t, res.Text, "Curriculum Chapter")
	})
}

func TestRunReadSymbol_RSGChapterAttribution(t *testing.T) {
	graphDir := t.TempDir()
	t.Setenv("SEMANTIC_GRAPH_DIR", graphDir)
	t.Setenv("ARCHIVE_ROOT", t.TempDir())

	owner, repo, sha := "acme", "clustered", "9999999999999999999999999999999999999999"
	artifact := &rsg.SemanticGraphArtifact{
		Version: 2,
		GitSha:  sha,
		Nodes: []rsg.SemanticGraphArtifactNode{
			{Path: "crates/policy/src/parser.rs", Role: rsg.RoleCoreContract, PageRank: 0.72},
			{Path: "crates/exec/src/runner.rs", Role: rsg.RolePipelineFlow, PageRank: 0.44},
			{Path: "crates/telemetry/src/sink.rs", Role: rsg.RoleLeafUtility, PageRank: 0.11},
		},
		SymbolsByFile: map[string][]rsg.SymbolEntry{
			"crates/policy/src/parser.rs": {{Name: "PolicyParser", Kind: "type", StartLine: 1, EndLine: 5, Exported: true}},
			"crates/exec/src/runner.rs":   {{Name: "RunBatch", Kind: "function", StartLine: 1, EndLine: 8, Exported: true}},
			"crates/telemetry/src/sink.rs": {
				{Name: "EmitMetric", Kind: "function", StartLine: 1, EndLine: 4, Exported: true},
			},
		},
	}
	_, err := rsg.SaveSemanticGraphArtifact(graphDir, owner, repo, sha, artifact)
	require.NoError(t, err)

	profileBytes, err := json.Marshal(map[string]any{
		"gitSha": sha,
		"codeClusters": []map[string]any{
			{
				"teachingOrder": 1,
				"title":         "Broad Crates Intro",
				"directories":   []string{"crates"},
				"files":         []string{"crates/main.rs"},
			},
			{
				"teachingOrder": 3,
				"title":         "Policy Parsing Layer",
				"directories":   []string{"crates/policy"},
				"files":         []string{"policy/src/parser.rs"},
			},
			{
				"teachingOrder": 4,
				"title":         "Execution Pipeline",
				"directories":   []string{"crates/exec"},
				"files":         []string{},
				"cognitive": map[string]any{
					"phase": "PIPELINE",
					"goldenSymbols": []cognitive.ModuleGoldenSymbol{
						{Name: "RunBatch", File: "crates/exec/src/runner.rs", Kind: "function"},
					},
				},
			},
			{
				"teachingOrder": 5,
				"title":         "Telemetry Sinks",
				"directories":   []string{"crates/telemetry"},
				"files":         []string{},
			},
		},
	})
	require.NoError(t, err)

	reader := &readService{}
	resolved := &ResolvedRepo{
		Repository: RepoRow{
			ID:          "repo-rsg-ch",
			Owner:       owner,
			Repo:        repo,
			Branch:      "main",
			RepoProfile: profileBytes,
		},
	}

	tests := []struct {
		name        string
		symbol      string
		wantChapter string
		wantRole    string
	}{
		{
			name:        "RSG symbol matches cluster via c.Files suffix",
			symbol:      "PolicyParser",
			wantChapter: "Chapter 3: Policy Parsing Layer",
			wantRole:    "Core Contract (核心契约)",
		},
		{
			name:        "RSG symbol matches cluster via GoldenSymbols",
			symbol:      "RunBatch",
			wantChapter: "Chapter 4: Execution Pipeline",
			wantRole:    "Pipeline Flow (流程管道)",
		},
		{
			name:        "RSG symbol matches most specific directory prefix over broad parent",
			symbol:      "EmitMetric",
			wantChapter: "Chapter 5: Telemetry Sinks",
			wantRole:    "Leaf Utility (基础工具)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sym := tt.symbol
			aspect := "architecture"
			res := reader.runReadSymbol(context.Background(), resolved, "user-1", "cursor", readSymbolArgs{
				Symbol: &sym,
				Aspect: &aspect,
			})
			assert.False(t, res.IsError)
			assert.Contains(t, res.Text, tt.wantChapter)
			assert.Contains(t, res.Text, tt.wantRole)
		})
	}
}

func TestRunSymbolTools_CanonicalToolHints(t *testing.T) {
	reader := &readService{store: newReadFakeStore()}
	resolved := &ResolvedRepo{
		Repository: RepoRow{ID: "r1", Owner: "acme", Repo: "app", Branch: "main"},
	}

	tests := []struct {
		name         string
		run          func() readResult
		wantContains []string
		forbid       []string
	}{
		{
			name: "missing symbol recommends browse(view=architecture)",
			run: func() readResult {
				return reader.runReadSymbol(context.Background(), resolved, "u1", "cursor", readSymbolArgs{})
			},
			wantContains: []string{`browse(view="architecture")`},
			forbid:       []string{"explore_concept", "list_resources"},
		},
		{
			name: "hub read_symbol missing repo recommends browse",
			run: func() readResult {
				sym := "Foo"
				return reader.runHubReadSymbol(context.Background(), "u1", "cursor", "", readSymbolArgs{Symbol: &sym})
			},
			wantContains: []string{"from browse"},
			forbid:       []string{"list_resources"},
		},
		{
			name: "hub search_symbols missing repo recommends browse",
			run: func() readResult {
				q := "Foo"
				return reader.runHubSearchSymbols(context.Background(), "u1", "cursor", "", searchSymbolsArgs{Query: &q})
			},
			wantContains: []string{"from browse"},
			forbid:       []string{"list_resources"},
		},
		{
			name: "empty search_symbols recommends search(filter=symbols) and browse",
			run: func() readResult {
				q := "Missing"
				return reader.runSearchSymbols(context.Background(), resolved, "u1", "cursor", searchSymbolsArgs{Query: &q})
			},
			wantContains: []string{`search(filter="symbols")`, "use browse"},
			forbid:       []string{"search_symbols", "outline"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := tt.run()
			for _, w := range tt.wantContains {
				assert.Contains(t, res.Text, w)
			}
			for _, f := range tt.forbid {
				assert.NotContains(t, res.Text, f)
			}
		})
	}
}

func TestRunReadSymbol_LazyPointLookupSkipsFullGraphCache(t *testing.T) {
	buildDir := t.TempDir()
	graphDir := t.TempDir()
	t.Setenv("SEMANTIC_GRAPH_DIR", graphDir)
	t.Setenv("ARCHIVE_ROOT", t.TempDir())

	const (
		owner = "lazyorg"
		repo  = "lazyrepo"
		sha   = "deadbeef123456"
	)

	artifact := &rsg.SemanticGraphArtifact{
		Version: 2,
		GitSha:  sha,
		Nodes: []rsg.SemanticGraphArtifactNode{
			{Path: "pkg/core/scheduler.go", Role: rsg.RoleCoreContract, PageRank: 0.512},
			{Path: "pkg/api/handler.go", Role: rsg.RoleEntryPoint, PageRank: 0.2},
		},
		SymbolsByFile: map[string][]rsg.SymbolEntry{
			"pkg/core/scheduler.go": {
				{Name: "ScheduleTick", Kind: "function", StartLine: 18, EndLine: 44, Exported: true, Importers: 4},
			},
		},
		CallEdges: []rsg.CallEdge{
			{CallerFile: "pkg/api/handler.go", CallerSymbol: "HandleTick", CalleeFile: "pkg/core/scheduler.go", CalleeSymbol: "ScheduleTick"},
		},
	}
	savedPath, err := rsg.SaveSemanticGraphArtifact(buildDir, owner, repo, sha, artifact)
	require.NoError(t, err)
	rawV3, err := os.ReadFile(savedPath)
	require.NoError(t, err)
	// Place the v3 file into a cold graphDir so semanticGraphCache starts empty (simulating cold disk read).
	coldPath, err := rsg.SemanticGraphPathFor(graphDir, owner, repo, sha)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(coldPath), 0755))
	require.NoError(t, os.WriteFile(coldPath, rawV3, 0644))

	reader := &readService{}
	resolved := &ResolvedRepo{
		Repository: RepoRow{
			ID:     "repo-lazy-1",
			Owner:  owner,
			Repo:   repo,
			Branch: "main",
			GitSha: sha,
		},
	}

	sym := "ScheduleTick"
	file := "pkg/core/scheduler.go"
	noCode := false
	noCallers := false
	withCallers := true
	aspectContract := "contract"

	t.Run("file+include_callers=false resolves via v3 lazy segment without loading full graph LRU", func(t *testing.T) {
		res := reader.runReadSymbol(context.Background(), resolved, "u1", "cursor", readSymbolArgs{
			Symbol:         &sym,
			File:           &file,
			Aspect:         &aspectContract,
			IncludeCode:    &noCode,
			IncludeCallers: &noCallers,
		})
		require.False(t, res.IsError, res.Text)
		assert.Contains(t, res.Text, "ScheduleTick")
		assert.Contains(t, res.Text, "pkg/core/scheduler.go")
		assert.Contains(t, res.Text, "Lines 18–44")
		assert.Nil(t, peekCachedSemanticGraph(graphDir, owner, repo, sha), "lazy point lookup must not pull full graph into canonical LRU")
	})

	t.Run("include_callers=true loads full graph to include cross-module callers", func(t *testing.T) {
		res := reader.runReadSymbol(context.Background(), resolved, "u1", "cursor", readSymbolArgs{
			Symbol:         &sym,
			File:           &file,
			Aspect:         &aspectContract,
			IncludeCode:    &noCode,
			IncludeCallers: &withCallers,
		})
		require.False(t, res.IsError, res.Text)
		assert.Contains(t, res.Text, "pkg/api/handler.go")
		assert.NotNil(t, peekCachedSemanticGraph(graphDir, owner, repo, sha), "full-graph lookup must populate canonical LRU")
	})
}
