package chapter

import (
	"testing"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/stretchr/testify/assert"
)

func TestSuggestOpeningMove_StatelessParallelRotation(t *testing.T) {
	t.Run("adjacent core chapters with identical evidence rotate deterministically without colliding", func(t *testing.T) {
		var moves []string
		for order := 2; order <= 5; order++ {
			m := SuggestOpeningMove(OpeningMoveInput{
				ChapterOrder:     order,
				TotalChapters:    6,
				ChapterRole:      cognitive.ChapterRoleCoreDissection,
				ContractSlots:    3,
				SpineSlots:       3,
				IntentInvariants: 2,
			})
			moves = append(moves, m)
		}
		assert.Len(t, moves, 4)
		for i := 1; i < len(moves); i++ {
			assert.NotEqual(t, moves[i-1], moves[i], "adjacent chapters must not collide on opening move")
		}
		// Deterministic repeatability for CAS friendliness.
		again := SuggestOpeningMove(OpeningMoveInput{
			ChapterOrder:     3,
			TotalChapters:    6,
			ChapterRole:      cognitive.ChapterRoleCoreDissection,
			ContractSlots:    3,
			SpineSlots:       3,
			IntentInvariants: 2,
		})
		assert.Equal(t, moves[1], again)
	})

	t.Run("respects AllowedMoves from a StylePack snapshot", func(t *testing.T) {
		m := SuggestOpeningMove(OpeningMoveInput{
			ChapterOrder:     1,
			TotalChapters:    4,
			ChapterRole:      cognitive.ChapterRoleOpeningThesis,
			ContractSlots:    2,
			SpineSlots:       1,
			IntentInvariants: 0,
			AllowedMoves:     []string{"data_layout_first", "trace_first"},
		})
		assert.Equal(t, OpeningMoveTraceFirst, m)
	})

	t.Run("CountChapterSlotKinds classifies contract and spine slots", func(t *testing.T) {
		menu := []SlotMenuItem{
			{ID: 1, FileIndex: 1, Anchor: "sdshdr8", Aspect: "contract"},
			{ID: 2, FileIndex: 1, Anchor: "sdsnewlen", Aspect: "core"},
			{ID: 3, FileIndex: 1, Anchor: "helper", Aspect: "core"},
		}
		contracts, spine := CountChapterSlotKinds(menu, map[string]bool{"sdsnewlen": true})
		assert.Equal(t, 1, contracts)
		assert.Equal(t, 1, spine)
	})
}
