package armor

import (
	"strings"

	"github.com/opengits/worker-sidecar/internal/mdpat"
)

type ResidualSlot struct {
	BlockIndex int    `json:"blockIndex"`
	Kind       string `json:"kind"`
	Snippet    string `json:"snippet"`
}

const (
	ResidualKindMarker           = "code_slot_marker"
	ResidualKindNotFoundSent     = "not_found_sentinel"
	ResidualKindEmptyBlock       = "empty_block"
	ResidualKindUnhydratedHandle = "unhydrated_handle"
)

const (
	notFoundSentinelPrefix = "// [Source code for "
	notFoundSentinelSuffix = " not found in archive]"
)

const residualSnippetMaxLen = 80

// Unhydrated handles, empty non-mermaid fences, or failure sentinels block DB persistence (fail-closed).
func ScanResidualCodeSlots(mdxContent string) []ResidualSlot {
	if strings.TrimSpace(mdxContent) == "" {
		return nil
	}
	parts := armorSplitByFence(mdxContent)
	var residuals []ResidualSlot
	blockIndex := 0
	for i := 0; i < len(parts); i++ {
		if i%2 == 1 {
			blockIndex++
			if r, ok := scanFencedBlockResidual(parts[i], blockIndex); ok {
				residuals = append(residuals, r)
			}
			continue
		}
		for _, ln := range strings.Split(parts[i], "\n") {
			if isCodeSlotMarkerLine(ln) {
				residuals = append(residuals, ResidualSlot{
					BlockIndex: 0,
					Kind:       ResidualKindMarker,
					Snippet:    truncateResidualSnippet(strings.TrimSpace(ln)),
				})
				continue
			}
			for _, handle := range armorInlineHandleRe.FindAllString(ln, -1) {
				residuals = append(residuals, ResidualSlot{
					BlockIndex: 0,
					Kind:       ResidualKindUnhydratedHandle,
					Snippet:    truncateResidualSnippet(handle),
				})
			}
		}
	}
	return residuals
}

// ScanUnhydratedHandles detects any numeric file handles ([File N], [99]) remaining in fence headers or prose
// after Stage 2 handle resolution.
func ScanUnhydratedHandles(mdxContent string) []ResidualSlot {
	if strings.TrimSpace(mdxContent) == "" {
		return nil
	}
	parts := armorSplitByFence(mdxContent)
	var unhydrated []ResidualSlot
	blockIndex := 0
	for i := 0; i < len(parts); i++ {
		if i%2 == 1 {
			blockIndex++
			newlineIdx := strings.Index(parts[i], "\n")
			if newlineIdx < 0 {
				continue
			}
			firstLine := strings.TrimSpace(parts[i][:newlineIdx])
			if _, ok := ParseCodeSlotHeader(firstLine); ok {
				unhydrated = append(unhydrated, ResidualSlot{
					BlockIndex: blockIndex,
					Kind:       ResidualKindUnhydratedHandle,
					Snippet:    truncateResidualSnippet(firstLine),
				})
				continue
			}
			// Skip hydrated repo source fences (which may legitimately contain test fixtures like "[File 1]").
			if !IsResolvedFenceHeader(firstLine) {
				body := stripClosingFenceLine(parts[i][newlineIdx+1:])
				for _, handle := range armorInlineHandleRe.FindAllString(body, -1) {
					unhydrated = append(unhydrated, ResidualSlot{
						BlockIndex: blockIndex,
						Kind:       ResidualKindUnhydratedHandle,
						Snippet:    truncateResidualSnippet(handle),
					})
				}
			}
			continue
		}
		for _, ln := range strings.Split(parts[i], "\n") {
			for _, handle := range armorInlineHandleRe.FindAllString(ln, -1) {
				unhydrated = append(unhydrated, ResidualSlot{
					BlockIndex: 0,
					Kind:       ResidualKindUnhydratedHandle,
					Snippet:    truncateResidualSnippet(handle),
				})
			}
		}
	}
	return unhydrated
}

