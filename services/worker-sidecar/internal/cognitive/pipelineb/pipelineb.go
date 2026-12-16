package pipelineb

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/cluster"
	"github.com/opengits/worker-sidecar/internal/atlas"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/platform/client"
	"github.com/opengits/worker-sidecar/internal/rsg"
)

type FileMap struct {
	Path       string
	Lang       string
	LOC        int
	FileDoc    string   `json:"fileDoc,omitempty"`
	Types      []string `json:"types,omitempty"`
	Exports    []string
	TopSymbols []string `json:"topSymbols,omitempty"`
	Imports    []string
	Hotness    int
	Layer      TopologicalLayer
	IsDoc      bool
	IsTest     bool
	IsConfig   bool
}

const (
	maxFileMapTypes    = 16
	maxFileDocRunes    = 120
	maxFileDocScanLine = 48
)

func clipRunes(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return strings.TrimSpace(string(runes[:max-1])) + "…"
}

const maxFileDocLines = 2

var hashCommentExts = map[string]bool{
	".py": true, ".pyi": true, ".rb": true, ".sh": true, ".bash": true, ".zsh": true,
	".ksh": true, ".fish": true, ".pl": true, ".pm": true, ".r": true,
	".yaml": true, ".yml": true, ".toml": true, ".mk": true, ".cmake": true,
	".nim": true, ".cr": true, ".ex": true, ".exs": true, ".tf": true, ".hcl": true,
	".conf": true, ".ini": true, ".cfg": true, ".properties": true, ".env": true,
}

var hashCommentBasenames = map[string]bool{
	"makefile": true, "dockerfile": true, "gemfile": true, "rakefile": true,
	"justfile": true, "cmakelists.txt": true,
}

func supportsHashLineComment(filePath string) bool {
	if filePath == "" {
		return true
	}
	base := strings.ToLower(filepath.Base(filePath))
	if hashCommentBasenames[base] {
		return true
	}
	return hashCommentExts[strings.ToLower(filepath.Ext(base))]
}

// extractLeadingFileDoc deterministically reads the file's opening author doc comment (0 LLM).
// Comment groups are scanned in order until the first code line; machine directives (guards, includes, shebangs,
// linter pragmas) are transparent. A group whose first paragraph is a licence notice is a banner and is dropped
// whole: licence text routinely trails into sentences no keyword list can enumerate, and a missing doc degrades
// gracefully while licence prose in a prompt does not.
func extractLeadingFileDoc(content string, filePath ...string) string {
	if content == "" {
		return ""
	}
	pathHint := ""
	if len(filePath) > 0 {
		pathHint = filePath[0]
	}
	allowHashComment := supportsHashLineComment(pathHint)
	lines := strings.Split(content, "\n")
	if len(lines) > maxFileDocScanLine {
		lines = lines[:maxFileDocScanLine]
	}

	for i := 0; i < len(lines); {
		trim := strings.TrimSpace(lines[i])
		if trim == "" {
			i++
			continue
		}
		if mdpat.IsMachineDirectiveLine(trim) {
			if strings.HasPrefix(trim, "/*") {
				_, next := blockCommentParagraph(lines, i)
				i = next
				continue
			}
			i++
			continue
		}
		var paragraph []string
		var next int
		switch {
		case strings.HasPrefix(trim, "/*"):
			paragraph, next = blockCommentParagraph(lines, i)
		case strings.HasPrefix(trim, "//"):
			paragraph, next = lineCommentParagraph(lines, i)
		case allowHashComment && strings.HasPrefix(trim, "#"):
			paragraph, next = lineCommentParagraph(lines, i)
		case strings.HasPrefix(trim, `"""`), strings.HasPrefix(trim, `'''`):
			paragraph, next = docstringParagraph(lines, i, trim[:3])
		default:
			return ""
		}
		if doc := fileDocFromParagraph(paragraph); doc != "" {
			return doc
		}
		i = next
	}
	return ""
}

// blockCommentParagraph returns the first non-empty paragraph of the block comment starting at lines[i] ("*"-only
// lines separate paragraphs) and the index of the first line after the block.
func blockCommentParagraph(lines []string, i int) ([]string, int) {
	var texts []string
	rest := strings.TrimSpace(lines[i])[2:]
	for {
		if end := strings.Index(rest, "*/"); end >= 0 {
			texts = append(texts, blockCommentText(rest[:end]))
			return leadingParagraph(texts), i + 1
		}
		texts = append(texts, blockCommentText(rest))
		i++
		if i >= len(lines) {
			return leadingParagraph(texts), i
		}
		rest = lines[i]
	}
}

func blockCommentText(raw string) string {
	return strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(raw), "*!"))
}

// lineCommentParagraph returns the leading paragraph of a "//" or "#" comment run and the index of the first line
// after the run.
func lineCommentParagraph(lines []string, i int) ([]string, int) {
	prefix := "#"
	if strings.HasPrefix(strings.TrimSpace(lines[i]), "//") {
		prefix = "//"
	}
	var texts []string
	for i < len(lines) {
		trim := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(trim, prefix) || mdpat.IsMachineDirectiveLine(trim) {
			break
		}
		texts = append(texts, lineCommentText(trim[len(prefix):], prefix))
		i++
	}
	return leadingParagraph(texts), i
}

// lineCommentText strips the remaining comment markers of a line-comment body: repeated marker characters ("///",
// "##") and, for slash comments, the "!" of Rust inner doc comments.
func lineCommentText(body, marker string) string {
	body = strings.TrimLeft(body, marker)
	if marker == "//" {
		body = strings.TrimPrefix(body, "!")
	}
	return strings.TrimSpace(body)
}

