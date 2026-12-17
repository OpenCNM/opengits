package chapter

import (
	"strings"

	"github.com/opengits/worker-sidecar/internal/cognitive"
)

const (
	OpeningMoveInvariantFirst      = "invariant_first"
	OpeningMoveDataLayoutFirst     = "data_layout_first"
	OpeningMoveTraceFirst          = "trace_first"
	OpeningMoveCounterexampleFirst = "counterexample_first"
	OpeningMoveProblemFirst        = "problem_first"
)

// OpeningMoveInput captures purely local chapter signals so opening-move assignment stays
// 100% deterministic and CAS-friendly even when chapters 1..N-1 execute in parallel.
type OpeningMoveInput struct {
	ChapterOrder     int
	TotalChapters    int
	ChapterRole      string
	ContractSlots    int
	SpineSlots       int
	IntentInvariants int
	AllowedMoves     []string
}

var defaultCoreOpeningRotation = []string{
	OpeningMoveDataLayoutFirst,
	OpeningMoveTraceFirst,
	OpeningMoveInvariantFirst,
	OpeningMoveCounterexampleFirst,
}

// CountChapterSlotKinds counts [CONTRACT] vs [SPINE] slots from a chapter's pre-validated slot menu.
func CountChapterSlotKinds(menu []SlotMenuItem, spineSymbols map[string]bool) (contractSlots, spineSlots int) {
	for _, item := range menu {
		if item.Aspect == "contract" {
			contractSlots++
		} else if spineSymbols[item.Anchor] {
			spineSlots++
		}
	}
	return contractSlots, spineSlots
}

// SuggestOpeningMove assigns a deterministic opening move for a chapter without reading
// in-flight sibling chapters. Adjacent core chapters rotate across evidence-compatible moves
// so multi-chapter tutorials do not repeat the same boilerplate opening structure.
func SuggestOpeningMove(in OpeningMoveInput) string {
	allowed := normalizeAllowedOpeningMoves(in.AllowedMoves)
	allowedSet := make(map[string]bool, len(allowed))
	for _, m := range allowed {
		allowedSet[m] = true
	}
	pickIfAllowed := func(candidate string) (string, bool) {
		if len(allowedSet) == 0 || allowedSet[candidate] {
			return candidate, true
		}
		return "", false
	}

	role := cognitive.NormalizeChapterRole(in.ChapterRole)
	if role == cognitive.ChapterRoleOpeningThesis && in.TotalChapters > 1 {
		for _, pref := range []string{OpeningMoveProblemFirst, OpeningMoveTraceFirst, OpeningMoveDataLayoutFirst} {
			if m, ok := pickIfAllowed(pref); ok {
				return m
			}
		}
	}
	if role == cognitive.ChapterRoleClosingSynthesis && in.TotalChapters > 1 {
		for _, pref := range []string{OpeningMoveInvariantFirst, OpeningMoveCounterexampleFirst, OpeningMoveProblemFirst} {
			if m, ok := pickIfAllowed(pref); ok {
				return m
			}
		}
	}

	// Build an evidence-weighted candidate cycle for core/single chapters so the chapter's
	// physical evidence steers the primary choice while ChapterOrder parity prevents adjacent collisions.
	var ranked []string
	appendUnique := func(move string) {
		if len(allowedSet) > 0 && !allowedSet[move] {
			return
		}
		for _, cur := range ranked {
			if cur == move {
				return
			}
		}
		ranked = append(ranked, move)
	}

	if in.IntentInvariants > 0 {
		appendUnique(OpeningMoveInvariantFirst)
	}
	if in.ContractSlots >= in.SpineSlots && in.ContractSlots > 0 {
		appendUnique(OpeningMoveDataLayoutFirst)
		if in.SpineSlots > 0 {
			appendUnique(OpeningMoveTraceFirst)
		}
	} else {
		if in.SpineSlots > 0 {
			appendUnique(OpeningMoveTraceFirst)
		}
		if in.ContractSlots > 0 {
			appendUnique(OpeningMoveDataLayoutFirst)
		}
	}
	for _, fallback := range defaultCoreOpeningRotation {
		appendUnique(fallback)
	}
	if len(ranked) == 0 && len(allowed) > 0 {
		ranked = allowed
	}
	if len(ranked) == 0 {
		return OpeningMoveProblemFirst
	}

	order := in.ChapterOrder
	if order < 1 {
		order = 1
	}
	idx := (order - 1) % len(ranked)
	return ranked[idx]
}

func normalizeAllowedOpeningMoves(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	var out []string
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		norm := strings.ToLower(strings.TrimSpace(strings.ReplaceAll(item, "-", "_")))
		switch norm {
		case OpeningMoveInvariantFirst,
			OpeningMoveDataLayoutFirst,
			OpeningMoveTraceFirst,
			OpeningMoveCounterexampleFirst,
			OpeningMoveProblemFirst:
			if !seen[norm] {
				seen[norm] = true
				out = append(out, norm)
			}
		}
	}
	return out
}
