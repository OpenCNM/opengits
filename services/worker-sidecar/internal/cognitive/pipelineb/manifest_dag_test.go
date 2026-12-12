package pipelineb

import (
	"fmt"
	"testing"

	"github.com/opengits/worker-sidecar/internal/platform/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildWorkspaceManifestDAG_MultiLanguage(t *testing.T) {
	tests := []struct {
		name           string
		manifests      map[string]string
		specs          []SubsystemSpec
		wantEdges      [][2]string
		wantTopPrefix  string
		wantMinCentral int
	}{
		{
			name: "cargo workspace ranks shared protocol crate above larger leaf crate",
			manifests: map[string]string{
				"crates/protocol/Cargo.toml": "[package]\nname = \"acme-protocol\"\n",
				"crates/core/Cargo.toml":     "[package]\nname = \"acme-core\"\n[dependencies]\nacme-protocol = { workspace = true }\n",
				"crates/tui/Cargo.toml":      "[package]\nname = \"acme-tui\"\n[dependencies]\nacme-core.workspace = true\nacme-protocol = { path = \"../protocol\" }\n",
				"crates/cli/Cargo.toml":      "[package]\nname = \"acme-cli\"\n[dependencies]\nacme-core = \"0.1\"\nacme-protocol = { workspace = true }\n",
			},
			specs: []SubsystemSpec{
				{Name: "leaf1", Prefix: "crates/leaf1", EstLOC: 8000},
				{Name: "leaf2", Prefix: "crates/leaf2", EstLOC: 7500},
				{Name: "leaf3", Prefix: "crates/leaf3", EstLOC: 7000},
				{Name: "leaf4", Prefix: "crates/leaf4", EstLOC: 6500},
				{Name: "leaf5", Prefix: "crates/leaf5", EstLOC: 6000},
				{Name: "leaf6", Prefix: "crates/leaf6", EstLOC: 5500},
				{Name: "leaf7", Prefix: "crates/leaf7", EstLOC: 5000},
				{Name: "protocol", Prefix: "crates/protocol", EstLOC: 1500},
				{Name: "core", Prefix: "crates/core", EstLOC: 4000},
				{Name: "tui", Prefix: "crates/tui", EstLOC: 3500},
				{Name: "cli", Prefix: "crates/cli", EstLOC: 1000},
			},
			wantEdges: [][2]string{
				{"crates/cli", "crates/core"},
				{"crates/cli", "crates/protocol"},
				{"crates/core", "crates/protocol"},
				{"crates/tui", "crates/core"},
				{"crates/tui", "crates/protocol"},
			},
			wantTopPrefix:  "crates/protocol",
			wantMinCentral: 9,
		},
		{
			name: "npm workspace resolves scoped package dependencies",
			manifests: map[string]string{
				"packages/shared/package.json": `{"name":"@acme/shared"}`,
				"packages/web/package.json":    `{"name":"@acme/web","dependencies":{"@acme/shared":"workspace:*","react":"19.0.0"}}`,
			},
			specs: []SubsystemSpec{
				{Name: "web", Prefix: "packages/web", EstLOC: 4000},
				{Name: "shared", Prefix: "packages/shared", EstLOC: 500},
			},
			wantEdges:      [][2]string{{"packages/web", "packages/shared"}},
			wantTopPrefix:  "packages/shared",
			wantMinCentral: 3,
		},
		{
			name: "go multi-module workspace resolves require edges",
			manifests: map[string]string{
				"services/sdk/go.mod": "module github.com/acme/sdk\n\ngo 1.24\n",
				"services/api/go.mod": "module github.com/acme/api\n\nrequire (\n\tgithub.com/acme/sdk v0.1.0\n\tgithub.com/stretchr/testify v1.9.0\n)\n",
			},
			specs: []SubsystemSpec{
				{Name: "api", Prefix: "services/api", EstLOC: 3000},
				{Name: "sdk", Prefix: "services/sdk", EstLOC: 900},
			},
			wantEdges:      [][2]string{{"services/api", "services/sdk"}},
			wantTopPrefix:  "services/sdk",
			wantMinCentral: 3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dag := BuildWorkspaceManifestDAG(tt.manifests, tt.specs)
			require.NotNil(t, dag)
			gotEdges := make([][2]string, 0, len(dag.Edges))
			for _, e := range dag.Edges {
				gotEdges = append(gotEdges, [2]string{e.FromPrefix, e.ToPrefix})
			}
			assert.Equal(t, tt.wantEdges, gotEdges)
			assert.GreaterOrEqual(t, dag.Centrality[tt.wantTopPrefix], tt.wantMinCentral)

			ranked := ApplyManifestCentrality(tt.specs, dag.Centrality)
			require.NotEmpty(t, ranked)
			assert.Equal(t, tt.wantTopPrefix, ranked[0].Prefix)
			assert.False(t, ranked[0].IsAuxiliary, "high-centrality foundational package must not collapse into auxiliary")
		})
	}
}

