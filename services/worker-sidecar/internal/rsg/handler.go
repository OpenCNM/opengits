package rsg

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/platform/authscope"
	"github.com/opengits/worker-sidecar/internal/platform/httpx"
)

type SymbolsExtractRequest struct {
	FilePath string `json:"filePath"`
	Content  string `json:"content"`
}

type SymbolsExtractImport struct {
	Module   string   `json:"module"`
	Bindings []string `json:"bindings"`
}

type SymbolsExtractCallSite struct {
	Name string `json:"name"`
	Line int    `json:"line"`
}

type SymbolsExtractResponse struct {
	Ok                  bool                     `json:"ok"`
	Symbols             []SymbolEntry            `json:"symbols"`
	Imports             []SymbolsExtractImport   `json:"imports"`
	CallSites           []SymbolsExtractCallSite `json:"callSites"`
	ReferencedConstants []string                 `json:"referencedConstants"`
}

type GraphBuildRequest struct {
	Owner string    `json:"owner"`
	Repo  string    `json:"repo"`
	Sha   string    `json:"sha"`
	Nodes []GitNode `json:"nodes,omitempty"`
}

type MemoryGate interface {
	Acquire(ctx context.Context, weight int) error
	Release(weight int)
	CalculateJobWeight(nodeCount int, isCodeRepo bool) int
}

type ArchiveEnsurer func(ctx context.Context, owner, repo, sha string) (string, error)

type CuratedFileLoader interface {
	LoadCuratedPaths(ctx context.Context, owner, repo string) ([]string, error)
}

type CuratedFileLoaderForSha interface {
	LoadCuratedPathsForSha(ctx context.Context, owner, repo, gitSha string) ([]string, error)
}

type GraphLockRepo interface {
	WithGraphLock(ctx context.Context, owner, repo, sha string, fn func() error) error
}

// RepoAccessChecker verifies repository read permission before reading or serving RSG artifacts.
type RepoAccessChecker interface {
	CanReadRepository(ctx context.Context, owner, repo, gitSha string, scope authscope.AccessScope) (bool, error)
}

type Handler struct {
	cfg           Config
	getDefs       func() *LanguageDefinitions
	getPatterns   func() Patterns
	gate          MemoryGate
	graphRepo     GraphArtifactRepo
	accessChecker RepoAccessChecker
	ensureArchive ArchiveEnsurer
	buildSF       singleflight.Group
}

func NewHandler(cfg Config, getDefs func() *LanguageDefinitions, getPatterns func() Patterns) *Handler {
	return &Handler{
		cfg:         cfg,
		getDefs:     getDefs,
		getPatterns: getPatterns,
	}
}

func (h *Handler) SetGate(g MemoryGate) {
	h.gate = g
}

func (h *Handler) SetAccessChecker(checker RepoAccessChecker) {
	h.accessChecker = checker
}

func (h *Handler) SetGraphRepo(repo GraphArtifactRepo) {
	h.graphRepo = repo
	if h.accessChecker == nil {
		if pgStore, ok := repo.(*cognitive.PgGraphStore); ok && pgStore == nil {
			return
		}
		if checker, ok := repo.(RepoAccessChecker); ok {
			h.accessChecker = checker
		}
	}
}

func (h *Handler) SetArchiveEnsurer(fn ArchiveEnsurer) {
	h.ensureArchive = fn
}

func (h *Handler) getLanguageDefs() *LanguageDefinitions {
	if h != nil && h.getDefs != nil {
		if d := h.getDefs(); d != nil {
			return d
		}
	}
	return DefaultLanguageDefinitions()
}

func (h *Handler) getIngestPatterns() Patterns {
	if h != nil && h.getPatterns != nil {
		if p := h.getPatterns(); p != nil {
			return p
		}
	}
	return DefaultIngestPatterns()
}