// docstringParagraph returns the leading paragraph of a Python module docstring and the index of the first line
// after it.
func docstringParagraph(lines []string, i int, quote string) ([]string, int) {
	var texts []string
	rest := strings.TrimSpace(lines[i])[3:]
	for {
		if end := strings.Index(rest, quote); end >= 0 {
			texts = append(texts, strings.TrimSpace(rest[:end]))
			return leadingParagraph(texts), i + 1
		}
		texts = append(texts, strings.TrimSpace(rest))
		i++
		if i >= len(lines) {
			return leadingParagraph(texts), i
		}
		rest = lines[i]
	}
}

func leadingParagraph(texts []string) []string {
	start := 0
	for start < len(texts) && texts[start] == "" {
		start++
	}
	end := start
	for end < len(texts) && texts[end] != "" {
		end++
	}
	return texts[start:end]
}

// fileDocFromParagraph checks the full first paragraph for licence vocabulary before clipping to maxFileDocLines
// so notices whose copyright/licence keywords start on line 3+ never leak.
func fileDocFromParagraph(paragraph []string) string {
	cleaned := make([]string, 0, len(paragraph))
	for _, text := range paragraph {
		text = strings.TrimSpace(strings.Trim(text, "=-_*~"))
		if text == "" {
			break
		}
		cleaned = append(cleaned, text)
	}
	if len(cleaned) == 0 || mdpat.IsLicenseNotice(strings.Join(cleaned, " ")) {
		return ""
	}
	if len(cleaned) > maxFileDocLines {
		cleaned = cleaned[:maxFileDocLines]
	}
	return clipRunes(strings.Join(strings.Fields(strings.Join(cleaned, " ")), " "), maxFileDocRunes)
}

