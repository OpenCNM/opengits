package transcription

import (
	"fmt"
	"strings"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdpat"
)

func normalizeArchiveLines(raw string) []string {
	trimmed := strings.TrimRight(strings.ReplaceAll(raw, "\r\n", "\n"), "\r\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

// Stamps verified AST/archive (Lstart-Lend) line ranges onto resolved source code fence headers
// so both path#Symbol blocks and verbatim source excerpts carry clickable line coordinates.
func stampFenceLineAnchors(
	mdxContent string,
	index cognitive.GroundingIndex,
	readFile func(cleanPath string) (string, bool),
) string {
	if strings.TrimSpace(mdxContent) == "" {
		return mdxContent
	}
	blocks := armor.EnumerateFencedBlocks(mdxContent)
	if len(blocks) == 0 {
		return mdxContent
	}

	fileLinesCache := make(map[string][]string)
	loadLines := func(cleanPath string) ([]string, bool) {
		if lines, ok := fileLinesCache[cleanPath]; ok {
			return lines, len(lines) > 0
		}
		if readFile == nil {
			return nil, false
		}
		raw, ok := readFile(cleanPath)
		if !ok || strings.TrimSpace(raw) == "" {
			fileLinesCache[cleanPath] = nil
			return nil, false
		}
		lines := normalizeArchiveLines(raw)
		fileLinesCache[cleanPath] = lines
		return lines, len(lines) > 0
	}

	headerUpdates := make(map[int]string)
	for _, b := range blocks {
		if armor.IsDiagramFenceLang(b.Lang) || !armor.IsResolvedFenceHeader(b.FirstLine) {
			continue
		}
		if armor.HasLineRangeFenceAnchor(b.FirstLine) {
			continue
		}

		// Case 1: path#Symbol -> stamp exact AST declaration line range only when archive body (if readable) matches.
		if claim, ok := resolvedFenceClaim(b.FirstLine); ok {
			filePath, sym, hasHash := strings.Cut(claim, "#")
			if hasHash && filePath != "" && sym != "" {
				if start, end, found := lookupSymbolRange(index, filePath, sym); found {
					if srcLines, hasSrc := loadLines(filePath); hasSrc {
						if matched, _ := verifyFenceBodyMatchesArchive(srcLines, stripFenceFromBlock(b), start, end); !matched {
							continue
						}
					}
					headerUpdates[b.Index] = fmt.Sprintf("%s (L%d-L%d)", strings.TrimRight(b.FirstLine, " \t"), start, end)
					continue
				}
			}
		}

		// Case 2: bare // path -> locate verbatim code lines in archive file to stamp verified (Lstart-Lend).
		cleanPath := extractResolvedFencePath(b.FirstLine)
		if cleanPath == "" {
			continue
		}
		srcLines, ok := loadLines(cleanPath)
		if !ok {
			continue
		}
		if start, end, matched := locateCodeExcerptLines(srcLines, stripFenceFromBlock(b)); matched {
			headerUpdates[b.Index] = fmt.Sprintf("%s (L%d-L%d)", strings.TrimRight(b.FirstLine, " \t"), start, end)
		}
	}

	if len(headerUpdates) == 0 {
		return mdxContent
	}
	return replaceFencedBlockFirstLines(mdxContent, headerUpdates)
}

const docCommentLookbackLines = 5

type excerptLine struct {
	text       string
	foldPrefix string
	isComment  bool
}

func isHydratorOmissionLine(trim string) bool {
	return strings.HasPrefix(trim, "// ...") ||
		strings.HasPrefix(trim, "# ...") ||
		strings.HasPrefix(trim, "-- ...") ||
		strings.HasPrefix(trim, "<!-- ...") ||
		strings.HasPrefix(trim, "/* ...") ||
		strings.HasPrefix(trim, "... [")
}

func isOptionalClosingDelimLine(trim string) bool {
	switch trim {
	case "}", "})", ")", "]", ");", "};", "},":
		return true
	}
	return false
}

func isCommentLinePrefix(trim string) bool {
	return strings.HasPrefix(trim, "//") ||
		strings.HasPrefix(trim, "#") ||
		strings.HasPrefix(trim, "*") ||
		strings.HasPrefix(trim, "/*")
}

func archiveLineMatchesExcerpt(srcLine string, sub excerptLine) bool {
	srcTrim := strings.TrimSpace(srcLine)
	if sub.foldPrefix != "" {
		return strings.HasPrefix(srcTrim, sub.foldPrefix)
	}
	return srcTrim == sub.text
}

// verifyFenceBodyMatchesArchive checks line bounds (when reqStart/reqEnd != 0) and verifies
// every substantive non-omission line in body matches srcLines in sequential order.
func verifyFenceBodyMatchesArchive(srcLines []string, body string, reqStart, reqEnd int) (bool, string) {
	if len(srcLines) == 0 {
		return false, "archive source file is empty"
	}
	if reqStart != 0 || reqEnd != 0 {
		if reqStart < 1 || reqEnd < reqStart || reqEnd > len(srcLines) {
			return false, fmt.Sprintf("line range (L%d-L%d) outside archive bounds [1, %d]", reqStart, reqEnd, len(srcLines))
		}
	}

	var subLines []excerptLine
	for _, raw := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(raw)
		if trim == "" || isHydratorOmissionLine(trim) || isOptionalClosingDelimLine(trim) {
			continue
		}
		var foldPrefix string
		if strings.HasSuffix(trim, " { ... }") {
			foldPrefix = strings.TrimSpace(strings.TrimSuffix(trim, " { ... }"))
		} else if strings.HasSuffix(trim, ": ...") {
			foldPrefix = strings.TrimSpace(strings.TrimSuffix(trim, " ..."))
		}
		subLines = append(subLines, excerptLine{
			text:       trim,
			foldPrefix: foldPrefix,
			isComment:  isCommentLinePrefix(trim),
		})
	}
	if len(subLines) == 0 {
		return false, "code block contains no verifiable source lines matching archive"
	}

	windowStart, windowEnd := 1, len(srcLines)
	if reqStart > 0 && reqEnd >= reqStart {
		windowStart, windowEnd = reqStart, reqEnd
	}

	firstStart := windowStart
	if reqStart > 1 && subLines[0].isComment {
		firstStart = max(1, reqStart-docCommentLookbackLines)
	}

	for pos := firstStart; pos <= windowEnd; pos++ {
		if !archiveLineMatchesExcerpt(srcLines[pos-1], subLines[0]) {
			continue
		}
		cursor := pos
		allMatched := true
		seenNonComment := !subLines[0].isComment
		for _, sub := range subLines[1:] {
			if !seenNonComment && !sub.isComment {
				seenNonComment = true
				if reqStart > 0 && cursor < reqStart-1 {
					cursor = reqStart - 1
				}
			}
			foundAt := 0
			searchFrom := cursor + 1
			if reqStart > 0 && !sub.isComment && searchFrom < reqStart {
				searchFrom = reqStart
			}
			for ln := searchFrom; ln <= windowEnd; ln++ {
				if archiveLineMatchesExcerpt(srcLines[ln-1], sub) {
					foundAt = ln
					break
				}
			}
			if foundAt == 0 {
				allMatched = false
				break
			}
			cursor = foundAt
		}
		if allMatched && (reqStart == 0 || seenNonComment || pos >= reqStart) {
			return true, ""
		}
	}

	if reqStart > 0 {
		return false, fmt.Sprintf("code block body does not match archive lines L%d-L%d", reqStart, reqEnd)
	}
	return false, "code block body does not match archive source"
}

func replaceFencedBlockFirstLines(mdxContent string, headerUpdates map[int]string) string {
	regions := armor.SplitFencedRegions(mdxContent)
	if len(regions) == 0 {
		return mdxContent
	}
	var sb strings.Builder
	sb.Grow(len(mdxContent) + len(headerUpdates)*16)
	blockIdx := 0
	for _, reg := range regions {
		if !reg.IsFence {
			sb.WriteString(reg.Text)
			continue
		}
		blockIdx++
		if newHeader, ok := headerUpdates[blockIdx]; ok {
			if nl := strings.IndexByte(reg.Text, '\n'); nl >= 0 {
				sb.WriteString(newHeader)
				sb.WriteString(reg.Text[nl:])
				continue
			}
			sb.WriteString(newHeader)
			continue
		}
		sb.WriteString(reg.Text)
	}
	return sb.String()
}

func extractResolvedFencePath(firstLine string) string {
	t := strings.TrimSpace(firstLine)
	if len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return ""
	}
	fenceLen := 0
	for fenceLen < len(t) && t[fenceLen] == t[0] {
		fenceLen++
	}
	rest := t[fenceLen:]
	langEnd := 0
	for langEnd < len(rest) {
		ch := rest[langEnd]
		if ch == ' ' || ch == '\t' || ch == '/' || ch == '#' || ch == '-' || ch == '[' {
			break
		}
		langEnd++
	}
	if langEnd >= len(rest) {
		return ""
	}
	rem := strings.TrimSpace(rest[langEnd:])
	for _, pref := range []string{"//", "--", "#"} {
		if strings.HasPrefix(rem, pref) {
			rem = strings.TrimSpace(rem[len(pref):])
			break
		}
	}
	fields := strings.Fields(rem)
	if len(fields) == 0 {
		return ""
	}
	clean, _ := mdpat.SplitPathAnchor(fields[0])
	if clean == "" {
		clean = fields[0]
	}
	return strings.TrimPrefix(clean, "/")
}

