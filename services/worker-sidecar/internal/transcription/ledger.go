package transcription

import (
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/opengits/worker-sidecar/internal/cluster"
)

type UpstreamPrecedentItem struct {
	ModuleTitle string   `json:"moduleTitle"`
	Concepts    []string `json:"concepts"`
	Summary     string   `json:"summary,omitempty"`
}

const (
	maxLedgerModules    = 4
	maxLedgerConcepts   = 5
	maxLedgerSummaryLen = 100
)

func BuildUpstreamTerminologySection(items []UpstreamPrecedentItem) string {
	if len(items) == 0 {
		return ""
	}

	var validLines []string
	count := 0
	for _, item := range items {
		title := strings.TrimSpace(item.ModuleTitle)
		summary := strings.TrimSpace(item.Summary)
		if len(summary) > maxLedgerSummaryLen {
			summary = summary[:maxLedgerSummaryLen] + "..."
		}

		var concepts []string
		for _, c := range item.Concepts {
			trimmed := strings.TrimSpace(c)
			if trimmed != "" {
				concepts = append(concepts, trimmed)
				if len(concepts) >= maxLedgerConcepts {
					break
				}
			}
		}

		if title == "" && len(concepts) == 0 && summary == "" {
			continue
		}

		if count >= maxLedgerModules {
			break
		}

		var line string
		if title != "" {
			if len(concepts) > 0 && summary != "" {
				line = fmt.Sprintf("- %s: %s (Context: %s)", title, strings.Join(concepts, ", "), summary)
			} else if len(concepts) > 0 {
				line = fmt.Sprintf("- %s: %s", title, strings.Join(concepts, ", "))
			} else if summary != "" {
				line = fmt.Sprintf("- %s: %s", title, summary)
			} else {
				line = fmt.Sprintf("- %s", title)
			}
		} else {
			if len(concepts) > 0 && summary != "" {
				line = fmt.Sprintf("- %s (Context: %s)", strings.Join(concepts, ", "), summary)
			} else if len(concepts) > 0 {
				line = fmt.Sprintf("- %s", strings.Join(concepts, ", "))
			} else {
				line = fmt.Sprintf("- %s", summary)
			}
		}

		validLines = append(validLines, line)
		count++
	}

	if len(validLines) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("[UPSTREAM PRECEDENT CONCEPTS & TERMINOLOGY — MANDATORY CONTINUITY]\n")
	sb.WriteString("The following foundational concepts have been established in earlier chapters:\n")
	for _, l := range validLines {
		sb.WriteString(l)
		sb.WriteString("\n")
	}
	sb.WriteString("DIRECTIVE: Maintain strict naming and concept consistency with these established terms. Do NOT re-explain or redefine them from scratch; reference them naturally as established prerequisites.")

	return sb.String()
}

func ExtractPrecedentsFromSnapshots(snapshots []cluster.ModuleSnapshot, upstreamModuleNames []string, currentTeachingOrder int) []UpstreamPrecedentItem {
	if len(snapshots) == 0 {
		return nil
	}

	upstreamSet := make(map[string]bool, len(upstreamModuleNames))
	for _, m := range upstreamModuleNames {
		trimmed := strings.TrimSpace(m)
		if trimmed != "" {
			upstreamSet[strings.ToLower(trimmed)] = true
		}
	}

	var items []UpstreamPrecedentItem
	for _, snap := range snapshots {
		order := snap.TeachingOrder
		if order <= 0 {
			order = snap.ChapterNo
		}

		isTarget := false
		if len(upstreamSet) > 0 {
			isTarget = upstreamSet[strings.ToLower(strings.TrimSpace(snap.Title))]
		} else if currentTeachingOrder > 1 && order > 0 && order < currentTeachingOrder {
			isTarget = true
		}

		if !isTarget {
			continue
		}

		var concepts []string
		if len(snap.Cognitive) > 0 {
			var cog ModuleCognition
			if err := json.Unmarshal(snap.Cognitive, &cog); err == nil {
				for _, sym := range cog.GoldenSymbols {
					if sym.Name != "" {
						concepts = append(concepts, sym.Name)
					}
				}
			}
		}

		title := snap.Title
		if order > 0 {
			title = fmt.Sprintf("Chapter %d (%s)", order, snap.Title)
		}

		items = append(items, UpstreamPrecedentItem{
			ModuleTitle: title,
			Concepts:    concepts,
			Summary:     snap.Summary,
		})

		if len(items) >= maxLedgerModules {
			break
		}
	}

	return items
}

const (
	maxOutlineChapters     = 40
	maxOutlineSummaryRunes = 90
	maxOutlineRoleRunes    = 80
)

