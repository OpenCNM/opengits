package pipelineb

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/rsg"
)

// Run background preparation on a detached context so client disconnect does not abort cold-start caching.
func (h *Handler) launchPrep(req TreeOutlineRequest) {
	h.prep.Start(PrepKey(req.Owner, req.Repo, req.SHA), func(ctx context.Context) error {
		// Convert nil factories inside detached prep goroutine to errors so panics cannot crash the process.
		if h.ensureDir == nil || h.defsFn == nil || h.patternsFn == nil {
			return errors.New("prep misconfigured: nil handler factories")
		}
		dir, err := h.ensureDir(ctx, req.Owner, req.Repo, req.SHA)
		if err != nil {
			return err
		}
		m, err := BuildScopedRepoMap(dir, req.Repo, "", h.defsFn(), h.patternsFn(), req.FileCap)
		if err != nil {
			return err
		}
		if m == nil || m.Tree == nil || m.Tree.FileCount == 0 {
			return errors.New("repo map build failed (empty archive or extraction failure)")
		}
		if h.CacheDir != "" && (req.FileCap <= 0 || req.FileCap >= DefaultMaxFilesInMap) {
			_, _ = SaveTreeMap(h.CacheDir, req.Owner, req.Repo, req.SHA, NewTreeMapCache(req.SHA, m, TreeMapSourceArchive))
		}
		return nil
	})
}

func (h *Handler) loadCachedOrBuild(root string, req TreeOutlineRequest, patterns cognitive.Patterns) (*RepoMap, error) {
	if h.CacheDir != "" && req.SHA != "" {
		// A sampled cache is never served when the archive is at hand: rebuild from it and overwrite the entry.
		if cache, err := LoadTreeMap(h.CacheDir, req.Owner, req.Repo, req.SHA); err == nil && cache.Tree != nil && !cache.IsSampled() {
			if m := cache.ToRepoMap(req.Repo); m != nil {
				return m, nil
			}
		}
	}
	var defs *rsg.LanguageDefinitions
	if h.defsFn != nil {
		defs = h.defsFn()
	}
	// When a shared cache is configured and the request uses standard capacity, build the full repo once so
	// prefix-scoped requests warm the cache and slice in memory via scopeMapToPrefix instead of rebuilding each time.
	canPersistFull := h.CacheDir != "" && req.SHA != "" && (req.FileCap <= 0 || req.FileCap >= DefaultMaxFilesInMap)
	buildPrefix := req.Prefix
	if canPersistFull {
		buildPrefix = ""
	}
	m, err := BuildScopedRepoMap(root, req.Repo, buildPrefix, defs, patterns, req.FileCap)
	if err != nil {
		return nil, err
	}
	if canPersistFull && m.Tree != nil && m.Tree.FileCount > 0 {
		_, _ = SaveTreeMap(h.CacheDir, req.Owner, req.Repo, req.SHA, NewTreeMapCache(req.SHA, m, TreeMapSourceArchive))
	}
	return m, nil
}

func filterRepoMapMetadata(m *RepoMap, keepFile func(string) bool, keepPrefix func(string) bool) {
	if m == nil {
		return
	}
	if len(m.CallEdges) > 0 {
		kept := make([]ASTCallEdge, 0, len(m.CallEdges))
		for _, ce := range m.CallEdges {
			if keepFile(ce.Caller) && keepFile(ce.Callee) {
				kept = append(kept, ce)
			}
		}
		m.CallEdges = kept
	}
	if len(m.ManifestEdges) > 0 {
		kept := make([]ManifestPackageEdge, 0, len(m.ManifestEdges))
		for _, me := range m.ManifestEdges {
			if keepPrefix(me.FromPrefix) && keepPrefix(me.ToPrefix) {
				kept = append(kept, me)
			}
		}
		m.ManifestEdges = kept
	}
	if len(m.SubsystemCentrality) > 0 {
		kept := make(map[string]int, len(m.SubsystemCentrality))
		for k, v := range m.SubsystemCentrality {
			if keepPrefix(k) {
				kept[k] = v
			}
		}
		m.SubsystemCentrality = kept
	}
	if len(m.Anchors) > 0 {
		kept := make([]cognitive.CandidateOutlineFile, 0, len(m.Anchors))
		for _, a := range m.Anchors {
			if keepFile(a.Path) {
				kept = append(kept, a)
			}
		}
		m.Anchors = kept
	}
}

