package armor

import (
	"fmt"
	"sort"
	"strings"
)

// ASTOutlineNode mirrors a syntactically atomic Tree-sitter child node inside a symbol body.
type ASTOutlineNode struct {
	StartLine int
	EndLine   int
	IsComment bool
	IsAttr    bool
	IsControl bool
}

// ASTSymbolOutline carries Tree-sitter parsed container bounds and direct body children.
type ASTSymbolOutline struct {
	IsTypeContainer bool
	BodyStartLine   int
	BodyEndLine     int
	HasSyntaxError  bool
	Children        []ASTOutlineNode
}

type ASTOutlineFunc func(lang, source string) (*ASTSymbolOutline, bool)
type SyntaxValidFunc func(lang, source string) bool

// HydrateOptions configures structure-preserving semantic projection and per-chapter deduplication.
type HydrateOptions struct {
	FocusSymbols     map[string]bool
	DeduplicateSpans bool
	MaxLines         int
	ASTOutline       ASTOutlineFunc
	SyntaxValid      SyntaxValidFunc
}

// SliceCodeSemanticProjection projects oversized symbols onto their causally relevant AST/control-flow
// skeleton (compact signature, spine-referenced fields or control-flow blocks) with exact physical
// line coordinates on every folded gap instead of blindly slicing the first N lines.
func SliceCodeSemanticProjection(
	sourceCode, symName, lang string,
	aspect CodeAspect,
	actualStart, actualEnd, maxLines int,
	focusSymbols map[string]bool,
) string {
	return SliceCodeSemanticProjectionWithAST(sourceCode, symName, lang, aspect, actualStart, actualEnd, maxLines, focusSymbols, nil, nil)
}

func SliceCodeSemanticProjectionWithAST(
	sourceCode, symName, lang string,
	aspect CodeAspect,
	actualStart, actualEnd, maxLines int,
	focusSymbols map[string]bool,
	astOutlineFn ASTOutlineFunc,
	syntaxValidFn SyntaxValidFunc,
) string {
	raw := strings.TrimRight(sourceCode, "\r\n")
	if raw == "" || aspect == AspectFull {
		return SliceCodeByAspect(sourceCode, symName, lang, aspect, actualStart, actualEnd, maxLines)
	}
	if maxLines <= 0 {
		maxLines = 40
	}
	lines := strings.Split(raw, "\n")

	var outline *ASTSymbolOutline
	if astOutlineFn != nil && len(lines) > maxLines {
		if parsed, ok := astOutlineFn(lang, raw); ok && parsed != nil && !parsed.HasSyntaxError {
			outline = parsed
		}
	}

	isTypeContainer := (outline != nil && outline.IsTypeContainer) || isTypeContainerDecl(lines)

	// Functions/methods with AspectContract extract a single-line signature; oversized type containers
	// (struct/enum/interface/class) use AST field-level folding for BOTH AspectContract and AspectCore.
	if aspect == AspectContract && !isTypeContainer {
		return SliceCodeByAspect(sourceCode, symName, lang, aspect, actualStart, actualEnd, maxLines)
	}
	if len(lines) <= maxLines {
		if aspect == AspectContract && !isTypeContainer {
			return SliceCodeByAspect(sourceCode, symName, lang, aspect, actualStart, actualEnd, maxLines)
		}
		return raw
	}

	normLang := strings.ToLower(strings.TrimSpace(lang))
	switch normLang {
	case "markdown", "md", "html", "xml", "bash", "sh", "zsh", "shell", "yaml", "yml", "toml", "sql", "text", "dockerfile", "lean", "lean4":
		return SliceCodeByAspect(sourceCode, symName, lang, aspect, actualStart, actualEnd, maxLines)
	case "python", "mojo":
		if proj, ok := projectLargePythonSymbol(lines, actualStart, maxLines, focusSymbols); ok {
			if syntaxValidFn == nil || syntaxValidFn(normLang, proj) {
				return proj
			}
		}
		return SliceCodeByAspect(sourceCode, symName, lang, aspect, actualStart, actualEnd, maxLines)
	}

	if isTypeContainer {
		if proj, ok := projectLargeTypeContainer(lines, normLang, actualStart, maxLines, focusSymbols, outline); ok {
			if syntaxValidFn == nil || syntaxValidFn(normLang, proj) {
				return proj
			}
		}
		if aspect == AspectContract {
			return SliceCodeByAspect(sourceCode, symName, lang, aspect, actualStart, actualEnd, maxLines)
		}
	}

	if proj, ok := projectLargeBraceFunction(lines, normLang, actualStart, maxLines, focusSymbols, outline, true); ok {
		if syntaxValidFn == nil || syntaxValidFn(normLang, proj) {
			return proj
		}
		// Fail-closed retry: keep only whole atomic AST blocks without mid-block slicing.
		if projWhole, ok2 := projectLargeBraceFunction(lines, normLang, actualStart, maxLines, focusSymbols, outline, false); ok2 {
			if syntaxValidFn(normLang, projWhole) {
				return projWhole
			}
		}
	}

	fallback := SliceCodeByAspect(sourceCode, symName, lang, aspect, actualStart, actualEnd, maxLines)
	if syntaxValidFn != nil && !syntaxValidFn(normLang, fallback) {
		if repaired, ok := projectSyntaxSafePrefix(lines, normLang, actualStart, maxLines, outline); ok && syntaxValidFn(normLang, repaired) {
			return repaired
		}
	}
	return fallback
}

