package armor

import (
	"fmt"
	"strings"
)

const (
	contractMaxLinesDefault  = 30
	contractMaxLinesTypeDecl = 60
	pythonContractMaxLines   = 15
	docCommentLookbackLines  = 5
)

var typeDeclModifiers = map[string]bool{
	"pub":         true,
	"export":      true,
	"default":     true,
	"declare":     true,
	"public":      true,
	"private":     true,
	"protected":   true,
	"internal":    true,
	"fileprivate": true,
	"open":        true,
	"final":       true,
	"sealed":      true,
	"abstract":    true,
	"static":      true,
	"unsafe":      true,
	"typedef":     true,
	"data":        true,
	"value":       true,
}

var typeDeclKeywords = map[string]bool{
	"struct":    true,
	"enum":      true,
	"trait":     true,
	"interface": true,
	"type":      true,
	"record":    true,
	"protocol":  true,
	"union":     true,
	"contract":  true,
	"message":   true,
	"service":   true,
}

var funcDeclKeywords = map[string]bool{
	"func":     true,
	"fn":       true,
	"function": true,
	"def":      true,
}

func isTypeDeclarationKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "struct", "enum", "trait", "interface", "type", "type_alias", "record", "protocol", "union":
		return true
	default:
		return false
	}
}

func isASCIIIdentChar(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_'
}

func looksLikeTypeDeclaration(firstLine string) bool {
	s := strings.TrimSpace(firstLine)
	sawFunc := false
	pos := 0

	for pos < len(s) {
		for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
			pos++
		}
		wordStart := pos
		for pos < len(s) && isASCIIIdentChar(s[pos]) {
			pos++
		}
		if pos == wordStart {
			break
		}
		word := s[wordStart:pos]

		// Rust visibility modifiers attach (...) directly to pub (e.g. pub(crate)) without whitespace.
		if word == "pub" && pos < len(s) && s[pos] == '(' {
			depth := 0
			for pos < len(s) {
				if s[pos] == '(' {
					depth++
				} else if s[pos] == ')' {
					depth--
					pos++
					if depth == 0 {
						break
					}
					continue
				}
				pos++
			}
		}

		if typeDeclKeywords[word] {
			rest := strings.TrimSpace(s[pos:])
			return !strings.HasPrefix(rest, "=")
		}
		if funcDeclKeywords[word] {
			sawFunc = true
			break
		}
		if !typeDeclModifiers[word] {
			break
		}
	}

	if sawFunc {
		return false
	}
	return strings.Contains(s, "struct {") || strings.Contains(s, "interface {")
}

func scanContractLineDelimiters(line string) (braceDelta, parenDelta, firstBracePos int, hasOpenBrace bool) {
	firstBracePos = -1
	var inDoubleQuote, inBacktick bool
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if ch == '\\' && inDoubleQuote && i+1 < len(line) {
			i++
			continue
		}
		if ch == '"' && !inBacktick {
			inDoubleQuote = !inDoubleQuote
			continue
		}
		if ch == '`' && !inDoubleQuote {
			inBacktick = !inBacktick
			continue
		}
		if !inDoubleQuote && !inBacktick {
			if ch == '/' && i+1 < len(line) && line[i+1] == '/' {
				break
			}
			switch ch {
			case '{':
				braceDelta++
				if !hasOpenBrace {
					hasOpenBrace = true
					firstBracePos = i
				}
			case '}':
				braceDelta--
			case '(':
				parenDelta++
			case ')':
				parenDelta--
			}
		}
	}
	return braceDelta, parenDelta, firstBracePos, hasOpenBrace
}

func ExtractSymbolSignature(sourceCode, symName, lang string) string {
	return ExtractSymbolSignatureForKind(sourceCode, symName, lang, "")
}

