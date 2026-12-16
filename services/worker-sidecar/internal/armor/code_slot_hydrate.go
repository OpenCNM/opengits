package armor

import (
	"strconv"
	"strings"

	"github.com/opengits/worker-sidecar/internal/mdpat"
)

func HydrateCodeSlotsAndSnap(mdxContent string, files []ArmorFileRef, resolver CodeSlotResolver) string {
	return HydrateCodeSlotsAndSnapWithOptions(mdxContent, files, resolver, HydrateOptions{})
}

func HydrateCodeSlotsAndSnapWithOptions(mdxContent string, files []ArmorFileRef, resolver CodeSlotResolver, opts HydrateOptions) string {
	if mdxContent == "" || len(files) == 0 {
		return mdxContent
	}

	maxLines := opts.MaxLines
	if maxLines <= 0 {
		maxLines = 40
	}

	parts := armorSplitByFence(mdxContent)
	hydratedBareDocFiles := make(map[int]bool)
	var hydratedSpans []hydratedSpanRecord
	for i := 1; i < len(parts); i += 2 {
		codeBlock := parts[i]
		if codeBlock == "" {
			continue
		}

		newlineIdx := strings.Index(codeBlock, "\n")
		if newlineIdx < 0 {
			continue
		}
		firstLine := codeBlock[:newlineIdx]
		bodyWithClose := codeBlock[newlineIdx+1:]

		header, ok := ParseCodeSlotHeader(firstLine)
		if !ok {
			if synthesized, synthOk := parseBodyCodeSlotHint(firstLine, bodyWithClose, files); synthOk {
				if synthHeader, synthHeaderOk := ParseCodeSlotHeader(synthesized); synthHeaderOk {
					header, ok = synthHeader, true
					firstLine = synthesized
				}
			}
		}
		if !ok || header.FileIndex < 1 || header.FileIndex > len(files) {
			continue
		}

		fileRef := files[header.FileIndex-1]
		relPath := fileRef.Path

		fenceChar := byte('`')
		trimmedFirst := strings.TrimSpace(firstLine)
		if strings.HasPrefix(trimmedFirst, "~") {
			fenceChar = '~'
		}
		initialCount := 0
		for initialCount < len(trimmedFirst) && trimmedFirst[initialCount] == fenceChar {
			initialCount++
		}
		if initialCount < 3 {
			initialCount = 3
		}

		isDocTarget := DetectSourceLanguage(relPath) == "markdown"
		isBareWholeFile := header.Symbol == "" && header.StartLine == 0 && header.EndLine == 0
		hasBody := hasRealCodeBody(bodyWithClose)

		// Protects authored protocol examples from bare .md overwrites; strips only the misleading handle.
		if isDocTarget && isBareWholeFile && hasBody && !isDocOrTextLang(header.RawLang) {
			cleanHeader := stripHandleKeepLangFenceHeader(fenceChar, initialCount, header.RawLang)
			parts[i] = cleanHeader + "\n" + bodyWithClose
			continue
		}

		// Hydrates bare whole-.md handles at most once per chapter to prevent duplicate content flooding.
		if isDocTarget && isBareWholeFile && hydratedBareDocFiles[header.FileIndex] {
			if hasBody {
				cleanHeader := stripHandleKeepLangFenceHeader(fenceChar, initialCount, header.RawLang)
				parts[i] = cleanHeader + "\n" + bodyWithClose
			} else {
				dropFencePartAndCollapseNewlines(parts, i)
			}
			continue
		}

		var sourceCode string
		var actualStart, actualEnd int
		var found bool

		if resolver != nil {
			sourceCode, actualStart, actualEnd, found = resolver(header.FileIndex, relPath, header.Symbol, header.StartLine, header.EndLine)
		}

		if !found || strings.TrimSpace(sourceCode) == "" ||
			(!isDocTarget && header.Symbol == "" && header.StartLine > 0 && !hasRealCodeBody(sourceCode)) {
			// Emit not_found_sentinel for empty, marker, or comment-only slots (including bare line-range
			// hits that land purely on comments) so slot_repair heals them onto real symbols or drops them.
			if !hasRealCodeBody(bodyWithClose) || (!isDocTarget && header.Symbol == "" && header.StartLine > 0 && found && !hasRealCodeBody(sourceCode)) {
				closingFence := "```"
				if strings.HasPrefix(firstLine, "~~~") {
					closingFence = "~~~"
				}
				missingTarget := header.Symbol
				if missingTarget == "" && header.StartLine > 0 {
					missingTarget = formatLineRangeTarget(header.StartLine, header.EndLine)
				}
				parts[i] = firstLine + "\n// [Source code for " + missingTarget + " not found in archive]\n" + closingFence
			}
			continue
		}

		lang := resolveSlotLanguage(relPath, header.RawLang, header.Symbol != "")
		if isDocTarget && isBareWholeFile {
			hydratedBareDocFiles[header.FileIndex] = true
		}

		if opts.DeduplicateSpans && actualStart > 0 && actualEnd >= actualStart {
			if isRedundantHydratedSpan(hydratedSpans, relPath, actualStart, actualEnd, header.Aspect) {
				dropFencePartAndCollapseNewlines(parts, i)
				continue
			}
			hydratedSpans = append(hydratedSpans, hydratedSpanRecord{
				relPath: relPath,
				start:   actualStart,
				end:     actualEnd,
				aspect:  header.Aspect,
			})
		}

		slotFocus := mergeAdjacentProseFocusSymbols(opts.FocusSymbols, parts, i)

		var slicedCode string
		if len(slotFocus) > 0 || opts.DeduplicateSpans || opts.ASTOutline != nil {
			slicedCode = SliceCodeSemanticProjectionWithAST(sourceCode, header.Symbol, lang, header.Aspect, actualStart, actualEnd, maxLines, slotFocus, opts.ASTOutline, opts.SyntaxValid)
		} else {
			slicedCode = SliceCodeByAspect(sourceCode, header.Symbol, lang, header.Aspect, actualStart, actualEnd, maxLines)
		}

		maxInner := 0
		curInner := 0
		for k := 0; k < len(slicedCode); k++ {
			if slicedCode[k] == fenceChar {
				curInner++
				if curInner > maxInner {
					maxInner = curInner
				}
			} else {
				curInner = 0
			}
		}

		targetCount := initialCount
		if maxInner >= targetCount {
			targetCount = maxInner + 1
		}

		closingFence := strings.Repeat(string(fenceChar), targetCount)

		cleanFenceHeader := rewriteFenceHeader(firstLine, fenceChar, targetCount, lang)

		parts[i] = cleanFenceHeader + "\n" + slicedCode + "\n" + closingFence
	}

	return strings.Join(parts, "")
}