func projectSyntaxSafePrefix(lines []string, lang string, actualStart, maxLines int, outline *ASTSymbolOutline) (string, bool) {
	blocks, headerEnd, closeIdx, usedAST := blocksFromASTOutline(lines, outline)
	if !usedAST {
		var ok bool
		headerEnd, ok = findHeaderCloseBraceLine(lines, lang)
		if !ok || headerEnd >= len(lines)-2 {
			return "", false
		}
		closeIdx = len(lines) - 1
		for closeIdx > headerEnd && strings.TrimSpace(lines[closeIdx]) == "" {
			closeIdx--
		}
		if !strings.Contains(lines[closeIdx], "}") {
			return "", false
		}
		blocks = parseTopLevelBlocks(lines, lang, headerEnd+1, closeIdx-1)
	}
	if len(blocks) == 0 {
		return "", false
	}

	compactSig := compactSignatureLines(lines, headerEnd, actualStart)
	indent := detectBodyIndent(lines, headerEnd)
	budget := maxLines - len(compactSig) - 3
	if budget < 6 {
		budget = 6
	}

	var out []string
	out = append(out, compactSig...)
	used := 0
	omittedFrom := -1
	for _, b := range blocks {
		sz := b.endIdx - b.startIdx + 1
		if used+sz <= budget {
			out = append(out, lines[b.startIdx:b.endIdx+1]...)
			used += sz
		} else {
			if used == 0 && budget >= 8 {
				// Single oversized block (e.g. return fn(func() { ... })) — close all open delimiters in LIFO order.
				sub := sliceOversizedBraceBlock(lines[b.startIdx:b.endIdx+1], lang, actualStart+b.startIdx, budget)
				out = append(out, sub...)
				if b.endIdx+1 < closeIdx {
					omittedFrom = b.endIdx + 1
				}
			} else {
				omittedFrom = b.startIdx
			}
			break
		}
	}
	if omittedFrom >= 0 && omittedFrom < closeIdx {
		n := closeIdx - omittedFrom
		span := formatLineSpanLabel(actualStart, omittedFrom, closeIdx-1)
		if span != "" {
			out = append(out, fmt.Sprintf("%s// ... [%s: %d lines omitted]", indent, span, n))
		} else {
			out = append(out, fmt.Sprintf("%s// ... [%d lines omitted]", indent, n))
		}
	}
	out = append(out, lines[closeIdx])
	return strings.Join(out, "\n"), true
}

func isTypeContainerDecl(lines []string) bool {
	limit := min(len(lines), 6)
	for i := 0; i < limit; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") ||
			strings.HasPrefix(trimmed, "*") || strings.HasPrefix(trimmed, "#[") || strings.HasPrefix(trimmed, "@") {
			continue
		}
		lower := strings.ToLower(trimmed)
		if strings.Contains(lower, "fn ") || strings.HasPrefix(lower, "func ") ||
			strings.HasPrefix(lower, "function ") || strings.HasPrefix(lower, "async function ") {
			return false
		}
		return strings.Contains(lower, "struct ") ||
			strings.Contains(lower, "enum ") ||
			strings.Contains(lower, "interface ") ||
			strings.Contains(lower, "class ") ||
			strings.Contains(lower, "trait ") ||
			strings.Contains(lower, "contract ") ||
			strings.Contains(lower, "message ") ||
			strings.Contains(lower, "service ")
	}
	return false
}

type braceBlock struct {
	startIdx     int // inclusive index in lines (including leading doc-comments/attrs)
	codeIdx      int // first non-comment/non-attr line index
	endIdx       int // inclusive index in lines
	hasDoc       bool
	focusHits    int
	isControl    bool
	isErrorGuard bool
}

func findHeaderCloseBraceLine(lines []string, lang string) (int, bool) {
	depth := 0
	for i, l := range lines {
		opens, closes, _ := stripLineBraces(l, lang)
		if opens > 0 && depth == 0 {
			return i, true
		}
		depth += opens - closes
		if i > 45 {
			break
		}
	}
	return -1, false
}

func detectBodyIndent(lines []string, headerEnd int) string {
	for i := headerEnd + 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		l := lines[i]
		n := 0
		for n < len(l) && (l[n] == ' ' || l[n] == '\t') {
			n++
		}
		if n > 0 {
			return l[:n]
		}
		break
	}
	return "    "
}

func formatLineSpanLabel(actualStart, startIdx, endIdx int) string {
	if actualStart <= 0 {
		return ""
	}
	l1 := actualStart + startIdx
	l2 := actualStart + endIdx
	if l2 <= l1 {
		return fmt.Sprintf("L%d", l1)
	}
	return fmt.Sprintf("L%d-L%d", l1, l2)
}

