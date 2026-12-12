package armor

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

type CodeAspect string

const (
	AspectAuto     CodeAspect = "auto"
	AspectCore     CodeAspect = "core"
	AspectContract CodeAspect = "contract"
	AspectFull     CodeAspect = "full"
)

func NormalizeCodeAspect(raw string) CodeAspect {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "core":
		return AspectCore
	case "contract":
		return AspectContract
	case "full", "implementation":
		return AspectFull
	default:
		return AspectAuto
	}
}

type CodeSlotHeader struct {
	FileIndex int        `json:"fileIndex"`
	Symbol    string     `json:"symbol"`
	StartLine int        `json:"startLine"`
	EndLine   int        `json:"endLine"`
	Aspect    CodeAspect `json:"aspect"`
	RawLang   string     `json:"rawLang"`
	RawFence  string     `json:"rawFence"`
	Path      string     `json:"path,omitempty"`
}

type CodeSlotResolver func(fileIndex int, relPath, symbol string, reqStart, reqEnd int) (sourceCode string, actualStart, actualEnd int, found bool)

func DetectSourceLanguage(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".go":
		return "go"
	case ".ts":
		return "typescript"
	case ".tsx":
		return "tsx"
	case ".js", ".mjs", ".cjs":
		return "javascript"
	case ".jsx":
		return "jsx"
	case ".py":
		return "python"
	case ".rs":
		return "rust"
	case ".java":
		return "java"
	case ".c", ".h":
		return "c"
	case ".cpp", ".cc", ".cxx", ".hpp":
		return "cpp"
	case ".rb":
		return "ruby"
	case ".php":
		return "php"
	case ".cs":
		return "csharp"
	case ".swift":
		return "swift"
	case ".kt", ".kts":
		return "kotlin"
	case ".json":
		return "json"
	case ".yaml", ".yml":
		return "yaml"
	case ".sql":
		return "sql"
	case ".sh", ".bash", ".zsh":
		return "bash"
	case ".md", ".markdown", ".mdx":
		return "markdown"
	case ".html", ".htm":
		return "html"
	case ".css", ".scss", ".less":
		return "css"
	case ".toml":
		return "toml"
	default:
		return "text"
	}
}

func ParseCodeSlotHeader(firstLine string) (*CodeSlotHeader, bool) {
	trimmed := strings.TrimSpace(firstLine)
	if trimmed == "" {
		return nil, false
	}

	if strings.HasPrefix(trimmed, "<!--") && strings.Contains(trimmed, "CODE_SLOT") {
		return parseXmlCodeSlotTag(trimmed)
	}

	fenceChar := trimmed[0]
	if fenceChar != '`' && fenceChar != '~' {
		return nil, false
	}
	fenceLen := 0
	for fenceLen < len(trimmed) && trimmed[fenceLen] == fenceChar {
		fenceLen++
	}
	if fenceLen < 3 {
		return nil, false
	}

	rest := strings.TrimSpace(trimmed[fenceLen:])
	if rest == "" {
		return nil, false
	}

	rawLang := ""
	langEnd := 0
	for langEnd < len(rest) {
		ch := rest[langEnd]
		if ch == ' ' || ch == '\t' || ch == '/' || ch == '#' || ch == '-' || ch == '[' {
			break
		}
		langEnd++
	}
	rawLang = strings.TrimSpace(rest[:langEnd])
	rem := strings.TrimSpace(rest[langEnd:])

	return parseFileHandleRemnant(rem, rawLang, trimmed)
}