func isDocOrTextLang(rawLang string) bool {
	switch strings.ToLower(strings.TrimSpace(rawLang)) {
	case "", "md", "markdown", "mdx", "text", "txt", "plain":
		return true
	default:
		return false
	}
}

func formatLineRangeTarget(startLine, endLine int) string {
	if endLine > startLine {
		return "L" + strconv.Itoa(startLine) + "-L" + strconv.Itoa(endLine)
	}
	return "L" + strconv.Itoa(startLine)
}

var cPreprocessorDirectives = []string{
	"#include", "#define", "#undef", "#if", "#ifdef", "#ifndef",
	"#elif", "#else", "#endif", "#pragma", "#error", "#warning", "#line",
}

func isCPreprocessorLine(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "#") {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, kw := range cPreprocessorDirectives {
		if strings.HasPrefix(lower, kw) {
			if len(lower) == len(kw) || lower[len(kw)] == ' ' || lower[len(kw)] == '\t' || lower[len(kw)] == '(' || lower[len(kw)] == '<' || lower[len(kw)] == '"' {
				return true
			}
		}
	}
	return false
}

// hasRealCodeBody scans code fence bodies while tracking /* ... */ and <!-- ... --> block comments so
// comment-only stubs (e.g. `// \`src/sds.h#sdshdrLayout\`` or doc-comment-only line slices) are distinguished
// from real declarations/statements without misclassifying C preprocessor directives (#include/#define).
func hasRealCodeBody(bodyWithClose string) bool {
	body := stripClosingFenceLine(bodyWithClose)
	inBlockComment := false
	inHTMLComment := false
	for _, ln := range strings.Split(body, "\n") {
		s := strings.TrimSpace(ln)
		for s != "" {
			if inBlockComment {
				end := strings.Index(s, "*/")
				if end < 0 {
					s = ""
					break
				}
				inBlockComment = false
				s = strings.TrimSpace(s[end+2:])
				continue
			}
			if inHTMLComment {
				end := strings.Index(s, "-->")
				if end < 0 {
					s = ""
					break
				}
				inHTMLComment = false
				s = strings.TrimSpace(s[end+3:])
				continue
			}
			if strings.HasPrefix(s, "/*") {
				inBlockComment = true
				s = strings.TrimSpace(s[2:])
				continue
			}
			if strings.HasPrefix(s, "<!--") {
				inHTMLComment = true
				s = strings.TrimSpace(s[4:])
				continue
			}
			if hasCodeSlotMarkerLine(s) {
				s = ""
				break
			}
			if isCPreprocessorLine(s) {
				return true
			}
			if isBodyCommentLine(s) {
				s = ""
				break
			}
			return true
		}
	}
	return false
}

