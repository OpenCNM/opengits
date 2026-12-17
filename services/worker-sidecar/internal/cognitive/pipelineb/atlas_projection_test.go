package pipelineb

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/opengits/worker-sidecar/internal/atlas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeAtlasStore struct {
	mu             sync.Mutex
	nodes          []atlas.Node
	deletedOrphans []string
}

func (f *fakeAtlasStore) ListNodes(_ context.Context, _, _ string) ([]atlas.Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]atlas.Node(nil), f.nodes...), nil
}

func (f *fakeAtlasStore) MergeAndUpsertNodes(_ context.Context, _, _ string, _ []atlas.Node) error {
	return nil
}

func (f *fakeAtlasStore) CurateNode(_ context.Context, _ atlas.CuratePatch) (*atlas.Node, error) {
	return nil, nil
}

func (f *fakeAtlasStore) DeleteNodeByID(_ context.Context, _ string) (string, string, error) {
	return "", "", nil
}

func (f *fakeAtlasStore) DeleteOrphans(_ context.Context, _, _ string, dirPaths []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletedOrphans = append(f.deletedOrphans, dirPaths...)
	return nil
}

func TestRenderMultiScaleMap_InjectsAtlasResponsibilitiesAndFocusedSubGroups(t *testing.T) {
	files := []FileMap{
		{Path: "src/sds.c", LOC: 400, Exports: []string{"sdsnewlen", "sdscat"}},
		{Path: "src/dict.c", LOC: 900, Exports: []string{"dictCreate", "dictRehash"}},
		{Path: "src/rdb.c", LOC: 1200, Exports: []string{"rdbSave", "rdbLoad"}},
		{Path: "modules/vector-sets/vset.c", LOC: 800, Exports: []string{"vsetAdd"}},
	}
	tree := BuildRepoTree(files, "redis")
	hashes := CollectDirStructHashes(tree)
	m := &RepoMap{
		RepoName:        "redis",
		Files:           files,
		TotalLOC:        3300,
		Tree:            tree,
		DirStructHashes: hashes,
		IntentTopics: []ResolvedIntentTopic{
			{Topic: "持久化", Files: []string{"src/rdb.c"}},
		},
		AtlasNodes: map[string]atlas.Node{
			"src": {
				Owner: "redis", Repo: "redis", DirPath: "src",
				Responsibility: "Redis 单线程核心引擎与内存数据结构",
				DirStructHash:  hashes["src"],
				Confidence:     atlas.ConfidenceVerified,
				SourceEditions: []string{"ed_1", "ed_2"},
				SubGroups: []atlas.SubGroup{
					{Key: "sds", Label: "动态字符串", Responsibility: "变长头二进制安全字符串", Files: []string{"src/sds.c"}, Confidence: atlas.ConfidenceVerified, Editions: []string{"ed_1"}},
					{Key: "rdb", Label: "持久化快照", Responsibility: "RDB 序列化与恢复", Files: []string{"src/rdb.c"}, Confidence: atlas.ConfidenceVerified, Editions: []string{"ed_1", "ed_2"}},
				},
			},
			"modules": {
				Owner: "redis", Repo: "redis", DirPath: "modules",
				Responsibility: "扩展模块集合（含向量检索 HNSW）",
				DirStructHash:  hashes["modules"],
				Confidence:     atlas.ConfidenceScout,
			},
		},
	}

	patterns := loadPatterns(t)
	subs := DiscoverSubsystemsForRepoMap(m, patterns)
	topo := BuildMacroTopology(m, "", 1, patterns)
	rendered := RenderMultiScaleMap(m, subs, topo, "", 4000)
	assert.Contains(t, rendered, "Redis 单线程核心引擎与内存数据结构")
	assert.Contains(t, rendered, "[L2 · 2/3 files verified · 2 editions]")
	assert.Contains(t, rendered, "[目录已实读功能分组（仅覆盖部分已读区域，未列出的文件仍可按当前视角探索）]")
	assert.Contains(t, rendered, "持久化快照] (2版互证)")
	assert.Contains(t, rendered, "src/rdb.c")
}