func ExtractSymbolSignatureForKind(sourceCode, symName, lang, kind string) string {
	raw := strings.TrimSpace(sourceCode)
	if raw == "" {
		return ""
	}
	lines := strings.Split(sourceCode, "\n")
	if len(lines) == 0 {
		return ""
	}

	startIdx := -1
	symLower := strings.ToLower(symName)
	for i, l := range lines {
		trimmed := strings.TrimSpace(l)
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "/*") {
			continue
		}
		if symLower != "" && strings.Contains(strings.ToLower(trimmed), symLower) {
			startIdx = i
			break
		}
	}
	if startIdx == -1 {
		startIdx = 0
	}

	docCommentStart := startIdx
	for docCommentStart > 0 {
		prev := strings.TrimSpace(lines[docCommentStart-1])
		if strings.HasPrefix(prev, "//") || strings.HasPrefix(prev, "#") || strings.HasPrefix(prev, "*") || strings.HasPrefix(prev, "/*") {
			docCommentStart--
			if startIdx-docCommentStart >= docCommentLookbackLines {
				break
			}
		} else {
			break
		}
	}

	var commentLines []string
	for i := docCommentStart; i < startIdx; i++ {
		commentLines = append(commentLines, lines[i])
	}

	var sigLines []string
	normLang := strings.ToLower(strings.TrimSpace(lang))
	if normLang == "python" || normLang == "mojo" {
		parenDepth := 0
		for i := startIdx; i < len(lines); i++ {
			line := lines[i]
			sigLines = append(sigLines, line)
			for _, ch := range line {
				if ch == '(' || ch == '[' || ch == '{' {
					parenDepth++
				} else if ch == ')' || ch == ']' || ch == '}' {
					parenDepth--
				}
			}
			trimmed := strings.TrimSpace(line)
			if parenDepth <= 0 && strings.HasSuffix(trimmed, ":") {
				break
			}
			if i-startIdx >= pythonContractMaxLines {
				break
			}
		}
		res := append(commentLines, sigLines...)
		lastIdx := len(res) - 1
		if lastIdx >= 0 {
			res[lastIdx] = strings.TrimRight(res[lastIdx], " ") + " ..."
		}
		return strings.Join(res, "\n")
	}

	// Keyword-closed, shell, and declarative brace blocks keep valid syntax when folded as header + language comment + real closer.
	switch normLang {
	case "ruby", "elixir", "lua", "objc", "bash", "sh", "zsh", "shell", "hcl", "nix", "lean", "lean4":
		if normLang == "lean" || normLang == "lean4" {
			res := append(commentLines, lines[startIdx])
			if strings.HasSuffix(strings.TrimSpace(lines[startIdx]), ":=") {
				for j := startIdx + 1; j < len(lines); j++ {
					t := strings.TrimSpace(lines[j])
					if t == "" || strings.HasPrefix(t, "--") {
						continue
					}
					res = append(res, lines[j])
					break
				}
			}
			res = append(res, "  -- ... [contract]")
			return strings.Join(res, "\n")
		}
		lastIdx := len(lines) - 1
		for lastIdx > startIdx && strings.TrimSpace(lines[lastIdx]) == "" {
			lastIdx--
		}
		lastTrim := strings.TrimSpace(lines[lastIdx])
		var closer, comment string
		switch normLang {
		case "ruby", "elixir":
			if lastTrim == "end" {
				closer, comment = lines[lastIdx], "  # ... [contract]"
			}
		case "lua":
			if lastTrim == "end" {
				closer, comment = lines[lastIdx], "  -- ... [contract]"
			}
		case "objc":
			if lastTrim == "@end" {
				closer, comment = lines[lastIdx], "// ... [contract]"
			}
		case "bash", "sh", "zsh", "shell", "hcl", "nix":
			if lastTrim == "}" {
				closer, comment = lines[lastIdx], "  # ... [contract]"
			}
		}
		if closer != "" {
			res := append(commentLines, lines[startIdx], comment, closer)
			return strings.Join(res, "\n")
		}
	}

	firstLine := strings.TrimSpace(lines[startIdx])
	isTypeDecl := isTypeDeclarationKind(kind)
	if !isTypeDecl && strings.TrimSpace(kind) == "" {
		isTypeDecl = looksLikeTypeDeclaration(firstLine)
	}

	maxSigLines := contractMaxLinesDefault
	if isTypeDecl {
		maxSigLines = contractMaxLinesTypeDecl
	}

	braceDepth := 0
	parenDepth := 0
	openedBrace := false
	for i := startIdx; i < len(lines); i++ {
		line := lines[i]
		sigLines = append(sigLines, line)
		braceDelta, parenDelta, firstBracePos, lineOpened := scanContractLineDelimiters(line)
		braceDepth += braceDelta
		parenDepth += parenDelta
		if lineOpened {
			openedBrace = true
		}

		trimmed := strings.TrimSpace(line)
		if isTypeDecl {
			if openedBrace && braceDepth <= 0 {
				break
			}
			if !openedBrace && parenDepth <= 0 && strings.HasSuffix(trimmed, ";") {
				break
			}
			if !openedBrace && parenDepth <= 0 && normLang == "go" &&
				strings.HasPrefix(trimmed, "type ") && !strings.HasSuffix(trimmed, "(") &&
				!strings.Contains(trimmed, "struct") && !strings.Contains(trimmed, "interface") {
				break
			}
		} else {
			if openedBrace {
				last := sigLines[len(sigLines)-1]
				if firstBracePos >= 0 {
					sigLines[len(sigLines)-1] = strings.TrimRight(last[:firstBracePos], " \t") + " { ... }"
				}
				break
			}
			if !openedBrace && parenDepth <= 0 && strings.HasSuffix(trimmed, ";") {
				break
			}
		}

		if i-startIdx >= maxSigLines {
			sigLines = append(sigLines, "// ... [contract truncated]")
			break
		}
	}

	allLines := append(commentLines, sigLines...)
	return strings.Join(allLines, "\n")
}

