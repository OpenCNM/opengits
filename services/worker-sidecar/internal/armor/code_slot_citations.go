package armor

import (
	"strconv"
	"strings"

	"github.com/opengits/worker-sidecar/internal/mdpat"
)

// ResolvedFenceHeader holds parsed path, optional symbol, and optional line-range bounds from a code fence opening line.
type ResolvedFenceHeader struct {
	Lang           string
	Path           string
	Symbol         string
	StartLine      int
	EndLine        int
	HasLineRange   bool
	ValidLineRange bool
}

// ParseLooseLineRange parses line specs like "10", "L10", "L10-L20", "10:20", or invalid forms like "L0" / "L20-L10".
// matched=true indicates the input structurally represents a line-range token; valid=true iff 1 <= start <= end.
func ParseLooseLineRange(raw string) (startLine, endLine int, valid, matched bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, 0, false, false
	}
	norm := strings.ReplaceAll(s, ":", "-")
	parts := strings.Split(norm, "-")
	if len(parts) > 2 {
		return 0, 0, false, false
	}
	stripL := func(part string) (string, bool) {
		p := strings.TrimSpace(part)
		hadL := strings.HasPrefix(p, "L") || strings.HasPrefix(p, "l")
		if hadL {
			p = p[1:]
		}
		if p == "" {
			return "", false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return "", false
			}
		}
		return p, true
	}
	p1, ok1 := stripL(parts[0])
	if !ok1 {
		return 0, 0, false, false
	}
	n1, err1 := strconv.Atoi(p1)
	if len(parts) == 1 {
		if err1 != nil {
			return -1, -1, false, true
		}
		return n1, n1, n1 >= 1, true
	}
	p2, ok2 := stripL(parts[1])
	if !ok2 {
		return 0, 0, false, false
	}
	n2, err2 := strconv.Atoi(p2)
	if err1 != nil || err2 != nil {
		return -1, -1, false, true
	}
	return n1, n2, n1 >= 1 && n2 >= n1, true
}

func isLineTokenParenOrBare(tok string) (startLine, endLine int, valid, matched bool) {
	if len(tok) < 3 || tok[0] != '(' || tok[len(tok)-1] != ')' {
		return 0, 0, false, false
	}
	return ParseLooseLineRange(tok[1 : len(tok)-1])
}

func splitFenceOpeningLine(firstLine string) (lang, rem string, ok bool) {
	t := strings.TrimSpace(firstLine)
	if len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return "", "", false
	}
	fenceLen := 0
	for fenceLen < len(t) && t[fenceLen] == t[0] {
		fenceLen++
	}
	if fenceLen < 3 {
		return "", "", false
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
		return "", "", false
	}
	return strings.TrimSpace(rest[:langEnd]), strings.TrimSpace(rest[langEnd:]), true
}

// ParseResolvedFenceHeader parses path-headed code fences (excluding diagram fences, slot handles, URLs, and non-file headers).
func ParseResolvedFenceHeader(firstLine string) (ResolvedFenceHeader, bool) {
	lang, rem, ok := splitFenceOpeningLine(firstLine)
	if !ok || IsDiagramFenceLang(lang) {
		return ResolvedFenceHeader{}, false
	}
	if strings.HasPrefix(rem, "[") {
		return ResolvedFenceHeader{}, false
	}
	hasCommentPrefix := false
	for _, pref := range []string{"//", "--", "#"} {
		if strings.HasPrefix(rem, pref) {
			hasCommentPrefix = true
			rem = strings.TrimSpace(rem[len(pref):])
			break
		}
	}
	if !hasCommentPrefix || rem == "" {
		return ResolvedFenceHeader{}, false
	}
	fields := strings.Fields(rem)
	if len(fields) == 0 {
		return ResolvedFenceHeader{}, false
	}
	origPathToken := fields[0]
	if strings.HasPrefix(origPathToken, "[") || strings.Contains(origPathToken, "://") {
		return ResolvedFenceHeader{}, false
	}
	pathToken := origPathToken
	out := ResolvedFenceHeader{Lang: lang}
	if hash := strings.IndexByte(pathToken, '#'); hash >= 0 {
		anchorPart := pathToken[hash+1:]
		pathToken = pathToken[:hash]
		if anchorPart != "" {
			if st, en, valid, matched := ParseLooseLineRange(anchorPart); matched {
				out.StartLine = st
				out.EndLine = en
				out.HasLineRange = true
				out.ValidLineRange = valid
			} else {
				out.Symbol = anchorPart
			}
		}
	}
	if !out.HasLineRange && out.Symbol == "" {
		if colon := strings.LastIndexByte(pathToken, ':'); colon > 0 {
			if st, en, valid, matched := ParseLooseLineRange(pathToken[colon+1:]); matched {
				pathToken = pathToken[:colon]
				out.StartLine = st
				out.EndLine = en
				out.HasLineRange = true
				out.ValidLineRange = valid
			}
		}
	}
	if !isPathLikeToken(pathToken) {
		return ResolvedFenceHeader{}, false
	}
	cleanPath, _ := mdpat.SplitPathAnchor(pathToken)
	if cleanPath == "" {
		return ResolvedFenceHeader{}, false
	}
	out.Path = cleanPath

	// Extract an optional parenthesized "(Lstart-Lend)" or "(Lstart - Lend)" immediately after the path token, ignoring trailing commentary.
	if !out.HasLineRange && strings.HasPrefix(rem, origPathToken) {
		afterPath := strings.TrimSpace(rem[len(origPathToken):])
		if strings.HasPrefix(afterPath, "(") {
			if closeParen := strings.IndexByte(afterPath, ')'); closeParen > 1 {
				if st, en, valid, matched := ParseLooseLineRange(afterPath[1:closeParen]); matched {
					out.StartLine = st
					out.EndLine = en
					out.HasLineRange = true
					out.ValidLineRange = valid
				}
			}
		}
	}
	return out, true
}