func stripHandleKeepLangFenceHeader(fenceChar byte, fenceCount int, rawLang string) string {
	return strings.Repeat(string(fenceChar), fenceCount) + strings.TrimSpace(rawLang)
}

// Keeps explicit non-doc language on .md#symbol snippets; otherwise prefers physical file extension.
func resolveSlotLanguage(relPath, rawLang string, hasSymbol bool) string {
	detected := DetectSourceLanguage(relPath)
	if detected == "markdown" && hasSymbol && !isDocOrTextLang(rawLang) {
		return strings.TrimSpace(rawLang)
	}
	if detected != "" && detected != "text" {
		return detected
	}
	if trimmed := strings.TrimSpace(rawLang); trimmed != "" {
		return trimmed
	}
	return "text"
}

// Preserves whitespace between lang and handle because ResolveFileHandles expects a space separator.
func rewriteFenceHeader(firstLine string, fenceChar byte, targetCount int, targetLang string) string {
	cleaned := stripAspectFromFence(firstLine)
	trimmed := strings.TrimSpace(cleaned)
	fenceLen := 0
	for fenceLen < len(trimmed) && trimmed[fenceLen] == fenceChar {
		fenceLen++
	}
	rest := strings.TrimLeft(trimmed[fenceLen:], " \t")
	langEnd := 0
	for langEnd < len(rest) {
		ch := rest[langEnd]
		if ch == ' ' || ch == '\t' || ch == '/' || ch == '#' || ch == '-' || ch == '[' {
			break
		}
		langEnd++
	}
	afterLang := rest[langEnd:]
	if afterLang != "" && afterLang[0] != ' ' && afterLang[0] != '\t' {
		afterLang = " " + afterLang
	}
	return strings.Repeat(string(fenceChar), targetCount) + targetLang + afterLang
}

func stripAspectFromFence(line string) string {
	for _, asp := range []string{":contract", ":core", ":full", ":implementation"} {
		if idx := strings.Index(line, asp); idx >= 0 {
			return line[:idx] + line[idx+len(asp):]
		}
	}
	return line
}

func IsResolvedFenceHeader(firstLine string) bool {
	t := strings.TrimSpace(firstLine)
	if len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return false
	}
	fenceLen := 0
	for fenceLen < len(t) && t[fenceLen] == t[0] {
		fenceLen++
	}
	if fenceLen < 3 {
		return false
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
	if langEnd >= len(rest) || (rest[langEnd] != ' ' && rest[langEnd] != '\t') {
		return false
	}
	fields := strings.Fields(stripLineCommentPrefix(strings.TrimSpace(rest[langEnd:])))
	if len(fields) == 0 || len(fields) > 2 {
		return false
	}
	pathToken := fields[0]
	if strings.HasPrefix(pathToken, "[") {
		return false
	}
	if hash := strings.IndexByte(pathToken, '#'); hash >= 0 {
		if hash == len(pathToken)-1 {
			return false
		}
		if len(fields) == 2 && !isLineRefToken(fields[1]) {
			return false
		}
		pathToken = pathToken[:hash]
	} else if len(fields) == 2 && !isLineRefToken(fields[1]) {
		return false
	}
	return isPathLikeToken(pathToken)
}

// Returns true only when a resolved code fence carries a symbol (#Symbol) or line-range ((Lx-Ly)) anchor,
// excluding bare file-path comments that lack verifiable symbol or line coordinates.
func HasPreciseFenceAnchor(firstLine string) bool {
	if !IsResolvedFenceHeader(firstLine) {
		return false
	}
	fields := resolvedFenceFields(firstLine)
	if len(fields) == 0 {
		return false
	}
	if strings.Contains(fields[0], "#") {
		return true
	}
	return len(fields) == 2 && isLineRefToken(fields[1])
}

// Returns true only when a resolved code fence carries an explicit line coordinate such as (L10-L42) or (L10).
func HasLineRangeFenceAnchor(firstLine string) bool {
	if !IsResolvedFenceHeader(firstLine) {
		return false
	}
	fields := resolvedFenceFields(firstLine)
	return len(fields) == 2 && isLineRefToken(fields[1])
}

