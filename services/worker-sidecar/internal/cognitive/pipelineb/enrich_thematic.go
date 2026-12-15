package pipelineb

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/platform/client"
	"github.com/opengits/worker-sidecar/internal/rsg"
)

const (
	thematicSparseThreshold = 0.1
	thematicSampleCap       = 50
	thematicFetchTimeout    = 90 * time.Second
)

func thematicAstSparse(m *RepoMap) bool {
	if m == nil || m.Tree == nil {
		return false
	}
	files := m.Tree.LeafFiles()
	total, exported := 0, 0
	for i := range files {
		if files[i].IsTest || files[i].IsConfig {
			continue
		}
		total++
		if len(files[i].Exports) > 0 {
			exported++
		}
	}
	if total == 0 {
		return true
	}
	return float64(exported)/float64(total) < thematicSparseThreshold
}

// Build an isolated working RepoMap copy on sparse cached trees without mutating or writing back shared TreeMapCache.
func (h *Handler) enrichMapWithThematicSampling(ctx context.Context, m *RepoMap, req TreeOutlineRequest, patterns cognitive.Patterns, cb ProgressCallback) *RepoMap {
	if req.CustomPrompt == "" || m == nil || m.Tree == nil {
		return m
	}

	old := m.Tree.LeafFiles()
	leafIdx := make(map[string]FileMap, len(old))
	for _, f := range old {
		leafIdx[f.Path] = f
	}

	explicitMatched := MatchPromptPathsInLeaves(req.CustomPrompt, old, req.Prefix)
	explicitUnparsed := make([]string, 0, len(explicitMatched))
	for _, p := range explicitMatched {
		fm, ok := leafIdx[p]
		if !ok || fm.IsTest || fm.IsConfig || fm.IsDoc {
			continue
		}
		if len(fm.Exports) == 0 && len(fm.TopSymbols) == 0 && len(fm.Imports) == 0 {
			explicitUnparsed = append(explicitUnparsed, p)
			if len(explicitUnparsed) >= thematicSampleCap {
				break
			}
		}
	}

	sparse := thematicAstSparse(m)
	var scoutUnparsed []string
	if sparse {
		for _, sf := range ScoutRetrievePromptFilesForRepo(req.CustomPrompt, old, req.Prefix, req.Repo, thematicSampleCap) {
			if len(sf.Exports) == 0 && len(sf.TopSymbols) == 0 && len(sf.Imports) == 0 {
				scoutUnparsed = append(scoutUnparsed, sf.Path)
			}
		}
	}
	needsIntentUnpack := len(m.IntentTopics) == 0 && len(old) > 60
	if !sparse && len(explicitUnparsed) == 0 && !needsIntentUnpack {
		return m
	}

	sampler := h.samplerForReq(overridesFromReq(req))
	if sampler == nil && len(explicitUnparsed) == 0 && len(scoutUnparsed) == 0 {
		return m
	}
	token := h.resolveOutlineToken(req)
	hasRemote := token != "" && req.Owner != "" && req.Repo != "" && req.SHA != "" && h.concurrentBlobFetcher != nil
	hasLocal := h.hasLocalArchiveSource(req)
	if !hasRemote && !hasLocal && !(needsIntentUnpack && sampler != nil) {
		log.Printf("[pipelineb] thematic enrich skipped: no remote git context or local archive")
		return m
	}
	defs := (*rsg.LanguageDefinitions)(nil)
	if h.defsFn != nil {
		defs = h.defsFn()
	}

	seen := make(map[string]bool, thematicSampleCap)
	toFetch := make([]string, 0, thematicSampleCap)
	for _, p := range explicitUnparsed {
		if !seen[p] && len(toFetch) < thematicSampleCap {
			seen[p] = true
			toFetch = append(toFetch, p)
		}
	}

	subsystems := DiscoverSubsystemsForRepoMap(m, patterns)
	var samplerRes *OutlineSamplerResult
	if (sparse || needsIntentUnpack) && sampler != nil && len(toFetch) < thematicSampleCap {
		skeleton := RenderSamplingSkeleton(m.Tree, defaultSamplingSkeletonBudget)
		if len(subsystems) > 0 {
			skeleton = RenderStratifiedSamplingSkeleton(m.Tree, subsystems, defaultSamplingSkeletonBudget)
		}

		// Skip AI sampler fallback output because rule fallback does not reflect user thematic intent.
		entries := make([]client.GitTreeEntry, 0, len(old))
		for _, f := range old {
			entries = append(entries, client.GitTreeEntry{Path: f.Path, Type: "blob", Size: int64(f.LOC)*32 + 1})
		}
		sreq := SampleRequest{
			Skeleton:            skeleton,
			Prefix:              req.Prefix,
			TeachingDepth:       req.TeachingDepth,
			LearnerArchetype:    req.LearnerArchetype,
			TranscriptionPreset: req.TranscriptionPreset,
			CustomPrompt:        req.CustomPrompt,
		}
		corePaths, sampleMode, rawRes := SampleOrFallbackWithIntent(ctx, sampler, entries, sreq, patterns, subsystems)
		samplerRes = rawRes
		if rawRes != nil {
			m.ExcludeHints = rawRes.ExcludeHints
			if len(rawRes.IncludeTopics) > 0 {
				intentFiles, resolvedTopics := RetrieveByStructuredIntent(rawRes, old, req.Prefix, thematicSampleCap)
				m.IntentTopics = resolvedTopics
				for _, f := range intentFiles {
					if len(toFetch) >= thematicSampleCap {
						break
					}
					if seen[f.Path] || len(f.Exports) > 0 || len(f.TopSymbols) > 0 {
						continue
					}
					seen[f.Path] = true
					toFetch = append(toFetch, f.Path)
				}
			}
		}
		if sampleMode != SamplingStrategyFallback8 {
			for _, p := range corePaths {
				clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "/")
				if clean == "" || seen[clean] || matchesExcludeHint(clean, m.ExcludeHints) {
					continue
				}
				if fm, ok := leafIdx[clean]; !ok || len(fm.Exports) > 0 || len(fm.TopSymbols) > 0 {
					continue
				}
				seen[clean] = true
				toFetch = append(toFetch, clean)
				if len(toFetch) >= thematicSampleCap {
					break
				}
			}
		}
	}
	// Top up sparse thematic maps with deterministic Scout hubs so prompt-matched packages always get AST signals.
	for _, p := range scoutUnparsed {
		if len(toFetch) >= thematicSampleCap {
			break
		}
		if !seen[p] && !matchesExcludeHint(p, m.ExcludeHints) {
			seen[p] = true
			toFetch = append(toFetch, p)
		}
	}
	if len(toFetch) == 0 || defs == nil || (!hasRemote && !hasLocal) {
		if len(toFetch) == 0 {
			log.Printf("[pipelineb] thematic enrich skipped: no sparse prompt targets to fetch")
		}
		return m
	}

	contents, truncated, err := h.fetchThematicBlobs(ctx, req, toFetch, token, hasRemote, hasLocal)
	if err != nil {
		log.Printf("[pipelineb] thematic enrich blob fetch failed (requested=%d): %v", len(toFetch), err)
		return m
	}
	if truncated {
		log.Printf("[pipelineb] thematic enrich blob fetch partial: fetched=%d/%d requested", len(contents), len(toFetch))
	}
	if len(contents) == 0 {
		log.Printf("[pipelineb] thematic enrich skipped: fetched 0/%d files", len(toFetch))
		return m
	}

	enriched, newEdges := extractBlobsWithAST(toFetch, contents, m.Files, defs, patterns)
	if len(enriched) == 0 {
		log.Printf("[pipelineb] thematic enrich skipped: 0/%d fetched files parsed", len(toFetch))
		return m
	}

	byPath := make(map[string]FileMap, len(enriched))
	for _, f := range enriched {
		byPath[f.Path] = f
	}
	all := make([]FileMap, 0, len(old)+len(byPath))
	for _, f := range old {
		if nf, ok := byPath[f.Path]; ok {
			all = append(all, nf)
			continue
		}
		all = append(all, f)
	}
	m.CallEdges = append(m.CallEdges, newEdges...)
	m.Tree = BuildRepoTree(all, m.RepoName)
	m.Files = all
	if samplerRes != nil && len(samplerRes.IncludeTopics) > 0 {
		_, refinedTopics := RetrieveByStructuredIntent(samplerRes, all, req.Prefix, thematicSampleCap)
		if len(refinedTopics) > 0 {
			m.IntentTopics = refinedTopics
		}
	}
	m.TotalLOC = 0
	for _, f := range all {
		m.TotalLOC += f.LOC
	}
	m.EstTokens = estimateTokensFor(m)

	if cb != nil {
		cb(ProgressStep{
			Stage:  "sample",
			Title:  "专题定向提取",
			Detail: fmt.Sprintf("已定向补提 %d 个专题文件的 AST 符号", len(enriched)),
		})
	}
	log.Printf("[pipelineb] thematic enrich done: upgraded=%d sampled=%d leaves=%d", len(enriched), len(toFetch), len(old))
	return m
}

