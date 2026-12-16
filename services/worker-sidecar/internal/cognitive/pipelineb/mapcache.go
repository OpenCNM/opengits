package pipelineb

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/platform/filecache"
	"github.com/opengits/worker-sidecar/internal/platform/httpx"
)

const TreeMapCacheVersion = 6

// Source records how a cached map was built. Only complete-provenance maps are persisted or served as complete; a
// sampled map is a per-request working copy that must be rebuilt from the archive whenever one is available.
const (
	// TreeMapSourceArchive is a local full-archive build.
	TreeMapSourceArchive = "archive"
	// TreeMapSourceFullAst means every content entry was fetched and parsed inline.
	TreeMapSourceFullAst = "full-ast"
	// TreeMapSourceSampled means only a subset of files carries AST signal.
	TreeMapSourceSampled = "sampled"
)

type TreeMapCache struct {
	Version             int                              `json:"version"`
	GitSha              string                           `json:"gitSha"`
	Source              string                           `json:"source,omitempty"`
	Tree                *RepoTreeNode                    `json:"tree"`
	IsMicroRepo         bool                             `json:"isMicroRepo,omitempty"`
	Anchors             []cognitive.CandidateOutlineFile `json:"anchors,omitempty"`
	CallEdges           []ASTCallEdge                    `json:"callEdges,omitempty"`
	ManifestEdges       []ManifestPackageEdge            `json:"manifestEdges,omitempty"`
	SubsystemCentrality map[string]int                   `json:"subsystemCentrality,omitempty"`
	Truncated           bool                             `json:"truncated,omitempty"`
}

// IsSampled reports whether the cache was built from a subset of files. Unknown sources fail closed as sampled.
func (c *TreeMapCache) IsSampled() bool {
	return c == nil || (c.Source != TreeMapSourceArchive && c.Source != TreeMapSourceFullAst)
}

// Clone returns a deep copy of the cache entry so LRU state never shares mutable trees, slices, or maps.
func (c *TreeMapCache) Clone() *TreeMapCache {
	if c == nil {
		return nil
	}
	out := &TreeMapCache{
		Version:     c.Version,
		GitSha:      c.GitSha,
		Source:      c.Source,
		Tree:        c.Tree.Clone(),
		IsMicroRepo: c.IsMicroRepo,
		Truncated:   c.Truncated,
	}
	if len(c.Anchors) > 0 {
		out.Anchors = append([]cognitive.CandidateOutlineFile(nil), c.Anchors...)
	}
	if len(c.CallEdges) > 0 {
		out.CallEdges = append([]ASTCallEdge(nil), c.CallEdges...)
	}
	if len(c.ManifestEdges) > 0 {
		out.ManifestEdges = append([]ManifestPackageEdge(nil), c.ManifestEdges...)
	}
	if len(c.SubsystemCentrality) > 0 {
		out.SubsystemCentrality = make(map[string]int, len(c.SubsystemCentrality))
		for k, v := range c.SubsystemCentrality {
			out.SubsystemCentrality[k] = v
		}
	}
	return out
}

// NewTreeMapCache builds an immutable-cloned cache payload from a built RepoMap.
func NewTreeMapCache(sha string, m *RepoMap, source string) *TreeMapCache {
	if m == nil {
		return &TreeMapCache{Version: TreeMapCacheVersion, GitSha: sha, Source: source}
	}
	raw := &TreeMapCache{
		Version:             TreeMapCacheVersion,
		GitSha:              sha,
		Source:              source,
		Tree:                m.Tree,
		IsMicroRepo:         m.IsMicroRepo,
		Anchors:             m.Anchors,
		CallEdges:           m.CallEdges,
		ManifestEdges:       m.ManifestEdges,
		SubsystemCentrality: m.SubsystemCentrality,
		Truncated:           m.Truncated,
	}
	return raw.Clone()
}