// Supplies verified chapter structure so opening/closing/transition narratives stay grounded in the real book.
// Opening and closing chapters also receive each chapter's PartTitle, Summary, and ThesisRole (already persisted
// in codeClusters) so book-level framing has full cross-chapter context at zero extra LLM/DB cost.
func BuildChapterOutlineSection(snapshots []cluster.ModuleSnapshot, currentTeachingOrder int) string {
	if len(snapshots) <= 1 {
		return ""
	}

	type outlineEntry struct {
		order      int
		title      string
		partTitle  string
		summary    string
		thesisRole string
	}
	entries := make([]outlineEntry, 0, len(snapshots))
	for _, snap := range snapshots {
		title := strings.TrimSpace(snap.Title)
		if title == "" {
			continue
		}
		order := snap.TeachingOrder
		if order <= 0 {
			order = snap.ChapterNo
		}
		entries = append(entries, outlineEntry{
			order:      order,
			title:      title,
			partTitle:  strings.TrimSpace(snap.PartTitle),
			summary:    clipRunes(snap.Summary, maxOutlineSummaryRunes),
			thesisRole: clipRunes(snap.ThesisRole, maxOutlineRoleRunes),
		})
	}
	if len(entries) <= 1 {
		return ""
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].order > 0 && entries[j].order > 0 {
			return entries[i].order < entries[j].order
		}
		if entries[i].order > 0 {
			return true
		}
		if entries[j].order > 0 {
			return false
		}
		return false
	})
	if len(entries) > maxOutlineChapters {
		entries = entries[:maxOutlineChapters]
	}

	isBookBoundary := currentTeachingOrder == 1 || (currentTeachingOrder > 0 && currentTeachingOrder >= len(entries))

	var sb strings.Builder
	sb.WriteString("[FULL BOOK CHAPTER OUTLINE — GROUND TRUTH]\n")
	sb.WriteString("The real, complete table of contents of this tutorial:\n")
	lastPart := ""
	for _, e := range entries {
		if isBookBoundary && e.partTitle != "" && e.partTitle != lastPart {
			fmt.Fprintf(&sb, "Part: %s\n", e.partTitle)
			lastPart = e.partTitle
		}
		marker := ""
		if currentTeachingOrder > 0 && e.order == currentTeachingOrder {
			marker = "  ← THIS CHAPTER"
		} else if currentTeachingOrder > 0 && e.order == currentTeachingOrder+1 {
			marker = "  ← NEXT CHAPTER"
		}
		meta := ""
		if isBookBoundary {
			var parts []string
			if e.summary != "" {
				parts = append(parts, e.summary)
			}
			if e.thesisRole != "" && !strings.EqualFold(e.thesisRole, e.summary) {
				parts = append(parts, "role: "+e.thesisRole)
			}
			if len(parts) > 0 {
				meta = " — " + strings.Join(parts, " | ")
			}
		}
		if e.order > 0 {
			fmt.Fprintf(&sb, "%d. %s%s%s\n", e.order, e.title, meta, marker)
		} else {
			fmt.Fprintf(&sb, "- %s%s%s\n", e.title, meta, marker)
		}
	}
	sb.WriteString("DIRECTIVE: In intros, retrospectives, and transition sentences, you may ONLY reference chapter topics that appear in this outline. NEVER invent, merge, or preview chapters that are not listed here.")
	return sb.String()
}

const (
	maxReceiptChapters   = 12
	maxReceiptAnchors    = 3
	maxReceiptClaimRunes = 120
	maxReceiptNoteRunes  = 120
)

// ChapterReceipt is derived deterministically in microseconds from a finalized chapter's verified MDX (zero extra DB/LLM cost).
type ChapterReceipt struct {
	Order           int
	Path            string
	Title           string
	CoreClaim       string
	VerifiedAnchors []string
	TradeoffNote    string
}

func clipRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if s == "" || maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes-1 {
			break
		}
		b.WriteRune(r)
		count++
	}
	b.WriteString("…")
	return b.String()
}

func stripInlineMarkdown(s string) string {
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "`", "")
	s = strings.Join(strings.Fields(s), " ")
	return strings.TrimSpace(s)
}

