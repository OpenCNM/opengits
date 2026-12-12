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

// Load SemanticGraphArtifact via canonical v3/v2 store first (which has built-in LRU cache),
// falling back to unversioned legacy JSON under SEMANTIC_GRAPH_DIR or STORAGE_ROOT.
func loadCachedSemanticGraph(graphDir, owner, repo, sha string) *rsg.SemanticGraphArtifact {
	if owner == "" || repo == "" || sha == "" {
		return nil
	}
	memKey := strings.ToLower(owner) + "/" + strings.ToLower(repo) + "@" + strings.ToLower(sha)
	if cached, ok := rsgDiskCache.Get(memKey); ok && cached != nil {
		return cached
	}
	if artifact, err := rsg.LoadSemanticGraphArtifact(graphDir, owner, repo, sha); err == nil && artifact != nil {
		rsgDiskCache.Put(memKey, artifact)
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
		rsgDiskCache.Put(memKey, &a)
		return &a
	}
	return nil
}

// putCachedSemanticGraph warms the in-memory LRU immediately and persists to disk so subsequent
// MCP read_code requests hit RAM in microseconds and survive process restarts.
func putCachedSemanticGraph(graphDir, owner, repo, sha string, artifact *rsg.SemanticGraphArtifact) {
	if owner == "" || repo == "" || sha == "" || artifact == nil {
		return
	}
	memKey := strings.ToLower(owner) + "/" + strings.ToLower(repo) + "@" + strings.ToLower(sha)
	rsgDiskCache.Put(memKey, artifact)
	if graphDir != "" {
		_, _ = rsg.SaveSemanticGraphArtifact(graphDir, owner, repo, sha, artifact)
	}
}

var (
	mcpTsOnce   sync.Once
	mcpTsEngine *treesitter.Engine
	mcpLangDefs *rsg.LanguageDefinitions
)

func initMcpTreeSitter() {
	mcpTsOnce.Do(func() {
		if eng, err := treesitter.NewEngine(context.Background()); err == nil {
			mcpTsEngine = eng
		}
		defs := rsg.DefaultLanguageDefinitions()
		if defs != nil && mcpTsEngine != nil {
			defs.SetTsEngine(mcpTsEngine)
		}
		mcpLangDefs = defs
	})
}

// Shared per-process Tree-sitter engine; avoids leaking a fresh WASM runtime on each MCP request.
func getMcpTsEngine() *treesitter.Engine {
	initMcpTreeSitter()
	return mcpTsEngine
}

func getMcpLanguageDefs() *rsg.LanguageDefinitions {
	initMcpTreeSitter()
	return mcpLangDefs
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
	if len(repo.RepoProfile) > 0 {
		var prof map[string]any
		if err := json.Unmarshal(repo.RepoProfile, &prof); err == nil {
			if sVal, ok := prof["gitSha"].(string); ok && sVal != "" {
				return sVal
			}
		}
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
	eng := getMcpTsEngine()
	if eng == nil {
		return nil, nil
	}
	outlineFn := func(lang, source string) (*armor.ASTSymbolOutline, bool) {
		canonical := treesitter.CanonicalLanguage(lang)
		if canonical == "" {
			return nil, false
		}
		out, err := eng.ExtractSymbolOutline(ctx, canonical, []byte(source))
		if err != nil || out == nil {
			return nil, false
		}
		children := make([]armor.ASTOutlineNode, len(out.Children))
		for i, c := range out.Children {
			children[i] = armor.ASTOutlineNode{
				StartLine: c.StartLine,
				EndLine:   c.EndLine,
				IsComment: c.IsComment,
				IsAttr:    c.IsAttr,
				IsControl: c.IsControl,
			}
		}
		return &armor.ASTSymbolOutline{
			IsTypeContainer: out.IsTypeContainer,
			BodyStartLine:   out.BodyStartLine,
			BodyEndLine:     out.BodyEndLine,
			HasSyntaxError:  out.HasSyntaxError,
			Children:        children,
		}, true
	}

	syntaxValidFn := func(lang, source string) bool {
		canonical := treesitter.CanonicalLanguage(lang)
		if canonical == "" {
			return true
		}
		hasErr, err := eng.HasSyntaxError(ctx, canonical, []byte(source))
		if err != nil {
			return true
		}
		return !hasErr
	}
	return outlineFn, syntaxValidFn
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