type lineScopeState struct {
	depthAfter    int
	stackSnapshot []string
	trimmed       string
}

func stripLineBraces(line, lang string) (opens, closes int, lineIndent string) {
	indentEnd := 0
	for indentEnd < len(line) && (line[indentEnd] == ' ' || line[indentEnd] == '\t') {
		indentEnd++
	}
	lineIndent = line[:indentEnd]

	var inSingleQuote, inDoubleQuote, inBacktick bool
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if ch == '\\' && (inSingleQuote || inDoubleQuote) && i+1 < len(line) {
			i++
			continue
		}
		if ch == '`' && !inSingleQuote && !inDoubleQuote {
			inBacktick = !inBacktick
			continue
		}
		if ch == '"' && !inSingleQuote && !inBacktick {
			inDoubleQuote = !inDoubleQuote
			continue
		}
		if ch == '\'' && !inDoubleQuote && !inBacktick {
			inSingleQuote = !inSingleQuote
			continue
		}
		if !inSingleQuote && !inDoubleQuote && !inBacktick {
			if ch == '/' && i+1 < len(line) && line[i+1] == '/' {
				break
			}
			if ch == '#' && (lang == "python" || lang == "mojo" || lang == "ruby" || lang == "bash" || lang == "sh" || lang == "powershell" || lang == "nix" || lang == "hcl") {
				break
			}
			if ch == '{' {
				opens++
			} else if ch == '}' {
				closes++
			}
		}
	}
	return opens, closes, lineIndent
}

