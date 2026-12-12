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
		if isMermaid {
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

// RehydrateFencedCodeSlots restores frozen fenced code blocks verbatim and returns any slot indices
// that the translation omitted so callers can retry or fail closed.
func RehydrateFencedCodeSlots(translated string, slots []string) (string, []int) {
	if len(slots) == 0 {
		return translated, nil
	}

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
