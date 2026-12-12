package ogis

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/opengits/worker-sidecar/internal/chunker"
	"github.com/opengits/worker-sidecar/internal/mdpat"
)

var (
	ogisTrailingHashRe = regexp.MustCompile(`\s*#+\s*$`)
	ogisHTMLCommentRe  = regexp.MustCompile(`(?s)<!--.*?-->`)

	ogisHTMLTagRe     = regexp.MustCompile(`<[^>]+>`)
	ogisImageRe       = regexp.MustCompile(`(?s)!\[.*?\]\(.*?\)`)
	ogisLinkRe        = regexp.MustCompile(`(?s)\[([^\]]+)\]\([^)]*\)`)
	ogisHeadingPreRe  = regexp.MustCompile("(?m)^[#\\s\\-*>`~]+")
	ogisBoldRe        = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	ogisItalicRe      = regexp.MustCompile(`\*([^*]+)\*`)
	ogisBoldUnderRe   = regexp.MustCompile(`__([^_]+)__`)
	ogisItalicUnderRe = regexp.MustCompile(`(?:^|\s)_([^_]+)_(?:\s|$)`)
	ogisPunctStripRe  = regexp.MustCompile("[|\\\\`~#]")
	docExtRe          = regexp.MustCompile(`(?i)\.(mdx?|markdown|html)$`)
	docDashUnderRe    = regexp.MustCompile(`[-_]`)
	docH1HeadingRe    = regexp.MustCompile(`(?m)^[ \t]{0,3}#\s+(.+)$`)
)

func StripFrontmatter(text string) string {
	clean := strings.TrimLeftFunc(text, unicode.IsSpace)
	if !strings.HasPrefix(clean, "---") {
		return clean
	}
	endIdx := strings.Index(clean[3:], "\n---")
	if endIdx == -1 {
		return clean
	}
	after := clean[3+endIdx+4:]
	after = strings.TrimPrefix(after, "\n")
	return strings.TrimLeftFunc(after, unicode.IsSpace)
}

func stripFrontmatter(text string) string {
	return StripFrontmatter(text)
}

