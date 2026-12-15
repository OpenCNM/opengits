package rsg

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengits/worker-sidecar/internal/archive"
)

type fakeMultiEditionRepo struct {
	mu           sync.Mutex
	artifacts    map[string]*SemanticGraphArtifact
	curatedBySha map[string][]string
	loadCalls    int
	saveCalls    int
	lockCalls    int
}

func newFakeMultiEditionRepo() *fakeMultiEditionRepo {
	return &fakeMultiEditionRepo{
		artifacts:    make(map[string]*SemanticGraphArtifact),
		curatedBySha: make(map[string][]string),
	}
}

func (f *fakeMultiEditionRepo) LoadArtifact(_ context.Context, owner, repo, sha string) (*SemanticGraphArtifact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loadCalls++
	return f.artifacts[owner+"/"+repo+"@"+sha], nil
}

func (f *fakeMultiEditionRepo) SaveArtifact(_ context.Context, owner, repo, sha string, art *SemanticGraphArtifact) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveCalls++
	f.artifacts[owner+"/"+repo+"@"+sha] = art
	return nil
}

func (f *fakeMultiEditionRepo) LoadCuratedPaths(_ context.Context, owner, repo string) ([]string, error) {
	return f.LoadCuratedPathsForSha(context.Background(), owner, repo, "")
}

func (f *fakeMultiEditionRepo) LoadCuratedPathsForSha(_ context.Context, owner, repo, sha string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if sha != "" {
		if paths, ok := f.curatedBySha[owner+"/"+repo+"@"+sha]; ok {
			return append([]string(nil), paths...), nil
		}
	}
	return append([]string(nil), f.curatedBySha[owner+"/"+repo]...), nil
}

func (f *fakeMultiEditionRepo) WithGraphLock(_ context.Context, _, _, _ string, fn func() error) error {
	f.mu.Lock()
	f.lockCalls++
	f.mu.Unlock()
	return fn()
}

func TestSelectBoundedNodesForGiantRepo_RustWorkspaceFairness(t *testing.T) {
	defs := DefaultLanguageDefinitions()
	patterns := DefaultIngestPatterns()

	var nodes []GitNode
	nodes = append(nodes, GitNode{
		Path: "Cargo.toml",
		Type: "blob",
		Size: 120,
	})
	// Build a workspace with 60 crates (crate_00..crate_59), 20 files each, plus a deep test file.
	for c := 0; c < 60; c++ {
		crateName := fmt.Sprintf("codex-rs/crate_%02d", c)
		nodes = append(nodes, GitNode{
			Path: crateName + "/Cargo.toml",
			Type: "blob",
			Size: 80,
		})
		nodes = append(nodes, GitNode{
			Path: crateName + "/src/lib.rs",
			Type: "blob",
			Size: 200,
		})
		nodes = append(nodes, GitNode{
			Path: crateName + "/src/session/tests.rs",
			Type: "blob",
			Size: 200,
		})
		for f := 0; f < 18; f++ {
			nodes = append(nodes, GitNode{
				Path: fmt.Sprintf("%s/src/mod_%02d.rs", crateName, f),
				Type: "blob",
				Size: 200,
			})
		}
	}

	selected := SelectBoundedNodesForGiantRepo(nodes, nil, defs, patterns, giantRepoScopedMaxFiles)
	require.LessOrEqual(t, len(selected), giantRepoScopedMaxFiles)

	seenCrates := make(map[string]bool)
	for _, n := range selected {
		assert.False(t, defs.IsTestFile(n.Path), "test file %s should be deferred in giant repo sample", n.Path)
		if filepath.Dir(filepath.Dir(n.Path)) != "." {
			dir := filepath.ToSlash(n.Path)
			if len(dir) >= len("codex-rs/crate_00") && dir[:len("codex-rs/crate_")] == "codex-rs/crate_" {
				seenCrates[dir[:len("codex-rs/crate_00")]] = true
			}
		}
	}
	assert.True(t, seenCrates["codex-rs/crate_00"])
	assert.True(t, seenCrates["codex-rs/crate_59"], "lexicographically late Rust workspace crate must not be starved")
	assert.GreaterOrEqual(t, len(seenCrates), 50, "workspace sampling must spread across a..z crates")
}