func (h *Handler) HandleSymbolsExtract(w http.ResponseWriter, r *http.Request) {
	var req SymbolsExtractRequest
	if !httpx.ReadJSON(w, r, &req, httpx.LimitMedium) {
		return
	}

	if req.Content == "" || req.FilePath == "" {
		httpx.WriteJSON(w, http.StatusOK, SymbolsExtractResponse{
			Ok:                  true,
			Symbols:             []SymbolEntry{},
			Imports:             []SymbolsExtractImport{},
			CallSites:           []SymbolsExtractCallSite{},
			ReferencedConstants: []string{},
		})
		return
	}

	defs := h.getLanguageDefs()
	if defs == nil {
		httpx.Error(w, http.StatusInternalServerError, "language definitions not initialized")
		return
	}

	ast := defs.ExtractFileAst(req.Content, req.FilePath)
	wireImports := make([]SymbolsExtractImport, 0, len(ast.Imports))
	for _, imp := range ast.Imports {
		bindings := imp.Bindings
		if bindings == nil {
			bindings = []string{}
		}
		wireImports = append(wireImports, SymbolsExtractImport{
			Module:   imp.Module,
			Bindings: bindings,
		})
	}
	wireCallSites := make([]SymbolsExtractCallSite, 0, len(ast.CallSites))
	for _, cs := range ast.CallSites {
		wireCallSites = append(wireCallSites, SymbolsExtractCallSite{
			Name: cs.Name,
			Line: cs.Line,
		})
	}
	resp := SymbolsExtractResponse{
		Ok:                  true,
		Symbols:             ast.Symbols,
		Imports:             wireImports,
		CallSites:           wireCallSites,
		ReferencedConstants: ast.ReferencedConstants,
	}
	if resp.Symbols == nil {
		resp.Symbols = []SymbolEntry{}
	}
	if resp.ReferencedConstants == nil {
		resp.ReferencedConstants = []string{}
	}

	httpx.WriteJSON(w, http.StatusOK, resp)
}

func (h *Handler) BuildGraphOnDemand(owner, repo, sha string) (*SemanticGraphArtifact, error) {
	return h.buildGraphArtifact(context.Background(), GraphBuildRequest{Owner: owner, Repo: repo, Sha: sha})
}

const graphBuildMaxValidFiles = 1000

const GraphBuildMaxValidFiles = graphBuildMaxValidFiles

const giantRepoScopedMaxFiles = 600

const GiantRepoScopedMaxFiles = giantRepoScopedMaxFiles

const giantRepoSampledMaxFileBytes = 64 * 1024

const giantRepoMaxConfigNodes = 64

var errGiantRepoBuild = fmt.Errorf("giant repo not eligible for semantic graph build (valid files > %d)", graphBuildMaxValidFiles)

func giantRepoScopedBudget(validSemanticCount int) int {
	switch {
	case validSemanticCount <= 2000:
		return giantRepoScopedMaxFiles
	case validSemanticCount <= 5000:
		return 550
	default:
		return 500
	}
}

func WalkArchiveNodes(archiveDir string) []GitNode {
	var nodes []GitNode
	_ = filepath.Walk(archiveDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(archiveDir, path)
		if err != nil {
			return nil
		}
		nodes = append(nodes, GitNode{
			Path: filepath.ToSlash(rel),
			Type: "blob",
			Size: info.Size(),
		})
		return nil
	})
	return nodes
}

func CountValidBlobs(nodes []GitNode, patterns Patterns) int {
	return countValidBlobs(nodes, patterns)
}