func (h *Handler) archiveRootDir() string {
	for _, v := range []string{h.ArchiveRoot, os.Getenv("ARCHIVE_ROOT"), os.Getenv("TARBALL_CACHE_DIR")} {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (h *Handler) hasLocalArchiveSource(req TreeOutlineRequest) bool {
	if req.RepoDir != "" {
		if st, err := os.Stat(req.RepoDir); err == nil && st.IsDir() {
			return true
		}
	}
	if req.Owner == "" || req.Repo == "" || req.SHA == "" {
		return false
	}
	if h.statDir != nil && h.statDir(req.Owner, req.Repo, req.SHA) && h.ensureDir != nil {
		return true
	}
	if h.statDir == nil && h.ensureDir != nil {
		return true
	}
	if root := h.archiveRootDir(); root != "" && archive.AssertSafeArchiveSegments(req.Owner, req.Repo, req.SHA) == nil {
		if st, err := os.Stat(archive.ArchiveDirFor(root, req.Owner, req.Repo, req.SHA)); err == nil && st.IsDir() {
			return true
		}
		if _, err := os.Stat(archive.ResolveCompactArchivePath(root, req.Owner, req.Repo, req.SHA)); err == nil {
			return true
		}
	}
	return false
}

func (h *Handler) fetchThematicBlobs(ctx context.Context, req TreeOutlineRequest, paths []string, token string, hasRemote, hasLocal bool) (map[string]string, bool, error) {
	if hasLocal && (!hasRemote || req.RepoDir != "") {
		contents, err := h.readLocalArchiveBlobs(ctx, req, paths)
		if err == nil && len(contents) > 0 {
			return contents, len(contents) < len(paths), nil
		}
		if !hasRemote {
			return nil, false, err
		}
	}
	if !hasRemote {
		return nil, false, os.ErrNotExist
	}
	apiBase := h.GitHubAPIBase
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	ua := h.UserAgent
	if ua == "" {
		ua = "OpenGits-Engine/1.0"
	}
	fetchCtx, cancel := context.WithTimeout(ctx, thematicFetchTimeout)
	defer cancel()
	contents, truncated, err := h.concurrentBlobFetcher(fetchCtx, apiBase, req.Owner, req.Repo, req.SHA, paths, token, ua)
	if (err != nil || len(contents) == 0) && hasLocal {
		if localContents, localErr := h.readLocalArchiveBlobs(ctx, req, paths); localErr == nil && len(localContents) > 0 {
			return localContents, len(localContents) < len(paths), nil
		}
	}
	return contents, truncated, err
}

func (h *Handler) readLocalArchiveBlobs(ctx context.Context, req TreeOutlineRequest, paths []string) (map[string]string, error) {
	if req.RepoDir != "" {
		if contents, err := readLocalRepoFiles(req.RepoDir, paths); err == nil {
			return contents, nil
		}
	}
	if req.Owner != "" && req.Repo != "" && req.SHA != "" {
		if h.ensureDir != nil && (h.statDir == nil || h.statDir(req.Owner, req.Repo, req.SHA)) {
			dirCtx, cancel := context.WithTimeout(ctx, thematicFetchTimeout)
			defer cancel()
			if dir, err := h.ensureDir(dirCtx, req.Owner, req.Repo, req.SHA); err == nil && dir != "" {
				if contents, readErr := readLocalRepoFiles(dir, paths); readErr == nil {
					return contents, nil
				}
			}
		}
		if root := h.archiveRootDir(); root != "" && archive.AssertSafeArchiveSegments(req.Owner, req.Repo, req.SHA) == nil {
			dir := archive.ArchiveDirFor(root, req.Owner, req.Repo, req.SHA)
			if contents, err := readLocalRepoFiles(dir, paths); err == nil {
				return contents, nil
			}
			compact := archive.ResolveCompactArchivePath(root, req.Owner, req.Repo, req.SHA)
			if _, err := os.Stat(compact); err == nil {
				return archive.ReadFilesFromCompactArchive(compact, paths, 1<<20)
			}
		}
	}
	return nil, os.ErrNotExist
}

func readLocalRepoFiles(root string, paths []string) (map[string]string, error) {
	cleanRoot := filepath.Clean(root)
	out := make(map[string]string, len(paths))
	for _, p := range paths {
		cleanRel := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "/")
		if cleanRel == "" {
			continue
		}
		full := filepath.Clean(filepath.Join(cleanRoot, filepath.FromSlash(cleanRel)))
		rel, err := filepath.Rel(cleanRoot, full)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		content, err := readFileLimited(full, 1<<20)
		if err != nil {
			continue
		}
		out[cleanRel] = content
	}
	if len(out) == 0 {
		return nil, os.ErrNotExist
	}
	return out, nil
}

func extractBlobsWithAST(
	paths []string,
	contents map[string]string,
	referenceFiles []FileMap,
	defs *rsg.LanguageDefinitions,
	patterns cognitive.Patterns,
) ([]FileMap, []ASTCallEdge) {
	if defs == nil {
		return nil, nil
	}
	exportIdx := newPipelineExportIndex(len(referenceFiles) * 4)
	exportIdx.recordFiles(referenceFiles)

	type parsedItem struct {
		fm  FileMap
		ext *rsg.FileAstExtraction
	}
	parsed := make([]parsedItem, 0, len(contents))
	for _, p := range paths {
		content, ok := contents[p]
		if !ok || content == "" {
			continue
		}
		fm := FileMap{
			Path:     p,
			LOC:      strings.Count(content, "\n") + 1,
			IsDoc:    patterns != nil && patterns.IsDocFile(p),
			IsTest:   patterns != nil && patterns.IsTestFile(p),
			IsConfig: patterns != nil && (patterns.IsConfigFile(p) || isMainConfigFile(strings.ToLower(filepath.Base(p)))),
		}
		if !fm.IsDoc && !fm.IsConfig {
			fm.FileDoc = extractLeadingFileDoc(content, p)
		}
		ext := defs.ExtractFileAst(content, p)
		if ext != nil {
			populateFileAstMetadata(&fm, ext)
			for _, exp := range fm.Exports {
				exportIdx.record(exp, p)
			}
		}
		parsed = append(parsed, parsedItem{fm: fm, ext: ext})
	}

	enriched := make([]FileMap, 0, len(parsed))
	var newEdges []ASTCallEdge
	for _, item := range parsed {
		fm := item.fm
		resolved := exportIdx.resolveFileCallEdges(fm.Path, item.ext)
		fm.Hotness += len(resolved)
		newEdges = append(newEdges, resolved...)
		enriched = append(enriched, fm)
	}
	return enriched, newEdges
}

func (h *Handler) makeSubtreeEnricher(req TreeOutlineRequest, patterns cognitive.Patterns) SubtreeEnricherFunc {
	return func(ctx context.Context, subLeaves []FileMap) ([]FileMap, []ASTCallEdge) {
		if h == nil || h.defsFn == nil {
			return nil, nil
		}
		defs := h.defsFn()
		if defs == nil {
			return nil, nil
		}
		candidates := make([]FileMap, 0, len(subLeaves))
		for _, f := range subLeaves {
			if f.IsTest || f.IsConfig || f.IsDoc {
				continue
			}
			if len(f.Exports) == 0 && len(f.TopSymbols) == 0 {
				candidates = append(candidates, f)
			}
		}
		if len(candidates) == 0 {
			return nil, nil
		}
		promptTokens := ExtractPromptDomainTokens(req.CustomPrompt)
		sort.SliceStable(candidates, func(i, j int) bool {
			si := filePhysicalHubScore(candidates[i]) + fileChapterMatchScore(candidates[i], promptTokens)*15
			sj := filePhysicalHubScore(candidates[j]) + fileChapterMatchScore(candidates[j], promptTokens)*15
			if si != sj {
				return si > sj
			}
			if candidates[i].LOC != candidates[j].LOC {
				return candidates[i].LOC > candidates[j].LOC
			}
			return candidates[i].Path < candidates[j].Path
		})
		if len(candidates) > onDemandSubtreeASTMaxFiles {
			candidates = candidates[:onDemandSubtreeASTMaxFiles]
		}
		toFetch := make([]string, len(candidates))
		for i := range candidates {
			toFetch[i] = candidates[i].Path
		}

		token := h.resolveOutlineToken(req)
		hasRemote := token != "" && req.Owner != "" && req.Repo != "" && req.SHA != "" && h.concurrentBlobFetcher != nil
		hasLocal := h.hasLocalArchiveSource(req)
		if !hasRemote && !hasLocal {
			return nil, nil
		}
		contents, _, err := h.fetchThematicBlobs(ctx, req, toFetch, token, hasRemote, hasLocal)
		if err != nil || len(contents) == 0 {
			return nil, nil
		}
		enriched, edges := extractBlobsWithAST(toFetch, contents, subLeaves, defs, patterns)
		if len(enriched) == 0 {
			return nil, nil
		}
		edgePairs := make([][2]string, len(edges))
		for i, e := range edges {
			edgePairs[i] = [2]string{e.Caller, e.Callee}
		}
		hot := ComputeHotnessPageRank(enriched, edgePairs)
		layers := ComputeTopologicalLayers(enriched, edgePairs, patterns)
		for i := range enriched {
			if hVal := hot[enriched[i].Path]; hVal > enriched[i].Hotness {
				enriched[i].Hotness = hVal
			}
			if layer := layers[enriched[i].Path]; layer != 0 {
				enriched[i].Layer = layer
			}
		}
		return enriched, edges
	}
}
