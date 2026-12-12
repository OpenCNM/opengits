package mcp

import (
	"testing"

	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStripTrailingPartSuffix_TableDriven(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "part 1 suffix", input: "第 3 章 > 投递员上路 (Part 1)", want: "第 3 章 > 投递员上路"},
		{name: "part 2 of 3 suffix", input: "Session Loop (Part 2/3)", want: "Session Loop"},
		{name: "lowercase part suffix", input: "Handler (part 4)", want: "Handler"},
		{name: "non-part parenthetical preserved", input: "Session (Core Engine)", want: "Session (Core Engine)"},
		{name: "no parenthetical", input: "Architecture Overview", want: "Architecture Overview"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, stripTrailingPartSuffix(tt.input))
		})
	}
}

func TestLookupSymbolDetail_TypeTopologyProjection(t *testing.T) {
	artifact := &rsg.SemanticGraphArtifact{
		Nodes: []rsg.SemanticGraphArtifactNode{
			{Path: "core/session.rs", PageRank: 0.08, Role: "pipeline_flow"},
			{Path: "core/handlers.rs", PageRank: 0.06, Role: "entry_point"},
			{Path: "core/protocol.rs", PageRank: 0.05, Role: "core_contract"},
		},
		SymbolsByFile: map[string][]rsg.SymbolEntry{
			"core/session.rs": {
				{Name: "Session", Kind: "type", StartLine: 10, EndLine: 60, Exported: true, Importers: 5},
				{Name: "Session::submit", Kind: "method", StartLine: 70, EndLine: 100, Exported: true},
				{Name: "run_turn", Kind: "function", StartLine: 110, EndLine: 220, Exported: true},
			},
			"core/handlers.rs": {
				{Name: "submission_loop", Kind: "function", StartLine: 1, EndLine: 80, Exported: true},
			},
		},
		Edges: []rsg.SemanticGraphEdge{
			{Source: "core/handlers.rs", Target: "core/session.rs"},
			{Source: "core/session.rs", Target: "core/protocol.rs"},
		},
		CallEdges: []rsg.CallEdge{
			{CallerFile: "core/handlers.rs", CallerSymbol: "submission_loop", CalleeFile: "core/session.rs", CalleeSymbol: "Session::submit"},
		},
	}

	detail := rsg.LookupSymbolDetail(artifact, "Session", "")
	require.NotNil(t, detail)
	assert.Contains(t, detail.TypeMethods, "Session::submit")
	assert.Contains(t, detail.TypeMethods, "run_turn")
	require.Len(t, detail.TopImporterFiles, 1)
	assert.Contains(t, detail.TopImporterFiles[0], "core/handlers.rs")
	assert.Contains(t, detail.TopImporterFiles[0], "submission_loop")
	assert.Equal(t, []string{"`core/protocol.rs`"}, detail.DirectDepFiles)
}

func TestParseBatchSymbolList_TableDriven(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{name: "single symbol returns nil", input: "Session", want: nil},
		{name: "comma-separated batch deduplicates case-insensitively", input: "Session, Op, session, EventMsg", want: []string{"Session", "Op", "EventMsg"}},
		{name: "trailing comma with single unique returns nil", input: "Session, ", want: nil},
		{name: "caps at maxBatchReadSymbols", input: "A,B,C,D,E,F,G,H,I,J,K,L", want: []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, parseBatchSymbolList(tt.input))
		})
	}
}

func TestExtractBatchSubgraphEdges_DirectBridgeAndImport(t *testing.T) {
	artifact := &rsg.SemanticGraphArtifact{
		CallEdges: []rsg.CallEdge{
			{CallerFile: "core/handlers.rs", CallerSymbol: "submission_loop", CalleeFile: "core/turn.rs", CalleeSymbol: "admit"},
			{CallerFile: "core/turn.rs", CallerSymbol: "admit", CalleeFile: "core/turn.rs", CalleeSymbol: "run_turn"},
		},
		Edges: []rsg.SemanticGraphEdge{
			{Source: "core/handlers.rs", Target: "core/turn.rs"},
		},
	}
	verified := []*rsg.SymbolLookupDetail{
		{Name: "submission_loop", File: "core/handlers.rs"},
		{Name: "run_turn", File: "core/turn.rs"},
	}

	edges := extractBatchSubgraphEdges(artifact, verified)
	assert.NotEmpty(t, edges)
	joined := ""
	for _, e := range edges {
		joined += e + "\n"
	}
	assert.Contains(t, joined, "`submission_loop` -> `admit` -> `run_turn` (1-hop call bridge)")
	assert.Contains(t, joined, "`core/handlers.rs` (submission_loop) imports `core/turn.rs` (run_turn)")
}

func TestSymbolRanking_ProductionBeatsAuxiliaryPaths(t *testing.T) {
	artifact := &rsg.SemanticGraphArtifact{
		Nodes: []rsg.SemanticGraphArtifactNode{
			{Path: "fuzzy/transport.go", PageRank: 0.05, Role: "entry_point"},
			{Path: "replication.go", PageRank: 0.02, Role: "pipeline_flow"},
			{Path: "libs/sdk-py/integration/scripts/_common.py", PageRank: 0.09, Role: "entry_point"},
			{Path: "libs/langgraph/langgraph/graph/state.py", PageRank: 0.04, Role: "core_contract"},
		},
		SymbolsByFile: map[string][]rsg.SymbolEntry{
			"fuzzy/transport.go": {
				{Name: "appendEntries", Kind: "type", StartLine: 10, EndLine: 25, Exported: true},
			},
			"replication.go": {
				{Name: "appendEntries", Kind: "function", StartLine: 100, EndLine: 200, Exported: true},
			},
			"libs/sdk-py/integration/scripts/_common.py": {
				{Name: "check_api_reachable", Kind: "function", StartLine: 1, EndLine: 30, Exported: true},
			},
			"libs/langgraph/langgraph/graph/state.py": {
				{Name: "StateGraph", Kind: "class", StartLine: 20, EndLine: 150, Exported: true},
			},
		},
	}

	t.Run("LookupSymbolDetail prefers production replication.go over fuzzy/transport.go", func(t *testing.T) {
		det := rsg.LookupSymbolDetail(artifact, "appendEntries", "")
		require.NotNil(t, det)
		assert.Equal(t, "replication.go", det.File)
	})

	t.Run("SearchSymbols empty-query discovery ranks StateGraph ahead of integration script", func(t *testing.T) {
		hits := rsg.SearchSymbols(artifact, rsg.SearchSymbolsOptions{Query: "", Limit: 2})
		require.NotEmpty(t, hits)
		assert.Equal(t, "StateGraph", hits[0].Name)
	})
}