func resolvedFenceFields(firstLine string) []string {
	t := strings.TrimSpace(firstLine)
	if len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return nil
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
		return nil
	}
	return strings.Fields(stripLineCommentPrefix(strings.TrimSpace(rest[langEnd:])))
}

func isPathLikeToken(token string) bool {
	return token != "" && (strings.Contains(token, "/") || mdpat.ExtTailRe.MatchString(token))
}

func isLineRefToken(tok string) bool {
	if len(tok) < 4 || tok[0] != '(' || tok[len(tok)-1] != ')' {
		return false
	}
	_, _, ok := parseLineRange(tok[1 : len(tok)-1])
	return ok
}

type hydratedSpanRecord struct {
	relPath string
	start   int
	end     int
	aspect  CodeAspect
}

func aspectRichness(a CodeAspect) int {
	switch a {
	case AspectContract:
		return 1
	case AspectFull:
		return 3
	default:
		return 2
	}
}

// isRedundantHydratedSpan deduplicates exact repeats, same-symbol downgrades (e.g. :core followed
// by a hollow :contract stub), and >=70% overlapping spans while still allowing :contract -> :core zoom-in.
func isRedundantHydratedSpan(seen []hydratedSpanRecord, relPath string, start, end int, aspect CodeAspect) bool {
	curRich := aspectRichness(aspect)
	curLen := end - start + 1
	if curLen <= 0 {
		return false
	}
	for _, prev := range seen {
		if prev.relPath != relPath {
			continue
		}
		if aspectRichness(prev.aspect) < curRich {
			continue
		}
		ovStart := prev.start
		if start > ovStart {
			ovStart = start
		}
		ovEnd := prev.end
		if end < ovEnd {
			ovEnd = end
		}
		overlap := ovEnd - ovStart + 1
		if overlap <= 0 {
			continue
		}
		prevLen := prev.end - prev.start + 1
		smaller := curLen
		if prevLen < smaller {
			smaller = prevLen
		}
		if overlap*10 >= smaller*7 {
			return true
		}
	}
	return false
}

var proseStopKeywords = map[string]bool{
	"int": true, "void": true, "const": true, "return": true, "true": true, "false": true,
	"null": true, "nil": true, "string": true, "bool": true, "var": true, "let": true,
	"for": true, "while": true, "else": true, "struct": true, "typedef": true, "static": true,
	"unsigned": true, "char": true, "double": true, "float": true, "auto": true, "pub": true,
	"func": true, "def": true, "class": true, "type": true, "enum": true, "import": true,
	"export": true, "async": true, "await": true, "try": true, "catch": true, "new": true,
}

// mergeAdjacentProseFocusSymbols extracts backticked identifiers from the prose immediately before
// and after a code fence so semantic folding pins the exact symbols/macros the lesson dissects.
func mergeAdjacentProseFocusSymbols(base map[string]bool, parts []string, fenceIdx int) map[string]bool {
	var proseIdents []string
	if fenceIdx-1 >= 0 {
		prev := parts[fenceIdx-1]
		if len(prev) > 1200 {
			prev = prev[len(prev)-1200:]
		}
		proseIdents = appendInlineCodeIdentifiers(proseIdents, prev)
	}
	if fenceIdx+1 < len(parts) {
		next := parts[fenceIdx+1]
		if len(next) > 1600 {
			next = next[:1600]
		}
		proseIdents = appendInlineCodeIdentifiers(proseIdents, next)
	}
	if len(proseIdents) == 0 {
		return base
	}
	merged := make(map[string]bool, len(base)+len(proseIdents))
	for k, v := range base {
		if v {
			merged[k] = true
		}
	}
	for _, id := range proseIdents {
		merged[id] = true
	}
	return merged
}

func appendInlineCodeIdentifiers(dst []string, prose string) []string {
	n := len(prose)
	i := 0
	for i < n {
		if prose[i] != '`' {
			i++
			continue
		}
		tickStart := i
		for i < n && prose[i] == '`' {
			i++
		}
		tickLen := i - tickStart
		closeIdx := findMatchingBacktickClose(prose, i, tickLen)
		if closeIdx < 0 {
			continue
		}
		inner := prose[i:closeIdx]
		for _, tok := range splitIdentTokens(inner) {
			if len(tok) < 3 {
				continue
			}
			if tok[0] >= '0' && tok[0] <= '9' {
				continue
			}
			if proseStopKeywords[tok] {
				continue
			}
			dst = append(dst, tok)
		}
		i = closeIdx + tickLen
	}
	return dst
}
