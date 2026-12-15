package rsg

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubGuardPatterns struct{}

func (stubGuardPatterns) IsNonContentDir(path string) bool {
	return strings.Contains(path, "node_modules")
}
func (stubGuardPatterns) IsNonContentFile(_ string) bool { return false }
func (stubGuardPatterns) IsCodeFile(_ string) bool       { return true }
func (stubGuardPatterns) IsDocFile(_ string) bool        { return true }

func TestCountValidBlobs(t *testing.T) {
	tests := []struct {
		name  string
		nodes []GitNode
		want  int
	}{
		{
			name: "tree nodes and non-content dirs are excluded",
			nodes: []GitNode{
				{Path: "src", Type: "tree"},
				{Path: "src/a.ts", Type: "blob"},
				{Path: "node_modules/pkg/b.js", Type: "blob"},
				{Path: "src/c.ts", Type: "blob"},
			},
			want: 2,
		},
		{
			name: "empty node list counts zero",
			want: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, countValidBlobs(tt.nodes, stubGuardPatterns{}))
		})
	}
}

func TestBuildGraphArtifactGiantGuard(t *testing.T) {
	makeBlobs := func(n int) []GitNode {
		nodes := make([]GitNode, 0, n)
		for i := 0; i < n; i++ {
			nodes = append(nodes, GitNode{
				Path: fmt.Sprintf("src/mod_%d/file_%d.ts", i%10, i),
				Type: "blob",
				Size: 100,
			})
		}
		return nodes
	}

	tests := []struct {
		name       string
		nodes      []GitNode
		wantGiant  bool
		wantErrMsg string
	}{
		{
			name:      "1001 valid blobs are refused as giant",
			nodes:     makeBlobs(graphBuildMaxValidFiles + 1),
			wantGiant: true,
		},
		{
			name:       "1000 valid blobs pass the guard and reach the real build stage",
			nodes:      makeBlobs(graphBuildMaxValidFiles),
			wantGiant:  false,
			wantErrMsg: "no parseable source files",
		},
		{
			name: "non-content files do not count toward the guard",
			nodes: func() []GitNode {
				nodes := makeBlobs(10)
				for i := 0; i < graphBuildMaxValidFiles; i++ {
					nodes = append(nodes, GitNode{
						Path: fmt.Sprintf("node_modules/dep/file_%d.js", i),
						Type: "blob",
						Size: 100,
					})
				}
				return nodes
			}(),
			wantGiant: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewHandler(Config{}, nil, func() Patterns { return stubGuardPatterns{} })
			artifact, err := h.buildGraphArtifact(context.Background(), GraphBuildRequest{
				Owner: "o", Repo: "r", Sha: "sha-guard", Nodes: tt.nodes,
			})
			require.Error(t, err, "guard tests must not succeed against a fixtureless archive")
			assert.Nil(t, artifact)
			if tt.wantGiant {
				assert.ErrorIs(t, err, errGiantRepoBuild, "oversized repo must be refused by the giant guard")
			} else {
				assert.NotErrorIs(t, err, errGiantRepoBuild, "repos within threshold must pass the guard")
				if tt.wantErrMsg != "" {
					assert.Contains(t, err.Error(), tt.wantErrMsg)
				}
			}
		})
	}
}

func TestCountValidBlobs_SemanticSourceAndDocOnly(t *testing.T) {
	patterns := DefaultIngestPatterns()
	makeNodes := func(ext string, n int) []GitNode {
		out := make([]GitNode, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, GitNode{
				Path: fmt.Sprintf("pkg/dir_%d/item_%d%s", i%10, i, ext),
				Type: "blob",
				Size: 128,
			})
		}
		return out
	}

	tests := []struct {
		name      string
		nodes     []GitNode
		wantCount int
		wantGiant bool
	}{
		{
			name: "300 source/doc files + 1000 json/png/svg/css/lock files stay below giant threshold",
			nodes: func() []GitNode {
				var all []GitNode
				all = append(all, makeNodes(".ts", 200)...)
				all = append(all, makeNodes(".go", 50)...)
				all = append(all, makeNodes(".md", 50)...)
				all = append(all, makeNodes(".json", 400)...)
				all = append(all, makeNodes(".png", 200)...)
				all = append(all, makeNodes(".svg", 200)...)
				all = append(all, makeNodes(".css", 100)...)
				all = append(all, makeNodes(".lock", 100)...)
				return all
			}(),
			wantCount: 300,
			wantGiant: false,
		},
		{
			name:      "1005 real source files trigger giant repo guard",
			nodes:     makeNodes(".ts", 1005),
			wantCount: 1005,
			wantGiant: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CountValidBlobs(tt.nodes, patterns)
			assert.Equal(t, tt.wantCount, got)

			h := NewHandler(Config{}, nil, func() Patterns { return patterns })
			_, err := h.buildGraphArtifact(context.Background(), GraphBuildRequest{
				Owner: "acme", Repo: "assets-heavy", Sha: "sha-assets", Nodes: tt.nodes,
			})
			require.Error(t, err)
			if tt.wantGiant {
				assert.ErrorIs(t, err, errGiantRepoBuild)
			} else {
				assert.NotErrorIs(t, err, errGiantRepoBuild)
			}
		})
	}
}