func isCommentOrAttrLine(trimmed string) bool {
	return strings.HasPrefix(trimmed, "//") ||
		strings.HasPrefix(trimmed, "/*") ||
		strings.HasPrefix(trimmed, "*") ||
		strings.HasPrefix(trimmed, "#[") ||
		strings.HasPrefix(trimmed, "@")
}

func isDocCommentLine(trimmed string) bool {
	return strings.HasPrefix(trimmed, "///") ||
		strings.HasPrefix(trimmed, "//!") ||
		strings.HasPrefix(trimmed, "/**")
}

func countFocusSymbolHits(blockLines []string, focusSymbols map[string]bool) int {
	if len(focusSymbols) == 0 {
		return 0
	}
	matched := make(map[string]bool)
	for _, l := range blockLines {
		for _, tok := range splitIdentTokens(l) {
			if focusSymbols[tok] {
				matched[tok] = true
			}
		}
	}
	return len(matched)
}

func splitIdentTokens(line string) []string {
	var out []string
	start := -1
	for i := 0; i < len(line); i++ {
		c := line[i]
		isIdent := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
		if isIdent {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			if i-start >= 2 {
				out = append(out, line[start:i])
			}
			start = -1
		}
	}
	if start >= 0 && len(line)-start >= 2 {
		out = append(out, line[start:])
	}
	return out
}

func blocksFromASTOutline(lines []string, outline *ASTSymbolOutline) ([]braceBlock, int, int, bool) {
	if outline == nil || len(outline.Children) == 0 || outline.BodyStartLine < 1 || outline.BodyEndLine > len(lines) || outline.BodyEndLine <= outline.BodyStartLine {
		return nil, -1, -1, false
	}
	headerEnd := outline.BodyStartLine - 1
	closeIdx := outline.BodyEndLine - 1
	var blocks []braceBlock
	pendingStart := -1
	pendingDoc := false

	for _, ch := range outline.Children {
		sIdx := ch.StartLine - 1
		eIdx := ch.EndLine - 1
		if sIdx < headerEnd+1 || eIdx >= closeIdx || eIdx < sIdx {
			continue
		}
		if ch.IsComment || ch.IsAttr {
			// Trailing inline comment/annotation on the previous block's line stays with that block
			// rather than starting the next block (which would duplicate the previous line).
			if len(blocks) > 0 && pendingStart < 0 && sIdx <= blocks[len(blocks)-1].endIdx {
				if eIdx > blocks[len(blocks)-1].endIdx {
					blocks[len(blocks)-1].endIdx = eIdx
				}
				continue
			}
			if pendingStart < 0 {
				pendingStart = sIdx
			}
			for l := sIdx; l <= eIdx; l++ {
				if isDocCommentLine(strings.TrimSpace(lines[l])) {
					pendingDoc = true
					break
				}
			}
			continue
		}
		bStart := sIdx
		if pendingStart >= 0 {
			bStart = pendingStart
		}
		// Enforce strictly disjoint line spans so sibling AST nodes sharing or overlapping lines
		// coalesce into one atomic block instead of emitting duplicate source lines.
		if len(blocks) > 0 && bStart <= blocks[len(blocks)-1].endIdx {
			prev := &blocks[len(blocks)-1]
			if eIdx > prev.endIdx {
				prev.endIdx = eIdx
			}
			prev.hasDoc = prev.hasDoc || pendingDoc
			prev.isControl = prev.isControl || ch.IsControl
			pendingStart = -1
			pendingDoc = false
			continue
		}
		blocks = append(blocks, braceBlock{
			startIdx:  bStart,
			codeIdx:   sIdx,
			endIdx:    eIdx,
			hasDoc:    pendingDoc,
			isControl: ch.IsControl,
		})
		pendingStart = -1
		pendingDoc = false
	}
	if len(blocks) == 0 {
		return nil, -1, -1, false
	}
	return blocks, headerEnd, closeIdx, true
}

func stripLineDelims(line, lang string) (braceOpens, braceCloses, parenDelta, bracketDelta int) {
	var inSingle, inDouble, inBacktick bool
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if ch == '\\' && (inSingle || inDouble) && i+1 < len(line) {
			i++
			continue
		}
		if ch == '`' && !inSingle && !inDouble {
			inBacktick = !inBacktick
			continue
		}
		if ch == '"' && !inSingle && !inBacktick {
			inDouble = !inDouble
			continue
		}
		if ch == '\'' && !inDouble && !inBacktick {
			inSingle = !inSingle
			continue
		}
		if !inSingle && !inDouble && !inBacktick {
			if ch == '/' && i+1 < len(line) && line[i+1] == '/' {
				break
			}
			if ch == '#' && (lang == "python" || lang == "mojo" || lang == "ruby" || lang == "bash" || lang == "sh" || lang == "powershell" || lang == "nix" || lang == "hcl") {
				break
			}
			switch ch {
			case '{':
				braceOpens++
			case '}':
				braceCloses++
			case '(':
				parenDelta++
			case ')':
				parenDelta--
			case '[':
				bracketDelta++
			case ']':
				bracketDelta--
			}
		}
	}
	return braceOpens, braceCloses, parenDelta, bracketDelta
}