func TestDirStructHash_InvariantUnderPruneAndScope(t *testing.T) {
	files := []FileMap{
		{Path: "src/sds.c", LOC: 400, Exports: []string{"sdsnewlen"}},
		{Path: "src/dict.c", LOC: 900},
		{Path: "modules/vset.c", LOC: 800},
		{Path: "tools/bench.py", LOC: 500},
		{Path: "deps/jemalloc.c", LOC: 600},
	}
	tree := BuildRepoTree(files, "redis")
	origHashes := CollectDirStructHashes(tree)
	require.NotEmpty(t, origHashes["src"])
	require.NotEmpty(t, origHashes[""])

	// Pruning deps/ must NOT mutate root or src canonical StructHash.
	pruned := PruneTree(tree, []string{"deps"})
	prunedHashes := CollectDirStructHashes(pruned)
	assert.Equal(t, origHashes[""], prunedHashes[""], "PruneTree must preserve canonical root StructHash")
	assert.Equal(t, origHashes["src"], prunedHashes["src"], "PruneTree must preserve canonical src StructHash")

	// Pruned views (e.g. auto-excluded tests/deps) must still emit the immutable full-tree canonical StructHash
	// for surviving genuine directories so L1 seeding and 0-LLM shortcuts remain active on real repos.
	m := &RepoMap{
		RepoName:         "redis",
		Files:            pruned.LeafFiles(),
		TotalLOC:         2600,
		Tree:             pruned,
		DirStructHashes:  origHashes,
		IsScopedOrPruned: true,
	}
	topo := BuildMacroTopology(m, "", 1, loadPatterns(t))
	require.Equal(t, "directory", topo.Strategy)
	var foundSrc bool
	for _, n := range topo.Nodes {
		if atlas.NormalizeDirPath(n.Path) == "src" {
			foundSrc = true
			assert.Equal(t, origHashes["src"], n.StructHash, "pruned view must emit canonical full-tree hash for surviving dir")
		}
	}
	assert.True(t, foundSrc, "expected surviving src directory in macro topology")
}

func TestAttachAtlasNodes_SkipsOrphanGCWhenScopedOrPruned(t *testing.T) {
	files := []FileMap{{Path: "src/sds.c", LOC: 400}}
	tree := BuildRepoTree(files, "redis")
	store := &fakeAtlasStore{
		nodes: []atlas.Node{
			{Owner: "redis", Repo: "redis", DirPath: "src", Responsibility: "核心源码", Confidence: atlas.ConfidenceVerified},
			{Owner: "redis", Repo: "redis", DirPath: "tests", Responsibility: "测试目录", Confidence: atlas.ConfidenceScout},
		},
	}
	h := &Handler{atlasStore: store}
	m := &RepoMap{RepoName: "redis", Files: files, Tree: tree, IsScopedOrPruned: true}
	h.attachAtlasNodes(context.Background(), TreeOutlineRequest{Owner: "redis", Repo: "redis"}, m)

	time.Sleep(40 * time.Millisecond)
	store.mu.Lock()
	defer store.mu.Unlock()
	assert.Empty(t, store.deletedOrphans, "pruned/scoped view must never GC hidden directories as orphans")
}

func TestAttachAtlasNodes_OrphanGCProtectsCurated(t *testing.T) {
	files := []FileMap{{Path: "src/sds.c", LOC: 400}}
	tree := BuildRepoTree(files, "redis")
	store := &fakeAtlasStore{
		nodes: []atlas.Node{
			{Owner: "redis", Repo: "redis", DirPath: "src", Responsibility: "核心源码", Confidence: atlas.ConfidenceVerified},
			{Owner: "redis", Repo: "redis", DirPath: "removed_dir", Responsibility: "已删除目录", Confidence: atlas.ConfidenceScout},
			{Owner: "redis", Repo: "redis", DirPath: "curated_ghost", Responsibility: "人工保留", Confidence: atlas.ConfidenceCurated},
		},
	}
	h := &Handler{atlasStore: store}
	m := &RepoMap{RepoName: "redis", Files: files, Tree: tree}
	h.attachAtlasNodes(context.Background(), TreeOutlineRequest{Owner: "redis", Repo: "redis"}, m)

	assert.Contains(t, m.AtlasNodes, "src")
	assert.NotContains(t, m.AtlasNodes, "removed_dir")
	assert.Eventually(t, func() bool {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.deletedOrphans) == 1 && store.deletedOrphans[0] == "removed_dir"
	}, time.Second, 10*time.Millisecond, "non-curated orphan must be GC'd while L3_CURATED is never deleted")
}