func scanFencedBlockResidual(block string, blockIndex int) (ResidualSlot, bool) {
	newlineIdx := strings.Index(block, "\n")
	if newlineIdx < 0 {
		return ResidualSlot{}, false
	}
	firstLine := strings.TrimSpace(block[:newlineIdx])
	body := block[newlineIdx+1:]

	if hasCodeSlotMarkerLine(body) {
		return ResidualSlot{
			BlockIndex: blockIndex,
			Kind:       ResidualKindMarker,
			Snippet:    truncateResidualSnippet(firstLine),
		}, true
	}
	if strings.Contains(body, notFoundSentinelPrefix) && strings.Contains(body, notFoundSentinelSuffix) {
		return ResidualSlot{
			BlockIndex: blockIndex,
			Kind:       ResidualKindNotFoundSent,
			Snippet:    truncateResidualSnippet(firstLine),
		}, true
	}
	if isMermaidFenceLine(firstLine) {
		return ResidualSlot{}, false
	}
	if strings.TrimSpace(stripClosingFenceLine(body)) == "" {
		return ResidualSlot{
			BlockIndex: blockIndex,
			Kind:       ResidualKindEmptyBlock,
			Snippet:    truncateResidualSnippet(firstLine),
		}, true
	}
	if isProgrammingFenceLang(fenceLineLang(firstLine)) && !hasRealCodeBody(body) {
		return ResidualSlot{
			BlockIndex: blockIndex,
			Kind:       ResidualKindEmptyBlock,
			Snippet:    truncateResidualSnippet(firstLine),
		}, true
	}
	return ResidualSlot{}, false
}

// CodeAnchorTag represents a JSX <CodeAnchor ... /> element extracted from prose.
type CodeAnchorTag struct {
	File   string
	Path   string
	Href   string
	Lines  string
	Symbol string
	Raw    string
}

func cleanJSXAttrValue(val string) string {
	v := strings.TrimSpace(val)
	if len(v) >= 2 && v[0] == '{' && v[len(v)-1] == '}' {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		v = v[1 : len(v)-1]
	}
	return strings.TrimSpace(v)
}

func readCodeAnchorTag(prose string, tag ProseTag, start int) CodeAnchorTag {
	entry := CodeAnchorTag{Raw: prose[start:tag.End]}
	if v, has := layerTagAttr(prose, tag, "file"); has {
		entry.File = cleanJSXAttrValue(v)
	}
	if v, has := layerTagAttr(prose, tag, "path"); has {
		entry.Path = cleanJSXAttrValue(v)
	}
	if v, has := layerTagAttr(prose, tag, "href"); has {
		entry.Href = cleanJSXAttrValue(v)
	}
	if v, has := layerTagAttr(prose, tag, "lines"); has {
		entry.Lines = cleanJSXAttrValue(v)
	}
	if v, has := layerTagAttr(prose, tag, "symbol"); has {
		entry.Symbol = cleanJSXAttrValue(v)
	}
	return entry
}

// Matches only standalone HTML placeholders so hydrated source containing "CODE_SLOT" literals does not false-positive.
func hasCodeSlotMarkerLine(body string) bool {
	commentOnly := true
	for _, ln := range strings.Split(body, "\n") {
		t := strings.TrimSpace(ln)
		if t == "" || isClosingFenceLine(t) {
			continue
		}
		if isCodeSlotMarkerLine(t) {
			return true
		}
		if !isBodyCommentLine(t) {
			commentOnly = false
		}
	}
	return commentOnly && strings.Contains(body, "CODE_SLOT")
}

func isCodeSlotMarkerLine(line string) bool {
	t := strings.TrimSpace(line)
	return strings.HasPrefix(t, "<!--") && strings.Contains(t, "CODE_SLOT")
}

func isClosingFenceLine(t string) bool {
	t = strings.TrimSpace(t)
	if len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return false
	}
	return strings.Trim(t, string(t[0])) == ""
}

func isMermaidFenceLine(firstLine string) bool {
	if len(firstLine) < 3 || (firstLine[0] != '`' && firstLine[0] != '~') {
		return false
	}
	fenceLen := 0
	for fenceLen < len(firstLine) && firstLine[fenceLen] == firstLine[0] {
		fenceLen++
	}
	rest := firstLine[fenceLen:]
	langEnd := 0
	for langEnd < len(rest) {
		ch := rest[langEnd]
		if ch == ' ' || ch == '\t' || ch == '/' || ch == '#' || ch == '[' {
			break
		}
		if ch == '-' && (langEnd == 0 || (langEnd+1 < len(rest) && rest[langEnd+1] == '-')) {
			break
		}
		langEnd++
	}
	lang := strings.ToLower(strings.TrimSpace(rest[:langEnd]))
	return lang == "mermaid" || lang == "memory-layout" || lang == "state-stepper" || lang == "tradeoff-matrix"
}