func parseTopLevelBlocks(lines []string, lang string, bodyStart, bodyEnd int) []braceBlock {
	var blocks []braceBlock
	depth := 1
	i := bodyStart
	for i <= bodyEnd {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			i++
			continue
		}
		blockStart := i
		hasDoc := false
		for i <= bodyEnd {
			t := strings.TrimSpace(lines[i])
			if t == "" {
				i++
				continue
			}
			if isCommentOrAttrLine(t) {
				if isDocCommentLine(t) {
					hasDoc = true
				}
				i++
				continue
			}
			break
		}
		if i > bodyEnd {
			break
		}
		codeIdx := i
		startDepth := depth
		codeTrim := strings.TrimSpace(lines[codeIdx])
		needsBodyBrace := strings.HasPrefix(codeTrim, "if ") ||
			strings.HasPrefix(codeTrim, "for ") ||
			strings.HasPrefix(codeTrim, "while ") ||
			strings.HasPrefix(codeTrim, "match ") ||
			strings.HasPrefix(codeTrim, "switch ") ||
			strings.HasPrefix(codeTrim, "loop")
		opens, closes, parenDepth, bracketDepth := stripLineDelims(lines[i], lang)
		depth += opens - closes
		// Never split while parens/brackets are open or while a control-flow header awaits its opening '{'.
		for i < bodyEnd {
			if depth <= startDepth && parenDepth <= 0 && bracketDepth <= 0 && (!needsBodyBrace || opens > 0) {
				t := strings.TrimSpace(lines[i])
				if opens > 0 || closes > 0 ||
					strings.HasSuffix(t, ";") ||
					strings.HasSuffix(t, ",") ||
					strings.HasSuffix(t, "}") {
					break
				}
				if !strings.HasSuffix(t, "(") && !strings.HasSuffix(t, "[") &&
					!strings.HasSuffix(t, "=") && !strings.HasSuffix(t, "&&") &&
					!strings.HasSuffix(t, "||") && !strings.HasSuffix(t, ":") &&
					!strings.HasSuffix(t, ".") && !strings.HasSuffix(t, "->") &&
					!strings.HasSuffix(t, "+") && !strings.HasSuffix(t, "-") {
					nextTrim := strings.TrimSpace(lines[i+1])
					if !strings.HasPrefix(nextTrim, ".") && !strings.HasPrefix(nextTrim, "&&") &&
						!strings.HasPrefix(nextTrim, "||") && !strings.HasPrefix(nextTrim, "?") &&
						!strings.HasPrefix(nextTrim, "else") && !strings.HasPrefix(nextTrim, ")") &&
						!strings.HasPrefix(nextTrim, "{") {
						break
					}
				}
			}
			i++
			o, c, pd, bd := stripLineDelims(lines[i], lang)
			opens += o
			closes += c
			depth += o - c
			parenDepth += pd
			bracketDepth += bd
			if depth < 1 {
				depth = 1
				break
			}
		}
		endIdx := i
		if endIdx > bodyEnd {
			endIdx = bodyEnd
		}
		blocks = append(blocks, braceBlock{
			startIdx: blockStart,
			codeIdx:  codeIdx,
			endIdx:   endIdx,
			hasDoc:   hasDoc,
		})
		i = endIdx + 1
	}
	return blocks
}

