package transcription

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/opengits/worker-sidecar/internal/mdpat"
)

const (
	codeSlotPrefix = "[[__OG_CODE_SLOT_"
	codeSlotSuffix = "__]]"
)

// FreezeFencedCodeSlots replaces non-mermaid fenced code blocks with deterministic slot placeholders
// so translation models neither burn tokens on source code nor mutate AST-validated code fences.
func FreezeFencedCodeSlots(mdxSource string) (string, []string) {
	return freezeFencedBlocks(mdxSource, false)
}

// FreezeAllFencedBlocks replaces every fenced block (code, Mermaid diagrams, and explorable widgets)
// with deterministic slot placeholders so same-language prose polish physically cannot touch code,
// diagrams, or interactive JSON payloads.
func FreezeAllFencedBlocks(mdxSource string) (string, []string) {
	return freezeFencedBlocks(mdxSource, true)
}

func freezeFencedBlocks(mdxSource string, freezeMermaid bool) (string, []string) {
	normalized := strings.ReplaceAll(mdxSource, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	out := make([]string, 0, len(lines))
	var slots []string

	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	isMermaid := false
	var fenceLines []string

	flushFence := func() {
		if len(fenceLines) == 0 {
			return
		}
		if isMermaid && !freezeMermaid {
			out = append(out, fenceLines...)
		} else {
			idx := len(slots)
			slots = append(slots, strings.Join(fenceLines, "\n"))
			out = append(out, fmt.Sprintf("%s%d%s", codeSlotPrefix, idx, codeSlotSuffix))
		}
		fenceLines = nil
	}

	for _, line := range lines {
		m := mdpat.FenceOpenRe.FindStringSubmatch(line)
		if !inFence {
			if m != nil {
				inFence = true
				fenceChar = m[1][0]
				fenceLen = len(m[1])
				isMermaid = mdpat.MermaidFenceOpenRe.MatchString(line)
				fenceLines = []string{line}
				continue
			}
			out = append(out, line)
			continue
		}

		fenceLines = append(fenceLines, line)
		if m != nil && m[1][0] == fenceChar && len(m[1]) >= fenceLen && strings.TrimSpace(m[2]) == "" {
			inFence = false
			flushFence()
		}
	}

	if inFence {
		flushFence()
	}

	return strings.Join(out, "\n"), slots
}

func findCodeSlotIndices(text string) map[int]bool {
	found := make(map[int]bool)
	offset := 0
	for offset < len(text) {
		rel := strings.Index(text[offset:], codeSlotPrefix)
		if rel < 0 {
			break
		}
		numStart := offset + rel + len(codeSlotPrefix)
		numEnd := numStart
		for numEnd < len(text) && text[numEnd] >= '0' && text[numEnd] <= '9' {
			numEnd++
		}
		if numEnd > numStart && strings.HasPrefix(text[numEnd:], codeSlotSuffix) {
			if idx, err := strconv.Atoi(text[numStart:numEnd]); err == nil {
				found[idx] = true
			}
			offset = numEnd + len(codeSlotSuffix)
			continue
		}
		offset = numStart
	}
	return found
}

func missingCodeSlotsFromExpected(translated string, expected map[int]bool) []int {
	if len(expected) == 0 {
		return nil
	}
	present := findCodeSlotIndices(translated)
	var missing []int
	for idx := range expected {
		if !present[idx] {
			missing = append(missing, idx)
		}
	}
	if len(missing) > 1 {
		sortInts(missing)
	}
	return missing
}

func sortInts(vals []int) {
	for i := 1; i < len(vals); i++ {
		cur := vals[i]
		j := i - 1
		for j >= 0 && vals[j] > cur {
			vals[j+1] = vals[j]
			j--
		}
		vals[j+1] = cur
	}
}

func formatMissingSlotTokens(indices []int) string {
	if len(indices) == 0 {
		return ""
	}
	tokens := make([]string, len(indices))
	for i, idx := range indices {
		tokens[i] = fmt.Sprintf("%s%d%s", codeSlotPrefix, idx, codeSlotSuffix)
	}
	return strings.Join(tokens, ", ")
}

func isStandaloneSlotLine(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) >= 2 && trimmed[0] == '`' && trimmed[len(trimmed)-1] == '`' {
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	if !strings.HasPrefix(trimmed, codeSlotPrefix) || !strings.HasSuffix(trimmed, codeSlotSuffix) {
		return "", false
	}
	numPart := trimmed[len(codeSlotPrefix) : len(trimmed)-len(codeSlotSuffix)]
	if numPart == "" {
		return "", false
	}
	for i := 0; i < len(numPart); i++ {
		if numPart[i] < '0' || numPart[i] > '9' {
			return "", false
		}
	}
	return trimmed, true
}

// unwrapFencedSlotSentinels strips accidental code fences that an LLM wrapped around a frozen
// [[__OG_CODE_SLOT_N__]] marker (e.g. ```json\n[[__OG_CODE_SLOT_0__]]\n``` or a stray opening
// ```json line immediately preceding the slot) so rehydration never produces nested double fences.
func unwrapFencedSlotSentinels(text string) string {
	if !strings.Contains(text, codeSlotPrefix) || (!strings.Contains(text, "```") && !strings.Contains(text, "~~~")) {
		return text
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		m := mdpat.FenceOpenRe.FindStringSubmatch(lines[i])
		if m != nil {
			fenceChar := m[1][0]
			fenceLen := len(m[1])
			// Look ahead past optional blank lines for a standalone slot marker.
			j := i + 1
			for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
				j++
			}
			if j < len(lines) {
				if slotToken, ok := isStandaloneSlotLine(lines[j]); ok {
					k := j + 1
					for k < len(lines) && strings.TrimSpace(lines[k]) == "" {
						k++
					}
					if k < len(lines) {
						if cm := mdpat.FenceOpenRe.FindStringSubmatch(lines[k]); cm != nil &&
							cm[1][0] == fenceChar && len(cm[1]) >= fenceLen && strings.TrimSpace(cm[2]) == "" {
							out = append(out, slotToken)
							i = k
							continue
						}
					}
					// Stray unclosed opening fence immediately above a slot sentinel (e.g. ```json before ```tradeoff-matrix).
					out = append(out, slotToken)
					i = j
					continue
				}
			}
		}
		out = append(out, lines[i])
	}
	return strings.Join(out, "\n")
}