func TestSpreadSelectEliminatesAlphabeticalTruncationBias(t *testing.T) {
	patterns := loadPatterns(t)

	// Build a crate with 30 alphabetically-first small helper files (a00..a29) plus real large core hubs later in the alphabet.
	entries := make([]client.GitTreeEntry, 0, 40)
	for i := 0; i < 30; i++ {
		entries = append(entries, client.GitTreeEntry{
			Path: fmt.Sprintf("ws/tui/src/a_helper_%02d.rs", i),
			Type: "blob",
			Size: 900,
		})
	}
	entries = append(entries,
		client.GitTreeEntry{Path: "ws/tui/Cargo.toml", Type: "blob", Size: 600},
		client.GitTreeEntry{Path: "ws/tui/src/lib.rs", Type: "blob", Size: 2200},
		client.GitTreeEntry{Path: "ws/tui/src/tui.rs", Type: "blob", Size: 18000},
		client.GitTreeEntry{Path: "ws/tui/src/chatwidget.rs", Type: "blob", Size: 85000},
		client.GitTreeEntry{Path: "ws/tui/src/stream_controller.rs", Type: "blob", Size: 32000},
	)

	m, err := BuildRepoMapFromTree(entries, nil, "demo", "", nil, patterns, 5)
	require.NoError(t, err)
	require.Len(t, m.Files, 5)

	selected := make(map[string]bool, len(m.Files))
	for _, f := range m.Files {
		selected[f.Path] = true
	}
	assert.True(t, selected["ws/tui/src/lib.rs"], "crate entrypoint lib.rs must outrank alphabetical a_helper files")
	assert.True(t, selected["ws/tui/src/tui.rs"], "eponymous crate hub tui.rs must outrank alphabetical a_helper files")
	assert.True(t, selected["ws/tui/src/chatwidget.rs"], "large state machine hub chatwidget.rs must outrank alphabetical a_helper files")
	assert.True(t, selected["ws/tui/src/stream_controller.rs"], "large controller must outrank alphabetical a_helper files")
	assert.False(t, selected["ws/tui/src/a_helper_00.rs"], "tiny alphabetical leaf must not crowd out core hubs")
}

func TestScoreSubtreeFilePrefersLargeHubOverAlphabeticalLeaf(t *testing.T) {
	files := []FileMap{
		{Path: "ws/tui/src/activation_key_guard.rs", LOC: 110},
		{Path: "ws/tui/src/additional_dirs.rs", LOC: 95},
		{Path: "ws/tui/src/chatwidget.rs", LOC: 2400},
		{Path: "ws/tui/src/tui.rs", LOC: 650},
		{Path: "ws/tui/src/lib.rs", LOC: 180},
	}
	sorted := sortSubtreeFilesForContext(files, TeachingDepthStandard, "", true)
	require.Len(t, sorted, 5)
	assert.Equal(t, "ws/tui/src/tui.rs", sorted[0].Path, "eponymous crate file should rank first")
	top3 := map[string]bool{sorted[0].Path: true, sorted[1].Path: true, sorted[2].Path: true}
	assert.True(t, top3["ws/tui/src/chatwidget.rs"], "2400-LOC hub must not be penalized below 100-LOC helpers")
	assert.True(t, top3["ws/tui/src/lib.rs"], "entrypoint must remain in top 3")
}