func projectLargeTypeContainer(lines []string, lang string, actualStart, maxLines int, focusSymbols map[string]bool, outline *ASTSymbolOutline) (string, bool) {
	blocks, headerEnd, closeIdx, usedAST := blocksFromASTOutline(lines, outline)
	if !usedAST {
		var ok bool
		headerEnd, ok = findHeaderCloseBraceLine(lines, lang)
		if !ok || headerEnd >= len(lines)-2 {
			return "", false
		}
		closeIdx = len(lines) - 1
		for closeIdx > headerEnd && strings.TrimSpace(lines[closeIdx]) == "" {
			closeIdx--
		}
		if !strings.Contains(lines[closeIdx], "}") {
			return "", false
		}
		blocks = parseTopLevelBlocks(lines, lang, headerEnd+1, closeIdx-1)
	}
	if len(blocks) < 6 {
		return "", false
	}

	type scoredBlock struct {
		idx   int
		score int
		size  int
	}
	scored := make([]scoredBlock, len(blocks))
	for i := range blocks {
		b := &blocks[i]
		b.focusHits = countFocusSymbolHits(lines[b.startIdx:b.endIdx+1], focusSymbols)
		sc := b.focusHits * 12
		if b.hasDoc {
			sc += 4
		}
		// Keep first 2 structural identity fields as anchors.
		if i < 2 {
			sc += 8
		}
		if i == len(blocks)-1 {
			sc += 2
		}
		scored[i] = scoredBlock{idx: i, score: sc, size: b.endIdx - b.startIdx + 1}
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].idx < scored[j].idx
	})

	budget := maxLines - (headerEnd + 1) - 4 // reserve closing brace + omission markers
	if budget < 8 {
		return "", false
	}
	selected := make(map[int]bool)
	used := 0
	for _, s := range scored {
		if s.size > budget && len(selected) > 0 {
			continue
		}
		if used+s.size > budget {
			if len(selected) >= 3 {
				continue
			}
			break
		}
		selected[s.idx] = true
		used += s.size
	}
	if len(selected) == 0 || len(selected) == len(blocks) {
		return "", false
	}

	indent := detectBodyIndent(lines, headerEnd)
	var out []string
	out = append(out, lines[:headerEnd+1]...)

	emitGap := func(gapStartIdx, gapEndIdx, fieldCount int) {
		if gapEndIdx < gapStartIdx || fieldCount <= 0 {
			return
		}
		span := formatLineSpanLabel(actualStart, gapStartIdx, gapEndIdx)
		if span != "" {
			out = append(out, fmt.Sprintf("%s// ... [%s: %d other fields omitted]", indent, span, fieldCount))
		} else {
			out = append(out, fmt.Sprintf("%s// ... [%d other fields omitted]", indent, fieldCount))
		}
	}

	gapStart := -1
	gapEnd := -1
	gapCount := 0
	for i, b := range blocks {
		if selected[i] {
			if gapCount > 0 {
				emitGap(gapStart, gapEnd, gapCount)
				gapStart, gapEnd, gapCount = -1, -1, 0
			}
			out = append(out, lines[b.startIdx:b.endIdx+1]...)
		} else {
			if gapStart < 0 {
				gapStart = b.startIdx
			}
			gapEnd = b.endIdx
			gapCount++
		}
	}
	if gapCount > 0 {
		emitGap(gapStart, gapEnd, gapCount)
	}
	out = append(out, lines[closeIdx])
	return strings.Join(out, "\n"), true
}

func isCoreControlFlowLine(trimmed string) bool {
	lower := strings.ToLower(trimmed)
	for _, kw := range []string{"loop ", "loop{", "while ", "for ", "match ", "switch ", "select!", "select {", "tokio::select!"} {
		if strings.HasPrefix(lower, kw) || strings.Contains(lower, " "+kw) || strings.Contains(lower, "= "+kw) {
			return true
		}
	}
	return false
}

func isDefensiveEarlyReturnBlock(blockLines []string) bool {
	if len(blockLines) == 0 || len(blockLines) > 18 {
		return false
	}
	first := strings.TrimSpace(blockLines[0])
	if !strings.HasPrefix(first, "if ") && !strings.HasPrefix(first, "if(") {
		return false
	}
	joined := strings.Join(blockLines, "\n")
	return strings.Contains(joined, "return Err(") ||
		strings.Contains(joined, "return err") ||
		strings.Contains(joined, "return nil, err") ||
		strings.Contains(joined, "return fmt.Errorf(") ||
		strings.Contains(joined, "return errors.") ||
		strings.Contains(joined, "throw ") ||
		strings.Contains(joined, "return false") ||
		strings.Contains(joined, "return NULL") ||
		strings.Contains(joined, "return -1") ||
		strings.Contains(joined, "SQLITE_MISUSE") ||
		strings.Contains(joined, "SQLITE_BUSY") ||
		strings.Contains(joined, "SQLITE_NOMEM") ||
		strings.Contains(joined, "SQLITE_CORRUPT") ||
		strings.Contains(joined, "SQLITE_ERROR")
}

func isInvariantAssertBlock(blockLines []string) bool {
	if len(blockLines) == 0 || len(blockLines) > 6 {
		return false
	}
	for _, ln := range blockLines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "assert(") ||
			strings.HasPrefix(t, "assert (") ||
			strings.HasPrefix(t, "debug_assert!(") ||
			strings.HasPrefix(t, "debug_assert_eq!(") ||
			strings.HasPrefix(t, "static_assert(") ||
			strings.HasPrefix(t, "ALWAYS(") ||
			strings.HasPrefix(t, "NEVER(") ||
			strings.HasPrefix(t, "testcase(") ||
			strings.HasPrefix(t, "DCHECK(") ||
			strings.HasPrefix(t, "CHECK(") {
			return true
		}
	}
	return false
}

func compactSignatureLines(lines []string, headerEnd, actualStart int) []string {
	sigCount := headerEnd + 1
	if sigCount <= 10 {
		return append([]string(nil), lines[:sigCount]...)
	}
	// Keep signature opener + first 3 parameter lines, fold middle parameters, keep return type & opening brace.
	headKeep := 4
	tailKeep := 3
	if headKeep+tailKeep+1 >= sigCount {
		return append([]string(nil), lines[:sigCount]...)
	}
	omittedStart := headKeep
	omittedEnd := sigCount - tailKeep - 1
	omittedN := omittedEnd - omittedStart + 1
	indent := detectBodyIndent(lines, 0)
	span := formatLineSpanLabel(actualStart, omittedStart, omittedEnd)
	var marker string
	if span != "" {
		marker = fmt.Sprintf("%s// ... [%s: %d signature lines omitted]", indent, span, omittedN)
	} else {
		marker = fmt.Sprintf("%s// ... [%d signature lines omitted]", indent, omittedN)
	}
	out := make([]string, 0, headKeep+tailKeep+1)
	out = append(out, lines[:headKeep]...)
	out = append(out, marker)
	out = append(out, lines[sigCount-tailKeep:sigCount]...)
	return out
}