func hasAlphaFileExtension(token string) bool {
	lastDot := strings.LastIndexByte(token, '.')
	if lastDot <= 0 || lastDot == len(token)-1 {
		return false
	}
	ext := token[lastDot+1:]
	if len(ext) > 10 {
		return false
	}
	hasLetter := false
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit {
			return false
		}
		if isLetter {
			hasLetter = true
		}
	}
	return hasLetter
}

func isSymbolIdentToken(tok string) bool {
	if tok == "" {
		return false
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '$'
		if !ok {
			return false
		}
	}
	return (tok[0] < '0' || tok[0] > '9')
}

// ProseCodeCitation represents a verified file, symbol, or line citation found in prose or <CodeAnchor>.
type ProseCodeCitation struct {
	File           string
	Symbol         string
	StartLine      int
	EndLine        int
	HasLineRange   bool
	ValidLineRange bool
	Raw            string
	InvalidLines   bool
}

// ParseCodeLinkTarget parses href payloads such as "code:path/to/file.go:L10-L20" or "#code:path#Sym".
func ParseCodeLinkTarget(href string) (ProseCodeCitation, bool) {
	s := strings.TrimSpace(href)
	s = strings.TrimPrefix(s, "#")
	if len(s) < 5 || !strings.EqualFold(s[:5], "code:") {
		return ProseCodeCitation{}, false
	}
	body := strings.TrimSpace(s[5:])
	if body == "" {
		return ProseCodeCitation{}, false
	}

	out := ProseCodeCitation{Raw: href}
	if hash := strings.IndexByte(body, '#'); hash >= 0 {
		filePart := strings.TrimSpace(body[:hash])
		anchorPart := strings.TrimSpace(body[hash+1:])
		out.File = normalizeCitedPath(filePart)
		if anchorPart != "" {
			if st, en, valid, matched := ParseLooseLineRange(anchorPart); matched {
				out.StartLine = st
				out.EndLine = en
				out.HasLineRange = true
				out.ValidLineRange = valid
			} else if isSymbolIdentToken(anchorPart) {
				out.Symbol = anchorPart
			}
		}
		return out, out.File != ""
	}

	if colon := strings.LastIndexByte(body, ':'); colon > 0 {
		tail := strings.TrimSpace(body[colon+1:])
		if st, en, valid, matched := ParseLooseLineRange(tail); matched {
			out.File = normalizeCitedPath(body[:colon])
			out.StartLine = st
			out.EndLine = en
			out.HasLineRange = true
			out.ValidLineRange = valid
			return out, out.File != ""
		}
	}

	out.File = normalizeCitedPath(body)
	return out, out.File != ""
}

// ParseInlineCodeRef parses backtick spans like `file.go#Sym`, `file.go#L10-L20`, or `file.go (L10-L20)`.
func ParseInlineCodeRef(span string) (ProseCodeCitation, bool) {
	s := strings.TrimSpace(span)
	if s == "" || strings.ContainsAny(s, "\r\n\t") || strings.Contains(s, "://") {
		return ProseCodeCitation{}, false
	}
	if strings.HasPrefix(s, "#") || strings.HasPrefix(s, "[") {
		return ProseCodeCitation{}, false
	}

	out := ProseCodeCitation{Raw: span}
	if strings.HasSuffix(s, ")") {
		if open := strings.LastIndexByte(s, '('); open > 0 {
			inner := s[open+1 : len(s)-1]
			if st, en, valid, matched := ParseLooseLineRange(inner); matched {
				s = strings.TrimSpace(s[:open])
				out.StartLine = st
				out.EndLine = en
				out.HasLineRange = true
				out.ValidLineRange = valid
			}
		}
	}

	if strings.ContainsAny(s, " \t") {
		return ProseCodeCitation{}, false
	}

	if hash := strings.IndexByte(s, '#'); hash >= 0 {
		filePart := s[:hash]
		anchorPart := s[hash+1:]
		if filePart == "" || anchorPart == "" || !hasAlphaFileExtension(filePart) {
			return ProseCodeCitation{}, false
		}
		out.File = normalizeCitedPath(filePart)
		if st, en, valid, matched := ParseLooseLineRange(anchorPart); matched && !out.HasLineRange {
			out.StartLine = st
			out.EndLine = en
			out.HasLineRange = true
			out.ValidLineRange = valid
			return out, out.File != ""
		}
		if isSymbolIdentToken(anchorPart) {
			out.Symbol = anchorPart
			return out, out.File != ""
		}
		return ProseCodeCitation{}, false
	}

	if out.HasLineRange && hasAlphaFileExtension(s) {
		out.File = normalizeCitedPath(s)
		return out, out.File != ""
	}
	return ProseCodeCitation{}, false
}

