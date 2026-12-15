package pipelineb

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTreeMapCache_IsSampled(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   bool
	}{
		{name: "local archive build is complete", source: TreeMapSourceArchive, want: false},
		{name: "inline full-AST build is complete", source: TreeMapSourceFullAst, want: false},
		{name: "sampled build is not complete", source: TreeMapSourceSampled, want: true},
		{name: "unknown source fails closed", source: "", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := []FileMap{{Path: "a.go", LOC: 3}}
			cache := NewTreeMapCache("sha", &RepoMap{RepoName: "demo", Files: files, Tree: BuildRepoTree(files, "demo")}, tt.source)
			assert.Equal(t, tt.want, cache.IsSampled())
			assert.Equal(t, tt.want, cache.Clone().IsSampled())
		})
	}
}

// A sampled cache must never be served when the archive is at hand: the map is rebuilt from disk and the entry is
// overwritten, instead of the previous behaviour of reloading the very cache that was just bypassed.
func TestLoadCachedOrBuild_ReplacesSampledCacheWithArchiveBuild(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.go"), []byte("package demo\n\nfunc A() {}\n"), 0o644))
	storeDir := t.TempDir()
	const owner, repo, sha = "redis", "redis", "sha-sampled"
	sampledFiles := []FileMap{{Path: "a.go", LOC: 1}}
	_, err := SaveTreeMap(storeDir, owner, repo, sha, NewTreeMapCache(sha, &RepoMap{
		RepoName: repo, Files: sampledFiles, Tree: BuildRepoTree(sampledFiles, repo),
	}, TreeMapSourceSampled))
	require.NoError(t, err)

	h := &Handler{CacheDir: storeDir, defsFn: func() *rsg.LanguageDefinitions { return loadLangDefs(t) }}
	m := h.loadCachedOrBuild(root, TreeOutlineRequest{Owner: owner, Repo: repo, SHA: sha}, loadPatterns(t))

	require.NotNil(t, m)
	require.Len(t, m.Files, 1)
	assert.Equal(t, 4, m.Files[0].LOC, "LOC must come from the archive file, not from the sampled cache")

	reloaded, err := LoadTreeMap(storeDir, owner, repo, sha)
	require.NoError(t, err)
	assert.Equal(t, TreeMapSourceArchive, reloaded.Source)
	assert.False(t, reloaded.IsSampled())
}

func TestLoadCachedOrBuild_ServesCompleteCacheWithoutRebuilding(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.go"), []byte("package demo\n\nfunc A() {}\n"), 0o644))
	storeDir := t.TempDir()
	const owner, repo, sha = "redis", "redis", "sha-complete"
	completeFiles := []FileMap{{Path: "a.go", LOC: 99}}
	_, err := SaveTreeMap(storeDir, owner, repo, sha, NewTreeMapCache(sha, &RepoMap{
		RepoName: repo, Files: completeFiles, Tree: BuildRepoTree(completeFiles, repo),
	}, TreeMapSourceArchive))
	require.NoError(t, err)

	h := &Handler{CacheDir: storeDir, defsFn: func() *rsg.LanguageDefinitions { return loadLangDefs(t) }}
	m := h.loadCachedOrBuild(root, TreeOutlineRequest{Owner: owner, Repo: repo, SHA: sha}, loadPatterns(t))

	require.NotNil(t, m)
	require.Len(t, m.Files, 1)
	assert.Equal(t, 99, m.Files[0].LOC, "a complete cache must be served as-is")
}