func projectLargeBraceFunction(lines []string, lang string, actualStart, maxLines int, focusSymbols map[string]bool, outline *ASTSymbolOutline, allowPartialBlock bool) (string, bool) {
	blocks, headerEnd, closeIdx, usedAST := blocksFromASTOutline(lines, outline)
	if !usedAST {
		var ok bool
		headerEnd, ok = findHeaderCloseBraceLine(lines, lang)
		if !ok || headerEnd >= len(lines)-2 {
			return "", false
		}
		closeIdx = len(lines) - 1
		for closeIdx > headerEnd && strings.TrimSpace(lines[closeIdx]) == "" {
			closeIdx--
		}
		if !strings.Contains(lines[closeIdx], "}") {
			return "", false
		}
		blocks = parseTopLevelBlocks(lines, lang, headerEnd+1, closeIdx-1)
	}
	if len(blocks) == 0 {
		return "", false
	}

	compactSig := compactSignatureLines(lines, headerEnd, actualStart)
	sigFolded := len(compactSig) < headerEnd+1

	hasSignal := sigFolded
	assertFlags := make([]bool, len(blocks))
	for i := range blocks {
		b := &blocks[i]
		bLines := lines[b.startIdx : b.endIdx+1]
		b.focusHits = countFocusSymbolHits(bLines, focusSymbols)
		if !b.isControl {
			b.isControl = isCoreControlFlowLine(strings.TrimSpace(lines[b.codeIdx]))
		}
		// Failure-mode guards and explicit invariant assertions are causal landmarks, never penalized as boilerplate.
		b.isErrorGuard = isDefensiveEarlyReturnBlock(lines[b.codeIdx : b.endIdx+1])
		assertFlags[i] = isInvariantAssertBlock(lines[b.codeIdx : b.endIdx+1])
		if b.focusHits > 0 || assertFlags[i] || (b.isControl && b.startIdx > headerEnd+10) {
			hasSignal = true
		}
	}
	// If no signature folding and no spine/control-flow landmark beyond the head window, preserve SliceCodeByAspect behavior.
	if !hasSignal {
		return "", false
	}

	type scoredBlock struct {
		idx   int
		score int
		size  int
	}
	scored := make([]scoredBlock, len(blocks))
	for i, b := range blocks {
		sc := b.focusHits * 10
		if b.isControl {
			sc += 6
		}
		if assertFlags[i] {
			sc += 5
		}
		if b.isErrorGuard {
			sc += 4
		}
		if b.hasDoc {
			sc += 2
		}
		scored[i] = scoredBlock{idx: i, score: sc, size: b.endIdx - b.startIdx + 1}
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].idx < scored[j].idx
	})

	budget := maxLines - len(compactSig) - 4
	if budget < 10 {
		budget = 10
	}

	selected := make(map[int]int) // blockIdx -> max lines allowed for that block
	used := 0
	for _, s := range scored {
		if s.score <= 0 && len(selected) > 0 {
			break
		}
		rem := budget - used
		if rem < 4 {
			break
		}
		if s.size <= rem {
			selected[s.idx] = s.size
			used += s.size
		} else if allowPartialBlock && (len(selected) == 0 || (s.score >= 6 && rem >= 10)) {
			// Partially project oversized core loop/match block within remaining budget.
			selected[s.idx] = rem
			used += rem
		}
	}
	if len(selected) == 0 {
		return "", false
	}

	indent := detectBodyIndent(lines, headerEnd)
	var out []string
	out = append(out, compactSig...)

	emitGap := func(gapStartIdx, gapEndIdx int) {
		n := gapEndIdx - gapStartIdx + 1
		if n <= 0 {
			return
		}
		span := formatLineSpanLabel(actualStart, gapStartIdx, gapEndIdx)
		if span != "" {
			out = append(out, fmt.Sprintf("%s// ... [%s: %d lines omitted]", indent, span, n))
		} else {
			out = append(out, fmt.Sprintf("%s// ... [%d lines omitted]", indent, n))
		}
	}

	gapStart := -1
	gapEnd := -1
	for i, b := range blocks {
		allowed, keep := selected[i]
		if !keep {
			if gapStart < 0 {
				gapStart = b.startIdx
			}
			gapEnd = b.endIdx
			continue
		}
		if gapStart >= 0 {
			emitGap(gapStart, gapEnd)
			gapStart, gapEnd = -1, -1
		}
		fullLen := b.endIdx - b.startIdx + 1
		if allowed >= fullLen {
			out = append(out, lines[b.startIdx:b.endIdx+1]...)
		} else {
			sub := sliceOversizedBraceBlock(lines[b.startIdx:b.endIdx+1], lang, actualStart+b.startIdx, allowed)
			out = append(out, sub...)
		}
	}
	if gapStart >= 0 {
		emitGap(gapStart, gapEnd)
	}
	out = append(out, lines[closeIdx])
	return strings.Join(out, "\n"), true
}