func parseFileHandleRemnant(rem, rawLang, rawFence string) (*CodeSlotHeader, bool) {
	if rem == "" {
		return nil, false
	}

	remNoComment := stripLineCommentPrefix(rem)
	fileIdxInRem := strings.Index(strings.ToLower(remNoComment), "file")
	var afterDigits string
	var fileIndex int

	if fileIdxInRem >= 0 {
		// Rejects slashes or alphanumerics before "file" so resolved paths like src/file2/x.ts#foo are never re-hydrated.
		for k := 0; k < fileIdxInRem; k++ {
			ch := remNoComment[k]
			if ch == ' ' || ch == '\t' || ch == '[' || ch == ']' || ch == '#' {
				continue
			}
			return nil, false
		}
		afterFile := remNoComment[fileIdxInRem+4:]
		p := 0
		for p < len(afterFile) && (afterFile[p] == ' ' || afterFile[p] == '\t') {
			p++
		}

		digitStart := p
		for p < len(afterFile) && afterFile[p] >= '0' && afterFile[p] <= '9' {
			p++
		}
		if p == digitStart {
			return nil, false
		}
		idx, err := strconv.Atoi(afterFile[digitStart:p])
		if err != nil || idx < 1 {
			return nil, false
		}
		// Restricts delimiters after fileIndex so root paths like file1.ts#sym are not mistaken for handles.
		tail := afterFile[p:]
		ts := 0
		for ts < len(tail) && (tail[ts] == ' ' || tail[ts] == '\t') {
			ts++
		}
		if ts < len(tail) && tail[ts] != '#' && tail[ts] != ']' {
			return nil, false
		}
		fileIndex = idx
		afterDigits = afterFile[p:]
	} else {
		if !strings.HasPrefix(remNoComment, "[") {
			return nil, false
		}
		afterBracket := remNoComment[1:]
		p := 0
		for p < len(afterBracket) && (afterBracket[p] == ' ' || afterBracket[p] == '\t' || afterBracket[p] == '#') {
			p++
		}
		digitStart := p
		for p < len(afterBracket) && afterBracket[p] >= '0' && afterBracket[p] <= '9' {
			p++
		}
		if p == digitStart {
			return nil, false
		}
		idx, err := strconv.Atoi(afterBracket[digitStart:p])
		if err != nil || idx < 1 {
			return nil, false
		}
		tail := afterBracket[p:]
		ts := 0
		for ts < len(tail) && (tail[ts] == ' ' || tail[ts] == '\t') {
			ts++
		}
		if ts >= len(tail) || (tail[ts] != '#' && tail[ts] != ']') {
			return nil, false
		}
		if tail[ts] == ']' && strings.TrimSpace(tail[ts+1:]) != "" {
			return nil, false
		}
		fileIndex = idx
		afterDigits = afterBracket[p:]
	}

	header := &CodeSlotHeader{
		FileIndex: fileIndex,
		Aspect:    AspectAuto,
		RawLang:   rawLang,
		RawFence:  rawFence,
	}

	hashIdx := strings.Index(afterDigits, "#")
	if hashIdx >= 0 {
		anchorRaw := afterDigits[hashIdx+1:]
		bracketIdx := strings.Index(anchorRaw, "]")
		if bracketIdx >= 0 {
			anchorRaw = anchorRaw[:bracketIdx]
		}
		anchorRaw = strings.TrimSpace(anchorRaw)

		colonIdx := strings.Index(anchorRaw, ":")
		if colonIdx >= 0 {
			header.Aspect = NormalizeCodeAspect(anchorRaw[colonIdx+1:])
			anchorRaw = strings.TrimSpace(anchorRaw[:colonIdx])
		}

		if strings.HasPrefix(anchorRaw, "L") || strings.HasPrefix(anchorRaw, "l") || (len(anchorRaw) > 0 && anchorRaw[0] >= '0' && anchorRaw[0] <= '9') {
			sLine, eLine, isRange := parseLineRange(anchorRaw)
			if isRange {
				header.StartLine = sLine
				header.EndLine = eLine
			} else {
				header.Symbol = anchorRaw
			}
		} else {
			header.Symbol = anchorRaw
		}
	}

	return header, true
}