// Locates a code excerpt's 1-based [start, end] span in srcLines using substantive anchor lines.
// Requires at least two matched anchor lines (or one unique >=16-rune line) to avoid false line matches on braces.
func locateCodeExcerptLines(srcLines []string, body string) (int, int, bool) {
	if len(srcLines) == 0 || strings.TrimSpace(body) == "" {
		return 0, 0, false
	}

	var anchors []string
	for _, raw := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(raw)
		if trim == "" || strings.HasPrefix(trim, "// ...") || strings.HasPrefix(trim, "# ...") || strings.HasPrefix(trim, "/* ...") {
			continue
		}
		if len(trim) < 8 || trim == "{" || trim == "}" || trim == ");" || trim == "};" {
			continue
		}
		anchors = append(anchors, trim)
	}
	if len(anchors) == 0 {
		return 0, 0, false
	}

	firstAnchor := anchors[0]
	lastAnchor := anchors[len(anchors)-1]

	var firstHits []int
	for i, line := range srcLines {
		if strings.TrimSpace(line) == firstAnchor {
			firstHits = append(firstHits, i+1)
		}
	}
	if len(firstHits) == 0 {
		return 0, 0, false
	}

	if len(anchors) == 1 {
		if len(firstHits) == 1 && len(firstAnchor) >= 16 {
			return firstHits[0], firstHits[0], true
		}
		return 0, 0, false
	}

	const maxExcerptSpanLines = 220
	bestStart, bestEnd := 0, 0
	bestMatches := 0
	for _, startLine := range firstHits {
		maxEnd := min(len(srcLines), startLine+maxExcerptSpanLines)
		endLine := 0
		for ln := startLine + 1; ln <= maxEnd; ln++ {
			if strings.TrimSpace(srcLines[ln-1]) == lastAnchor {
				endLine = ln
				break
			}
		}
		if endLine == 0 {
			continue
		}
		// Verify ordered subsequence match of interior anchors inside [startLine, endLine].
		cursor := startLine
		matched := 1
		for _, anc := range anchors[1:] {
			for ln := cursor + 1; ln <= endLine; ln++ {
				if strings.TrimSpace(srcLines[ln-1]) == anc {
					matched++
					cursor = ln
					break
				}
			}
		}
		if matched >= 2 && matched*2 >= len(anchors) && matched > bestMatches {
			bestMatches = matched
			bestStart = startLine
			bestEnd = endLine
		}
	}
	if bestStart > 0 && bestEnd >= bestStart {
		return bestStart, bestEnd, true
	}
	return 0, 0, false
}
