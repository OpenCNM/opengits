package mcp

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/opengits/worker-sidecar/internal/mdpat"
)

type CodeAnchorRef struct {
	File      string
	Symbol    string
	StartLine int
	EndLine   int
}

type SymbolDocAnchor struct {
	DocPath     string
	DocTitle    string
	HeadingPath string
	Address     string
	Snippet     string
	ExactAnchor bool
}

type SymbolDocGrounding struct {
	Sections []SymbolDocAnchor
	Gotchas  []string
}

// ExtractCodeAnchorsFromMarkdown scans fenced code headers for grounded `file#Symbol (Lx-Ly)` anchors.
func ExtractCodeAnchorsFromMarkdown(markdown string) []CodeAnchorRef {
	if strings.TrimSpace(markdown) == "" {
		return nil
	}
	lines := strings.Split(markdown, "\n")
	var out []CodeAnchorRef
	seen := make(map[string]bool)

	inFence := false
	fenceChar := byte(0)
	fenceLen := 0
	expectFirstBodyLine := false

	for _, line := range lines {
		if !inFence {
			if m := mdpat.FenceOpenRe.FindStringSubmatch(line); m != nil {
				delim := m[1]
				lang := strings.ToLower(strings.TrimSpace(m[2]))
				inFence = true
				fenceChar = delim[0]
				fenceLen = len(delim)
				// Skip mermaid/diagram fences; only scan code blocks for file#symbol anchors.
				expectFirstBodyLine = !strings.HasPrefix(lang, "mermaid")
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if len(trimmed) >= fenceLen && isClosingFence(trimmed, fenceChar, fenceLen) {
			inFence = false
			expectFirstBodyLine = false
			continue
		}
		if expectFirstBodyLine {
			if trimmed == "" {
				continue
			}
			expectFirstBodyLine = false
			if ref, ok := parseCodeFenceAnchorLine(line); ok {
				key := ref.File + "#" + ref.Symbol
				if !seen[key] {
					seen[key] = true
					out = append(out, ref)
				}
			}
		}
	}
	return out
}

func isClosingFence(trimmed string, ch byte, minLen int) bool {
	if len(trimmed) < minLen {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != ch {
			return false
		}
	}
	return true
}

func parseCodeFenceAnchorLine(line string) (CodeAnchorRef, bool) {
	m := mdpat.CodeFenceAnchorHeaderRe.FindStringSubmatch(line)
	if m == nil {
		return CodeAnchorRef{}, false
	}
	file := strings.TrimSpace(m[1])
	sym := strings.TrimSpace(m[2])
	if file == "" {
		return CodeAnchorRef{}, false
	}
	ref := CodeAnchorRef{
		File:   file,
		Symbol: sym,
	}
	if m[3] != "" && m[4] != "" {
		s, err1 := strconv.Atoi(m[3])
		e, err2 := strconv.Atoi(m[4])
		if err1 == nil && err2 == nil && s > 0 && e >= s {
			ref.StartLine = s
			ref.EndLine = e
		}
	}
	return ref, true
}

// FormatAnchoredSymbolsFooter renders a compact zero-materialization bridge from tutorial prose to read_code.
func FormatAnchoredSymbolsFooter(markdown string, maxItems int) string {
	anchors := ExtractCodeAnchorsFromMarkdown(markdown)
	if len(anchors) == 0 {
		return ""
	}
	if maxItems <= 0 {
		maxItems = 8
	}
	var b strings.Builder
	b.WriteString("\n\n---\n### 🔗 Anchored Code Symbols (drill down via `read_code`)\n")
	shown := 0
	for _, a := range anchors {
		if a.Symbol == "" {
			continue
		}
		linePart := ""
		if a.StartLine > 0 && a.EndLine >= a.StartLine {
			linePart = fmt.Sprintf(" (L%d-L%d)", a.StartLine, a.EndLine)
		}
		fmt.Fprintf(&b, "- `%s` in `%s`%s\n", a.Symbol, a.File, linePart)
		shown++
		if shown >= maxItems {
			break
		}
	}
	if shown == 0 {
		return ""
	}
	return b.String()
}

func extractGotchaCallouts(markdown string, maxAlerts int) []string {
	if strings.TrimSpace(markdown) == "" || maxAlerts <= 0 {
		return nil
	}
	lines := strings.Split(markdown, "\n")
	var alerts []string
	seen := make(map[string]bool)

	for i := 0; i < len(lines); i++ {
		m := mdpat.MarkdownAlertHeaderRe.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		kind := strings.ToUpper(m[1])
		var parts []string
		if tail := strings.TrimSpace(m[2]); tail != "" {
			parts = append(parts, tail)
		}
		for j := i + 1; j < len(lines); j++ {
			trimmed := strings.TrimSpace(lines[j])
			if !strings.HasPrefix(trimmed, ">") {
				break
			}
			body := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			if body != "" {
				parts = append(parts, body)
			}
			i = j
		}
		if len(parts) == 0 {
			continue
		}
		msg := fmt.Sprintf("[%s] %s", kind, mdpat.TruncateRunes(strings.Join(parts, " "), 220, "..."))
		if !seen[msg] {
			seen[msg] = true
			alerts = append(alerts, msg)
			if len(alerts) >= maxAlerts {
				break
			}
		}
	}
	return alerts
}

// FindSymbolDocGrounding resolves tutorial sections and gotcha callouts that anchor or explain a code symbol.
func (s *readService) FindSymbolDocGrounding(
	ctx context.Context,
	resolved *ResolvedRepo,
	matchedChapterTitle string,
	symFile, symName string,
) *SymbolDocGrounding {
	return s.findSymbolDocGroundingWithCache(ctx, resolved, matchedChapterTitle, symFile, symName, nil)
}

func (s *readService) findSymbolDocGroundingWithCache(
	ctx context.Context,
	resolved *ResolvedRepo,
	matchedChapterTitle string,
	symFile, symName string,
	docChunkCache map[string][]Chunk,
) *SymbolDocGrounding {
	if s == nil || s.store == nil || resolved == nil || len(resolved.Documents) == 0 || strings.TrimSpace(symName) == "" {
		return nil
	}

	// Prioritize the chapter matching this symbol so we inspect at most a few docs in <2ms.
	orderedDocs := prioritizeDocsForSymbol(resolved.Documents, matchedChapterTitle, symFile)
	if len(orderedDocs) > 6 {
		orderedDocs = orderedDocs[:6]
	}

	symLower := strings.ToLower(strings.TrimSpace(symName))
	cleanSymFile := strings.ToLower(strings.Trim(strings.TrimPrefix(symFile, "./"), "/"))

	grounding := &SymbolDocGrounding{}
	seenAddr := make(map[string]bool)
	seenGotcha := make(map[string]bool)

	for _, doc := range orderedDocs {
		var chunks []Chunk
		var err error
		if docChunkCache != nil {
			if cached, ok := docChunkCache[doc.ID]; ok {
				chunks = cached
			} else {
				chunks, err = s.store.ListChunksByDoc(ctx, doc.ID)
				if err == nil {
					docChunkCache[doc.ID] = chunks
				}
			}
		} else {
			chunks, err = s.store.ListChunksByDoc(ctx, doc.ID)
		}
		if err != nil || len(chunks) == 0 {
			continue
		}
		for _, ch := range chunks {
			anchors := ExtractCodeAnchorsFromMarkdown(ch.Content)
			exact := false
			for _, a := range anchors {
				if strings.EqualFold(a.Symbol, symName) {
					if cleanSymFile == "" || strings.HasSuffix(strings.ToLower(a.File), cleanSymFile) || strings.HasSuffix(cleanSymFile, strings.ToLower(a.File)) {
						exact = true
						break
					}
				}
			}
			mentioned := exact || strings.Contains(strings.ToLower(ch.Content), symLower)
			if !mentioned {
				continue
			}

			hp := deref(ch.HeadingPath)
			if hp == "" {
				hp = deref(ch.Heading)
			}
			addr := doc.Path
			if hp != "" {
				addr = buildCleanSectionAddress(doc.Path, hp)
			}
			if !seenAddr[addr] {
				seenAddr[addr] = true
				grounding.Sections = append(grounding.Sections, SymbolDocAnchor{
					DocPath:     doc.Path,
					DocTitle:    doc.Title,
					HeadingPath: hp,
					Address:     addr,
					ExactAnchor: exact,
				})
			}

			for _, alert := range extractGotchaCallouts(ch.Content, 2) {
				if !seenGotcha[alert] && len(grounding.Gotchas) < 3 {
					seenGotcha[alert] = true
					grounding.Gotchas = append(grounding.Gotchas, alert)
				}
			}
		}
		if len(grounding.Sections) >= 4 {
			break
		}
	}

	// Put exact `#Symbol` anchored sections first.
	if len(grounding.Sections) > 1 {
		exactList := make([]SymbolDocAnchor, 0, len(grounding.Sections))
		otherList := make([]SymbolDocAnchor, 0, len(grounding.Sections))
		for _, sec := range grounding.Sections {
			if sec.ExactAnchor {
				exactList = append(exactList, sec)
			} else {
				otherList = append(otherList, sec)
			}
		}
		grounding.Sections = append(exactList, otherList...)
	}
	if len(grounding.Sections) > 3 {
		grounding.Sections = grounding.Sections[:3]
	}

	if len(grounding.Sections) == 0 && len(grounding.Gotchas) == 0 {
		return nil
	}
	return grounding
}

func prioritizeDocsForSymbol(docs []DocMeta, matchedChapterTitle, symFile string) []DocMeta {
	titleLower := strings.ToLower(strings.TrimSpace(matchedChapterTitle))
	var high, rest []DocMeta
	for _, d := range docs {
		if titleLower != "" && (strings.EqualFold(d.Title, matchedChapterTitle) || strings.Contains(strings.ToLower(d.Title), titleLower)) {
			high = append(high, d)
			continue
		}
		rest = append(rest, d)
	}
	return append(high, rest...)
}

func formatSymbolDocGrounding(g *SymbolDocGrounding) string {
	if g == nil || (len(g.Sections) == 0 && len(g.Gotchas) == 0) {
		return ""
	}
	var b strings.Builder
	if len(g.Sections) > 0 {
		b.WriteString("\n### 📖 Grounded Tutorial & Design Sections\n")
		for _, sec := range g.Sections {
			tag := ""
			if sec.ExactAnchor {
				tag = " [exact anchor]"
			}
			fmt.Fprintf(&b, "- `%s`%s\n", sec.Address, tag)
		}
	}
	if len(g.Gotchas) > 0 {
		b.WriteString("\n### ⚠️ Related Gotchas & Invariants\n")
		for _, alert := range g.Gotchas {
			fmt.Fprintf(&b, "- %s\n", alert)
		}
	}
	return b.String()
}
