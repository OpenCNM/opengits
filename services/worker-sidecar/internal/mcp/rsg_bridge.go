package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/platform/filecache"
	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/opengits/worker-sidecar/internal/treesitter"
)

var rsgDiskCache = filecache.New[*rsg.SemanticGraphArtifact](16)

// peekCachedSemanticGraph returns an already-resident graph from the canonical file-backed LRU without reading disk.
func peekCachedSemanticGraph(graphDir, owner, repo, sha string) *rsg.SemanticGraphArtifact {
	if owner == "" || repo == "" || sha == "" {
		return nil
	}
	if cached, ok := rsg.PeekCachedSemanticGraphArtifact(graphDir, owner, repo, sha); ok && cached != nil {
		return cached
	}
	if legacyRoot := strings.TrimSpace(os.Getenv("STORAGE_ROOT")); legacyRoot != "" {
		lp := filepath.Join(legacyRoot, owner, repo, sha+".json")
		if cached, ok := rsgDiskCache.Get(lp); ok && cached != nil {
			return cached
		}
	}
	return nil
}

// Load SemanticGraphArtifact via canonical v3/v2 store first (which has built-in LRU cache),
// falling back to unversioned legacy JSON under SEMANTIC_GRAPH_DIR or STORAGE_ROOT.
func loadCachedSemanticGraph(graphDir, owner, repo, sha string) *rsg.SemanticGraphArtifact {
	if owner == "" || repo == "" || sha == "" {
		return nil
	}
	if artifact, err := rsg.LoadSemanticGraphArtifact(graphDir, owner, repo, sha); err == nil && artifact != nil {
		return artifact
	}
	var paths []string
	if p, err := rsg.SemanticGraphPathFor(graphDir, owner, repo, sha); err == nil && p != "" {
		paths = append(paths, p)
	}
	if legacyRoot := strings.TrimSpace(os.Getenv("STORAGE_ROOT")); legacyRoot != "" {
		lp := filepath.Join(legacyRoot, owner, repo, sha+".json")
		if len(paths) == 0 || lp != paths[0] {
			paths = append(paths, lp)
		}
	}
	for _, p := range paths {
		if cached, ok := rsgDiskCache.Get(p); ok {
			return cached
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var a rsg.SemanticGraphArtifact
		if err := json.Unmarshal(data, &a); err != nil {
			continue
		}
		rsgDiskCache.Put(p, &a)
		return &a
	}
	return nil
}

// putCachedSemanticGraph persists to disk via the canonical v3 store (which also warms its file-backed LRU)
// so subsequent MCP read_code requests hit RAM in microseconds and survive process restarts.
func putCachedSemanticGraph(graphDir, owner, repo, sha string, artifact *rsg.SemanticGraphArtifact) {
	if owner == "" || repo == "" || sha == "" || artifact == nil {
		return
	}
	if graphDir != "" {
		_, _ = rsg.SaveSemanticGraphArtifact(graphDir, owner, repo, sha, artifact)
	}
}

var (
	mcpTsMu     sync.Mutex
	mcpTsEngine *treesitter.Engine
	mcpLangDefs *rsg.LanguageDefinitions
)

// SetTsEngine injects a dedicated online Tree-sitter worker pool for MCP so batch
// transcription workloads cannot head-of-line block interactive MCP queries.
func SetTsEngine(eng *treesitter.Engine) {
	mcpTsMu.Lock()
	mcpTsEngine = eng
	if mcpLangDefs != nil && eng != nil {
		mcpLangDefs.SetTsEngine(eng)
	}
	mcpTsMu.Unlock()
}

func initMcpTreeSitter() {
	mcpTsMu.Lock()
	defer mcpTsMu.Unlock()
	if mcpTsEngine == nil {
		if eng, err := treesitter.NewEngineWithPoolSize(context.Background(), 2); err == nil {
			mcpTsEngine = eng
		}
	}
	if mcpLangDefs == nil {
		defs := rsg.DefaultLanguageDefinitions()
		if defs != nil && mcpTsEngine != nil {
			defs.SetTsEngine(mcpTsEngine)
		}
		mcpLangDefs = defs
	}
}

// Shared per-process Tree-sitter engine; avoids leaking a fresh WASM runtime on each MCP request.
func getMcpTsEngine() *treesitter.Engine {
	initMcpTreeSitter()
	mcpTsMu.Lock()
	eng := mcpTsEngine
	mcpTsMu.Unlock()
	return eng
}

func getMcpLanguageDefs() *rsg.LanguageDefinitions {
	initMcpTreeSitter()
	mcpTsMu.Lock()
	defs := mcpLangDefs
	mcpTsMu.Unlock()
	return defs
}

func resolveGraphDir() string {
	if d := strings.TrimSpace(os.Getenv("SEMANTIC_GRAPH_DIR")); d != "" {
		return d
	}
	return "storage/graphs"
}

func (s *readService) resolveRepoSha(ctx context.Context, repo RepoRow) string {
	if strings.TrimSpace(repo.GitSha) != "" {
		return strings.TrimSpace(repo.GitSha)
	}
	if s != nil && s.store != nil && repo.ID != "" {
		if _, _, sha, ok := s.store.GetRepoGitSha(ctx, repo.ID); ok && sha != "" {
			return sha
		}
	}
	if sVal := parseRepoProfileCached(repo).GitSha; sVal != "" {
		return sVal
	}
	return repo.Branch
}

func (s *readService) loadRepoSemanticGraph(ctx context.Context, repo RepoRow) *rsg.SemanticGraphArtifact {
	if s == nil || repo.Owner == "" || repo.Repo == "" {
		return nil
	}
	sha := s.resolveRepoSha(ctx, repo)
	return s.loadSemanticGraphForMCP(ctx, resolveGraphDir(), repo.Owner, repo.Repo, sha, repo.Branch)
}

type rsgBackboneFile struct {
	Path     string
	Role     string
	PageRank float64
}

func selectBackboneFiles(a *rsg.SemanticGraphArtifact, limit int) []rsgBackboneFile {
	if a == nil || len(a.Nodes) == 0 || limit <= 0 {
		return nil
	}
	out := make([]rsgBackboneFile, 0, len(a.Nodes))
	for _, n := range a.Nodes {
		if n.IsBackbone || n.Role == rsg.RoleCoreContract || n.Role == rsg.RoleEntryPoint {
			out = append(out, rsgBackboneFile{
				Path:     n.Path,
				Role:     string(n.Role),
				PageRank: n.PageRank,
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].PageRank != out[j].PageRank {
			return out[i].PageRank > out[j].PageRank
		}
		return out[i].Path < out[j].Path
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

type rsgRankedSymbol struct {
	Name  string
	Kind  string
	File  string
	Score float64
}

func selectTopGoldenSymbols(a *rsg.SemanticGraphArtifact, limit int) []rsgRankedSymbol {
	if a == nil || len(a.GoldenSymbols) == 0 || limit <= 0 {
		return nil
	}
	backboneSet := make(map[string]bool)
	nodePR := make(map[string]float64, len(a.Nodes))
	for _, n := range a.Nodes {
		nodePR[n.Path] = n.PageRank
		if n.IsBackbone || n.Role == rsg.RoleCoreContract || n.Role == rsg.RoleEntryPoint {
			backboneSet[n.Path] = true
		}
	}
	var out []rsgRankedSymbol
	for _, gs := range a.GoldenSymbols {
		if len(backboneSet) > 0 && !backboneSet[gs.File] {
			continue
		}
		sc := gs.Score
		if sc == 0 {
			sc = nodePR[gs.File]
		}
		out = append(out, rsgRankedSymbol{
			Name:  gs.Name,
			Kind:  gs.Kind,
			File:  gs.File,
			Score: sc,
		})
	}
	if len(out) == 0 {
		for _, gs := range a.GoldenSymbols {
			sc := gs.Score
			if sc == 0 {
				sc = nodePR[gs.File]
			}
			out = append(out, rsgRankedSymbol{
				Name:  gs.Name,
				Kind:  gs.Kind,
				File:  gs.File,
				Score: sc,
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func buildMcpTreeSitterHooks(ctx context.Context) (armor.ASTOutlineFunc, armor.SyntaxValidFunc) {
	return getMcpTsEngine().HydrationHooks(ctx)
}

type SymbolTestContract struct {
	Name       string
	File       string
	StartLine  int
	EndLine    int
	Assertions []string
}

// Extract behavioral test contracts referencing symName from inline or sibling test code via Tree-sitter AST.
func extractSymbolTestContracts(rawSource, filePath, symName string, maxTests int) []SymbolTestContract {
	if strings.TrimSpace(rawSource) == "" || strings.TrimSpace(symName) == "" || maxTests <= 0 {
		return nil
	}
	defs := getMcpLanguageDefs()
	if defs == nil {
		return nil
	}
	ast := defs.ExtractFileAst(rawSource, filePath)
	if ast == nil {
		return nil
	}

	candidates := ast.TestSymbols
	if len(candidates) == 0 && rsg.IsTestFile(filePath) {
		candidates = ast.Symbols
	}
	if len(candidates) == 0 {
		return nil
	}

	lines := strings.Split(rawSource, "\n")
	symLower := strings.ToLower(strings.TrimSpace(symName))
	var out []SymbolTestContract
	seen := make(map[string]bool)

	for _, ts := range candidates {
		if ts.Name == "" || ts.StartLine <= 0 || ts.StartLine > len(lines) {
			continue
		}
		endLine := ts.EndLine
		if endLine < ts.StartLine || endLine > len(lines) {
			endLine = minInt(len(lines), ts.StartLine+60)
		}
		body := strings.Join(lines[ts.StartLine-1:endLine], "\n")
		if !strings.Contains(strings.ToLower(body), symLower) {
			continue
		}
		if seen[ts.Name] {
			continue
		}
		seen[ts.Name] = true

		var assertions []string
		for _, bl := range lines[ts.StartLine-1 : endLine] {
			trimmed := strings.TrimSpace(bl)
			low := strings.ToLower(trimmed)
			if strings.Contains(low, "assert") || strings.Contains(low, "expect(") || strings.Contains(low, "require.") {
				assertions = append(assertions, mdpat.TruncateRunes(trimmed, 120, "..."))
				if len(assertions) >= 2 {
					break
				}
			}
		}

		out = append(out, SymbolTestContract{
			Name:       ts.Name,
			File:       filePath,
			StartLine:  ts.StartLine,
			EndLine:    endLine,
			Assertions: assertions,
		})
		if len(out) >= maxTests {
			break
		}
	}
	return out
}

func formatTestContractsBlock(b *strings.Builder, contracts []SymbolTestContract) {
	if len(contracts) == 0 {
		return
	}
	b.WriteString("\n### 🧪 Behavioral Test Contracts\n")
	for _, tc := range contracts {
		fmt.Fprintf(b, "- `%s` (`%s` L%d-L%d)", tc.Name, tc.File, tc.StartLine, tc.EndLine)
		if len(tc.Assertions) > 0 {
			fmt.Fprintf(b, " — `%s`", strings.Join(tc.Assertions, "`; `"))
		}
		b.WriteString("\n")
	}
}

func siblingTestFileCandidates(relPath string) []string {
	clean := strings.TrimSpace(relPath)
	if clean == "" {
		return nil
	}
	switch {
	case strings.HasSuffix(clean, ".go") && !strings.HasSuffix(clean, "_test.go"):
		return []string{strings.TrimSuffix(clean, ".go") + "_test.go"}
	case strings.HasSuffix(clean, ".ts") && !strings.HasSuffix(clean, ".test.ts"):
		base := strings.TrimSuffix(clean, ".ts")
		return []string{base + ".test.ts", base + ".spec.ts"}
	case strings.HasSuffix(clean, ".tsx") && !strings.HasSuffix(clean, ".test.tsx"):
		base := strings.TrimSuffix(clean, ".tsx")
		return []string{base + ".test.tsx", base + ".spec.tsx"}
	default:
		return nil
	}
}