func stripClosingFenceLine(body string) string {
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	if len(lines) == 0 {
		return body
	}
	last := strings.TrimSpace(lines[len(lines)-1])
	if len(last) >= 3 && (last[0] == '`' || last[0] == '~') {
		onlyFence := true
		for k := 0; k < len(last); k++ {
			if last[k] != last[0] {
				onlyFence = false
				break
			}
		}
		if onlyFence {
			return strings.Join(lines[:len(lines)-1], "\n")
		}
	}
	return body
}

func truncateResidualSnippet(s string) string {
	return mdpat.TruncateRunes(strings.TrimSpace(s), residualSnippetMaxLen, "…")
}

type SlotEdit struct {
	BlockIndex  int
	Mode        string
	FenceHeader string
}

const (
	SlotEditModeMap  = "map"
	SlotEditModeDrop = "drop"
)

func ApplyFencedBlockEdits(mdxContent string, edits []SlotEdit) string {
	if len(edits) == 0 || strings.TrimSpace(mdxContent) == "" {
		return mdxContent
	}
	editByIndex := make(map[int]SlotEdit, len(edits))
	dropped := make(map[int]bool)
	for _, e := range edits {
		if e.BlockIndex < 1 {
			continue
		}
		if e.Mode == SlotEditModeDrop {
			dropped[e.BlockIndex] = true
			continue
		}
		if e.Mode == SlotEditModeMap && strings.TrimSpace(e.FenceHeader) != "" {
			editByIndex[e.BlockIndex] = e
		}
	}
	if len(editByIndex) == 0 && len(dropped) == 0 {
		return mdxContent
	}

	parts := armorSplitByFence(mdxContent)
	blockIndex := 0
	for i := 1; i < len(parts); i += 2 {
		blockIndex++
		if edit, ok := editByIndex[blockIndex]; ok {
			closing := closingFenceForHeader(edit.FenceHeader)
			parts[i] = edit.FenceHeader + "\n" + closing
			continue
		}
		if dropped[blockIndex] {
			dropFencePartAndCollapseNewlines(parts, i)
		}
	}
	return strings.Join(parts, "")
}

func dropFencePartAndCollapseNewlines(parts []string, i int) {
	parts[i] = ""
	if i+1 < len(parts) {
		prev := strings.TrimRight(parts[i-1], "\n")
		next := strings.TrimLeft(parts[i+1], "\n")
		if strings.TrimSpace(prev) == "" {
			parts[i-1] = next
			parts[i+1] = ""
		} else if strings.TrimSpace(next) == "" {
			parts[i-1] = prev + "\n\n"
			parts[i+1] = ""
		} else {
			parts[i-1] = prev + "\n\n"
			parts[i+1] = next
		}
	} else {
		parts[i-1] = strings.TrimRight(parts[i-1], "\n") + "\n"
	}
}

func closingFenceForHeader(header string) string {
	t := strings.TrimSpace(header)
	if len(t) >= 3 && (t[0] == '`' || t[0] == '~') {
		n := 0
		for n < len(t) && t[n] == t[0] {
			n++
		}
		if n >= 3 {
			return strings.Repeat(string(t[0]), n)
		}
	}
	return "```"
}

type FencedBlockView struct {
	Index          int
	FirstLine      string
	Lang           string
	Body           string
	BodyDroppable  bool
	PrecedingProse string
}

func EnumerateFencedBlocks(mdxContent string) []FencedBlockView {
	parts := armorSplitByFence(mdxContent)
	views := make([]FencedBlockView, 0)
	idx := 0
	for i := 1; i < len(parts); i += 2 {
		idx++
		block := parts[i]
		newlineIdx := strings.Index(block, "\n")
		if newlineIdx < 0 {
			continue
		}
		firstLine := block[:newlineIdx]
		body := block[newlineIdx+1:]
		views = append(views, FencedBlockView{
			Index:          idx,
			FirstLine:      firstLine,
			Lang:           fenceLineLang(firstLine),
			Body:           body,
			BodyDroppable:  blockBodyDroppable(firstLine, body),
			PrecedingProse: parts[i-1],
		})
	}
	return views
}

type FencedRegion struct {
	IsFence bool
	Text    string
}

