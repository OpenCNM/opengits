package transcription

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/chapter"
)

type introBlockKind int

const (
	introBlockProse introBlockKind = iota
	introBlockPreserved
)

type introBlock struct {
	Kind  introBlockKind
	Sep   string
	Raw   string
	Index int
}

func repairChapterIntro(ctx context.Context, llm LlmGatewayAPI, prep *PrepareResult, doc BookAuditDoc, defect bookAuditDefect, uid string) (string, error) {
	spanStart, spanEnd, blocks, trailing := splitIntroBlocks(doc.Content)
	if len(blocks) == 0 {
		return "", fmt.Errorf("intro span empty even after first-section fallback")
	}
	var introParts []string
	for _, b := range blocks {
		if b.Kind == introBlockProse {
			introParts = append(introParts, fmt.Sprintf("[%d]\n%s", b.Index, b.Raw))
		}
	}
	if len(introParts) == 0 {
		return "", fmt.Errorf("no editable prose paragraphs in intro for %s", doc.Path)
	}
	editableCount := len(introParts)

	targetLang := ""
	if prep != nil {
		targetLang = strings.TrimSpace(derefStrPtr(prep.Effective.TargetLanguage))
	}
	if targetLang == "" || targetLang == "none" {
		targetLang = "zh"
	}

	outline := BuildChapterOutlineSection(chapter.ParseModuleSnapshots(prep.Doc.RepoProfile["codeClusters"]), 0)
	res, err := withLlmRetry(ctx, func() (LlmTextResult, error) {
		return llm.Complete(ctx, "chapter_intro_repair", map[string]any{
			"chapterOutline": outline,
			"chapterTitle":   doc.Title,
			"chapterIndex":   chapterOrderOfPath(doc.Path),
			"totalChapters":  len(chapter.ParseModuleSnapshots(prep.Doc.RepoProfile["codeClusters"])),
			"introSection":   strings.Join(introParts, "\n\n"),
			"fixHint":        defect.FixHint,
			"targetLanguage": targetLang,
		}, &uid)
	})
	if err != nil {
		return "", err
	}

	var payload struct {
		Paragraphs []struct {
			Index int    `json:"index"`
			Text  string `json:"text"`
		} `json:"paragraphs"`
	}
	if err := json.Unmarshal([]byte(normalizeSlotRepairJSON(res.Text)), &payload); err != nil {
		return "", fmt.Errorf("parse intro repair JSON: %w", err)
	}
	if len(payload.Paragraphs) == 0 {
		return "", fmt.Errorf("intro repair returned no paragraphs")
	}

	updates := make(map[int]string, len(payload.Paragraphs))
	for _, p := range payload.Paragraphs {
		if p.Index < 1 || p.Index > editableCount {
			return "", fmt.Errorf("intro paragraph index %d out of range [1,%d]", p.Index, editableCount)
		}
		if _, dup := updates[p.Index]; dup {
			return "", fmt.Errorf("duplicate intro paragraph index %d", p.Index)
		}
		text := strings.TrimSpace(p.Text)
		if text == "" || introRewriteContainsForbiddenSyntax(text) {
			return "", fmt.Errorf("intro paragraph %d empty or contains fences/headings", p.Index)
		}
		updates[p.Index] = text
	}

	var sb strings.Builder
	for _, b := range blocks {
		sb.WriteString(b.Sep)
		if b.Kind == introBlockProse {
			if repl, ok := updates[b.Index]; ok {
				sb.WriteString(repl)
				continue
			}
		}
		sb.WriteString(b.Raw)
	}
	sb.WriteString(trailing)
	return doc.Content[:spanStart] + sb.String() + doc.Content[spanEnd:], nil
}

func introRewriteContainsForbiddenSyntax(text string) bool {
	if strings.Contains(text, "```") || strings.Contains(text, "~~~") {
		return true
	}
	for _, ln := range strings.Split(text, "\n") {
		if isMarkdownHeadingLine(strings.TrimSpace(ln)) {
			return true
		}
	}
	return false
}