// Kept separate from Exports so top-level script declarations do not pollute CallEdges or sparse-AST detection.
func collectFallbackTopSymbols(ext *rsg.FileAstExtraction, hasExports bool) []string {
	if hasExports || ext == nil || len(ext.Symbols) == 0 {
		return nil
	}
	const fallbackTopSymbolCap = 24
	seen := make(map[string]bool, min(len(ext.Symbols), fallbackTopSymbolCap))
	out := make([]string, 0, min(len(ext.Symbols), fallbackTopSymbolCap))
	for _, s := range ext.Symbols {
		name := strings.TrimSpace(s.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
		if len(out) >= fallbackTopSymbolCap {
			break
		}
	}
	return out
}

func populateFileAstMetadata(fm *FileMap, ext *rsg.FileAstExtraction) {
	if fm == nil || ext == nil {
		return
	}
	if len(ext.Symbols) > 0 {
		seenExp := make(map[string]bool, len(ext.Symbols))
		seenTypes := make(map[string]bool, min(len(ext.Symbols), maxFileMapTypes))
		for _, s := range ext.Symbols {
			name := strings.TrimSpace(s.Name)
			if name == "" {
				continue
			}
			if s.Exported && !seenExp[name] {
				seenExp[name] = true
				fm.Exports = append(fm.Exports, name)
			}
			// The tree-sitter worker normalises every declaration kind to "function" or "type"; nothing else reaches here.
			if s.Kind == "type" && !seenTypes[name] && len(fm.Types) < maxFileMapTypes {
				seenTypes[name] = true
				fm.Types = append(fm.Types, name)
			}
		}
	}
	fm.TopSymbols = collectFallbackTopSymbols(ext, len(fm.Exports) > 0)
	if len(ext.Imports) > 0 {
		seenImp := make(map[string]bool, len(ext.Imports))
		for _, imp := range ext.Imports {
			if imp.Module != "" && !seenImp[imp.Module] {
				seenImp[imp.Module] = true
				fm.Imports = append(fm.Imports, imp.Module)
			}
		}
	}
}

type ASTCallEdge struct {
	Caller string `json:"caller"`
	Callee string `json:"callee"`
	Symbol string `json:"symbol,omitempty"`
}

type RepoMap struct {
	Files     []FileMap
	TotalLOC  int
	EstTokens int
	Truncated bool
	RepoName  string
	// LeafFiles() preserves full lexicographic order matching Files.
	Tree                *RepoTreeNode                    `json:"tree,omitempty"`
	IsMicroRepo         bool                             `json:"isMicroRepo,omitempty"`
	Anchors             []cognitive.CandidateOutlineFile `json:"anchors,omitempty"`
	CallEdges           []ASTCallEdge                    `json:"callEdges,omitempty"`
	ManifestEdges       []ManifestPackageEdge            `json:"manifestEdges,omitempty"`
	SubsystemCentrality map[string]int                   `json:"subsystemCentrality,omitempty"`
	IntentTopics        []ResolvedIntentTopic            `json:"intentTopics,omitempty"`
	ExcludeHints        []string                         `json:"excludeHints,omitempty"`
	// Persisted RepoAtlasNode cards & per-request canonical dir hash index (never serialized to TreeMapCache).
	AtlasNodes       map[string]atlas.Node `json:"-"`
	DirStructHashes  map[string]string     `json:"-"`
	IsScopedOrPruned bool                  `json:"-"`
}

const (
	DefaultMaxFilesInMap       = 1200
	DefaultDrillSubtreeFileCap = 400
)

func MaxFilesInMap(override ...int) int {
	if len(override) > 0 && override[0] > 0 {
		return override[0]
	}
	if v := os.Getenv("OUTLINE_MAP_FILE_CAP"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return DefaultMaxFilesInMap
}

func DrillSubtreeFileCap(override ...int) int {
	if len(override) > 0 && override[0] > 0 {
		return override[0]
	}
	if v := os.Getenv("DRILL_SUBTREE_FILE_CAP"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return DefaultDrillSubtreeFileCap
}

func BuildRepoMap(root, repoName string, defs *rsg.LanguageDefinitions, patterns cognitive.Patterns, fileCap ...int) (*RepoMap, error) {
	return BuildScopedRepoMap(root, repoName, "", defs, patterns, fileCap...)
}

func BuildScopedRepoMap(root, repoName, prefixScope string, defs *rsg.LanguageDefinitions, patterns cognitive.Patterns, fileCap ...int) (*RepoMap, error) {
	all, err := walkContentFiles(root, patterns, prefixScope)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("empty repository: no content files found under %s", repoName)
	}
	fullTreeFiles := make([]FileMap, 0, len(all))
	for _, f := range all {
		isManifest := isMainConfigFile(strings.ToLower(filepath.Base(f.rel)))
		fullTreeFiles = append(fullTreeFiles, FileMap{
			Path: f.rel, LOC: int(f.size)/32 + 1,
			IsDoc: patterns.IsDocFile(f.rel), IsTest: patterns.IsTestFile(f.rel),
			IsConfig: patterns.IsConfigFile(f.rel) || isManifest,
		})
	}
	files := all
	cap := MaxFilesInMap(fileCap...)
	m := &RepoMap{RepoName: repoName, Truncated: len(all) > cap}
	if m.Truncated {
		files = spreadSelect(all, cap, patterns)
	}
	extracted := make([]FileMap, 0, len(files))
	fileAsts := make([]*rsg.FileAstExtraction, len(files))
	for i, f := range files {
		content, err := readFileLimited(f.full, 1<<20)
		if err != nil {
			continue
		}
		isManifest := isMainConfigFile(strings.ToLower(filepath.Base(f.rel)))
		fm := FileMap{
			Path: f.rel, LOC: strings.Count(content, "\n") + 1,
			IsDoc: patterns.IsDocFile(f.rel), IsTest: patterns.IsTestFile(f.rel),
			IsConfig: patterns.IsConfigFile(f.rel) || isManifest,
		}
		if !fm.IsDoc && !fm.IsConfig {
			fm.FileDoc = extractLeadingFileDoc(content, f.rel)
		}
		if defs != nil {
			ext := defs.ExtractFileAst(content, f.rel)
			fileAsts[i] = ext
			populateFileAstMetadata(&fm, ext)
		}
		extracted = append(extracted, fm)
	}
	var edges [][2]string
	if defs != nil {
		exportIdx := newPipelineExportIndex(len(extracted) * 4)
		exportIdx.recordFiles(extracted)
		for i, f := range files {
			for _, ce := range exportIdx.resolveFileCallEdges(f.rel, fileAsts[i]) {
				edges = append(edges, [2]string{ce.Caller, ce.Callee})
				m.CallEdges = append(m.CallEdges, ce)
			}
		}
		hot := ComputeHotnessPageRank(extracted, edges)
		for i := range extracted {
			extracted[i].Hotness = hot[extracted[i].Path]
		}
	}
	layers := ComputeTopologicalLayers(extracted, edges, patterns)
	for i := range extracted {
		extracted[i].Layer = layers[extracted[i].Path]
	}
	m.Files = extracted
	for _, fm := range extracted {
		m.TotalLOC += fm.LOC
	}

	var codeCandidates, docCandidates []cognitive.CandidateOutlineFile
	for _, f := range extracted {
		if f.IsDoc {
			docCandidates = append(docCandidates, cognitive.CandidateOutlineFile{Path: f.Path, IsDoc: true})
		} else if !f.IsTest && !f.IsConfig && patterns.IsCodeFile(f.Path) {
			codeCandidates = append(codeCandidates, cognitive.CandidateOutlineFile{Path: f.Path, IsDoc: false})
		}
	}
	if len(codeCandidates) > 0 && len(codeCandidates) <= 3 {
		m.IsMicroRepo = true
		allNodes := make([]cluster.GitNode, 0, len(all))
		for _, f := range all {
			allNodes = append(allNodes, cluster.GitNode{Path: f.rel, Type: "blob", Size: f.size})
		}
		fileReader := func(path string) ([]byte, error) {
			return os.ReadFile(filepath.Join(root, path))
		}
		m.Anchors = cognitive.ExtractSubFileAnchors(codeCandidates, docCandidates, allNodes, fileReader, defs, patterns)
	}

	mergeExtractedIntoFullTree(fullTreeFiles, extracted)
	attachManifestDAGFromDisk(m, root, all, fullTreeFiles, patterns)
	m.EstTokens = mdpat.EstimateTokens(RenderMap(m))
	if m.Truncated {
		m.Tree = BuildRepoTree(fullTreeFiles, m.RepoName)
	} else {
		m.Tree = BuildRepoTree(m.Files, m.RepoName)
	}
	return m, nil
}

func attachManifestDAGFromDisk(m *RepoMap, root string, all []walkedFile, fullTreeFiles []FileMap, patterns cognitive.Patterns) {
	if m == nil || root == "" || len(all) == 0 {
		return
	}
	specs := DiscoverSubsystems(SubsystemSourcesFromLeaves(fullTreeFiles), patterns)
	if len(specs) < 2 {
		return
	}
	manifestBlobs := make(map[string]string)
	for _, f := range all {
		if len(manifestBlobs) >= maxManifestBlobsToRead {
			break
		}
		if !IsWorkspaceManifestPath(f.rel) || f.size > maxManifestBlobBytes {
			continue
		}
		if raw, err := readFileLimited(f.full, maxManifestBlobBytes); err == nil && strings.TrimSpace(raw) != "" {
			manifestBlobs[f.rel] = raw
		}
	}
	if dag := BuildWorkspaceManifestDAG(manifestBlobs, specs); dag != nil {
		m.ManifestEdges = dag.Edges
		m.SubsystemCentrality = dag.Centrality
	}
}

// Preserve AST signals extracted from sampled files across the full directory tree so persisted treemaps stay AST-backed.
func mergeExtractedIntoFullTree(fullTreeFiles, extracted []FileMap) {
	if len(fullTreeFiles) == 0 || len(extracted) == 0 {
		return
	}
	extractedByPath := make(map[string]FileMap, len(extracted))
	for _, fm := range extracted {
		extractedByPath[fm.Path] = fm
	}
	for i := range fullTreeFiles {
		if fm, ok := extractedByPath[fullTreeFiles[i].Path]; ok {
			fullTreeFiles[i].FileDoc = fm.FileDoc
			fullTreeFiles[i].Types = fm.Types
			fullTreeFiles[i].Exports = fm.Exports
			fullTreeFiles[i].TopSymbols = fm.TopSymbols
			fullTreeFiles[i].Imports = fm.Imports
			fullTreeFiles[i].Hotness = fm.Hotness
			fullTreeFiles[i].Layer = fm.Layer
			fullTreeFiles[i].LOC = fm.LOC
		}
	}
}

func spreadSelect(files []walkedFile, cap int, patterns cognitive.Patterns) []walkedFile {
	pathFn := func(f walkedFile) string { return f.rel }
	tierFn := func(f walkedFile) int {
		isTest := patterns.IsTestFile(f.rel)
		if isTest {
			return 2
		}
		if isVendoredPath(f.rel) {
			return 1
		}
		return 0
	}
	return selectSpreadByTiers(files, cap, tierFn, func(tier []walkedFile, tierCap int) []walkedFile {
		return roundRobinSpreadSelect(
			tier,
			tierCap,
			"",
			pathFn,
			[]func(walkedFile) bool{
				func(f walkedFile) bool {
					return patterns.IsDocFile(f.rel) && strings.Count(f.rel, "/") == 0
				},
			},
			func(f walkedFile) bool { return patterns.IsTestFile(f.rel) },
			func(f walkedFile) int { return scoreArchitecturalTreeFile(f.rel, "", f.size, patterns) },
		)
	})
}

// selectSpreadByTiers runs round-robin selection across 3 priority tiers (0: first-party source & root docs,
// 1: vendored non-test source, 2: tests) so vendored trees never crowd out first-party source and first-party
// tests never starve vendored production code.
func selectSpreadByTiers[T any](items []T, cap int, tierFn func(T) int, selectFn func(tier []T, tierCap int) []T) []T {
	var tiers [3][]T
	for _, item := range items {
		t := 0
		if tierFn != nil {
			t = tierFn(item)
		}
		if t < 0 {
			t = 0
		} else if t > 2 {
			t = 2
		}
		tiers[t] = append(tiers[t], item)
	}
	out := make([]T, 0, min(len(items), cap))
	for _, tier := range tiers {
		remain := cap - len(out)
		if remain <= 0 {
			break
		}
		if len(tier) == 0 {
			continue
		}
		out = append(out, selectFn(tier, remain)...)
	}
	return out
}

func spreadBucketKey(rel, scope string) string {
	p := strings.TrimPrefix(filepath.ToSlash(rel), "/")
	if scope != "" {
		p = strings.TrimPrefix(p, strings.Trim(filepath.ToSlash(scope), "/")+"/")
	}
	segs := strings.Split(p, "/")
	if len(segs) >= 3 && segs[0] != "" && segs[1] != "" {
		return segs[0] + "/" + segs[1]
	}
	if len(segs) >= 2 && segs[0] != "" {
		return segs[0]
	}
	return "(root)"
}

func roundRobinSpreadSelect[T any](
	items []T,
	cap int,
	scope string,
	pathFn func(T) string,
	priorityPhases []func(T) bool,
	isTestFn func(T) bool,
	rankFn ...func(T) int,
) []T {
	if cap <= 0 || len(items) == 0 {
		return nil
	}
	var rankItem func(T) int
	if len(rankFn) > 0 {
		rankItem = rankFn[0]
	}
	out := make([]T, 0, min(cap, len(items)))
	seen := make(map[string]bool, len(items))

	for _, pred := range priorityPhases {
		for _, item := range items {
			if pred == nil || !pred(item) {
				continue
			}
			rel := strings.TrimPrefix(filepath.ToSlash(pathFn(item)), "/")
			if seen[rel] {
				continue
			}
			out = append(out, item)
			seen[rel] = true
			if len(out) >= cap {
				return out
			}
		}
	}

	byBucket := make(map[string][]T)
	testByBucket := make(map[string][]T)
	var order []string
	for _, item := range items {
		rel := strings.TrimPrefix(filepath.ToSlash(pathFn(item)), "/")
		if seen[rel] {
			continue
		}
		bucket := spreadBucketKey(rel, scope)
		if _, ok := byBucket[bucket]; !ok {
			byBucket[bucket] = nil
			order = append(order, bucket)
		}
		if isTestFn != nil && isTestFn(item) {
			testByBucket[bucket] = append(testByBucket[bucket], item)
		} else {
			byBucket[bucket] = append(byBucket[bucket], item)
		}
	}
	// Rank non-test files inside each bucket by physical architectural weight so round-robin never truncates alphabetically.
	for _, bucket := range order {
		if rankItem != nil && len(byBucket[bucket]) > 1 {
			list := byBucket[bucket]
			sort.SliceStable(list, func(i, j int) bool {
				ri, rj := rankItem(list[i]), rankItem(list[j])
				if ri != rj {
					return ri > rj
				}
				return pathFn(list[i]) < pathFn(list[j])
			})
			byBucket[bucket] = list
		}
		if tests := testByBucket[bucket]; len(tests) > 0 {
			byBucket[bucket] = append(byBucket[bucket], tests...)
		}
	}

	for idx := 0; len(out) < cap; idx++ {
		progressed := false
		for _, bucket := range order {
			list := byBucket[bucket]
			if idx >= len(list) {
				continue
			}
			candidate := list[idx]
			rel := strings.TrimPrefix(filepath.ToSlash(pathFn(candidate)), "/")
			if !seen[rel] {
				out = append(out, candidate)
				seen[rel] = true
				progressed = true
				if len(out) >= cap {
					return out
				}
			}
		}
		if !progressed {
			break
		}
	}
	return out
}

func topSegment(p string) string {
	p = strings.TrimPrefix(p, "/")
	if idx := strings.Index(p, "/"); idx > 0 {
		return p[:idx]
	}
	return "(root)"
}

func RenderMap(m *RepoMap) string {
	var sb strings.Builder
	if m.IsMicroRepo {
		fmt.Fprintf(&sb, "repo: %s | files: %d | loc: %d (micro-repo mode: fine-grained anchors enabled)\n", m.RepoName, len(m.Files), m.TotalLOC)
	} else {
		fmt.Fprintf(&sb, "repo: %s | files: %d | loc: %d\n", m.RepoName, len(m.Files), m.TotalLOC)
	}

	anchorsByPath := map[string][]cognitive.CandidateOutlineFile{}
	if m.IsMicroRepo && len(m.Anchors) > 0 {
		for _, a := range m.Anchors {
			anchorsByPath[a.Path] = append(anchorsByPath[a.Path], a)
		}
	}

	grouped := [3][]FileMap{}
	for _, f := range m.Files {
		layer := int(f.Layer)
		if layer < 0 || layer > 2 {
			layer = 1
		}
		grouped[layer] = append(grouped[layer], f)
	}

	for i := 0; i < 3; i++ {
		sort.Slice(grouped[i], func(a, b int) bool {
			if grouped[i][a].Hotness != grouped[i][b].Hotness {
				return grouped[i][a].Hotness > grouped[i][b].Hotness
			}
			return grouped[i][a].Path < grouped[i][b].Path
		})
	}

	layerHeaders := [3]string{
		"=== [Layer 0: 基础底座与数据契约 (Foundation & Contracts)] ===",
		"=== [Layer 1: 核心引擎与数据管道 (Core Engine & Pipelines)] ===",
		"=== [Layer 2: 交付入口与接口契约 (Entrypoints & Interfaces)] ===",
	}

	for i := 0; i < 3; i++ {
		if len(grouped[i]) == 0 {
			continue
		}
		sb.WriteString(layerHeaders[i])
		sb.WriteByte('\n')
		for _, f := range grouped[i] {
			fmt.Fprintf(&sb, "%s | loc=%d | hot=%d", f.Path, f.LOC, f.Hotness)
			if m.IsMicroRepo && f.LOC < 150 && !f.IsDoc && !f.IsTest {
				sb.WriteString(" | compact-core")
			}
			if f.IsDoc {
				sb.WriteString(" | doc")
			}
			if f.IsTest {
				sb.WriteString(" | test")
			}
			if f.IsConfig {
				sb.WriteString(" | config")
			}
			if len(f.Exports) > 0 {
				sb.WriteString(" | exports: " + strings.Join(f.Exports, ","))
			}
			if len(f.Imports) > 0 {
				sb.WriteString(" | imports: " + strings.Join(f.Imports, ","))
			}
			sb.WriteByte('\n')

			if m.IsMicroRepo {
				for _, a := range anchorsByPath[f.Path] {
					if a.Anchor != "" {
						kind := a.Kind
						if kind == "" {
							kind = "symbol"
						}
						detail := ""
						if a.Detail != "" {
							detail = " | " + a.Detail
						}
						fmt.Fprintf(&sb, "  - %s#%s | %s%s\n", a.Path, a.Anchor, kind, detail)
					}
				}
			}
		}
	}

	if m.Truncated {
		sb.WriteString("(map truncated to file cap)\n")
	}
	return sb.String()
}

type OutlineIntentKind string

const (
	OutlineIntentFullTour       OutlineIntentKind = "full_tour"
	OutlineIntentThematicCustom OutlineIntentKind = "thematic_custom"
)

const (
	IntentModeFullRepo      = "full_repo"
	IntentModeThematicSlice = "thematic_slice"
)

// OutlineIntent unifies Depth-1 and Depth-2 thematic/full-tour contract and diagnostic reporting.
type OutlineIntent struct {
	Kind         OutlineIntentKind
	Mode         string
	CustomPrompt string
	Prefix       string
	Thematic     bool
}

func ResolveOutlineIntent(customPrompt, prefix string) OutlineIntent {
	cp := strings.TrimSpace(customPrompt)
	pref := strings.Trim(filepath.ToSlash(strings.TrimSpace(prefix)), "/ ")
	if cp != "" {
		return OutlineIntent{
			Kind:         OutlineIntentThematicCustom,
			Mode:         IntentModeThematicSlice,
			CustomPrompt: cp,
			Prefix:       pref,
			Thematic:     true,
		}
	}
	return OutlineIntent{
		Kind:   OutlineIntentFullTour,
		Mode:   IntentModeFullRepo,
		Prefix: pref,
	}
}

func (i OutlineIntent) IsThematic() bool {
	return i.Thematic || i.Kind == OutlineIntentThematicCustom || i.Mode == IntentModeThematicSlice
}

func (i OutlineIntent) WireMode() string {
	if i.IsThematic() {
		return IntentModeThematicSlice
	}
	return IntentModeFullRepo
}

type outlineIntentCtxKey struct{}

func WithOutlineIntent(ctx context.Context, intent OutlineIntent) context.Context {
	if ctx == nil {
		return nil
	}
	return context.WithValue(ctx, outlineIntentCtxKey{}, intent)
}

func OutlineIntentFromContext(ctx context.Context) (OutlineIntent, bool) {
	if ctx == nil {
		return OutlineIntent{}, false
	}
	intent, ok := ctx.Value(outlineIntentCtxKey{}).(OutlineIntent)
	return intent, ok
}

type intentTopicsCtxKey struct{}

type IntentTopicContext struct {
	Topics       []ResolvedIntentTopic
	ExcludeHints []string
}

func WithIntentTopics(ctx context.Context, topics []ResolvedIntentTopic, excludeHints []string) context.Context {
	if ctx == nil || (len(topics) == 0 && len(excludeHints) == 0) {
		return ctx
	}
	return context.WithValue(ctx, intentTopicsCtxKey{}, IntentTopicContext{
		Topics:       topics,
		ExcludeHints: excludeHints,
	})
}

func IntentTopicsFromContext(ctx context.Context) (IntentTopicContext, bool) {
	if ctx == nil {
		return IntentTopicContext{}, false
	}
	ic, ok := ctx.Value(intentTopicsCtxKey{}).(IntentTopicContext)
	return ic, ok
}

func resolveEffectiveOutlineIntent(ctx context.Context, model OutlineModel) OutlineIntent {
	if intent, ok := OutlineIntentFromContext(ctx); ok {
		return intent
	}
	if ca, ok := model.(teachingContextAware); ok {
		_, cp := ca.TeachingContext()
		return ResolveOutlineIntent(cp, "")
	}
	return ResolveOutlineIntent("", "")
}

type ModelRequest struct {
	RepoMap             *RepoMap
	ArchModel           *ArchitecturalModel
	TargetLanguage      string
	ContinuationPrompt  string
	CoverageFeedback    string
	Intent              *OutlineIntent
	UseFlatCandidateMap bool
}

type OutlineModel interface {
	Complete(ctx context.Context, req ModelRequest) (string, error)
}

type OutlineResult struct {
	Chapters     []cognitive.OutlineChapter
	BookBrief    *cognitive.BookNarrativeBrief
	DroppedPaths []string
	ModelRawLen  int
	EstPromptTok int
	Duration     time.Duration
	Diagnostics  PipelineDiagnostics `json:"diagnostics,omitempty"`
}

func Run(ctx context.Context, m *RepoMap, model OutlineModel, patterns cognitive.Patterns, targetLanguage string) (*OutlineResult, error) {
	return RunWithIntent(ctx, m, model, patterns, targetLanguage, resolveEffectiveOutlineIntent(ctx, model))
}

// Keep the repair contract aligned with outline_map_v1's {"chapters": [...]} schema so the gateway accepts it.
func outlineRepairPrompt(thematic bool) string {
	if thematic {
		return "【格式警告与急救】：前次响应未能解析出有效章节。请严格按照本提示词的响应 schema 重新输出完整大纲：顶层 JSON 对象包含 bookBrief 与 chapters，每个章节对象不得省略 chapterRole、thesisRole。严禁包含任何前缀、思考过程或 markdown 围栏。"
	}
	return "【格式警告与急救】：前次响应未能解析出有效章节。请严格按照 schema 输出顶层 JSON 对象：{\"chapters\": [{\"name\": \"章节标题\", \"summary\": \"核心动机\", \"files\": [\"代表文件\"], \"phase\": \"入门\"}]}，严禁包含任何前缀、思考过程或 markdown 围栏。"
}

func RunWithIntent(ctx context.Context, m *RepoMap, model OutlineModel, patterns cognitive.Patterns, targetLanguage string, intent OutlineIntent) (*OutlineResult, error) {
	start := time.Now()
	arch := BuildArchitecturalModel(m, patterns)
	// Estimate prompt tokens from the actual multi-scale or arch-model text sent to the model.
	promptTok := mdpat.EstimateTokens(RenderArchModel(arch))
	if model != nil {
		depth := TeachingDepthStandard
		stylePreset := ""
		if ca, ok := model.(teachingContextAware); ok {
			d, cp := ca.TeachingContext()
			if d != "" {
				depth = d
			}
			if intent.CustomPrompt == "" && cp != "" {
				intent = ResolveOutlineIntent(cp, intent.Prefix)
			}
		}
		if pa, ok := model.(presetContextAware); ok {
			stylePreset = pa.StylePreset()
		}
		subsystems := DiscoverSubsystemsForRepoMap(m, patterns)
		topo := BuildMacroTopology(m, outlineMapScope, outlineMapScale, patterns)
		promptTok = mdpat.EstimateTokens(RenderMultiScaleMapForIntent(m, subsystems, topo, depth, stylePreset, intent, MultiScaleMapMaxTokens))
	}

	var sanOpts []cognitive.SanitizeOption
	if intent.IsThematic() {
		sanOpts = append(sanOpts, cognitive.WithoutReadmeBackfill())
	}
	diag := PipelineDiagnostics{IntentMode: intent.WireMode()}

	nodes := make([]cluster.GitNode, 0, len(m.Files))
	candidates := make([]cognitive.CandidateOutlineFile, 0, len(m.Files)+len(m.Anchors))
	for _, f := range m.Files {
		nodes = append(nodes, cluster.GitNode{Path: f.Path, Type: "blob"})
		candidates = append(candidates, cognitive.CandidateOutlineFile{Path: f.Path, IsDoc: f.IsDoc})
	}
	if m.IsMicroRepo && len(m.Anchors) > 0 {
		candidates = append(candidates, m.Anchors...)
	}

	if model == nil {
		deterministicChapters := DeriveDeterministicOutline(arch, targetLanguage)
		san := cognitive.SanitizeAndIntersectOutline(deterministicChapters, nodes, "", targetLanguage, candidates, patterns, sanOpts...)
		if !intent.IsThematic() {
			if subsystems := DiscoverSubsystemsForRepoMap(m, patterns); len(subsystems) > 0 {
				if fb := evaluateSubsystemCoverageFromFiles(subsystems, san.Sanitized, m.Files, "", "", ""); fb != nil {
					log.Printf("[pipelineb] CoverageGate deterministic baseline missing core subsystems %v (%s) — observability only\n",
						fb.MissingSubsystems, subsystemCoverageSummary(subsystems, san.Sanitized, ""))
				}
			}
		}
		return &OutlineResult{
			Chapters:     san.Sanitized,
			DroppedPaths: san.DroppedPaths,
			ModelRawLen:  0,
			EstPromptTok: promptTok,
			Duration:     time.Since(start),
			Diagnostics:  diag,
		}, nil
	}

	llmCtx, llmCancel := context.WithTimeout(ctx, outlineLlmBudget(ctx))
	defer llmCancel()

	raw, err := model.Complete(llmCtx, ModelRequest{
		RepoMap:        m,
		ArchModel:      arch,
		TargetLanguage: targetLanguage,
		Intent:         &intent,
	})

	var draft []cognitive.OutlineChapter
	var bookBrief *cognitive.BookNarrativeBrief
	if err == nil {
		draft, bookBrief, _ = ParseOutlineWithMeta(raw)
	}

	isStreamPartial := errors.Is(err, client.ErrStreamPartial)

	if len(draft) == 0 && raw != "" {
		if salvaged, salvagedBrief := SalvageOutlineWithMeta(raw); len(salvaged) > 0 {
			log.Printf("[pipelineb] OutlineRun Layer 1 salvage: %d chapters recovered from raw (len=%d)\n", len(salvaged), len(raw))
			draft = salvaged
			diag.TruncatedSalvaged = true
			if bookBrief == nil {
				bookBrief = salvagedBrief
			}
			err = nil
		}
	}

	needsContinuation := len(draft) >= 1 && (isStreamPartial || (len(draft) < 3 && len(m.Files) > 10))
	if needsContinuation && ctx.Err() == nil {
		contBudget := outlineContinuationBudgetCeiling
		if d, ok := ctx.Deadline(); ok {
			rem := time.Until(d) - outlineArmorReserve
			if rem < contBudget {
				contBudget = rem
			}
		}
		if contBudget >= 5*time.Second {
			var contSb strings.Builder
			contSb.WriteString("【断点续写模式】：前序章节已生成完毕如下：\n")
			for i, ch := range draft {
				contSb.WriteString(fmt.Sprintf("%d. %s: %s\n", i+1, ch.Name, ch.Summary))
			}
			roleClause := ""
			if intent.IsThematic() {
				roleClause = "，每个章节对象必须携带 chapterRole 与 thesisRole"
			}
			contSb.WriteString(fmt.Sprintf("请紧接上方已规划的进度，仅规划并输出后续剩余章节（从第 %d 章开始）%s。严禁重复前序章节！必须输出包含 chapters 数组的顶层 JSON 对象 {\"chapters\": [...]}。\n", len(draft)+1, roleClause))

			contCtx, contCancel := context.WithTimeout(ctx, contBudget)
			contRaw, contErr := model.Complete(contCtx, ModelRequest{
				RepoMap:            m,
				ArchModel:          arch,
				TargetLanguage:     targetLanguage,
				ContinuationPrompt: contSb.String(),
				Intent:             &intent,
			})
			contCancel()

			contAppended := false
			if contErr == nil || contRaw != "" {
				contDraft, contBrief, _ := ParseOutlineWithMeta(contRaw)
				if len(contDraft) == 0 {
					contDraft, contBrief = SalvageOutlineWithMeta(contRaw)
				}
				if len(contDraft) > 0 {
					log.Printf("[pipelineb] OutlineRun Layer 2 continuation: %d additional chapters appended\n", len(contDraft))
					draft = append(draft, contDraft...)
					if bookBrief == nil && contBrief != nil {
						bookBrief = contBrief
					}
					contAppended = true
					err = nil
				}
			}
			if !contAppended {
				diag.ContinuationFailed = true
			}
		} else {
			diag.ContinuationFailed = true
		}
	}

	// Skip repair on permanent auth/quota/config errors so key failures are never masked as format errors.
	if len(draft) == 0 && ctx.Err() == nil && !isPermanentGatewayConfigError(err) {
		repBudget := outlineRepairBudgetCeiling
		if d, ok := ctx.Deadline(); ok {
			rem := time.Until(d) - outlineArmorReserve
			if rem < repBudget {
				repBudget = rem
			}
		}
		if repBudget >= 5*time.Second {
			repairPrompt := outlineRepairPrompt(intent.IsThematic())
			repCtx, repCancel := context.WithTimeout(ctx, repBudget)
			repRaw, repErr := model.Complete(repCtx, ModelRequest{
				RepoMap:            m,
				ArchModel:          arch,
				TargetLanguage:     targetLanguage,
				ContinuationPrompt: repairPrompt,
				Intent:             &intent,
			})
			repCancel()

			if repErr == nil || repRaw != "" {
				repDraft, repBrief, _ := ParseOutlineWithMeta(repRaw)
				if len(repDraft) == 0 {
					repDraft, repBrief = SalvageOutlineWithMeta(repRaw)
				}
				if len(repDraft) > 0 {
					log.Printf("[pipelineb] OutlineRun Layer 2 repair: %d chapters recovered\n", len(repDraft))
					draft = repDraft
					if repBrief != nil {
						bookBrief = repBrief
					}
					err = nil
				}
			}
		}
	}

	if len(draft) == 0 {
		if err != nil {
			return nil, fmt.Errorf("curriculum outline generation failed to converge: %w", err)
		}
		return nil, errors.New("curriculum outline generation failed: model produced zero valid chapters")
	}

	san := cognitive.SanitizeAndIntersectOutline(draft, nodes, "", targetLanguage, candidates, patterns, sanOpts...)
	if len(san.Sanitized) == 0 {
		return nil, errors.New("curriculum outline hallucination armor rejected all candidate paths (no physical matches)")
	}

	decorateChapterDimensions(san.Sanitized, arch)

	chapters := applyCoverageGateWithIntent(ctx, m, arch, model, patterns, nodes, candidates, targetLanguage, san.Sanitized, intent)

	return &OutlineResult{
		Chapters:     chapters,
		BookBrief:    bookBrief,
		DroppedPaths: san.DroppedPaths,
		ModelRawLen:  len(raw),
		EstPromptTok: promptTok,
		Duration:     time.Since(start),
		Diagnostics:  diag,
	}, nil
}

const (
	outlineLlmBudgetFloor            = 10 * time.Second
	outlineLlmBudgetCeiling          = 110 * time.Second
	outlineContinuationBudgetCeiling = 45 * time.Second
	outlineRepairBudgetCeiling       = 45 * time.Second
	outlineArmorReserve              = 8 * time.Second
	outlineLlmDefaultBudget          = 30 * time.Second
)

// Derive LLM slice budget from remaining context deadline minus finalization reserve; default 30s if unbounded.
func outlineLlmBudget(ctx context.Context) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return outlineLlmDefaultBudget
	}
	remaining := time.Until(deadline) - outlineArmorReserve
	if remaining < outlineLlmBudgetFloor {
		return outlineLlmBudgetFloor
	}
	if remaining > outlineLlmBudgetCeiling {
		return outlineLlmBudgetCeiling
	}
	return remaining
}

