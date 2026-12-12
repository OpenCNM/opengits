package rsg

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createCompactedTestArchive(t *testing.T, archiveRoot, owner, repo, sha string, files map[string]string) string {
	t.Helper()
	dir := archive.ArchiveDirFor(archiveRoot, owner, repo, sha)
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
	}
	_, err := archive.CompactArchive(context.Background(), archiveRoot, owner, repo, sha)
	require.NoError(t, err)
	_, statErr := os.Stat(dir)
	require.True(t, os.IsNotExist(statErr), "expanded archive directory must be removed after compaction")
	compactPath := archive.CompactArchivePathFor(archiveRoot, owner, repo, sha)
	require.FileExists(t, compactPath)
	return compactPath
}

func TestWalkArchiveOrCompactNodes_And_HasArchiveSource(t *testing.T) {
	sha := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	tests := []struct {
		name      string
		setup     func(t *testing.T, archiveRoot string)
		wantFound bool
		wantPaths []string
	}{
		{
			name:      "missing both raw and compact returns false and nil nodes",
			setup:     func(_ *testing.T, _ string) {},
			wantFound: false,
			wantPaths: nil,
		},
		{
			name: "compact archive only provides blob nodes without unpacked dir",
			setup: func(t *testing.T, archiveRoot string) {
				t.Helper()
				createCompactedTestArchive(t, archiveRoot, "acme", "compact-only", sha, map[string]string{
					"src/main.go": "package main\nfunc Main() {}\n",
					"README.md":   "# Readme\n",
				})
			},
			wantFound: true,
			wantPaths: []string{"README.md", "src/main.go"},
		},
		{
			name: "prefers unpacked raw directory over compact archive when both exist",
			setup: func(t *testing.T, archiveRoot string) {
				t.Helper()
				createCompactedTestArchive(t, archiveRoot, "acme", "compact-only", sha, map[string]string{
					"stale.go": "package main\n",
				})
				rawDir := archive.ArchiveDirFor(archiveRoot, "acme", "compact-only", sha)
				require.NoError(t, os.MkdirAll(filepath.Join(rawDir, "fresh"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(rawDir, "fresh", "app.go"), []byte("package fresh\n"), 0o644))
			},
			wantFound: true,
			wantPaths: []string{"fresh/app.go"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			archiveRoot := t.TempDir()
			tt.setup(t, archiveRoot)

			assert.Equal(t, tt.wantFound, hasArchiveSource(archiveRoot, "acme", "compact-only", sha))
			nodes := WalkArchiveOrCompactNodes(archiveRoot, "acme", "compact-only", sha)
			var gotPaths []string
			for _, n := range nodes {
				assert.Equal(t, "blob", n.Type)
				assert.Greater(t, n.Size, int64(0))
				gotPaths = append(gotPaths, n.Path)
			}
			assert.ElementsMatch(t, tt.wantPaths, gotPaths)
		})
	}
}

func TestCompactArchiveSemanticGraphBuild(t *testing.T) {
	ctx := context.Background()
	sha := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	files := map[string]string{
		"pkg/policy.ts": `export interface PolicyEngine {
	enabled: boolean;
}

export function EvaluatePolicy(name: string): boolean {
	return name.length > 0;
}
`,
		"cmd/app/main.ts": `import { EvaluatePolicy } from "../../pkg/policy";

export function RunApp(): boolean {
	return EvaluatePolicy("strict");
}
`,
	}

	tests := []struct {
		name string
		run  func(t *testing.T, archiveRoot, graphDir string) (*SemanticGraphArtifact, error)
	}{
		{
			name: "BuildRepoSemanticGraph builds directly from compact archive without unpacked dir",
			run: func(t *testing.T, archiveRoot, graphDir string) (*SemanticGraphArtifact, error) {
				t.Helper()
				nodes := WalkArchiveOrCompactNodes(archiveRoot, "acme", "demo", sha)
				require.NotEmpty(t, nodes)
				return BuildRepoSemanticGraph(ctx, archiveRoot, graphDir, "acme", "demo", sha, DefaultLanguageDefinitions(), DefaultIngestPatterns(), nodes)
			},
		},
		{
			name: "Handler LoadOrBuildSemanticGraph succeeds from compact archive without archive ensurer",
			run: func(t *testing.T, archiveRoot, graphDir string) (*SemanticGraphArtifact, error) {
				t.Helper()
				h := NewHandler(Config{ArchiveRoot: archiveRoot, SemanticGraphDir: graphDir}, nil, nil)
				h.SetArchiveEnsurer(func(_ context.Context, _, _, _ string) (string, error) {
					t.Fatal("archive ensurer should not be called when compact archive exists")
					return "", nil
				})
				return h.LoadOrBuildSemanticGraph(ctx, "acme", "demo", sha)
			},
		},
		{
			name: "EnsureBoundedSemanticGraph succeeds directly from compact archive",
			run: func(t *testing.T, archiveRoot, graphDir string) (*SemanticGraphArtifact, error) {
				t.Helper()
				return EnsureBoundedSemanticGraph(ctx, archiveRoot, graphDir, "acme", "demo", sha, DefaultLanguageDefinitions(), DefaultIngestPatterns(), nil, nil, nil, nil)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			archiveRoot := t.TempDir()
			graphDir := t.TempDir()
			createCompactedTestArchive(t, archiveRoot, "acme", "demo", sha, files)

			art, err := tt.run(t, archiveRoot, graphDir)
			require.NoError(t, err)
			require.NotNil(t, art)

			policySyms := art.SymbolsByFile["pkg/policy.ts"]
			require.NotEmpty(t, policySyms)
			var names []string
			for _, s := range policySyms {
				names = append(names, s.Name)
			}
			assert.Contains(t, names, "PolicyEngine")
			assert.Contains(t, names, "EvaluatePolicy")

			mainSyms := art.SymbolsByFile["cmd/app/main.ts"]
			require.NotEmpty(t, mainSyms)
			assert.Equal(t, "RunApp", mainSyms[0].Name)
			assert.Contains(t, art.Edges, SemanticGraphEdge{Source: "cmd/app/main.ts", Target: "pkg/policy.ts"})
		})
	}
}