func SelectBoundedNodesForGiantRepo(
	nodes []GitNode,
	curatedPaths []string,
	defs *LanguageDefinitions,
	patterns Patterns,
	maxFiles int,
) []GitNode {
	if maxFiles <= 0 {
		maxFiles = giantRepoScopedMaxFiles
	}
	if maxFiles > graphBuildMaxValidFiles {
		maxFiles = graphBuildMaxValidFiles
	}
	if defs == nil {
		defs = DefaultLanguageDefinitions()
	}
	maxBytes := defs.Config.MaxParseFileBytes
	if maxBytes <= 0 {
		maxBytes = 1024 * 1024
	}
	maxLargeSourceBytes := maxBytes * 4

	curatedSet := make(map[string]bool, len(curatedPaths))
	curatedRank := make(map[string]int, len(curatedPaths))
	for i, p := range curatedPaths {
		norm := normalizeCuratedNodePath(p)
		if norm != "" && !curatedSet[norm] {
			curatedSet[norm] = true
			curatedRank[norm] = i
		}
	}

	var curatedNodes, configNodes, testNodes, nonTestNodes []GitNode
	topCounts := make(map[string]int)

	for _, n := range nodes {
		if n.Type != "blob" {
			continue
		}
		if patterns != nil && (patterns.IsNonContentDir(n.Path) || patterns.IsNonContentFile(n.Path)) {
			continue
		}
		cleanPath := strings.TrimPrefix(strings.ReplaceAll(filepath.ToSlash(n.Path), "\\", "/"), "./")
		if isBoundedConfigNode(cleanPath) {
			if n.Size <= int64(maxBytes) {
				configNodes = append(configNodes, n)
			}
			continue
		}
		if defs.DetectLanguage(cleanPath) == nil || n.Size > int64(maxLargeSourceBytes) {
			continue
		}
		if curatedSet[strings.ToLower(cleanPath)] {
			curatedNodes = append(curatedNodes, n)
			continue
		}
		if defs.IsTestFile(cleanPath) {
			testNodes = append(testNodes, n)
			continue
		}
		nonTestNodes = append(nonTestNodes, n)
		top := cleanPath
		if idx := strings.IndexByte(cleanPath, '/'); idx >= 0 {
			top = cleanPath[:idx]
		}
		topCounts[top]++
	}

	sortByDepthThenPath := func(s []GitNode) {
		sort.Slice(s, func(i, j int) bool {
			di := strings.Count(s[i].Path, "/")
			dj := strings.Count(s[j].Path, "/")
			if di != dj {
				return di < dj
			}
			return s[i].Path < s[j].Path
		})
	}
	// Preserve caller priority order on curatedPaths before depth tie-breaking so newly added edition paths are not crowded out.
	sort.Slice(curatedNodes, func(i, j int) bool {
		ni := normalizeCuratedNodePath(curatedNodes[i].Path)
		nj := normalizeCuratedNodePath(curatedNodes[j].Path)
		ri, okI := curatedRank[ni]
		rj, okJ := curatedRank[nj]
		if okI && okJ && ri != rj {
			return ri < rj
		}
		di := strings.Count(curatedNodes[i].Path, "/")
		dj := strings.Count(curatedNodes[j].Path, "/")
		if di != dj {
			return di < dj
		}
		return curatedNodes[i].Path < curatedNodes[j].Path
	})
	sortByDepthThenPath(configNodes)
	maxConfigNodes := maxFiles / 5
	if maxConfigNodes > giantRepoMaxConfigNodes {
		maxConfigNodes = giantRepoMaxConfigNodes
	}
	if maxConfigNodes < 4 && maxFiles >= 4 {
		maxConfigNodes = 4
	}
	if len(configNodes) > maxConfigNodes {
		configNodes = configNodes[:maxConfigNodes]
	}

	// Subdivide workspace monorepo roots (e.g. codex-rs/<crate>) by 2-level subdir so crates g..z are never starved alphabetically.
	subdivideThreshold := len(nonTestNodes) / 3
	if subdivideThreshold < 20 {
		subdivideThreshold = 20
	}
	nonTestByBucket := make(map[string][]GitNode)
	for _, n := range nonTestNodes {
		cleanPath := strings.TrimPrefix(filepath.ToSlash(n.Path), "./")
		parts := strings.SplitN(cleanPath, "/", 3)
		bucket := parts[0]
		if len(parts) >= 3 && topCounts[parts[0]] > subdivideThreshold {
			bucket = parts[0] + "/" + parts[1]
		}
		nonTestByBucket[bucket] = append(nonTestByBucket[bucket], n)
	}

	bucketKeys := make([]string, 0, len(nonTestByBucket))
	for key, bucket := range nonTestByBucket {
		sort.Slice(bucket, func(i, j int) bool {
			ei := defs.entryPointFilesSet[strings.ToLower(path.Base(bucket[i].Path))]
			ej := defs.entryPointFilesSet[strings.ToLower(path.Base(bucket[j].Path))]
			if ei != ej {
				return ei
			}
			di := strings.Count(bucket[i].Path, "/")
			dj := strings.Count(bucket[j].Path, "/")
			if di != dj {
				return di < dj
			}
			return bucket[i].Path < bucket[j].Path
		})
		nonTestByBucket[key] = bucket
		bucketKeys = append(bucketKeys, key)
	}
	sort.Strings(bucketKeys)

	selected := make([]GitNode, 0, maxFiles)
	appendWithinBudget := func(n GitNode) bool {
		if len(selected) >= maxFiles {
			return false
		}
		selected = append(selected, n)
		return true
	}

	for _, n := range configNodes {
		if !appendWithinBudget(n) {
			return selected
		}
	}
	for _, n := range curatedNodes {
		if !appendWithinBudget(n) {
			return selected
		}
	}

	for idx := 0; len(selected) < maxFiles; idx++ {
		progressed := false
		for _, key := range bucketKeys {
			bucket := nonTestByBucket[key]
			if idx < len(bucket) {
				progressed = true
				if !appendWithinBudget(bucket[idx]) {
					return selected
				}
			}
		}
		if !progressed {
			break
		}
	}

	if len(selected) == 0 && len(testNodes) > 0 {
		sortByDepthThenPath(testNodes)
		for _, n := range testNodes {
			if !appendWithinBudget(n) {
				break
			}
		}
	}
	return selected
}

