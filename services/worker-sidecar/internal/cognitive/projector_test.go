package cognitive

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProjectModuleIntelligence_FiltersBoilerplateAndRanksCallFlow(t *testing.T) {
	artifact := &SemanticGraphArtifact{
		Nodes: []SemanticGraphArtifactNode{
			{Path: "crates/core/src/entry.rs", PageRank: 0.4},
			{Path: "crates/core/src/engine.rs", PageRank: 0.9},
			{Path: "crates/core/src/helper.rs", PageRank: 0.2},
			{Path: "crates/other/src/outside.rs", PageRank: 0.99},
		},
		SymbolsByFile: map[string][]SymbolEntry{
			"crates/core/src/entry.rs": {
				{Name: "main_entry", Kind: "function", Exported: true},
				{Name: "local_private", Kind: "function", Exported: false},
			},
			"crates/core/src/engine.rs": {
				{Name: "dispatch", Kind: "function", Exported: true},
				{Name: "get", Kind: "function", Exported: true},
				{Name: "Err", Kind: "type", Exported: true},
			},
			"crates/core/src/helper.rs": {
				{Name: "aux_internal", Kind: "function", Exported: false},
			},
		},
		CallEdges: []CallEdge{
			// Out-of-scope and non-callable type-only targets are filtered structurally
			{CallerFile: "crates/core/src/entry.rs", CallerSymbol: "main_entry", CalleeFile: "crates/core/src/engine.rs", CalleeSymbol: "Err"},
			{CallerFile: "crates/core/src/entry.rs", CallerSymbol: "main_entry", CalleeFile: "crates/other/src/outside.rs", CalleeSymbol: "remote"},
			// Intra-file edge (appears early in slice, should rank behind cross-file exported)
			{CallerFile: "crates/core/src/entry.rs", CallerSymbol: "main_entry", CalleeFile: "crates/core/src/entry.rs", CalleeSymbol: "local_private"},
			// Cross-file unexported edge (lower PageRank)
			{CallerFile: "crates/core/src/entry.rs", CallerSymbol: "main_entry", CalleeFile: "crates/core/src/helper.rs", CalleeSymbol: "aux_internal"},
			// Highest priority: cross-file exported + high callee PageRank (including domain method get)
			{CallerFile: "crates/core/src/entry.rs", CallerSymbol: "main_entry", CalleeFile: "crates/core/src/engine.rs", CalleeSymbol: "dispatch"},
			{CallerFile: "crates/core/src/entry.rs", CallerSymbol: "main_entry", CalleeFile: "crates/core/src/engine.rs", CalleeSymbol: "get"},
		},
		GoldenSymbols: []GoldenSymbol{
			{File: "crates/core/src/engine.rs", Name: "dispatch", Kind: "function", Score: 0.9, Importers: 3},
			{File: "crates/other/src/outside.rs", Name: "Outside", Kind: "type", Score: 1.0, Importers: 4},
		},
	}

	golden, flow := ProjectModuleIntelligence(artifact, []string{"crates/core"})
	require.Len(t, golden, 1)
	assert.Equal(t, "dispatch", golden[0].Name)

	require.Len(t, flow, 4)
	assert.Equal(t, "dispatch", flow[0].Callee, "cross-file exported highest PageRank must rank first")
	assert.Equal(t, "get", flow[1].Callee, "domain methods like get must be preserved cleanly")
	assert.Equal(t, "aux_internal", flow[2].Callee, "cross-file should outrank intra-file")
	assert.Equal(t, "local_private", flow[3].Callee)
}

func TestProjectToCognitiveGradient_ExactChapterFileScopingPreventsSiblingCallFlowPollution(t *testing.T) {
	artifact := &SemanticGraphArtifact{
		Nodes: []SemanticGraphArtifactNode{
			{Path: "src/dict.c", PageRank: 0.5, Role: RoleCoreContract},
			{Path: "src/dict.h", PageRank: 0.4, Role: RoleCoreContract},
			{Path: "src/acl.c", PageRank: 0.9, Role: RoleCoreContract},
			{Path: "src/connection.h", PageRank: 0.95, Role: RoleCoreContract},
		},
		SymbolsByFile: map[string][]SymbolEntry{
			"src/dict.c":       {{Name: "dictRehash", Kind: "function", Exported: true}, {Name: "dictExpand", Kind: "function", Exported: true}},
			"src/acl.c":        {{Name: "ACLAuthenticateUser", Kind: "function", Exported: true}},
			"src/connection.h": {{Name: "connIsTLS", Kind: "function", Exported: true}, {Name: "connectionTypeTls", Kind: "function", Exported: true}},
		},
		CallEdges: []CallEdge{
			{CallerFile: "src/connection.h", CallerSymbol: "connIsTLS", CalleeFile: "src/connection.h", CalleeSymbol: "connectionTypeTls"},
			{CallerFile: "src/dict.c", CallerSymbol: "dictExpand", CalleeFile: "src/dict.c", CalleeSymbol: "dictRehash"},
		},
		GoldenSymbols: []GoldenSymbol{
			{File: "src/acl.c", Name: "ACLAuthenticateUser", Kind: "function", Score: 0.95},
			{File: "src/dict.c", Name: "dictRehash", Kind: "function", Score: 0.6},
		},
	}

	projected := ProjectToCognitiveGradient(artifact, []ModuleDraftInput{
		{
			Name:        "渐进式 Rehash",
			Summary:     "dict",
			Directories: []string{"src/"},
			Files:       []string{"src/dict.c", "src/dict.h"},
		},
	}, PhaseVoteOptions{})

	require.Len(t, projected, 1)
	require.Len(t, projected[0].GoldenSymbols, 1)
	assert.Equal(t, "dictRehash", projected[0].GoldenSymbols[0].Name)
	require.Len(t, projected[0].CallFlow, 1)
	assert.Equal(t, "dictExpand", projected[0].CallFlow[0].Caller)
	assert.Equal(t, "dictRehash", projected[0].CallFlow[0].Callee)
}