func TestEnsureBoundedSemanticGraph_MultiEditionUnionSameSha(t *testing.T) {
	ctx := context.Background()
	archiveRoot := t.TempDir()
	graphDir := t.TempDir()
	owner, repoName := "acme", "monorepo"
	sha := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	dir := archive.ArchiveDirFor(archiveRoot, owner, repoName, sha)
	defs := DefaultLanguageDefinitions()
	patterns := DefaultIngestPatterns()

	var allNodes []GitNode
	writeFileNode := func(rel, content string) {
		t.Helper()
		abs := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
		require.NoError(t, os.WriteFile(abs, []byte(content), 0o644))
		allNodes = append(allNodes, GitNode{Path: rel, Type: "blob", Size: int64(len(content))})
	}

	writeFileNode("Cargo.toml", "[workspace]\nmembers = [\"crates/alpha\", \"crates/zeta\"]\n")
	writeFileNode("crates/alpha/Cargo.toml", "[package]\nname = \"alpha\"\n")
	writeFileNode("crates/zeta/Cargo.toml", "[package]\nname = \"zeta\"\n")
	writeFileNode("crates/alpha/src/entry.rs", "pub fn alpha_curated_entry() {}\n")
	writeFileNode("crates/zeta/src/deep/engine.rs", "pub fn zeta_curated_engine() {}\n")

	// Exceed graphBuildMaxValidFiles (1000) to force bounded giant-repo path.
	for i := 0; i < graphBuildMaxValidFiles+10; i++ {
		crateDir := "crates/alpha"
		if i%2 == 1 {
			crateDir = "crates/zeta"
		}
		rel := fmt.Sprintf("%s/src/bg/file_%04d.rs", crateDir, i)
		writeFileNode(rel, fmt.Sprintf("pub fn bg_%d() {}\n", i))
	}

	graphRepo := newFakeMultiEditionRepo()
	graphRepo.curatedBySha[owner+"/"+repoName+"@"+sha] = []string{"crates/alpha/src/entry.rs"}

	// Edition 1 builds with curated path A.
	art1, err := EnsureBoundedSemanticGraph(ctx, archiveRoot, graphDir, owner, repoName, sha, defs, patterns, allNodes, []string{"crates/alpha/src/entry.rs"}, graphRepo, nil)
	require.NoError(t, err)
	require.NotNil(t, art1)
	assert.LessOrEqual(t, len(art1.Nodes), giantRepoScopedMaxFiles)
	assert.Contains(t, art1.SymbolsByFile, "crates/alpha/src/entry.rs")
	assert.NotContains(t, art1.SymbolsByFile, "crates/zeta/src/deep/engine.rs")
	savesAfterEd1 := graphRepo.saveCalls

	// Repeat call with identical curated path -> cache hit, no rebuild.
	artHit, err := EnsureBoundedSemanticGraph(ctx, archiveRoot, graphDir, owner, repoName, sha, defs, patterns, allNodes, []string{"crates/alpha/src/entry.rs"}, graphRepo, nil)
	require.NoError(t, err)
	assert.Equal(t, len(art1.Nodes), len(artHit.Nodes))

	// Edition 2 introduces uncovered curated path B on the SAME SHA (also DB union returns both A and B).
	graphRepo.curatedBySha[owner+"/"+repoName+"@"+sha] = []string{"crates/alpha/src/entry.rs", "crates/zeta/src/deep/engine.rs"}
	art2, err := EnsureBoundedSemanticGraph(ctx, archiveRoot, graphDir, owner, repoName, sha, defs, patterns, nil, []string{"crates/zeta/src/deep/engine.rs"}, graphRepo, nil)
	require.NoError(t, err)
	require.NotNil(t, art2)
	assert.LessOrEqual(t, len(art2.Nodes), giantRepoScopedMaxFiles)
	assert.Contains(t, art2.SymbolsByFile, "crates/alpha/src/entry.rs", "earlier edition curated symbols must be preserved")
	assert.Contains(t, art2.SymbolsByFile, "crates/zeta/src/deep/engine.rs", "new edition curated symbols must enrich the shared RSG")
	assert.Greater(t, graphRepo.saveCalls, savesAfterEd1)
	assert.GreaterOrEqual(t, graphRepo.lockCalls, 2)
}