func SliceCodeByAspect(sourceCode, symName, lang string, aspect CodeAspect, actualStart, actualEnd int, maxLines int) string {
	raw := strings.TrimRight(sourceCode, "\r\n")
	if raw == "" {
		return "// [Source code slice unavailable in archive]"
	}

	if aspect == AspectContract {
		return ExtractSymbolSignature(raw, symName, lang)
	}

	if aspect == AspectFull {
		return raw
	}

	lines := strings.Split(raw, "\n")
	if maxLines <= 0 {
		maxLines = 40
	}

	if len(lines) <= maxLines {
		return raw
	}

	coordNotice := ""
	if actualStart > 0 && actualEnd >= actualStart {
		coordNotice = fmt.Sprintf(" (L%d-L%d)", actualStart, actualEnd)
	}

	normLang := strings.ToLower(strings.TrimSpace(lang))
	if normLang == "python" || normLang == "mojo" {
		ceiling := maxLines - 3
		if ceiling > len(lines)-1 {
			ceiling = len(lines) - 1
		}
		minRequired := 10
		if ceiling < minRequired {
			minRequired = ceiling / 2
		}

		baseIndent := 0
		for _, l := range lines {
			if strings.TrimSpace(l) != "" {
				baseIndent = len(l) - len(strings.TrimLeft(l, " "))
				break
			}
		}
		targetIndent := baseIndent + 4

		snapIdx := -1
		for i := ceiling; i >= minRequired; i-- {
			trimmed := strings.TrimSpace(lines[i])
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			leadingSpaces := len(lines[i]) - len(strings.TrimLeft(lines[i], " "))
			if leadingSpaces == targetIndent {
				snapIdx = i
				break
			}
		}
		if snapIdx == -1 {
			snapIdx = ceiling
		}

		for snapIdx > 0 && (strings.TrimSpace(lines[snapIdx]) == "" || strings.HasPrefix(strings.TrimSpace(lines[snapIdx]), "#")) {
			snapIdx--
		}

		keptLines := lines[:snapIdx+1]
		omittedCount := len(lines) - len(keptLines)

		var b strings.Builder
		b.WriteString(strings.Join(keptLines, "\n"))
		b.WriteString("\n")
		fmt.Fprintf(&b, "%s# ... [%d lines of internal implementation omitted for pedagogy%s]\n", strings.Repeat(" ", targetIndent), omittedCount, coordNotice)
		return strings.TrimRight(b.String(), "\n")
	}

	// Structured/script and keyword-closed (end/@end) languages never snap via C-style braces.
	switch normLang {
	case "markdown", "md", "html", "xml", "bash", "sh", "zsh", "shell", "yaml", "yml", "toml", "sql", "text", "dockerfile",
		"ruby", "elixir", "lua", "objc", "lean", "lean4":
		ceiling := maxLines - 3
		if ceiling > len(lines)-1 {
			ceiling = len(lines) - 1
		}
		minRequired := 10
		if ceiling < minRequired {
			minRequired = ceiling / 2
		}

		snapIdx := -1
		for i := ceiling; i >= minRequired; i-- {
			trimmed := strings.TrimSpace(lines[i])
			if trimmed == "" {
				snapIdx = i
				break
			}
		}
		if snapIdx == -1 {
			snapIdx = ceiling
		}

		for snapIdx > 0 && strings.TrimSpace(lines[snapIdx]) == "" {
			snapIdx--
		}

		keptLines := lines[:snapIdx+1]
		closingLine := ""
		lastIdx := len(lines) - 1
		for lastIdx > snapIdx && strings.TrimSpace(lines[lastIdx]) == "" {
			lastIdx--
		}
		if lastIdx > snapIdx {
			lastTrim := strings.TrimSpace(lines[lastIdx])
			switch normLang {
			case "ruby", "elixir", "lua":
				if lastTrim == "end" {
					closingLine = lines[lastIdx]
				}
			case "objc":
				if lastTrim == "@end" {
					closingLine = lines[lastIdx]
				}
			case "bash", "sh", "zsh", "shell":
				if lastTrim == "}" {
					closingLine = lines[lastIdx]
				}
			}
		}
		omittedCount := len(lines) - len(keptLines)
		if closingLine != "" {
			omittedCount = lastIdx - len(keptLines)
		}

		var b strings.Builder
		b.WriteString(strings.Join(keptLines, "\n"))
		b.WriteString("\n")

		switch normLang {
		case "markdown", "md", "html", "xml":
			fmt.Fprintf(&b, "<!-- ... [%d lines omitted for pedagogy%s] -->\n", omittedCount, coordNotice)
		case "sql", "lua", "lean", "lean4":
			fmt.Fprintf(&b, "-- ... [%d lines of defensive/internal logic omitted for pedagogy%s]\n", omittedCount, coordNotice)
		case "objc":
			fmt.Fprintf(&b, "// ... [%d lines of defensive/internal logic omitted for pedagogy%s]\n", omittedCount, coordNotice)
		case "text":
			fmt.Fprintf(&b, "... [%d lines omitted for pedagogy%s]\n", omittedCount, coordNotice)
		default:
			fmt.Fprintf(&b, "# ... [%d lines of defensive/internal logic omitted for pedagogy%s]\n", omittedCount, coordNotice)
		}
		if closingLine != "" {
			b.WriteString(closingLine)
			b.WriteString("\n")
		}

		return strings.TrimRight(b.String(), "\n")
	}

	ceiling := maxLines - 3
	if ceiling > len(lines)-1 {
		ceiling = len(lines) - 1
	}
	if ceiling < 0 {
		ceiling = 0
	}
	minRequired := 10
	if ceiling < minRequired {
		minRequired = ceiling / 2
	}

	states := make([]lineScopeState, ceiling+1)
	var stack []string
	baseBodyDepth := 1

	defaultIndent := "\t"
	for _, l := range lines {
		if strings.HasPrefix(l, "\t") {
			defaultIndent = "\t"
			break
		}
		if strings.HasPrefix(l, "    ") {
			defaultIndent = "    "
			break
		}
	}

	for i := 0; i <= ceiling; i++ {
		l := lines[i]
		opens, closes, lineIndent := stripLineBraces(l, lang)
		for k := 0; k < opens; k++ {
			stack = append(stack, lineIndent)
		}
		for k := 0; k < closes; k++ {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
		stackCopy := make([]string, len(stack))
		copy(stackCopy, stack)
		trimmed := strings.TrimSpace(l)
		states[i] = lineScopeState{
			depthAfter:    len(stack),
			stackSnapshot: stackCopy,
			trimmed:       trimmed,
		}
	}

	snapIdx := -1
	for i := ceiling; i >= minRequired; i-- {
		s := states[i]
		if s.depthAfter == baseBodyDepth && s.trimmed != "" && !strings.HasPrefix(s.trimmed, "//") && !strings.HasPrefix(s.trimmed, "/*") {
			snapIdx = i
			break
		}
	}

	if snapIdx == -1 {
		for i := ceiling; i >= minRequired; i-- {
			s := states[i]
			if s.depthAfter == baseBodyDepth+1 && s.trimmed != "" && !strings.HasPrefix(s.trimmed, "//") && !strings.HasPrefix(s.trimmed, "/*") {
				snapIdx = i
				break
			}
		}
	}

	if snapIdx == -1 {
		minD := 99999
		for i := ceiling; i >= minRequired; i-- {
			s := states[i]
			if s.trimmed != "" && s.depthAfter < minD {
				minD = s.depthAfter
				snapIdx = i
			}
		}
	}

	if snapIdx == -1 {
		snapIdx = ceiling
	}

	for snapIdx > 0 && (strings.TrimSpace(lines[snapIdx]) == "" || strings.HasPrefix(strings.TrimSpace(lines[snapIdx]), "//") || strings.HasPrefix(strings.TrimSpace(lines[snapIdx]), "/*")) {
		snapIdx--
	}

	keptLines := lines[:snapIdx+1]
	omittedCount := len(lines) - len(keptLines)
	snapState := states[snapIdx]

	var b strings.Builder
	b.WriteString(strings.Join(keptLines, "\n"))
	b.WriteString("\n")

	commentIndent := defaultIndent
	if len(snapState.stackSnapshot) > 0 {
		topIndent := snapState.stackSnapshot[len(snapState.stackSnapshot)-1]
		commentIndent = topIndent + defaultIndent
	}

	commentPrefix := "//"
	if normLang == "powershell" || normLang == "nix" || normLang == "hcl" {
		commentPrefix = "#"
	}
	fmt.Fprintf(&b, "%s%s ... [%d lines of defensive/internal logic omitted for pedagogy%s]\n", commentIndent, commentPrefix, omittedCount, coordNotice)

	for k := len(snapState.stackSnapshot) - 1; k >= 0; k-- {
		braceIndent := snapState.stackSnapshot[k]
		fmt.Fprintf(&b, "%s}\n", braceIndent)
	}

	return strings.TrimRight(b.String(), "\n")
}