func parseXmlCodeSlotTag(tag string) (*CodeSlotHeader, bool) {
	header := &CodeSlotHeader{
		Aspect:   AspectAuto,
		RawFence: tag,
	}

	if idx := strings.Index(tag, "file="); idx >= 0 {
		sub := tag[idx+5:]
		sub = strings.TrimPrefix(sub, "\"")
		sub = strings.TrimPrefix(sub, "'")
		p := 0
		for p < len(sub) && sub[p] >= '0' && sub[p] <= '9' {
			p++
		}
		if p > 0 {
			if n, err := strconv.Atoi(sub[:p]); err == nil {
				header.FileIndex = n
			}
		}
	}
	if header.FileIndex < 1 {
		if path, sLine, eLine, ok := parseCodeSlotPathPayload(tag); ok {
			header.Path = path
			header.StartLine = sLine
			header.EndLine = eLine
			return header, true
		}
		return nil, false
	}

	if idx := strings.Index(tag, "symbol="); idx >= 0 {
		sub := tag[idx+7:]
		if len(sub) > 0 && (sub[0] == '"' || sub[0] == '\'') {
			quote := sub[0]
			sub = sub[1:]
			if endQ := strings.IndexByte(sub, quote); endQ >= 0 {
				header.Symbol = sub[:endQ]
			}
		}
	}

	if idx := strings.Index(tag, "aspect="); idx >= 0 {
		sub := tag[idx+7:]
		if len(sub) > 0 && (sub[0] == '"' || sub[0] == '\'') {
			quote := sub[0]
			sub = sub[1:]
			if endQ := strings.IndexByte(sub, quote); endQ >= 0 {
				header.Aspect = NormalizeCodeAspect(sub[:endQ])
			}
		}
	}

	if idx := strings.Index(tag, "lang="); idx >= 0 {
		sub := tag[idx+5:]
		if len(sub) > 0 && (sub[0] == '"' || sub[0] == '\'') {
			quote := sub[0]
			sub = sub[1:]
			if endQ := strings.IndexByte(sub, quote); endQ >= 0 {
				header.RawLang = sub[:endQ]
			}
		}
	}

	return header, true
}

func parseCodeSlotPathPayload(tag string) (path string, startLine, endLine int, ok bool) {
	idx := strings.Index(tag, "CODE_SLOT")
	if idx < 0 {
		return "", 0, 0, false
	}
	rest := tag[idx+len("CODE_SLOT"):]
	p := 0
	for p < len(rest) && (rest[p] == ' ' || rest[p] == '\t') {
		p++
	}
	if p >= len(rest) || rest[p] != ':' {
		return "", 0, 0, false
	}
	payload := rest[p+1:]
	if endIdx := strings.Index(payload, "-->"); endIdx >= 0 {
		payload = payload[:endIdx]
	}
	payload = strings.TrimSpace(strings.Trim(strings.TrimSpace(payload), "`"))
	if payload == "" {
		return "", 0, 0, false
	}
	if strings.HasSuffix(payload, ")") {
		if open := strings.LastIndex(payload, "("); open > 0 {
			inner := strings.TrimSpace(payload[open+1 : len(payload)-1])
			if s, e, isRange := parseLineRange(inner); isRange {
				return strings.TrimSpace(payload[:open]), s, e, true
			}
		}
	}
	// Requires a valid Lx-Ly suffix after ':' so colons inside file paths are not stripped.
	if c := strings.LastIndex(payload, ":"); c > 0 {
		if s, e, isRange := parseLineRange(strings.TrimSpace(payload[c+1:])); isRange {
			return strings.TrimSpace(payload[:c]), s, e, true
		}
	}
	return payload, 0, 0, true
}

func lookupFileIndexByPath(files []ArmorFileRef, path string) int {
	path = strings.TrimSpace(strings.Trim(strings.TrimSpace(path), "`"))
	if path == "" {
		return 0
	}
	for i := range files {
		if files[i].Path == path {
			return i + 1
		}
	}
	return 0
}

var lineCommentPrefixes = []string{"//", "#", "--", ";;", "%", "/*", "*"}

func stripLineCommentPrefix(line string) string {
	s := strings.TrimSpace(line)
	for s != "" {
		matched := false
		for _, p := range lineCommentPrefixes {
			if strings.HasPrefix(s, p) {
				s = strings.TrimSpace(strings.TrimPrefix(s, p))
				matched = true
				break
			}
		}
		if !matched {
			return s
		}
	}
	return s
}

func synthesizeFenceHeader(fenceChar byte, fenceLen int, rawLang string, header *CodeSlotHeader) (string, bool) {
	if header == nil || header.FileIndex < 1 {
		return "", false
	}
	if fenceLen < 3 {
		fenceLen = 3
	}
	anchor := header.Symbol
	if anchor == "" && header.StartLine > 0 {
		anchor = fmt.Sprintf("L%d", header.StartLine)
		if header.EndLine > header.StartLine {
			anchor = fmt.Sprintf("L%d-L%d", header.StartLine, header.EndLine)
		}
	}
	var b strings.Builder
	b.WriteString(strings.Repeat(string(fenceChar), fenceLen))
	if rawLang != "" {
		b.WriteString(rawLang)
	}
	b.WriteString(" // [File ")
	b.WriteString(strconv.Itoa(header.FileIndex))
	if anchor != "" {
		b.WriteString("#")
		b.WriteString(anchor)
	}
	if header.Aspect != "" && header.Aspect != AspectAuto {
		b.WriteString(":")
		b.WriteString(string(header.Aspect))
	}
	b.WriteString("]")
	return b.String(), true
}