type openDelim struct {
	closeChar byte
	indent    string
}

func scanLineOpenDelims(line, lang string, stack []openDelim) []openDelim {
	indentEnd := 0
	for indentEnd < len(line) && (line[indentEnd] == ' ' || line[indentEnd] == '\t') {
		indentEnd++
	}
	lineIndent := line[:indentEnd]
	var inSingle, inDouble, inBacktick bool
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if ch == '\\' && (inSingle || inDouble) && i+1 < len(line) {
			i++
			continue
		}
		if ch == '`' && !inSingle && !inDouble {
			inBacktick = !inBacktick
			continue
		}
		if ch == '"' && !inSingle && !inBacktick {
			inDouble = !inDouble
			continue
		}
		if ch == '\'' && !inDouble && !inBacktick {
			inSingle = !inSingle
			continue
		}
		if !inSingle && !inDouble && !inBacktick {
			if ch == '/' && i+1 < len(line) && line[i+1] == '/' {
				break
			}
			if ch == '#' && (lang == "python" || lang == "mojo" || lang == "ruby" || lang == "bash" || lang == "sh" || lang == "powershell" || lang == "nix" || lang == "hcl") {
				break
			}
			switch ch {
			case '{':
				stack = append(stack, openDelim{closeChar: '}', indent: lineIndent})
			case '(':
				stack = append(stack, openDelim{closeChar: ')', indent: lineIndent})
			case '[':
				stack = append(stack, openDelim{closeChar: ']', indent: lineIndent})
			case '}', ')', ']':
				if len(stack) > 0 && stack[len(stack)-1].closeChar == ch {
					stack = stack[:len(stack)-1]
				}
			}
		}
	}
	return stack
}

func sliceOversizedBraceBlock(blockLines []string, lang string, blockActualStart, maxBlockLines int) []string {
	if len(blockLines) <= maxBlockLines {
		return blockLines
	}
	ceiling := maxBlockLines - 2
	if ceiling < 4 {
		ceiling = 4
	}
	if ceiling >= len(blockLines) {
		ceiling = len(blockLines) - 1
	}

	type snapPoint struct {
		delims []openDelim
		safe   bool
	}
	snaps := make([]snapPoint, ceiling)
	var stack []openDelim
	for i := 0; i < ceiling; i++ {
		stack = scanLineOpenDelims(blockLines[i], lang, stack)
		t := strings.TrimSpace(blockLines[i])
		// Safe cut point: innermost open delimiter is a '{' block (not mid-argument '(' or '[').
		innerIsBrace := len(stack) > 0 && stack[len(stack)-1].closeChar == '}'
		safe := innerIsBrace && t != "" && !strings.HasPrefix(t, "//") &&
			(strings.HasSuffix(t, ";") || strings.HasSuffix(t, "{") || strings.HasSuffix(t, "}") || strings.HasSuffix(t, ",") || lang == "go")
		stCopy := append([]openDelim(nil), stack...)
		snaps[i] = snapPoint{delims: stCopy, safe: safe}
	}

	keep := ceiling
	for i := ceiling - 1; i >= 2; i-- {
		if snaps[i].safe {
			keep = i + 1
			break
		}
	}
	keepDelims := snaps[keep-1].delims

	out := make([]string, 0, keep+len(keepDelims)+2)
	out = append(out, blockLines[:keep]...)
	omittedStart := keep
	omittedEnd := len(blockLines) - 1
	omittedN := omittedEnd - omittedStart + 1
	commentIndent := "        "
	if len(keepDelims) > 0 {
		commentIndent = keepDelims[len(keepDelims)-1].indent + "    "
	}
	if blockActualStart > 0 {
		l1 := blockActualStart + omittedStart
		l2 := blockActualStart + omittedEnd
		out = append(out, fmt.Sprintf("%s// ... [L%d-L%d: %d lines omitted]", commentIndent, l1, l2, omittedN))
	} else {
		out = append(out, fmt.Sprintf("%s// ... [%d lines omitted]", commentIndent, omittedN))
	}
	// Close all open delimiters in exact LIFO order, collapsing adjacent `}` + `)` on the same line when sharing indent.
	for k := len(keepDelims) - 1; k >= 0; k-- {
		d := keepDelims[k]
		if d.closeChar == ')' && len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "}" {
			out[len(out)-1] = out[len(out)-1] + ")"
			continue
		}
		out = append(out, d.indent+string(d.closeChar))
	}
	return out
}

