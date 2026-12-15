package pipelineb

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/platform/client"
	"github.com/opengits/worker-sidecar/internal/rsg"
)

const (
	TreeFirstFullAstCapEnvVar    = "TREE_FIRST_FULL_AST_CAP"
	TreeFirstFullAstBytesEnvVar  = "TREE_FIRST_FULL_AST_BYTES"
	defaultTreeFirstFullAstCap   = 600
	defaultTreeFirstFullAstBytes = 15 << 20
	// Skip AST parsing on >256KB files where parse latency outweighs structural signal.
	fullAstPrefilterMaxBytes      = 256 << 10
	defaultSamplingSkeletonBudget = 160
)

var errNeedsFullArchivePrep = errors.New("repo exceeds inline full-ast cap: deferring to full archive prep")

func treeFirstFullAstFileCap() int {
	if v := os.Getenv(TreeFirstFullAstCapEnvVar); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return defaultTreeFirstFullAstCap
}

func treeFirstFullAstBytesCap() int64 {
	if v := os.Getenv(TreeFirstFullAstBytesEnvVar); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return defaultTreeFirstFullAstBytes
}

type SamplingStats struct {
	Strategy         string
	SampledFileCount int
	AstCoverageRatio float64
}

func samplingStatsFields(stats map[string]any, s *SamplingStats) map[string]any {
	if s == nil {
		return stats
	}
	stats["samplingStrategy"] = s.Strategy
	stats["sampledFileCount"] = s.SampledFileCount
	stats["astCoverageRatio"] = s.AstCoverageRatio
	return stats
}

func (h *Handler) resolveOutlineToken(req TreeOutlineRequest) string {
	if t := req.GitHubToken; t != "" {
		return t
	}
	if t := req.Token; t != "" {
		return t
	}
	return h.GitHubToken
}

func (h *Handler) tryTreeFirst(ctx context.Context, req TreeOutlineRequest, patterns cognitive.Patterns, progressFn ...ProgressCallback) (*RepoMap, *SamplingStats, error) {
	if h.treeFetcher == nil {
		return nil, nil, errors.New("tree fetcher not configured")
	}

	var cb ProgressCallback
	if len(progressFn) > 0 && progressFn[0] != nil {
		cb = progressFn[0]
	}

	effectiveToken := h.resolveOutlineToken(req)
	if effectiveToken == "" {
		return nil, nil, errors.New("no github token available for tree-first ingest")
	}

	apiBase := h.GitHubAPIBase
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	ua := h.UserAgent
	if ua == "" {
		ua = "OpenGits-Engine/1.0"
	}

	fetchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	treeResp, err := h.treeFetcher(fetchCtx, apiBase, req.Owner, req.Repo, req.SHA, effectiveToken, ua)
	if err != nil {
		return nil, nil, fmt.Errorf("tree fetch: %w", err)
	}
	if treeResp == nil {
		return nil, nil, errors.New("nil tree response")
	}
	if treeResp.Truncated {
		return nil, nil, fmt.Errorf("tree truncated (>100k entries)")
	}
	if len(treeResp.Tree) == 0 {
		return nil, nil, errors.New("empty git tree")
	}

	if cb != nil {
		cb(ProgressStep{
			Stage:  "tree",
			Title:  "代码树纯内存提取",
			Detail: fmt.Sprintf("已感知 %d 个文件", len(treeResp.Tree)),
		})
	}

	contentEntries := FilterContentEntries(treeResp.Tree, patterns, req.Prefix)
	if len(contentEntries) == 0 {
		return nil, nil, fmt.Errorf("empty repository: no content files found")
	}

	var defs *rsg.LanguageDefinitions
	if h.defsFn != nil {
		defs = h.defsFn()
	}

	var totalBytes int64
	for _, e := range contentEntries {
		totalBytes += e.Size
	}
	if h.concurrentBlobFetcher != nil &&
		len(contentEntries) <= treeFirstFullAstFileCap() &&
		totalBytes <= treeFirstFullAstBytesCap() {
		m, stats, err := h.tryFullAstMap(fetchCtx, apiBase, req, ua, effectiveToken, treeResp.Tree, contentEntries, defs, patterns, cb)
		if err != nil {
			return nil, nil, err
		}
		return m, stats, nil
	}
	// Prefer one-time local tarball full-AST build over 40-file sparse sampling when persistent archive prep is enabled.
	if h.CacheDir != "" && h.statDir != nil && h.ensureDir != nil {
		return nil, nil, errNeedsFullArchivePrep
	}
	return h.tryStratifiedMap(fetchCtx, apiBase, req, ua, effectiveToken, treeResp.Tree, contentEntries, defs, patterns, cb)
}