func TestSelectBoundedNodesForGiantRepo_LargeFilesAndSmoothBudget(t *testing.T) {
	defs := DefaultLanguageDefinitions()
	patterns := DefaultIngestPatterns()

	assert.Greater(t, GiantRepoScopedMaxFiles, 120, "giant-repo budget cliff at 120 must be raised")

	t.Run("large >64KB and >1MB non-curated core engine files are retained with bounded AST symbols", func(t *testing.T) {
		archiveRoot := t.TempDir()
		graphDir := t.TempDir()
		owner, repo, sha := "acme", "giant-core", "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
		dir := archive.ArchiveDirFor(archiveRoot, owner, repo, sha)

		writeNode := func(rel, content string) GitNode {
			t.Helper()
			full := filepath.Join(dir, filepath.FromSlash(rel))
			require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
			require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
			return GitNode{Path: rel, Type: "blob", Size: int64(len(content))}
		}

		// 96KB core engine file (> 64KB giantRepoSampledMaxFileBytes)
		var engineBuf strings.Builder
		engineBuf.WriteString("export function CoreEngineBoot(): string { return 'boot'; }\n")
		for i := 0; i < 1900; i++ {
			engineBuf.WriteString("// padding comment line to exceed 64KB threshold cleanly\n")
		}
		engineBuf.WriteString("export function CoreEngineLateExport(): number { return 42; }\n")
		require.Greater(t, engineBuf.Len(), giantRepoSampledMaxFileBytes)

		// 1.1MB core compiler file (> 1MB MaxParseFileBytes)
		var compilerBuf strings.Builder
		compilerBuf.WriteString("export function BigCompilerHead(): string { return 'head'; }\n")
		for i := 0; i < 22000; i++ {
			compilerBuf.WriteString("// compiler padding line exceeding 1MB cap cleanly\n")
		}
		require.Greater(t, compilerBuf.Len(), defs.Config.MaxParseFileBytes)

		var nodes []GitNode
		nodes = append(nodes, writeNode("src/engine.ts", engineBuf.String()))
		nodes = append(nodes, writeNode("src/compiler.ts", compilerBuf.String()))
		for i := 0; i < 1050; i++ {
			rel := fmt.Sprintf("packages/mod_%d/deep/file_%04d.ts", i%12, i)
			nodes = append(nodes, writeNode(rel, fmt.Sprintf("export const v%d = %d;\n", i, i)))
		}

		selected := SelectBoundedNodesForGiantRepo(nodes, nil, defs, patterns, GiantRepoScopedMaxFiles)
		selectedSet := make(map[string]bool, len(selected))
		for _, n := range selected {
			selectedSet[n.Path] = true
		}
		assert.True(t, selectedSet["src/engine.ts"], ">64KB core file must not be excised in SelectBoundedNodesForGiantRepo")
		assert.True(t, selectedSet["src/compiler.ts"], ">1MB large file within cap must remain eligible for bounded AST extraction")

		h := NewHandler(Config{ArchiveRoot: archiveRoot, SemanticGraphDir: graphDir}, nil, func() Patterns { return patterns })
		art, err := h.LoadOrBuildSemanticGraph(context.Background(), owner, repo, sha)
		require.NoError(t, err)
		require.NotNil(t, art)
		assert.Greater(t, len(art.Nodes), 120, "smooth scaling budget should preserve >120 files for giant repo")
		assert.LessOrEqual(t, len(art.Nodes), GiantRepoScopedMaxFiles)

		var engineSyms []string
		for _, s := range art.SymbolsByFile["src/engine.ts"] {
			engineSyms = append(engineSyms, s.Name)
		}
		assert.Contains(t, engineSyms, "CoreEngineBoot")
		assert.Contains(t, engineSyms, "CoreEngineLateExport")

		var compilerSyms []string
		for _, s := range art.SymbolsByFile["src/compiler.ts"] {
			compilerSyms = append(compilerSyms, s.Name)
		}
		assert.Contains(t, compilerSyms, "BigCompilerHead", ">1MB large source file must extract bounded AST symbols")
	})
}