// Count only parseable/semantic source and documentation blobs so non-semantic JSON/assets never trigger giant-repo cliffs.
func countValidBlobs(nodes []GitNode, patterns Patterns) int {
	defs := DefaultLanguageDefinitions()
	defaultPat := DefaultIngestPatterns()
	count := 0
	for _, n := range nodes {
		if n.Type != "blob" {
			continue
		}
		if patterns != nil && (patterns.IsNonContentDir(n.Path) || patterns.IsNonContentFile(n.Path)) {
			continue
		}
		cleanPath := strings.TrimPrefix(strings.ReplaceAll(n.Path, "\\", "/"), "./")
		if patterns != nil {
			if !patterns.IsCodeFile(cleanPath) && !patterns.IsDocFile(cleanPath) {
				continue
			}
		} else if defs.DetectLanguage(cleanPath) == nil && !defaultPat.IsDocFile(cleanPath) {
			continue
		}
		count++
	}
	return count
}

func (h *Handler) buildGraphArtifact(ctx context.Context, req GraphBuildRequest) (*SemanticGraphArtifact, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	archiveRoot := "storage/repos"
	if h != nil && h.cfg.ArchiveRoot != "" {
		archiveRoot = h.cfg.ArchiveRoot
	} else if envDir := strings.TrimSpace(os.Getenv("TARBALL_CACHE_DIR")); envDir != "" {
		archiveRoot = envDir
	}
	graphDir := "storage/graphs"
	if h != nil && h.cfg.SemanticGraphDir != "" {
		graphDir = h.cfg.SemanticGraphDir
	}

	if existing, err := LoadSemanticGraphArtifact(graphDir, req.Owner, req.Repo, req.Sha); err == nil && existing != nil {
		return existing, nil
	}
	if h != nil && h.graphRepo != nil {
		if persisted, err := h.graphRepo.LoadArtifact(ctx, req.Owner, req.Repo, req.Sha); err == nil && persisted != nil {
			_, _ = SaveSemanticGraphArtifact(graphDir, req.Owner, req.Repo, req.Sha, persisted)
			return persisted, nil
		}
	}

	nodes := req.Nodes
	if len(nodes) == 0 {
		nodes = WalkArchiveOrCompactNodes(archiveRoot, req.Owner, req.Repo, req.Sha)
	}

	defs := h.getLanguageDefs()
	patterns := h.getIngestPatterns()

	if countValidBlobs(nodes, patterns) > graphBuildMaxValidFiles {
		return nil, errGiantRepoBuild
	}

	if h != nil && h.gate != nil {
		weight := h.gate.CalculateJobWeight(len(nodes), true)
		if err := h.gate.Acquire(ctx, weight); err != nil {
			return nil, err
		}
		defer h.gate.Release(weight)
	}

	artifact, err := BuildRepoSemanticGraph(ctx, archiveRoot, graphDir, req.Owner, req.Repo, req.Sha, defs, patterns, nodes)
	if err == nil && artifact != nil && h != nil && h.graphRepo != nil {
		if serr := h.graphRepo.SaveArtifact(ctx, req.Owner, req.Repo, req.Sha, artifact); serr != nil {
			log.Printf("[rsg] persist semantic graph to DB failed (%s/%s@%s): %v", req.Owner, req.Repo, req.Sha, serr)
		}
	}
	return artifact, err
}

func hasArchiveFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

func hasArchiveSource(archiveRoot, owner, repo, sha string) bool {
	if hasArchiveFiles(archive.ArchiveDirFor(archiveRoot, owner, repo, sha)) {
		return true
	}
	compactPath := archive.ResolveCompactArchivePath(archiveRoot, owner, repo, sha)
	st, err := os.Stat(compactPath)
	return err == nil && st.Mode().IsRegular()
}

func WalkArchiveOrCompactNodes(archiveRoot, owner, repo, sha string) []GitNode {
	archiveDir := archive.ArchiveDirFor(archiveRoot, owner, repo, sha)
	if hasArchiveFiles(archiveDir) {
		return WalkArchiveNodes(archiveDir)
	}
	compactPath := archive.ResolveCompactArchivePath(archiveRoot, owner, repo, sha)
	entries, err := archive.ListCompactArchiveEntries(compactPath)
	if err != nil || len(entries) == 0 {
		return nil
	}
	nodes := make([]GitNode, 0, len(entries))
	for _, e := range entries {
		nodes = append(nodes, GitNode{
			Path: e.Path,
			Type: "blob",
			Size: e.Size,
		})
	}
	return nodes
}