const maxBodyHintLines = 3

// Any non-comment body line marks a freeform code block (e.g. step "[1]" or "// arr[1]") that stays verbatim.
func parseBodyCodeSlotHint(firstLine, bodyWithClose string, files []ArmorFileRef) (string, bool) {
	trimmed := strings.TrimSpace(firstLine)
	if trimmed == "" {
		return "", false
	}
	fenceChar := trimmed[0]
	if fenceChar != '`' && fenceChar != '~' {
		return "", false
	}
	fenceLen := 0
	for fenceLen < len(trimmed) && trimmed[fenceLen] == fenceChar {
		fenceLen++
	}
	if fenceLen < 3 {
		return "", false
	}
	rest := strings.TrimSpace(trimmed[fenceLen:])
	langEnd := 0
	for langEnd < len(rest) {
		ch := rest[langEnd]
		if ch == ' ' || ch == '\t' || ch == '/' || ch == '#' || ch == '-' || ch == '[' {
			break
		}
		langEnd++
	}
	rawLang := strings.TrimSpace(rest[:langEnd])
	if strings.TrimSpace(rest[langEnd:]) != "" {
		return "", false
	}

	var synth string
	found := false
	probed := 0
	for _, ln := range strings.Split(stripClosingFenceLine(bodyWithClose), "\n") {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		if probed < maxBodyHintLines && !found {
			probed++
			if header, ok := parseBodyHintLine(t, files); ok {
				if s, ok2 := synthesizeFenceHeader(fenceChar, fenceLen, rawLang, header); ok2 {
					synth, found = s, true
				}
			}
		}
		if !isBodyCommentLine(t) {
			return "", false
		}
	}
	if !found {
		return "", false
	}
	return synth, true
}

func parseBodyHintLine(t string, files []ArmorFileRef) (*CodeSlotHeader, bool) {
	if strings.HasPrefix(t, "<!--") && strings.Contains(t, "CODE_SLOT") {
		header, ok := parseXmlCodeSlotTag(t)
		if !ok {
			return nil, false
		}
		if header.FileIndex < 1 && header.Path != "" {
			header.FileIndex = lookupFileIndexByPath(files, header.Path)
		}
		return header, header.FileIndex >= 1
	}
	rem := stripLineCommentPrefix(t)
	if rem == t || rem == "" || !strings.HasPrefix(rem, "[") || !strings.HasSuffix(rem, "]") {
		return nil, false
	}
	header, ok := parseFileHandleRemnant(rem, "", t)
	if !ok || header.FileIndex < 1 {
		return nil, false
	}
	if !strings.HasPrefix(strings.ToLower(rem), "[file") && !strings.Contains(rem, "#") {
		return nil, false
	}
	return header, true
}

func isBodyCommentLine(t string) bool {
	if strings.HasPrefix(t, "<!--") {
		return true
	}
	return stripLineCommentPrefix(t) != t
}

func ParseLineRange(raw string) (int, int, bool) {
	return parseLineRange(raw)
}

func parseLineRange(raw string) (int, int, bool) {
	clean := strings.TrimPrefix(strings.TrimPrefix(raw, "L"), "l")
	parts := strings.Split(clean, "-")
	if len(parts) == 1 {
		p1 := strings.TrimPrefix(strings.TrimPrefix(parts[0], "L"), "l")
		if n, err := strconv.Atoi(p1); err == nil && n > 0 {
			return n, n, true
		}
		return 0, 0, false
	}
	if len(parts) == 2 {
		p1 := strings.TrimPrefix(strings.TrimPrefix(parts[0], "L"), "l")
		p2 := strings.TrimPrefix(strings.TrimPrefix(parts[1], "L"), "l")
		n1, err1 := strconv.Atoi(p1)
		n2, err2 := strconv.Atoi(p2)
		if err1 == nil && err2 == nil && n1 > 0 && n2 >= n1 {
			return n1, n2, true
		}
	}
	return 0, 0, false
}