func normalizeCitedPath(raw string) string {
	p := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	for strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "./")
	}
	return strings.TrimLeft(p, "/")
}

// ExtractProseCodeCitations extracts inline `code:` links, backtick `file#Sym` / `file (Lx-Ly)` refs, and <CodeAnchor> attributes outside fenced blocks.
func ExtractProseCodeCitations(mdxContent string) []ProseCodeCitation {
	if strings.TrimSpace(mdxContent) == "" {
		return nil
	}
	var out []ProseCodeCitation
	for _, reg := range SplitFencedRegions(mdxContent) {
		if reg.IsFence || reg.Text == "" {
			continue
		}
		prose := reg.Text
		n := len(prose)
		for i := 0; i < n; {
			if prose[i] == '`' && !isEscapedAt(prose, i) {
				end, closed := ScanInlineCodeSpanEnd(prose, i, n)
				if closed {
					inner := strings.Trim(prose[i:end], "`")
					if c, ok := ParseInlineCodeRef(inner); ok {
						out = append(out, c)
					}
				}
				i = end
				continue
			}
			if prose[i] == '<' {
				if end, handled := ScanHTMLCommentEnd(prose, i, n); handled {
					i = end
					continue
				}
				if tag, ok := ScanProseTag(prose, i, n); ok {
					if !tag.Closing && (tag.Name == "codeanchor" || tag.Name == "code-anchor") {
						out = append(out, citationFromCodeAnchor(prose, tag, i)...)
					}
					i = tag.End
					continue
				}
			}
			if prose[i] == '[' {
				if c, _, ok := scanMarkdownCodeLink(prose, i, n); ok {
					out = append(out, c)
					i++
					continue
				}
			}
			i++
		}
	}
	return out
}

func citationFromCodeAnchor(prose string, tag ProseTag, start int) []ProseCodeCitation {
	anchor := readCodeAnchorTag(prose, tag, start)
	var base ProseCodeCitation
	base.Raw = anchor.Raw
	if anchor.Href != "" {
		if c, ok := ParseCodeLinkTarget(anchor.Href); ok {
			base = c
			base.Raw = anchor.Raw
		}
	}
	chosenPath := anchor.File
	if chosenPath == "" {
		chosenPath = anchor.Path
	}
	if chosenPath != "" {
		base.File = normalizeCitedPath(chosenPath)
	}
	if anchor.Symbol != "" {
		base.Symbol = anchor.Symbol
	}
	if anchor.Lines != "" {
		st, en, valid, matched := ParseLooseLineRange(anchor.Lines)
		base.HasLineRange = true
		if matched {
			base.StartLine = st
			base.EndLine = en
			base.ValidLineRange = valid
		} else {
			base.ValidLineRange = false
			base.InvalidLines = true
		}
	}
	if base.File == "" && base.Symbol == "" && !base.HasLineRange {
		return nil
	}
	return []ProseCodeCitation{base}
}

func scanMarkdownCodeLink(prose string, i, limit int) (ProseCodeCitation, int, bool) {
	closeBracket := -1
	for j := i + 1; j < limit; j++ {
		if prose[j] == '\n' || prose[j] == '[' {
			return ProseCodeCitation{}, 0, false
		}
		if prose[j] == ']' {
			closeBracket = j
			break
		}
	}
	if closeBracket < 0 || closeBracket+1 >= limit || prose[closeBracket+1] != '(' {
		return ProseCodeCitation{}, 0, false
	}
	closeParen := -1
	for j := closeBracket + 2; j < limit; j++ {
		if prose[j] == '\n' || prose[j] == ' ' || prose[j] == '\t' {
			return ProseCodeCitation{}, 0, false
		}
		if prose[j] == ')' {
			closeParen = j
			break
		}
	}
	if closeParen < 0 {
		return ProseCodeCitation{}, 0, false
	}
	href := prose[closeBracket+2 : closeParen]
	c, ok := ParseCodeLinkTarget(href)
	if !ok {
		return ProseCodeCitation{}, 0, false
	}
	c.Raw = prose[i : closeParen+1]
	return c, closeParen + 1, true
}