func (h *Handler) LoadOrBuildSemanticGraph(ctx context.Context, owner, repo, sha string) (*SemanticGraphArtifact, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	graphDir := "storage/graphs"
	if h != nil && h.cfg.SemanticGraphDir != "" {
		graphDir = h.cfg.SemanticGraphDir
	}
	archiveRoot := "storage/repos"
	if h != nil && h.cfg.ArchiveRoot != "" {
		archiveRoot = h.cfg.ArchiveRoot
	} else if envDir := strings.TrimSpace(os.Getenv("TARBALL_CACHE_DIR")); envDir != "" {
		archiveRoot = envDir
	}

	if loaded, err := LoadSemanticGraphArtifact(graphDir, owner, repo, sha); err == nil && loaded != nil {
		return loaded, nil
	}

	if h != nil && h.graphRepo != nil {
		if persisted, err := h.graphRepo.LoadArtifact(ctx, owner, repo, sha); err == nil && persisted != nil {
			_, _ = SaveSemanticGraphArtifact(graphDir, owner, repo, sha, persisted)
			return persisted, nil
		}
	}

	if h == nil || owner == "" || repo == "" || sha == "" {
		return nil, os.ErrNotExist
	}

	sfKey := strings.ToLower(owner) + "/" + strings.ToLower(repo) + "@" + strings.ToLower(sha)
	res, err, _ := h.buildSF.Do(sfKey, func() (any, error) {
		if loaded, lerr := LoadSemanticGraphArtifact(graphDir, owner, repo, sha); lerr == nil && loaded != nil {
			return loaded, nil
		}
		if h.graphRepo != nil {
			if persisted, perr := h.graphRepo.LoadArtifact(ctx, owner, repo, sha); perr == nil && persisted != nil {
				_, _ = SaveSemanticGraphArtifact(graphDir, owner, repo, sha, persisted)
				return persisted, nil
			}
		}

		buildCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()

		if !hasArchiveSource(archiveRoot, owner, repo, sha) {
			if h.ensureArchive == nil || strings.EqualFold(owner, "web-docs") {
				return nil, os.ErrNotExist
			}
			if _, eerr := h.ensureArchive(buildCtx, owner, repo, sha); eerr != nil {
				return nil, eerr
			}
			if !hasArchiveSource(archiveRoot, owner, repo, sha) {
				return nil, os.ErrNotExist
			}
		}

		allNodes := WalkArchiveOrCompactNodes(archiveRoot, owner, repo, sha)
		art, berr := h.buildGraphArtifact(buildCtx, GraphBuildRequest{Owner: owner, Repo: repo, Sha: sha, Nodes: allNodes})
		if errors.Is(berr, errGiantRepoBuild) {
			var curated []string
			if shaLoader, ok := h.graphRepo.(CuratedFileLoaderForSha); ok {
				if paths, lerr := shaLoader.LoadCuratedPathsForSha(buildCtx, owner, repo, sha); lerr == nil {
					curated = paths
				}
			} else if loader, ok := h.graphRepo.(CuratedFileLoader); ok {
				if paths, lerr := loader.LoadCuratedPaths(buildCtx, owner, repo); lerr == nil {
					curated = paths
				}
			}
			patterns := h.getIngestPatterns()
			scopedNodes := SelectBoundedNodesForGiantRepo(
				allNodes,
				curated,
				h.getLanguageDefs(),
				patterns,
				giantRepoScopedBudget(countValidBlobs(allNodes, patterns)),
			)
			if len(scopedNodes) == 0 {
				return nil, berr
			}
			log.Printf("[rsg] giant repo %s/%s@%s scoped semantic graph build (curated=%d, sampled=%d)", owner, repo, sha, len(curated), len(scopedNodes))
			scopedArt, serr := h.buildGraphArtifact(buildCtx, GraphBuildRequest{
				Owner: owner,
				Repo:  repo,
				Sha:   sha,
				Nodes: scopedNodes,
			})
			if serr != nil {
				log.Printf("[rsg] giant repo %s/%s@%s scoped build failed: %v", owner, repo, sha, serr)
			} else if scopedArt != nil {
				log.Printf("[rsg] giant repo %s/%s@%s scoped build succeeded (nodes=%d)", owner, repo, sha, len(scopedArt.Nodes))
			}
			return scopedArt, serr
		}
		return art, berr
	})
	if err != nil {
		return nil, err
	}
	art, _ := res.(*SemanticGraphArtifact)
	return art, nil
}

// Shard graph ensure mutexes across 128 fixed slots to bound memory without an unbounded map.
var ensureBoundedLockShards [128]sync.Mutex

func withEnsureGraphMutex(key string, fn func() error) error {
	var h uint64 = 14695981039346656037
	for i := 0; i < len(key); i++ {
		h ^= uint64(key[i])
		h *= 1099511628211
	}
	mu := &ensureBoundedLockShards[h%128]
	mu.Lock()
	defer mu.Unlock()
	return fn()
}

func isBoundedConfigNode(cleanPath string) bool {
	norm := strings.TrimPrefix(strings.ReplaceAll(cleanPath, "\\", "/"), "./")
	base := path.Base(norm)
	return base == "Cargo.toml" ||
		base == "go.mod" ||
		strings.HasSuffix(strings.ToLower(norm), "composer.json") ||
		isTsConfigPath(norm)
}