func (h *Handler) tryFullAstMap(
	ctx context.Context, apiBase string, req TreeOutlineRequest, ua, token string,
	treeEntries, contentEntries []client.GitTreeEntry,
	defs *rsg.LanguageDefinitions, patterns cognitive.Patterns, cb ProgressCallback,
) (*RepoMap, *SamplingStats, error) {
	paths := make([]string, 0, len(contentEntries))
	oversizeSkipped := false
	for _, e := range contentEntries {
		if e.Size > fullAstPrefilterMaxBytes {
			oversizeSkipped = true
			continue
		}
		paths = append(paths, strings.TrimPrefix(filepath.ToSlash(e.Path), "/"))
	}

	contents, truncated, err := h.concurrentBlobFetcher(ctx, apiBase, req.Owner, req.Repo, req.SHA, paths, token, ua)
	if err != nil {
		return nil, nil, fmt.Errorf("full-ast concurrent blob fetch: %w", err)
	}
	if contents == nil {
		contents = map[string]string{}
	}

	if cb != nil {
		cb(ProgressStep{
			Stage:  "sample",
			Title:  "全量 AST 建图",
			Detail: fmt.Sprintf("阈值内仓库：已全量提取 %d/%d 个文件", len(contents), len(contentEntries)),
		})
	}

	fileCap := req.FileCap
	if fileCap < len(contentEntries) {
		fileCap = len(contentEntries)
	}
	m, err := BuildRepoMapFromTree(treeEntries, contents, req.Repo, req.Prefix, defs, patterns, fileCap)
	if err != nil {
		return nil, nil, err
	}

	strategy := SamplingStrategyFullAst
	if truncated || oversizeSkipped {
		strategy = SamplingStrategyPartialAst
	}
	ratio := 1.0
	if len(contentEntries) > 0 {
		ratio = float64(len(contents)) / float64(len(contentEntries))
	}
	return m, &SamplingStats{
		Strategy:         strategy,
		SampledFileCount: len(contents),
		AstCoverageRatio: ratio,
	}, nil
}