func decorateChapterDimensions(chapters []cognitive.OutlineChapter, arch *ArchitecturalModel) {
	if len(chapters) == 0 {
		return
	}

	if canonicalizeLLMPartTitles(chapters) {
		return
	}

	if arch == nil || len(arch.Dimensions) == 0 {
		return
	}

	fileToDim := make(map[string]string)
	branchToDim := make(map[string]string)
	for _, dim := range arch.Dimensions {
		for _, kf := range dim.KeyFiles {
			fileToDim[kf] = dim.Title
		}
		for _, b := range dim.SubBranches {
			for _, bkf := range b.KeyFiles {
				fileToDim[bkf] = dim.Title
			}
			branchToDim[b.Prefix] = dim.Title
		}
	}

	for i := range chapters {
		if chapters[i].PartTitle != "" {
			continue
		}
		matched := ""
		for _, cf := range chapters[i].Files {
			if dt, ok := fileToDim[cf.Path]; ok {
				matched = dt
				break
			}
			for prefix, dt := range branchToDim {
				if strings.HasPrefix(cf.Path, prefix) {
					matched = dt
					break
				}
			}
			if matched != "" {
				break
			}
		}
		if matched != "" {
			chapters[i].PartTitle = matched
			continue
		}

		dimIdx := i
		if dimIdx >= len(arch.Dimensions) {
			dimIdx = len(arch.Dimensions) - 1
		}
		chapters[i].PartTitle = arch.Dimensions[dimIdx].Title
	}
}

func estimateTokensFor(m *RepoMap) int {
	if m == nil {
		return 0
	}
	arch := BuildArchitecturalModel(m, nil)
	return mdpat.EstimateTokens(RenderArchModel(arch))
}