func normalizeCuratedNodePath(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '#'); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	s = strings.ReplaceAll(s, "\\", "/")
	s = strings.TrimPrefix(s, "./")
	s = strings.TrimLeft(s, "/")
	return strings.ToLower(s)
}

func unionRawPaths(groups ...[]string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, group := range groups {
		for _, p := range group {
			norm := normalizeCuratedNodePath(p)
			if norm == "" || seen[norm] {
				continue
			}
			seen[norm] = true
			clean := strings.TrimSpace(p)
			if idx := strings.IndexByte(clean, '#'); idx > 0 {
				clean = strings.TrimSpace(clean[:idx])
			}
			clean = strings.TrimLeft(strings.TrimPrefix(strings.ReplaceAll(clean, "\\", "/"), "./"), "/")
			if clean != "" {
				out = append(out, clean)
			}
		}
	}
	return out
}

func filterUncoveredCuratedNodes(
	curated []string,
	existingNodes map[string]bool,
	eligibleSet map[string]bool,
	defs *LanguageDefinitions,
	patterns Patterns,
) []string {
	var missing []string
	for _, raw := range curated {
		norm := normalizeCuratedNodePath(raw)
		if norm == "" || existingNodes[norm] {
			continue
		}
		if len(eligibleSet) > 0 && !eligibleSet[norm] {
			continue
		}
		if patterns != nil && (patterns.IsNonContentDir(norm) || patterns.IsNonContentFile(norm)) {
			continue
		}
		if defs != nil && defs.DetectLanguage(norm) == nil {
			continue
		}
		missing = append(missing, raw)
	}
	return missing
}