func scopeMapToPrefix(m *RepoMap, prefix string) *RepoMap {
	prefix = strings.Trim(filepath.ToSlash(prefix), "/ ")
	if prefix == "" || m == nil || (m.Tree == nil && len(m.Files) == 0) {
		return m
	}
	scopedName := m.RepoName + "/" + prefix
	var scopedTree *RepoTreeNode
	var files []FileMap
	if m.Tree != nil {
		scopedTree = m.Tree.FilterByPrefix(prefix, scopedName)
		leaves := scopedTree.LeafFiles()
		files = make([]FileMap, len(leaves))
		for i, f := range leaves {
			files[i] = cloneFileMap(f)
		}
	} else {
		files = make([]FileMap, 0, len(m.Files))
		for _, f := range m.Files {
			if pathInPrefixScope(f.Path, prefix) {
				files = append(files, cloneFileMap(f))
			}
		}
		scopedTree = BuildRepoTree(files, scopedName)
	}

	scoped := &RepoMap{
		RepoName:        scopedName,
		Files:           files,
		Tree:            scopedTree,
		DirStructHashes: m.DirStructHashes,
	}
	codeCount := 0
	for _, f := range files {
		scoped.TotalLOC += f.LOC
		if !f.IsDoc && !f.IsTest && !f.IsConfig {
			codeCount++
		}
	}
	if len(m.CallEdges) > 0 {
		scoped.CallEdges = append([]ASTCallEdge(nil), m.CallEdges...)
	}
	if len(m.ManifestEdges) > 0 {
		scoped.ManifestEdges = append([]ManifestPackageEdge(nil), m.ManifestEdges...)
	}
	if len(m.SubsystemCentrality) > 0 {
		scoped.SubsystemCentrality = make(map[string]int, len(m.SubsystemCentrality))
		for k, v := range m.SubsystemCentrality {
			scoped.SubsystemCentrality[k] = v
		}
	}
	if len(m.Anchors) > 0 {
		scoped.Anchors = append([]cognitive.CandidateOutlineFile(nil), m.Anchors...)
	}
	inPrefix := func(p string) bool { return pathInPrefixScope(p, prefix) }
	filterRepoMapMetadata(scoped, inPrefix, inPrefix)

	scoped.IsMicroRepo = m.IsMicroRepo && (len(scoped.Anchors) > 0 || (codeCount > 0 && codeCount <= 3))
	scoped.Truncated = m.Truncated && scopedTree != nil && scopedTree.FileCount > len(files)
	scoped.EstTokens = estimateTokensFor(scoped)
	return scoped
}

type ExcludedFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	Note   string `json:"note,omitempty"`
}

func ComputeExcludedFiles(m *RepoMap, chapters []cognitive.OutlineChapter, thematic bool) []ExcludedFile {
	if m == nil || len(m.Files) == 0 {
		return nil
	}
	chosen := make(map[string]bool, len(m.Files))
	for _, ch := range chapters {
		for _, f := range ch.Files {
			clean := strings.Trim(filepath.ToSlash(f.Path), "/ ")
			chosen[clean] = true
			for _, comp := range f.CompanionFiles {
				chosen[strings.Trim(filepath.ToSlash(comp), "/ ")] = true
			}
		}
	}

	var excluded []ExcludedFile
	for _, f := range m.Files {
		clean := strings.Trim(filepath.ToSlash(f.Path), "/ ")
		if clean == "" || chosen[clean] {
			continue
		}
		reason := "辅助文件"
		if thematic {
			reason = "非当前专题范围"
		}
		lower := strings.ToLower(clean)
		if f.IsTest || strings.Contains(lower, "test") || strings.Contains(lower, "spec") {
			reason = "测试文件"
		} else if strings.HasPrefix(lower, "records/") || strings.HasPrefix(lower, "benchmarks/") || strings.HasPrefix(lower, "evals/") || mdpat.IsRunRecordDump(f.Path) {
			// Single source of truth shared with outline_sanitizer to filter logs and hashed runtime dumps.
			reason = "评测与运行记录"
		} else if strings.Contains(lower, "testdata/") || strings.Contains(lower, "fixtures/") || strings.Contains(lower, "fixture/") {
			reason = "测试样本/数据"
		} else if strings.HasPrefix(lower, "dist/") || strings.HasPrefix(lower, "build/") || strings.HasPrefix(lower, "out/") {
			reason = "构建产物"
		} else if f.IsConfig {
			reason = "环境配置"
		} else if f.IsDoc {
			reason = "补充文档"
		}

		note := f.Lang
		if f.LOC > 0 {
			if note != "" {
				note = fmt.Sprintf("%s · %d 行", note, f.LOC)
			} else {
				note = fmt.Sprintf("%d 行", f.LOC)
			}
		}

		excluded = append(excluded, ExcludedFile{
			Path:   f.Path,
			Reason: reason,
			Note:   note,
		})
	}
	return excluded
}
