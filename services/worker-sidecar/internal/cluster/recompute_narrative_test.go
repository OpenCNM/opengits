package cluster

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Re-running a repo against a new SHA rebuilds snapshots from the previous ones, so the narrative contract fields
// must survive that rebuild or every later chapter silently loses its book-level role.
func TestRecomputeModuleSnapshots_PreservesNarrativeContract(t *testing.T) {
	patterns := makeTestIngestPatterns(t)
	old := []ModuleSnapshot{
		{
			TeachingOrder: 1, ChapterNo: 1, Title: "第 1 章", Summary: "s", PartTitle: "第一卷",
			ChapterRole: "opening_thesis", ThesisRole: "立论",
			Directories: []string{"src/core"},
			Files:       []string{"src/core/engine.ts"},
		},
	}
	nodes := []GitNode{{Path: "src/core/engine.ts", Type: "blob"}}

	recomputed := RecomputeModuleSnapshots(old, nodes, patterns)

	require.Len(t, recomputed, 1)
	assert.Equal(t, "第一卷", recomputed[0].PartTitle)
	assert.Equal(t, "opening_thesis", recomputed[0].ChapterRole)
	assert.Equal(t, "立论", recomputed[0].ThesisRole)
}