func StripFencedBlocks(text string) string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	lines := strings.Split(normalized, "\n")
	var out []string
	var fenceChar byte
	fenceLen := 0
	openAt := -1
	for i, line := range lines {
		trimmedLine := strings.TrimRight(line, "\r")
		if openAt >= 0 {
			body := strings.TrimLeft(trimmedLine, " \t")
			if len(body) >= fenceLen && body[0] == fenceChar && strings.Trim(body, string(fenceChar)+" \t") == "" {

				out = append(out[:openAt], " ")
				openAt = -1
				fenceChar = 0
				fenceLen = 0
				continue
			}
			out = append(out, lines[i])
			continue
		}
		if m := mdpat.FenceOpenRe.FindStringSubmatch(trimmedLine); len(m) >= 2 {
			openAt = len(out)
			fenceChar = m[1][0]
			fenceLen = len(m[1])
			out = append(out, lines[i])
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func stripFencedBlocks(text string) string {
	return StripFencedBlocks(text)
}

func CleanMarkdownForSnippet(text string) string {
	if text == "" {
		return ""
	}
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	clean := stripFrontmatter(normalized)

	// Strip fenced blocks before HTML comments so "<!--" examples inside code fences stay intact.
	clean = stripFencedBlocks(clean)
	clean = ogisHTMLCommentRe.ReplaceAllString(clean, "")
	clean = mdpat.StripInlineCode(clean)
	clean = ogisHTMLTagRe.ReplaceAllString(clean, " ")
	clean = ogisImageRe.ReplaceAllString(clean, " ")
	clean = ogisLinkRe.ReplaceAllString(clean, "$1")
	clean = ogisHeadingPreRe.ReplaceAllString(clean, " ")
	clean = ogisBoldRe.ReplaceAllString(clean, "$1")
	clean = ogisItalicRe.ReplaceAllString(clean, "$1")
	clean = ogisBoldUnderRe.ReplaceAllString(clean, "$1")
	clean = ogisItalicUnderRe.ReplaceAllString(clean, " $1 ")
	clean = ogisPunctStripRe.ReplaceAllString(clean, " ")
	return strings.Join(strings.Fields(clean), " ")
}

func cleanMarkdownForSnippet(text string) string {
	return CleanMarkdownForSnippet(text)
}

func ExtractContextSnippet(text string, query string, maxLen int) string {
	if text == "" {
		return ""
	}
	cleanText := cleanMarkdownForSnippet(text)
	if cleanText == "" {
		return ""
	}

	runes := []rune(cleanText)
	q := strings.ToLower(strings.TrimSpace(query))
	qRunes := []rune(q)

	if len(qRunes) == 0 {
		end := maxLen
		if end > len(runes) {
			end = len(runes)
		}
		startSnippet := strings.TrimSpace(string(runes[:end]))
		if len([]rune(startSnippet)) < len(runes) {
			return startSnippet + "..."
		}
		return startSnippet
	}

	cleanLower := []rune(strings.ToLower(cleanText))
	matchIndex := -1
	if len(cleanLower) >= len(qRunes) {
		for i := 0; i <= len(cleanLower)-len(qRunes); i++ {
			match := true
			for j := 0; j < len(qRunes); j++ {
				if cleanLower[i+j] != qRunes[j] {
					match = false
					break
				}
			}
			if match {
				matchIndex = i
				break
			}
		}
	}

	if matchIndex == -1 {
		end := maxLen
		if end > len(runes) {
			end = len(runes)
		}
		startSnippet := strings.TrimSpace(string(runes[:end]))
		if len([]rune(startSnippet)) < len(runes) {
			return startSnippet + "..."
		}
		return startSnippet
	}

	leadChars := 28
	start := matchIndex - leadChars
	if start < 0 {
		start = 0
	}
	if start > 0 {
		prevSpace := -1
		for i := start; i >= 0; i-- {
			if runes[i] == ' ' {
				prevSpace = i
				break
			}
		}
		if prevSpace != -1 && start-prevSpace <= 10 {
			start = prevSpace + 1
		}
	}
	end := start + maxLen
	if end > len(runes) {
		end = len(runes)
	}

	snippet := strings.TrimSpace(string(runes[start:end]))
	if start > 0 {
		snippet = "..." + snippet
	}
	if end < len(runes) {
		snippet = snippet + "..."
	}

	return snippet
}

func ResolveDocTitle(title, path, content string) string {
	t := strings.TrimSpace(title)
	if t != "" && strings.ToLower(t) != "untitled" {
		clean := chunker.CleanMarkdownHeading(t)
		if clean != "" {
			return clean
		}
		return t
	}
	if content != "" {
		normalized := strings.ReplaceAll(content, "\r\n", "\n")
		normalized = strings.ReplaceAll(normalized, "\r", "\n")
		nonCode := stripFrontmatter(normalized)
		nonCode = stripFencedBlocks(nonCode)
		nonCode = mdpat.InlineFenceSpanRe.ReplaceAllString(nonCode, "")
		if title := extractH1Title(nonCode); title != "" {
			return title
		}
	}
	if path != "" {
		cleanPath := strings.TrimRight(path, "/")
		parts := strings.Split(cleanPath, "/")
		basename := parts[len(parts)-1]
		if basename == "" {
			basename = path
		}
		cleanName := docExtRe.ReplaceAllString(basename, "")
		cleanName = docDashUnderRe.ReplaceAllString(cleanName, " ")
		if cleanName != "" {
			runes := []rune(cleanName)
			return string(unicode.ToUpper(runes[0])) + string(runes[1:])
		}
	}
	return "未命名文档"
}

func extractContextSnippetNoQuery(text string, maxLen int) string {
	return ExtractContextSnippet(text, "", maxLen)
}

func CleanSnippetForIndex(content string) string {
	return extractContextSnippetNoQuery(content, 160)
}

func cleanSnippetForIndex(content string) string {
	return CleanSnippetForIndex(content)
}

// HasGotchaMetadataSignal reports whether title, path, or heading metadata expresses a gotcha/breaking signal.
func HasGotchaMetadataSignal(parts ...string) bool {
	return mdpat.HasGotchaTextSignal(parts...)
}

func scanGotchaSignals(content string) (admonMarker string, gotchaHeading string) {
	if content == "" {
		return "", ""
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	scan := mdpat.ScanGotchaSignals(stripFrontmatter(normalized))
	admonMarker = scan.AdmonitionMarker
	if scan.GotchaHeading != "" {
		gotchaHeading = chunker.CleanMarkdownHeading(scan.GotchaHeading)
		if gotchaHeading == "" {
			gotchaHeading = scan.GotchaHeading
		}
	}
	return admonMarker, gotchaHeading
}

// IsGotchaChunk verifies that a chunk carries a real gotcha signal outside fenced code blocks.
func IsGotchaChunk(title, path, heading, headingPath, content string) bool {
	if HasGotchaMetadataSignal(title, path, heading, headingPath) {
		return true
	}
	admon, gotchaHeading := scanGotchaSignals(content)
	return admon != "" || gotchaHeading != ""
}

// ExtractGotchaSnippet centers a snippet (~320 runes by default) on the first non-fenced warning/caution admonition.
func ExtractGotchaSnippet(content, fallbackQuery string, maxRunes int) string {
	if content == "" {
		return ""
	}
	if maxRunes <= 0 {
		maxRunes = 320
	}
	admonMarker, gotchaHeading := scanGotchaSignals(content)
	if admonMarker != "" {
		cleanText := cleanMarkdownForSnippet(content)
		if cleanText != "" {
			runes := []rune(cleanText)
			if len(runes) <= maxRunes {
				return cleanText
			}
			lowerRunes := []rune(strings.ToLower(cleanText))
			markerRunes := []rune(admonMarker)
			matchIdx := indexRuneSlice(lowerRunes, markerRunes)
			if matchIdx >= 0 {
				leadRunes := 32
				if maxRunes < 120 {
					leadRunes = maxRunes / 4
				}
				start := matchIdx - leadRunes
				if start < 0 {
					start = 0
				}
				if start+maxRunes > len(runes) {
					start = max(0, len(runes)-maxRunes)
				}
				if start > 0 {
					for i := start; i >= 0 && start-i <= 10; i-- {
						if runes[i] == ' ' {
							start = i + 1
							break
						}
					}
				}
				end := start + maxRunes
				if end > len(runes) {
					end = len(runes)
				}
				snippet := strings.TrimSpace(string(runes[start:end]))
				if start > 0 {
					snippet = "..." + snippet
				}
				if end < len(runes) {
					snippet += "..."
				}
				return snippet
			}
		}
	}

	if strings.TrimSpace(fallbackQuery) != "" {
		cleanText := cleanMarkdownForSnippet(content)
		if cleanText != "" && indexRuneSlice([]rune(strings.ToLower(cleanText)), []rune(strings.ToLower(strings.TrimSpace(fallbackQuery)))) >= 0 {
			return ExtractContextSnippet(content, fallbackQuery, maxRunes)
		}
	}
	if gotchaHeading != "" {
		return ExtractContextSnippet(content, gotchaHeading, maxRunes)
	}
	return ExtractContextSnippet(content, fallbackQuery, maxRunes)
}

func indexRuneSlice(haystack, needle []rune) int {
	if len(needle) == 0 || len(haystack) < len(needle) {
		return -1
	}
	for i := 0; i <= len(haystack)-len(needle); i++ {
		match := true
		for j := 0; j < len(needle); j++ {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func extractH1Title(nonCode string) string {
	m := docH1HeadingRe.FindStringSubmatch(nonCode)
	if m == nil {
		return ""
	}
	cand := strings.TrimSpace(m[1])
	if cand == "" || strings.ToLower(cand) == "untitled" {
		return ""
	}
	rawTitle := ogisTrailingHashRe.ReplaceAllString(cand, "")
	return chunker.CleanMarkdownHeading(rawTitle)
}