func (h *Handler) tryStratifiedMap(
	ctx context.Context, apiBase string, req TreeOutlineRequest, ua, token string,
	treeEntries, contentEntries []client.GitTreeEntry,
	defs *rsg.LanguageDefinitions, patterns cognitive.Patterns, cb ProgressCallback,
) (*RepoMap, *SamplingStats, error) {
	subsystems := DiscoverSubsystems(SubsystemSourcesFromTreeEntries(contentEntries), patterns)

	coreFiles := make(map[string]string)
	readmePath := FindReadmePathFromEntries(treeEntries, req.Prefix)
	var readmeContent string

	sampler := h.samplerForReq(overridesFromReq(req))
	if sampler != nil && readmePath != "" && h.blobFetcher != nil {
		readmeBlobs, rErr := h.blobFetcher(ctx, apiBase, req.Owner, req.Repo, req.SHA, []string{readmePath}, token, ua)
		if rErr != nil {
			log.Printf("[pipelineb] stratified readme fetch skipped (optional): %v", rErr)
		} else if readmeBlobs != nil {
			if content, ok := readmeBlobs[readmePath]; ok {
				readmeContent = content
				coreFiles[readmePath] = content
			}
		}
	}

	previewFiles := make([]FileMap, 0, len(contentEntries))
	for _, e := range contentEntries {
		rel := strings.TrimPrefix(filepath.ToSlash(e.Path), "/")
		loc := int(e.Size)/32 + 1
		if c, ok := coreFiles[rel]; ok {
			loc = strings.Count(c, "\n") + 1
		}
		previewFiles = append(previewFiles, FileMap{
			Path:     rel,
			LOC:      loc,
			IsDoc:    patterns != nil && patterns.IsDocFile(rel),
			IsTest:   patterns != nil && patterns.IsTestFile(rel),
			IsConfig: patterns != nil && (patterns.IsConfigFile(rel) || isMainConfigFile(strings.ToLower(filepath.Base(rel)))),
		})
	}
	previewTree := BuildRepoTree(previewFiles, req.Repo)
	skeleton := RenderSamplingSkeleton(previewTree)
	if len(subsystems) > 0 {
		skeleton = RenderStratifiedSamplingSkeleton(previewTree, subsystems, defaultSamplingSkeletonBudget)
	}

	sreq := SampleRequest{
		Skeleton:            skeleton,
		Readme:              readmeContent,
		Prefix:              req.Prefix,
		TeachingDepth:       req.TeachingDepth,
		LearnerArchetype:    req.LearnerArchetype,
		TranscriptionPreset: req.TranscriptionPreset,
		CustomPrompt:        req.CustomPrompt,
	}
	corePaths, sampleMode, samplerRes := SampleOrFallbackWithIntent(ctx, sampler, treeEntries, sreq, patterns, subsystems)
	var intentTopics []ResolvedIntentTopic
	var excludeHints []string
	if samplerRes != nil {
		excludeHints = samplerRes.ExcludeHints
		if len(samplerRes.IncludeTopics) > 0 {
			intentFiles, resolvedTopics := RetrieveByStructuredIntent(samplerRes, previewFiles, req.Prefix, thematicSampleCap)
			intentTopics = resolvedTopics
			if len(intentFiles) > 0 {
				// Prioritize deterministic topic-resolved first-party files ahead of generic sampler picks.
				merged := make([]string, 0, len(intentFiles)+len(corePaths))
				seenMerged := make(map[string]bool, len(intentFiles)+len(corePaths))
				for _, f := range intentFiles {
					if !seenMerged[f.Path] {
						seenMerged[f.Path] = true
						merged = append(merged, f.Path)
					}
				}
				for _, p := range corePaths {
					if !seenMerged[p] && !matchesExcludeHint(p, excludeHints) {
						seenMerged[p] = true
						merged = append(merged, p)
					}
				}
				corePaths = merged
			}
		}
	}

	if cb != nil {
		cb(ProgressStep{
			Stage:  "sample",
			Title:  "AI 架构探针",
			Detail: fmt.Sprintf("已定向抽样 %d 个核心文件提取 AST", len(corePaths)),
		})
	}

	entrySize := make(map[string]int64, len(contentEntries))
	for _, e := range contentEntries {
		entrySize[strings.TrimPrefix(filepath.ToSlash(e.Path), "/")] = e.Size
	}
	var toFetch []string
	fetchSeen := make(map[string]bool, len(corePaths)+40)
	for _, p := range corePaths {
		if _, ok := coreFiles[p]; ok || fetchSeen[p] {
			continue
		}
		if sz := entrySize[p]; sz > fullAstPrefilterMaxBytes {
			log.Printf("[pipelineb] stratified skip oversized sample (%d bytes > %d cap): %s", sz, fullAstPrefilterMaxBytes, p)
			continue
		}
		fetchSeen[p] = true
		toFetch = append(toFetch, p)
	}
	// Include workspace manifests in stratified fetch so remote tree-first builds compute real package centrality DAGs.
	if len(subsystems) >= 2 {
		const stratifiedManifestCap = 40
		manifestsAdded := 0
		for _, e := range contentEntries {
			if manifestsAdded >= stratifiedManifestCap {
				break
			}
			rel := strings.TrimPrefix(filepath.ToSlash(e.Path), "/")
			if _, ok := coreFiles[rel]; ok || fetchSeen[rel] || e.Size > maxManifestBlobBytes {
				continue
			}
			if !IsWorkspaceManifestPath(rel) {
				continue
			}
			fetchSeen[rel] = true
			toFetch = append(toFetch, rel)
			manifestsAdded++
		}
	}

	fetchTruncated := false
	if len(toFetch) > 0 {
		var (
			blobs map[string]string
			bErr  error
		)
		if h.concurrentBlobFetcher != nil {
			blobs, fetchTruncated, bErr = h.concurrentBlobFetcher(ctx, apiBase, req.Owner, req.Repo, req.SHA, toFetch, token, ua)
		} else if h.blobFetcher != nil {
			blobs, bErr = h.blobFetcher(ctx, apiBase, req.Owner, req.Repo, req.SHA, toFetch, token, ua)
		}
		if bErr != nil {
			log.Printf("[pipelineb] stratified blob fetch partial failure: have=%d requested=%d: %v", len(coreFiles), len(toFetch), bErr)
		}
		for k, v := range blobs {
			coreFiles[k] = v
		}
		if len(coreFiles) == 0 {
			if bErr != nil {
				return nil, nil, fmt.Errorf("stratified sampling fetched 0/%d core files: %w", len(toFetch), bErr)
			}
			return nil, nil, fmt.Errorf("stratified sampling fetched 0/%d core files (empty batch result)", len(toFetch))
		}
		if fetchTruncated {
			log.Printf("[pipelineb] stratified blob fetch partial: fetched=%d/%d requested files, continuing fail-open", len(blobs), len(toFetch))
		}
	}

	m, err := BuildRepoMapFromTree(treeEntries, coreFiles, req.Repo, req.Prefix, defs, patterns, req.FileCap)
	if err != nil {
		return nil, nil, fmt.Errorf("build repo map from tree: %w", err)
	}
	if samplerRes != nil && len(samplerRes.IncludeTopics) > 0 {
		// Re-resolve against AST-enriched leaves so symbolHints also refine topic anchor ordering.
		_, refinedTopics := RetrieveByStructuredIntent(samplerRes, m.Files, req.Prefix, thematicSampleCap)
		if len(refinedTopics) > 0 {
			intentTopics = refinedTopics
		}
	}
	m.IntentTopics = intentTopics
	m.ExcludeHints = excludeHints

	ratio := 1.0
	if len(contentEntries) > 0 {
		ratio = float64(len(coreFiles)) / float64(len(contentEntries))
	}
	strategy := sampleMode
	if fetchTruncated {
		strategy = SamplingStrategyStratifiedPartial
	}
	return m, &SamplingStats{
		Strategy:         strategy,
		SampledFileCount: len(coreFiles),
		AstCoverageRatio: ratio,
	}, nil
}
