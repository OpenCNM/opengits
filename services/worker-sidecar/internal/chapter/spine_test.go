package chapter

import (
	"testing"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildExecutionSpine_CrossFileCausality(t *testing.T) {
	files := []string{
		"crates/core/src/codex.rs",
		"crates/core/src/tasks/regular.rs",
		"crates/tui/src/chatwidget.rs",
	}
	symbols := map[string][]cognitive.SymbolEntry{
		"crates/core/src/codex.rs": {
			{Name: "SessionState", Kind: "struct", StartLine: 10, EndLine: 45, Importers: 4},
			{Name: "submission_loop", Kind: "function", StartLine: 50, EndLine: 120},
		},
		"crates/core/src/tasks/regular.rs": {
			{Name: "run_turn", Kind: "function", StartLine: 20, EndLine: 90},
		},
		"crates/tui/src/chatwidget.rs": {
			{Name: "ChatWidget", Kind: "struct", StartLine: 1, EndLine: 60, Importers: 2},
			{Name: "handle_event", Kind: "function", StartLine: 70, EndLine: 140},
		},
	}
	edges := []cognitive.CallEdge{
		{CallerFile: "crates/cli/src/main.rs", CallerSymbol: "run_cli", CalleeFile: "crates/core/src/codex.rs", CalleeSymbol: "submission_loop"},
		{CallerFile: "crates/core/src/codex.rs", CallerSymbol: "submission_loop", CalleeFile: "crates/core/src/tasks/regular.rs", CalleeSymbol: "run_turn"},
		{CallerFile: "crates/core/src/tasks/regular.rs", CallerSymbol: "run_turn", CalleeFile: "crates/tui/src/chatwidget.rs", CalleeSymbol: "handle_event"},
		{CallerFile: "crates/tui/src/chatwidget.rs", CallerSymbol: "handle_event", CalleeFile: "crates/tui/src/stream_controller.rs", CalleeSymbol: "push_delta"},
	}

	spine := BuildExecutionSpine(files, symbols, edges)
	require.NotEmpty(t, spine.Chains)
	require.Len(t, spine.Chains[0], 2, "must trace 2-hop cross-file chain inside chapter")
	assert.Equal(t, "submission_loop", spine.Chains[0][0].CallerSymbol)
	assert.Equal(t, "run_turn", spine.Chains[0][0].CalleeSymbol)
	assert.Equal(t, "handle_event", spine.Chains[0][1].CalleeSymbol)
	require.Len(t, spine.ExternalCallers, 1)
	require.Len(t, spine.ExternalCallees, 1)
	require.Len(t, spine.Contracts, 2)

	section := FormatExecutionSpineSection(spine)
	assert.Contains(t, section, "SessionState")
	assert.Contains(t, section, "codex.rs::submission_loop")
	assert.Contains(t, section, "regular.rs::run_turn")
	assert.Contains(t, section, "chatwidget.rs::handle_event")

	steps := ExtractSpineCallFlowSteps(spine, 6)
	require.GreaterOrEqual(t, len(steps), 2)
	assert.Equal(t, "submission_loop", steps[0].Caller)
	assert.Equal(t, "run_turn", steps[0].Callee)
}

func TestBuildExecutionSpine_ProductionBoundariesAndContractMethods(t *testing.T) {
	files := []string{"raft.go"}
	symbols := map[string][]cognitive.SymbolEntry{
		"raft.go": {
			{Name: "Raft", Kind: "type", StartLine: 10, EndLine: 60, Importers: 5, Exported: true},
			{Name: "runLeader", Kind: "function", StartLine: 70, EndLine: 150, Exported: false},
			{Name: "appendEntries", Kind: "function", StartLine: 160, EndLine: 220, Exported: false},
		},
	}
	edges := []cognitive.CallEdge{
		{CallerFile: "raft_test.go", CallerSymbol: "TestAppendEntries", CalleeFile: "raft.go", CalleeSymbol: "appendEntries"},
		{CallerFile: "fuzzy/raft_test.go", CallerSymbol: "TestFuzzyLeader", CalleeFile: "raft.go", CalleeSymbol: "runLeader"},
		{CallerFile: "replication.go", CallerSymbol: "replicateTo", CalleeFile: "raft.go", CalleeSymbol: "appendEntries"},
		{CallerFile: "raft.go", CallerSymbol: "runLeader", CalleeFile: "raft.go", CalleeSymbol: "appendEntries"},
	}

	spine := BuildExecutionSpine(files, symbols, edges)
	require.Len(t, spine.ExternalCallers, 1, "production external callers must exclude test/fuzzy files when available")
	assert.Equal(t, "replication.go", spine.ExternalCallers[0].CallerFile)
	require.Contains(t, spine.ContractMethods, "Raft")
	assert.Contains(t, spine.ContractMethods["Raft"], "appendEntries")

	section := FormatExecutionSpineSection(spine)
	assert.Contains(t, section, "key methods:")
	assert.Contains(t, section, "replication.go::replicateTo")
	assert.NotContains(t, section, "raft_test.go")
}