func EnsureBoundedSemanticGraph(
	ctx context.Context,
	archiveRoot, graphDir, owner, repo, sha string,
	defs *LanguageDefinitions,
	patterns Patterns,
	rawNodes []GitNode,
	curatedPaths []string,
	graphRepo GraphArtifactRepo,
	gate MemoryGate,
) (*SemanticGraphArtifact, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if owner == "" || repo == "" || sha == "" || strings.EqualFold(owner, "web-docs") {
		return nil, os.ErrNotExist
	}
	if defs == nil {
		return nil, fmt.Errorf("language definitions not loaded")
	}
	if graphDir == "" {
		graphDir = "storage/graphs"
	}
	if archiveRoot == "" {
		archiveRoot = "storage/repos"
		if envDir := strings.TrimSpace(os.Getenv("TARBALL_CACHE_DIR")); envDir != "" {
			archiveRoot = envDir
		}
	}

	lockKey := strings.ToLower(strings.TrimSpace(owner)) + "/" + strings.ToLower(strings.TrimSpace(repo)) + "@" + strings.ToLower(strings.TrimSpace(sha))
	var outArtifact *SemanticGraphArtifact
	runLocked := func() error {
		var dbCurated []string
		if shaLoader, ok := graphRepo.(CuratedFileLoaderForSha); ok {
			if paths, lerr := shaLoader.LoadCuratedPathsForSha(ctx, owner, repo, sha); lerr == nil {
				dbCurated = paths
			}
		} else if loader, ok := graphRepo.(CuratedFileLoader); ok {
			if paths, lerr := loader.LoadCuratedPaths(ctx, owner, repo); lerr == nil {
				dbCurated = paths
			}
		}
		allCurated := unionRawPaths(curatedPaths, dbCurated)

		var existing *SemanticGraphArtifact
		loadedFromDisk := false
		loadedFromDB := false
		if diskArt, err := LoadSemanticGraphArtifact(graphDir, owner, repo, sha); err == nil && diskArt != nil {
			existing = diskArt
			loadedFromDisk = true
		}
		// Only pull the multi-MB DB blob when disk lacks the artifact; avoids redundant PG download + gunzip on warm hits.
		if existing == nil && graphRepo != nil {
			if persisted, err := graphRepo.LoadArtifact(ctx, owner, repo, sha); err == nil && persisted != nil {
				existing = persisted
				loadedFromDB = true
			}
		}

		// Fast path: reuse existing artifact only when all requested & DB curated code files are already covered.
		if existing != nil {
			existingNodeSet := make(map[string]bool, len(existing.Nodes))
			existingPaths := make([]string, 0, len(existing.Nodes))
			for _, n := range existing.Nodes {
				norm := normalizeCuratedNodePath(n.Path)
				if norm != "" {
					existingNodeSet[norm] = true
					existingPaths = append(existingPaths, n.Path)
				}
			}

			var archiveNodes []GitNode
			eligibleSet := make(map[string]bool)
			if len(rawNodes) > 0 {
				archiveNodes = rawNodes
			} else if hasArchiveSource(archiveRoot, owner, repo, sha) {
				archiveNodes = WalkArchiveOrCompactNodes(archiveRoot, owner, repo, sha)
			}
			maxBytes := defs.Config.MaxParseFileBytes
			if maxBytes <= 0 {
				maxBytes = 1024 * 1024
			}
			maxLargeSourceBytes := maxBytes * 4
			for _, n := range archiveNodes {
				if n.Type == "blob" && n.Size <= int64(maxLargeSourceBytes) && defs.DetectLanguage(n.Path) != nil {
					if patterns == nil || (!patterns.IsNonContentDir(n.Path) && !patterns.IsNonContentFile(n.Path)) {
						eligibleSet[normalizeCuratedNodePath(n.Path)] = true
					}
				}
			}

			uncovered := filterUncoveredCuratedNodes(allCurated, existingNodeSet, eligibleSet, defs, patterns)
			if len(uncovered) == 0 || (!hasArchiveSource(archiveRoot, owner, repo, sha) && len(rawNodes) == 0) {
				// Avoid zero-diff double writes on the fast path; only backfill whichever store missed.
				if !loadedFromDisk {
					_, _ = SaveSemanticGraphArtifact(graphDir, owner, repo, sha, existing)
				}
				if graphRepo != nil && !loadedFromDB {
					// PgGraphStore.LoadArtifact reports a missing row as (nil, nil), so the artifact must be
					// checked too or disk-only graphs never backfill into the DB.
					if persisted, err := graphRepo.LoadArtifact(ctx, owner, repo, sha); err != nil || persisted == nil {
						if serr := graphRepo.SaveArtifact(ctx, owner, repo, sha, existing); serr != nil {
							log.Printf("[rsg] backfill semantic graph to DB failed (%s/%s@%s): %v", owner, repo, sha, serr)
						}
					}
				}
				outArtifact = existing
				return nil
			}

			if !hasArchiveSource(archiveRoot, owner, repo, sha) {
				outArtifact = existing
				return nil
			}
			// Rebuild over union(allCurated, existingNodes) keeping current curated paths highest priority.
			if len(archiveNodes) == 0 {
				archiveNodes = WalkArchiveOrCompactNodes(archiveRoot, owner, repo, sha)
			}
			unionPriorities := unionRawPaths(allCurated, existingPaths)
			var buildNodes []GitNode
			if validCount := countValidBlobs(archiveNodes, patterns); validCount >= graphBuildMaxValidFiles {
				buildNodes = SelectBoundedNodesForGiantRepo(archiveNodes, unionPriorities, defs, patterns, giantRepoScopedBudget(validCount))
			} else {
				targetSet := make(map[string]bool, len(unionPriorities))
				for _, p := range unionPriorities {
					targetSet[normalizeCuratedNodePath(p)] = true
				}
				for _, n := range archiveNodes {
					if n.Type != "blob" {
						continue
					}
					cleanPath := strings.TrimPrefix(filepath.ToSlash(n.Path), "./")
					if isBoundedConfigNode(cleanPath) || targetSet[normalizeCuratedNodePath(n.Path)] {
						buildNodes = append(buildNodes, n)
					}
				}
			}
			if len(buildNodes) == 0 {
				outArtifact = existing
				return nil
			}

			if gate != nil {
				weight := gate.CalculateJobWeight(len(buildNodes), true)
				if err := gate.Acquire(ctx, weight); err != nil {
					return err
				}
				defer gate.Release(weight)
			}
			rebuilt, err := BuildRepoSemanticGraph(ctx, archiveRoot, graphDir, owner, repo, sha, defs, patterns, buildNodes)
			if err != nil {
				return err
			}
			if rebuilt != nil && graphRepo != nil {
				if serr := graphRepo.SaveArtifact(ctx, owner, repo, sha, rebuilt); serr != nil {
					log.Printf("[rsg] persist multi-edition semantic graph failed (%s/%s@%s): %v", owner, repo, sha, serr)
				}
			}
			outArtifact = rebuilt
			return nil
		}

		if !hasArchiveSource(archiveRoot, owner, repo, sha) {
			return os.ErrNotExist
		}

		buildNodes := rawNodes
		if len(buildNodes) == 0 {
			buildNodes = WalkArchiveOrCompactNodes(archiveRoot, owner, repo, sha)
		}

		if validCount := countValidBlobs(buildNodes, patterns); validCount >= graphBuildMaxValidFiles {
			allNodes := buildNodes
			if len(rawNodes) > 0 && hasArchiveSource(archiveRoot, owner, repo, sha) {
				if walked := WalkArchiveOrCompactNodes(archiveRoot, owner, repo, sha); len(walked) > len(allNodes) {
					allNodes = walked
				}
			}
			buildNodes = SelectBoundedNodesForGiantRepo(allNodes, allCurated, defs, patterns, giantRepoScopedBudget(countValidBlobs(allNodes, patterns)))
		}
		if len(buildNodes) == 0 {
			return fmt.Errorf("no eligible source files for semantic graph in %s/%s@%s", owner, repo, sha)
		}

		if gate != nil {
			weight := gate.CalculateJobWeight(len(buildNodes), true)
			if err := gate.Acquire(ctx, weight); err != nil {
				return err
			}
			defer gate.Release(weight)
		}

		artifact, err := BuildRepoSemanticGraph(ctx, archiveRoot, graphDir, owner, repo, sha, defs, patterns, buildNodes)
		if err == nil && artifact != nil && graphRepo != nil {
			if serr := graphRepo.SaveArtifact(ctx, owner, repo, sha, artifact); serr != nil {
				log.Printf("[rsg] persist bounded semantic graph to DB failed (%s/%s@%s): %v", owner, repo, sha, serr)
			}
		}
		outArtifact = artifact
		return err
	}

	if err := withEnsureGraphMutex(lockKey, func() error {
		if locker, ok := graphRepo.(GraphLockRepo); ok {
			return locker.WithGraphLock(ctx, owner, repo, sha, runLocked)
		}
		return runLocked()
	}); err != nil {
		return nil, err
	}
	return outArtifact, nil
}