func hasFenceLine(text string) bool {
	if !strings.Contains(text, "```") && !strings.Contains(text, "~~~") {
		return false
	}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if mdpat.FenceOpenRe.MatchString(line) {
			return true
		}
	}
	return false
}

// RehydrateFencedCodeSlots restores frozen fenced code blocks verbatim and returns any slot indices
// that the translation omitted so callers can retry or fail closed.
func RehydrateFencedCodeSlots(translated string, slots []string) (string, []int) {
	if len(slots) == 0 {
		return translated, nil
	}
	translated = unwrapFencedSlotSentinels(translated)

	seen := make([]bool, len(slots))
	var b strings.Builder
	b.Grow(len(translated))

	i := 0
	for i < len(translated) {
		rel := strings.Index(translated[i:], codeSlotPrefix)
		if rel < 0 {
			b.WriteString(translated[i:])
			break
		}
		absStart := i + rel
		numStart := absStart + len(codeSlotPrefix)
		numEnd := numStart
		for numEnd < len(translated) && translated[numEnd] >= '0' && translated[numEnd] <= '9' {
			numEnd++
		}
		if numEnd > numStart && strings.HasPrefix(translated[numEnd:], codeSlotSuffix) {
			idx, err := strconv.Atoi(translated[numStart:numEnd])
			absEnd := numEnd + len(codeSlotSuffix)
			if err == nil && idx >= 0 && idx < len(slots) {
				seen[idx] = true
				prefix := translated[i:absStart]
				// Strip stray inline backticks if the translator wrapped the slot sentinel.
				if strings.HasSuffix(prefix, "`") && absEnd < len(translated) && translated[absEnd] == '`' {
					prefix = prefix[:len(prefix)-1]
					absEnd++
				}
				b.WriteString(prefix)
				if b.Len() > 0 {
					built := b.String()
					if built[len(built)-1] != '\n' {
						b.WriteString("\n\n")
					}
				}
				b.WriteString(slots[idx])
				if absEnd < len(translated) && translated[absEnd] != '\n' {
					b.WriteString("\n\n")
				}
				i = absEnd
				continue
			}
		}
		b.WriteString(translated[i:numStart])
		i = numStart
	}

	var missing []int
	for idx, ok := range seen {
		if !ok {
			missing = append(missing, idx)
		}
	}
	return b.String(), missing
}

func countMarkdownSubheadingsOutsideFences(mdxText string) int {
	lines := strings.Split(strings.ReplaceAll(mdxText, "\r\n", "\n"), "\n")
	count := 0
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	for _, line := range lines {
		if m := mdpat.FenceOpenRe.FindStringSubmatch(line); m != nil {
			if !inFence {
				inFence = true
				fenceChar = m[1][0]
				fenceLen = len(m[1])
				continue
			}
			if m[1][0] == fenceChar && len(m[1]) >= fenceLen && strings.TrimSpace(m[2]) == "" {
				inFence = false
				continue
			}
		}
		if inFence {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "### ") {
			count++
		}
	}
	return count
}