// Ignores headings inside <details data-layer="deep"> so injected code sections remain on the main layer.
func findH2OffsetsOutsideFences(body string) []int {
	var offsets []int
	regionStart := 0
	for _, reg := range armor.SplitLayerRegions(body) {
		if !reg.IsFence && !reg.IsDeepDive {
			pos := 0
			text := reg.Text
			for pos < len(text) {
				nl := strings.IndexByte(text[pos:], '\n')
				var line string
				var nextPos int
				if nl < 0 {
					line = text[pos:]
					nextPos = len(text)
				} else {
					line = text[pos : pos+nl]
					nextPos = pos + nl + 1
				}
				trimmed := strings.TrimRight(line, "\r")
				if strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "##\t") {
					offsets = append(offsets, regionStart+pos)
				}
				pos = nextPos
			}
		}
		regionStart += len(reg.Text)
	}
	return offsets
}

func locateIntroBounds(content string) (start, end int) {
	_, body := splitFrontmatter(content)
	bodyOffset := len(content) - len(body)
	h2s := findH2OffsetsOutsideFences(body)
	if len(h2s) == 0 {
		return 0, 0
	}
	if h2s[0] > 0 && strings.TrimSpace(body[:h2s[0]]) != "" {
		return bodyOffset, bodyOffset + h2s[0]
	}
	start = bodyOffset + h2s[0]
	if len(h2s) > 1 {
		return start, bodyOffset + h2s[1]
	}
	return start, len(content)
}

func splitIntroBlocks(content string) (spanStart, spanEnd int, blocks []introBlock, trailing string) {
	spanStart, spanEnd = locateIntroBounds(content)
	if spanEnd <= spanStart {
		return 0, 0, nil, ""
	}
	span := content[spanStart:spanEnd]
	regions := armor.SplitFencedRegions(span)

	var pendingSep strings.Builder
	proseIndex := 0

	for _, reg := range regions {
		if reg.IsFence {
			if reg.Text != "" {
				blocks = append(blocks, introBlock{
					Kind: introBlockPreserved,
					Sep:  pendingSep.String(),
					Raw:  reg.Text,
				})
				pendingSep.Reset()
			}
			continue
		}

		type blockState int
		const (
			stateNone blockState = iota
			stateProse
			statePreserved
		)
		state := stateNone
		var currSep string
		var currRaw strings.Builder
		var currTrailingNL string
		inDirective := false
		inHTMLComment := false
		var jsxStack []string
		pendingOpenTag := false

		flush := func() {
			if state == stateNone {
				return
			}
			kind := introBlockPreserved
			idx := 0
			if state == stateProse {
				kind = introBlockProse
				proseIndex++
				idx = proseIndex
			}
			blocks = append(blocks, introBlock{
				Kind:  kind,
				Sep:   currSep,
				Raw:   currRaw.String(),
				Index: idx,
			})
			pendingSep.WriteString(currTrailingNL)
			currSep = ""
			currRaw.Reset()
			currTrailingNL = ""
			state = stateNone
		}

		appendLine := func(newState blockState, line, nl string) {
			if state == stateNone {
				state = newState
				currSep = pendingSep.String()
				pendingSep.Reset()
				currRaw.WriteString(line)
				currTrailingNL = nl
				return
			}
			currRaw.WriteString(currTrailingNL)
			currRaw.WriteString(line)
			currTrailingNL = nl
		}

		text := reg.Text
		pos := 0
		for pos < len(text) {
			nlIdx := strings.IndexByte(text[pos:], '\n')
			var line, nl string
			if nlIdx < 0 {
				line = text[pos:]
				nl = ""
				pos = len(text)
			} else {
				line = text[pos : pos+nlIdx]
				nl = "\n"
				pos = pos + nlIdx + 1
			}
			trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))

			if inDirective {
				appendLine(statePreserved, line, nl)
				if trimmed == ":::" {
					inDirective = false
					flush()
				}
				continue
			}
			if inHTMLComment {
				appendLine(statePreserved, line, nl)
				if strings.Contains(trimmed, "-->") {
					inHTMLComment = false
					flush()
				}
				continue
			}
			if len(jsxStack) > 0 || pendingOpenTag {
				appendLine(statePreserved, line, nl)
				jsxStack, pendingOpenTag = updateJSXStack(line, jsxStack, pendingOpenTag)
				if len(jsxStack) == 0 && !pendingOpenTag {
					flush()
				}
				continue
			}

			if trimmed == "" {
				flush()
				pendingSep.WriteString(line)
				pendingSep.WriteString(nl)
				continue
			}

			if isMarkdownHeadingLine(trimmed) || isHorizontalRuleLine(trimmed) {
				flush()
				appendLine(statePreserved, line, nl)
				flush()
				continue
			}

			if strings.HasPrefix(trimmed, ":::") {
				flush()
				appendLine(statePreserved, line, nl)
				inDirective = true
				continue
			}

			if strings.HasPrefix(trimmed, "<") {
				flush()
				appendLine(statePreserved, line, nl)
				if strings.HasPrefix(trimmed, "<!--") {
					if !strings.Contains(trimmed, "-->") {
						inHTMLComment = true
					} else {
						flush()
					}
					continue
				}
				jsxStack, pendingOpenTag = updateJSXStack(line, jsxStack, pendingOpenTag)
				if len(jsxStack) == 0 && !pendingOpenTag {
					flush()
				}
				continue
			}

			if isStructuralProseBreaker(trimmed) {
				if state == stateProse {
					flush()
				}
				appendLine(statePreserved, line, nl)
				continue
			}

			if state == statePreserved {
				appendLine(statePreserved, line, nl)
				continue
			}
			appendLine(stateProse, line, nl)
		}
		flush()
	}

	return spanStart, spanEnd, blocks, pendingSep.String()
}