func (h *Handler) HandleTopologySlice(w http.ResponseWriter, r *http.Request) {
	var req TopologySliceRequest
	if !httpx.ReadJSON(w, r, &req, httpx.LimitMedium) {
		return
	}

	if req.Owner == "" || req.Repo == "" || req.Path == "" {
		httpx.Error(w, http.StatusBadRequest, "missing required fields (owner, repo, path)")
		return
	}

	if err := httpx.AssertSafeSegment(req.Owner); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid owner parameter")
		return
	}
	if err := httpx.AssertSafeSegment(req.Repo); err != nil {
		httpx.Error(w, http.StatusBadRequest, "invalid repo parameter")
		return
	}
	if req.Sha != "" {
		if err := httpx.AssertSafeSegment(req.Sha); err != nil {
			httpx.Error(w, http.StatusBadRequest, "invalid sha parameter")
			return
		}
	}

	if h == nil || h.accessChecker == nil {
		httpx.Error(w, http.StatusServiceUnavailable, "repository access checker unavailable")
		return
	}

	scope := req.EffectiveScope()
	allowed, err := h.accessChecker.CanReadRepository(r.Context(), req.Owner, req.Repo, req.Sha, scope)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, "failed to verify repository access")
		return
	}
	if !allowed {
		httpx.Error(w, http.StatusForbidden, "repository access forbidden")
		return
	}

	graphDir := "storage/graphs"
	if h.cfg.SemanticGraphDir != "" {
		graphDir = h.cfg.SemanticGraphDir
	}

	var artifact *SemanticGraphArtifact

	if req.Sha != "" {
		artifact, err = h.LoadOrBuildSemanticGraph(r.Context(), req.Owner, req.Repo, req.Sha)
		if err != nil {
			log.Printf("[worker-sidecar] load graph for slice-context (%s/%s@%s): %v", req.Owner, req.Repo, req.Sha, err)
		}
	} else {

		// Sort by mtime instead of os.ReadDir lexicographical order so the newest graph artifact is selected.
		repoGraphDir := filepath.Join(graphDir, filepath.Clean(req.Owner), filepath.Clean(req.Repo))
		if entries, err := os.ReadDir(repoGraphDir); err == nil && len(entries) > 0 {
			type cand struct {
				name  string
				mtime time.Time
			}
			var cands []cand
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
					continue
				}
				if info, ierr := e.Info(); ierr == nil {
					cands = append(cands, cand{e.Name(), info.ModTime()})
				}
			}
			sort.Slice(cands, func(i, j int) bool { return cands[i].mtime.After(cands[j].mtime) })
			for _, c := range cands {
				shaFromFilename := strings.TrimSuffix(c.name, ".json")
				shaAllowed, shaErr := h.accessChecker.CanReadRepository(r.Context(), req.Owner, req.Repo, shaFromFilename, scope)
				if shaErr != nil || !shaAllowed {
					continue
				}
				if a, err := LoadSemanticGraphArtifact(graphDir, req.Owner, req.Repo, shaFromFilename); err == nil && a != nil {
					artifact = a
					break
				}
			}
		}
	}

	sliceResp := ExtractTopologySlice(artifact, req)
	httpx.WriteJSON(w, http.StatusOK, sliceResp)
}