func parseChapterOrderFromPathOrTitle(docPath, title string) int {
	if m := docPathDigitsRe.FindString(path.Base(docPath)); m != "" {
		if n, err := strconv.Atoi(m); err == nil && n > 0 {
			return n
		}
	}
	if m := docPathDigitsRe.FindString(title); m != "" {
		if n, err := strconv.Atoi(m); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func extractJSXAttrValue(line, attr string) string {
	needle := attr + `="`
	idx := strings.Index(line, needle)
	if idx < 0 {
		return ""
	}
	rest := line[idx+len(needle):]
	end := strings.IndexByte(rest, '"')
	if end <= 0 {
		return ""
	}
	return strings.TrimSpace(rest[:end])
}

func isTradeoffSignalLine(lower string) bool {
	return strings.Contains(lower, "代价") ||
		strings.Contains(lower, "权衡") ||
		strings.Contains(lower, "不适用") ||
		strings.Contains(lower, "边界") ||
		strings.Contains(lower, "陷阱") ||
		strings.Contains(lower, "取舍") ||
		strings.Contains(lower, "trade-off") ||
		strings.Contains(lower, "tradeoff") ||
		strings.Contains(lower, "caveat") ||
		strings.Contains(lower, "pitfall") ||
		strings.Contains(lower, "cost:")
}

func ExtractChapterReceipt(order int, docPath, title, mdx string) ChapterReceipt {
	if order <= 0 {
		order = parseChapterOrderFromPathOrTitle(docPath, title)
	}
	rec := ChapterReceipt{
		Order: order,
		Path:  strings.TrimSpace(docPath),
		Title: strings.TrimSpace(title),
	}
	if rec.Title == "" {
		rec.Title = path.Base(rec.Path)
	}
	lines := strings.Split(strings.ReplaceAll(mdx, "\r\n", "\n"), "\n")

	i := 0
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for i = 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				i++
				break
			}
		}
	}

	inFence := false
	inCallout := false
	calloutInteresting := false
	anchorSeen := map[string]bool{}
	addAnchor := func(a string) {
		a = strings.TrimSpace(a)
		if a == "" || anchorSeen[a] || len(rec.VerifiedAnchors) >= maxReceiptAnchors {
			return
		}
		anchorSeen[a] = true
		rec.VerifiedAnchors = append(rec.VerifiedAnchors, a)
	}

	for ; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "```") {
			if !inFence {
				inFence = true
				if fileAttr := extractJSXAttrValue(trimmed, "file"); fileAttr != "" {
					linesAttr := extractJSXAttrValue(trimmed, "lines")
					if linesAttr != "" {
						addAnchor(fileAttr + ":" + linesAttr)
					} else {
						addAnchor(fileAttr)
					}
				}
			} else {
				inFence = false
			}
			continue
		}
		if inFence {
			continue
		}

		if strings.Contains(trimmed, "<CodeAnchor") {
			p := extractJSXAttrValue(trimmed, "path")
			if p == "" {
				p = extractJSXAttrValue(trimmed, "file")
			}
			sym := extractJSXAttrValue(trimmed, "symbol")
			lns := extractJSXAttrValue(trimmed, "lines")
			if p != "" {
				switch {
				case sym != "":
					addAnchor(p + "#" + sym)
				case lns != "":
					addAnchor(p + ":" + lns)
				default:
					addAnchor(p)
				}
			}
		}

		if strings.HasPrefix(trimmed, "<Callout") {
			inCallout = true
			ct := strings.ToLower(extractJSXAttrValue(trimmed, "type"))
			calloutInteresting = ct == "warning" || ct == "important" || ct == "note" || ct == "danger"
			continue
		}
		if strings.HasPrefix(trimmed, "</Callout>") {
			inCallout = false
			calloutInteresting = false
			continue
		}

		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "<") || strings.HasPrefix(trimmed, "|") || strings.HasPrefix(trimmed, "---") {
			continue
		}

		clean := stripInlineMarkdown(strings.TrimLeft(trimmed, "-*•> "))
		if clean == "" {
			continue
		}

		if inCallout && calloutInteresting && rec.TradeoffNote == "" && utf8.RuneCountInString(clean) >= 12 {
			rec.TradeoffNote = clipRunes(clean, maxReceiptNoteRunes)
			continue
		}

		if rec.CoreClaim == "" && !inCallout && utf8.RuneCountInString(clean) >= 16 {
			rec.CoreClaim = clipRunes(clean, maxReceiptClaimRunes)
		}

		if rec.TradeoffNote == "" && isTradeoffSignalLine(strings.ToLower(clean)) && utf8.RuneCountInString(clean) >= 16 {
			rec.TradeoffNote = clipRunes(clean, maxReceiptNoteRunes)
		}
	}

	return rec
}

func FormatChapterReceiptsSection(receipts []ChapterReceipt) string {
	if len(receipts) == 0 {
		return ""
	}
	sorted := append([]ChapterReceipt(nil), receipts...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Order > 0 && sorted[j].Order > 0 && sorted[i].Order != sorted[j].Order {
			return sorted[i].Order < sorted[j].Order
		}
		return sorted[i].Path < sorted[j].Path
	})
	if len(sorted) > maxReceiptChapters {
		sorted = sorted[:maxReceiptChapters]
	}

	var sb strings.Builder
	sb.WriteString("[PRECEDING CHAPTER RECEIPTS — VERIFIED BOOK CONTINUITY]\n")
	sb.WriteString("Every preceding chapter below has already been written and AST-verified. Synthesize and build directly on these proven conclusions:\n")
	for _, r := range sorted {
		prefix := r.Title
		if r.Order > 0 {
			prefix = fmt.Sprintf("Ch%02d %s", r.Order, r.Title)
		}
		fmt.Fprintf(&sb, "- %s", prefix)
		if r.CoreClaim != "" {
			fmt.Fprintf(&sb, " | Core: %s", r.CoreClaim)
		}
		if len(r.VerifiedAnchors) > 0 {
			fmt.Fprintf(&sb, " | Anchors: %s", strings.Join(r.VerifiedAnchors, ", "))
		}
		if r.TradeoffNote != "" {
			fmt.Fprintf(&sb, " | Trade-off/Boundary: %s", r.TradeoffNote)
		}
		sb.WriteString("\n")
	}
	sb.WriteString("DIRECTIVE: Cross-reference these verified preceding chapters by exact mechanism and anchor in your closing synthesis. Do NOT contradict or re-explain them from scratch.")
	return sb.String()
}