// VerifyTranslationStructure validates 1:1 structural conservation in <1ms without LLM calls so silent
// summarizations, dropped section subheadings, or stripped JSX anchors retry and fail closed.
func VerifyTranslationStructure(maskedSource, translatedMasked string) string {
	srcAnchors := strings.Count(maskedSource, "<CodeAnchor")
	dstAnchors := strings.Count(translatedMasked, "<CodeAnchor")
	if srcAnchors > 0 && dstAnchors < srcAnchors {
		return fmt.Sprintf(
			"source has %d <CodeAnchor> tags but translation only kept %d; preserve every <CodeAnchor ... /> tag verbatim",
			srcAnchors, dstAnchors,
		)
	}

	srcDeep := strings.Count(maskedSource, `data-layer="deep"`)
	dstDeep := strings.Count(translatedMasked, `data-layer="deep"`)
	if srcDeep > 0 && dstDeep < srcDeep {
		return fmt.Sprintf(
			"source has %d data-layer=\"deep\" blocks but translation only kept %d",
			srcDeep, dstDeep,
		)
	}

	srcHeadings := countMarkdownSubheadingsOutsideFences(maskedSource)
	dstHeadings := countMarkdownSubheadingsOutsideFences(translatedMasked)
	if srcHeadings >= 3 && dstHeadings*2 < srcHeadings {
		return fmt.Sprintf(
			"source has %d section headings (##/###) but translation only kept %d; translate 1:1 without merging or dropping sections",
			srcHeadings, dstHeadings,
		)
	}

	srcLen := len(strings.TrimSpace(maskedSource))
	dstLen := len(strings.TrimSpace(translatedMasked))
	if srcLen >= 800 && dstLen*5 < srcLen {
		return "translation output is abnormally truncated/summarized compared to source; translate every paragraph 1:1 completely"
	}

	return ""
}

func countMarkdownHeadingsByLevelOutsideFences(mdxText string) (h2, h3, callouts int) {
	lines := strings.Split(strings.ReplaceAll(mdxText, "\r\n", "\n"), "\n")
	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	for _, line := range lines {
		if m := mdpat.FenceOpenRe.FindStringSubmatch(line); m != nil {
			if !inFence {
				inFence = true
				fenceChar = m[1][0]
				fenceLen = len(m[1])
				continue
			}
			if m[1][0] == fenceChar && len(m[1]) >= fenceLen && strings.TrimSpace(m[2]) == "" {
				inFence = false
				continue
			}
		}
		if inFence {
			continue
		}
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "## "):
			h2++
		case strings.HasPrefix(trimmed, "### "):
			h3++
		case strings.HasPrefix(trimmed, "> [!"):
			callouts++
		}
	}
	return h2, h3, callouts
}

// VerifyPolishStructure enforces strict structural conservation on Pass 2 prose polish in <1ms so
// editorial polishing never drops headings, subheadings, deep-dive blocks, alerts, or <CodeAnchor> tags,
// and never silently summarizes or bloats the chapter.
func VerifyPolishStructure(maskedSource, polishedMasked string) string {
	srcAnchors := strings.Count(maskedSource, "<CodeAnchor")
	dstAnchors := strings.Count(polishedMasked, "<CodeAnchor")
	if srcAnchors > 0 && dstAnchors < srcAnchors {
		return fmt.Sprintf("code_anchor_dropped (%d->%d)", srcAnchors, dstAnchors)
	}

	srcDeep := strings.Count(maskedSource, `data-layer="deep"`)
	dstDeep := strings.Count(polishedMasked, `data-layer="deep"`)
	if srcDeep != dstDeep {
		return fmt.Sprintf("deep_dive_count_changed (%d->%d)", srcDeep, dstDeep)
	}

	srcH2, srcH3, srcCallouts := countMarkdownHeadingsByLevelOutsideFences(maskedSource)
	dstH2, dstH3, dstCallouts := countMarkdownHeadingsByLevelOutsideFences(polishedMasked)
	if srcH2 > 0 && dstH2 != srcH2 {
		return fmt.Sprintf("h2_count_changed (%d->%d)", srcH2, dstH2)
	}
	if srcH3 > 0 && (dstH3 == 0 || dstH3 < srcH3-1) {
		return fmt.Sprintf("h3_dropped (%d->%d)", srcH3, dstH3)
	}
	if srcCallouts > 0 && dstCallouts < srcCallouts {
		return fmt.Sprintf("callout_dropped (%d->%d)", srcCallouts, dstCallouts)
	}

	srcLower := strings.ToLower(maskedSource)
	dstLower := strings.ToLower(polishedMasked)
	if !strings.Contains(srcLower, "<style") && strings.Contains(dstLower, "<style") {
		return "stray_style_tag_injected"
	}
	if !hasFenceLine(maskedSource) && hasFenceLine(polishedMasked) {
		return "stray_fence_injected"
	}

	srcLen := len(strings.TrimSpace(maskedSource))
	dstLen := len(strings.TrimSpace(polishedMasked))
	if srcLen >= 600 {
		if dstLen*100 < srcLen*55 {
			return fmt.Sprintf("over_truncated (%d->%d)", srcLen, dstLen)
		}
		if dstLen*100 > srcLen*135 {
			return fmt.Sprintf("over_bloated (%d->%d)", srcLen, dstLen)
		}
	}

	return ""
}