func projectLargePythonSymbol(lines []string, actualStart, maxLines int, focusSymbols map[string]bool) (string, bool) {
	// Find end of def/class signature line (first line ending with ':').
	headerEnd := -1
	for i := 0; i < len(lines) && i < 30; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasSuffix(trimmed, ":") && !strings.HasPrefix(trimmed, "#") {
			headerEnd = i
			break
		}
	}
	if headerEnd < 0 || headerEnd >= len(lines)-2 {
		return "", false
	}

	// Only fold when signature is long (>8 lines) or focusSymbols point deep into the body.
	sigLines := lines[:headerEnd+1]
	sigFolded := false
	if len(sigLines) > 10 {
		headKeep := 4
		tailKeep := 2
		omittedStart := headKeep
		omittedEnd := len(sigLines) - tailKeep - 1
		span := formatLineSpanLabel(actualStart, omittedStart, omittedEnd)
		marker := fmt.Sprintf("    # ... [%d signature lines omitted]", omittedEnd-omittedStart+1)
		if span != "" {
			marker = fmt.Sprintf("    # ... [%s: %d signature lines omitted]", span, omittedEnd-omittedStart+1)
		}
		compact := make([]string, 0, headKeep+tailKeep+1)
		compact = append(compact, sigLines[:headKeep]...)
		compact = append(compact, marker)
		compact = append(compact, sigLines[len(sigLines)-tailKeep:]...)
		sigLines = compact
		sigFolded = true
	}

	if !sigFolded && len(focusSymbols) == 0 {
		return "", false
	}

	baseIndent := len(lines[0]) - len(strings.TrimLeft(lines[0], " "))
	bodyIndent := baseIndent + 4

	// Partition body into top-level indented statements.
	var blocks []braceBlock
	i := headerEnd + 1
	for i < len(lines) {
		if strings.TrimSpace(lines[i]) == "" {
			i++
			continue
		}
		start := i
		i++
		for i < len(lines) {
			t := strings.TrimSpace(lines[i])
			if t == "" {
				i++
				continue
			}
			ind := len(lines[i]) - len(strings.TrimLeft(lines[i], " "))
			if ind <= bodyIndent {
				break
			}
			i++
		}
		end := i - 1
		for end > start && strings.TrimSpace(lines[end]) == "" {
			end--
		}
		blocks = append(blocks, braceBlock{startIdx: start, codeIdx: start, endIdx: end})
	}
	if len(blocks) == 0 {
		return "", false
	}

	hasDeepHit := sigFolded
	for idx := range blocks {
		b := &blocks[idx]
		b.focusHits = countFocusSymbolHits(lines[b.startIdx:b.endIdx+1], focusSymbols)
		t := strings.TrimSpace(lines[b.codeIdx])
		b.isControl = strings.HasPrefix(t, "for ") || strings.HasPrefix(t, "while ") ||
			strings.HasPrefix(t, "match ") || strings.HasPrefix(t, "try:") || strings.HasPrefix(t, "async for ")
		if b.focusHits > 0 && b.startIdx > headerEnd+15 {
			hasDeepHit = true
		}
	}
	if !hasDeepHit {
		return "", false
	}

	type scoredBlock struct {
		idx   int
		score int
		size  int
	}
	scored := make([]scoredBlock, len(blocks))
	for idx, b := range blocks {
		sc := b.focusHits*10 + boolInt(b.isControl)*5
		if idx == 0 {
			sc += 2
		}
		scored[idx] = scoredBlock{idx: idx, score: sc, size: b.endIdx - b.startIdx + 1}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].idx < scored[j].idx
	})

	budget := maxLines - len(sigLines) - 3
	if budget < 8 {
		budget = 8
	}
	selected := make(map[int]int)
	used := 0
	for _, s := range scored {
		if s.score <= 0 && len(selected) > 0 {
			break
		}
		rem := budget - used
		if rem < 3 {
			break
		}
		if s.size <= rem {
			selected[s.idx] = s.size
			used += s.size
		} else if len(selected) == 0 {
			selected[s.idx] = rem
			used += rem
		}
	}
	if len(selected) == 0 {
		return "", false
	}

	indentStr := strings.Repeat(" ", bodyIndent)
	var out []string
	out = append(out, sigLines...)
	emitGap := func(gStart, gEnd int) {
		n := gEnd - gStart + 1
		if n <= 0 {
			return
		}
		span := formatLineSpanLabel(actualStart, gStart, gEnd)
		if span != "" {
			out = append(out, fmt.Sprintf("%s# ... [%s: %d lines omitted]", indentStr, span, n))
		} else {
			out = append(out, fmt.Sprintf("%s# ... [%d lines omitted]", indentStr, n))
		}
	}
	gapStart, gapEnd := -1, -1
	for idx, b := range blocks {
		allowed, keep := selected[idx]
		if !keep {
			if gapStart < 0 {
				gapStart = b.startIdx
			}
			gapEnd = b.endIdx
			continue
		}
		if gapStart >= 0 {
			emitGap(gapStart, gapEnd)
			gapStart, gapEnd = -1, -1
		}
		fullLen := b.endIdx - b.startIdx + 1
		if allowed >= fullLen {
			out = append(out, lines[b.startIdx:b.endIdx+1]...)
		} else {
			out = append(out, lines[b.startIdx:b.startIdx+allowed]...)
			emitGap(b.startIdx+allowed, b.endIdx)
		}
	}
	if gapStart >= 0 {
		emitGap(gapStart, gapEnd)
	}
	return strings.Join(out, "\n"), true
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