func isMarkdownHeadingLine(trimmed string) bool {
	if trimmed == "" || trimmed[0] != '#' {
		return false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == '#' {
		n++
	}
	if n > 6 {
		return false
	}
	return n == len(trimmed) || trimmed[n] == ' ' || trimmed[n] == '\t'
}

func isHorizontalRuleLine(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	count := 0
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == ch {
			count++
		} else if trimmed[i] != ' ' && trimmed[i] != '\t' {
			return false
		}
	}
	return count >= 3
}

func isStructuralProseBreaker(trimmed string) bool {
	if strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "|") {
		return true
	}
	if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "+ ") ||
		trimmed == "-" || trimmed == "*" || trimmed == "+" ||
		strings.HasPrefix(trimmed, "-\t") || strings.HasPrefix(trimmed, "*\t") || strings.HasPrefix(trimmed, "+\t") {
		return true
	}
	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	if i > 0 && i+1 < len(trimmed) && (trimmed[i] == '.' || trimmed[i] == ')') && (trimmed[i+1] == ' ' || trimmed[i+1] == '\t') {
		return true
	}
	return false
}

var htmlVoidTags = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

func updateJSXStack(line string, stack []string, pendingOpen bool) ([]string, bool) {
	i := 0
	if pendingOpen {
		gt := strings.IndexByte(line, '>')
		if gt < 0 {
			return stack, true
		}
		if gt > 0 && line[gt-1] == '/' && len(stack) > 0 {
			stack = stack[:len(stack)-1]
		}
		pendingOpen = false
		i = gt + 1
	}
	for i < len(line) {
		lt := strings.IndexByte(line[i:], '<')
		if lt < 0 {
			break
		}
		pos := i + lt
		if strings.HasPrefix(line[pos:], "<!--") {
			if end := strings.Index(line[pos+4:], "-->"); end >= 0 {
				i = pos + 4 + end + 3
				continue
			}
			break
		}
		if pos+1 >= len(line) {
			break
		}
		if line[pos+1] == '/' {
			end := pos + 2
			for end < len(line) && isTagNameChar(line[end]) {
				end++
			}
			name := line[pos+2 : end]
			for j := len(stack) - 1; j >= 0; j-- {
				if stack[j] == name {
					stack = stack[:j]
					break
				}
			}
			if gt := strings.IndexByte(line[end:], '>'); gt >= 0 {
				i = end + gt + 1
			} else {
				i = end
			}
			continue
		}
		if !isTagStartChar(line[pos+1]) {
			i = pos + 1
			continue
		}
		end := pos + 1
		for end < len(line) && isTagNameChar(line[end]) {
			end++
		}
		name := line[pos+1 : end]
		gt := strings.IndexByte(line[end:], '>')
		if gt < 0 {
			if !htmlVoidTags[strings.ToLower(name)] {
				stack = append(stack, name)
				pendingOpen = true
			}
			break
		}
		closeIdx := end + gt
		selfClosing := closeIdx > end && line[closeIdx-1] == '/'
		if !selfClosing && !htmlVoidTags[strings.ToLower(name)] {
			stack = append(stack, name)
		}
		i = closeIdx + 1
	}
	return stack, pendingOpen
}

func isTagStartChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isTagNameChar(b byte) bool {
	return isTagStartChar(b) || (b >= '0' && b <= '9') || b == '_' || b == '-' || b == '.'
}