func SplitFencedRegions(content string) []FencedRegion {
	parts := armorSplitByFence(content)
	regions := make([]FencedRegion, 0, len(parts))
	for i, p := range parts {
		regions = append(regions, FencedRegion{IsFence: i%2 == 1, Text: p})
	}
	return regions
}

// MaxIllustrativeContrastFencesPerChapter caps how many unanchored illustrative anti-pattern snippets
// may be exempted from anchored-code-ratio denominators per chapter.
const MaxIllustrativeContrastFencesPerChapter = 2

var illustrativeCommentMarkers = []string{
	"illustrative", "anti-pattern", "antipattern", "counterexample",
	"bad example", "naive", "示意", "反例", "伪代码", "常见冗余", "错误写法", "反面教材", "对比示例",
}

// IsIllustrativeContrastFence reports whether an unanchored non-diagram code fence carries an explicit
// illustrative/anti-pattern comment label on its opening body line.
func IsIllustrativeContrastFence(firstLine, body string) bool {
	if isMermaidFenceLine(firstLine) || IsResolvedFenceHeader(firstLine) {
		return false
	}
	for _, rawLine := range strings.Split(body, "\n") {
		trim := strings.TrimSpace(rawLine)
		if trim == "" {
			continue
		}
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			return false
		}
		if !strings.HasPrefix(trim, "//") &&
			!strings.HasPrefix(trim, "#") &&
			!strings.HasPrefix(trim, "/*") &&
			!strings.HasPrefix(trim, "--") &&
			!strings.HasPrefix(trim, ";") {
			return false
		}
		lower := strings.ToLower(trim)
		for _, marker := range illustrativeCommentMarkers {
			if strings.Contains(lower, marker) {
				return true
			}
		}
		return false
	}
	return false
}

func fenceLineLang(firstLine string) string {
	t := strings.TrimSpace(firstLine)
	if len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return ""
	}
	n := 0
	for n < len(t) && t[n] == t[0] {
		n++
	}
	rest := t[n:]
	langEnd := 0
	for langEnd < len(rest) {
		ch := rest[langEnd]
		if ch == ' ' || ch == '\t' || ch == '/' || ch == '#' || ch == '-' || ch == '[' {
			break
		}
		langEnd++
	}
	return strings.TrimSpace(rest[:langEnd])
}

func blockBodyDroppable(firstLine, body string) bool {
	content := strings.TrimSpace(stripClosingFenceLine(body))
	if content == "" {
		return true
	}
	if isProgrammingFenceLang(fenceLineLang(firstLine)) && !hasRealCodeBody(body) {
		return true
	}
	for _, ln := range strings.Split(content, "\n") {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		if isCodeSlotMarkerLine(t) {
			continue
		}
		if strings.HasPrefix(t, notFoundSentinelPrefix) && strings.HasSuffix(t, notFoundSentinelSuffix) {
			continue
		}
		return false
	}
	return true
}

var nonProgrammingFenceLangs = map[string]bool{
	"": true, "mermaid": true, "memory-layout": true, "state-stepper": true, "tradeoff-matrix": true,
	"plantuml": true, "puml": true, "d2": true, "dot": true, "graphviz": true, "erd": true,
	"text": true, "txt": true, "plain": true, "plaintext": true,
	"markdown": true, "md": true, "mdx": true,
	"bash": true, "sh": true, "zsh": true, "shell": true, "console": true, "terminal": true,
	"json": true, "jsonc": true, "yaml": true, "yml": true, "toml": true, "ini": true, "env": true,
	"diff": true, "csv": true, "xml": true, "http": true,
}

func isProgrammingFenceLang(lang string) bool {
	return !nonProgrammingFenceLangs[strings.ToLower(strings.TrimSpace(lang))]
}

var diagramFenceLangs = map[string]bool{
	"mermaid":         true,
	"memory-layout":   true,
	"state-stepper":   true,
	"tradeoff-matrix": true,
	"plantuml":        true,
	"puml":            true,
	"d2":              true,
	"dot":             true,
	"graphviz":        true,
	"erd":             true,
}

// IsDiagramFenceLang reports whether a fence language denotes a conceptual diagram rather than source code.
func IsDiagramFenceLang(lang string) bool {
	return diagramFenceLangs[strings.ToLower(strings.TrimSpace(lang))]
}