// ToRepoMap reconstructs a full RepoMap with cloned mutable slices/maps and read-only shared Tree.
func (c *TreeMapCache) ToRepoMap(repoName string) *RepoMap {
	if c == nil || c.Tree == nil {
		return nil
	}
	files := c.Tree.LeafFiles()
	clonedFiles := make([]FileMap, len(files))
	totalLOC := 0
	for i, f := range files {
		clonedFiles[i] = cloneFileMap(f)
		totalLOC += f.LOC
	}
	m := &RepoMap{
		RepoName:    repoName,
		Files:       clonedFiles,
		TotalLOC:    totalLOC,
		Tree:        c.Tree,
		IsMicroRepo: c.IsMicroRepo,
		Truncated:   c.Truncated,
	}
	if len(c.Anchors) > 0 {
		m.Anchors = append([]cognitive.CandidateOutlineFile(nil), c.Anchors...)
	}
	if len(c.CallEdges) > 0 {
		m.CallEdges = append([]ASTCallEdge(nil), c.CallEdges...)
	}
	if len(c.ManifestEdges) > 0 {
		m.ManifestEdges = append([]ManifestPackageEdge(nil), c.ManifestEdges...)
	}
	if len(c.SubsystemCentrality) > 0 {
		m.SubsystemCentrality = make(map[string]int, len(c.SubsystemCentrality))
		for k, v := range c.SubsystemCentrality {
			m.SubsystemCentrality[k] = v
		}
	}
	m.EstTokens = estimateTokensFor(m)
	return m
}

func TreeMapPathFor(storeDir, owner, repo, sha string) (string, error) {
	if err := httpx.AssertSafeSegment(owner); err != nil {
		return "", err
	}
	if err := httpx.AssertSafeSegment(repo); err != nil {
		return "", err
	}
	if err := httpx.AssertSafeSegment(sha); err != nil {
		return "", err
	}
	if storeDir == "" {
		storeDir = "storage/treemaps"
	}
	return filepath.Join(storeDir, owner, repo, sha+".json"), nil
}

func SaveTreeMap(storeDir, owner, repo, sha string, cache *TreeMapCache) (string, error) {
	if cache == nil || cache.Tree == nil || cache.Tree.FileCount == 0 {
		return "", errors.New("refusing to persist empty treemap cache")
	}
	if cache.IsSampled() {
		return "", errors.New("refusing to persist sampled or unknown-source treemap cache")
	}
	cache.Version = TreeMapCacheVersion
	file, err := TreeMapPathFor(storeDir, owner, repo, sha)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", fmt.Errorf("ensure dir %s: %w", filepath.Dir(file), err)
	}
	data, err := json.Marshal(cache)
	if err != nil {
		return "", fmt.Errorf("marshal treemap: %w", err)
	}
	tmpF, err := os.CreateTemp(filepath.Dir(file), ".treemap-tmp-*")
	if err != nil {
		return "", fmt.Errorf("create tmp treemap: %w", err)
	}
	tmp := tmpF.Name()
	if _, err := tmpF.Write(data); err != nil {
		_ = tmpF.Close()
		_ = os.Remove(tmp)
		return "", fmt.Errorf("write tmp treemap: %w", err)
	}
	if err := tmpF.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("close tmp treemap: %w", err)
	}
	_ = os.Chmod(tmp, 0o644)
	if err := os.Rename(tmp, file); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("rename treemap: %w", err)
	}
	treemapCache.Put(file, cache.Clone())
	return file, nil
}

// In-process LRU validates mtime+size against immutable SHA caches; callers must treat returned trees as read-only.
var treemapCache = filecache.New[*TreeMapCache](16)

func LoadTreeMap(storeDir, owner, repo, sha string) (*TreeMapCache, error) {
	file, err := TreeMapPathFor(storeDir, owner, repo, sha)
	if err != nil {
		return nil, err
	}
	if cached, ok := treemapCache.Get(file); ok {
		return cached, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var cache TreeMapCache
	if err := json.Unmarshal(data, &cache); err != nil {
		return nil, fmt.Errorf("malformed treemap %s: %w", file, err)
	}
	if cache.Version != TreeMapCacheVersion {
		return nil, fmt.Errorf("treemap version mismatch: got %d want %d (%s)", cache.Version, TreeMapCacheVersion, file)
	}
	treemapCache.Put(file, &cache)
	return &cache, nil
}
