package webdoc

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

func applyDOMContentLifting(root *html.Node, pageURL string, store *liftStore, tel *ContentLiftTelemetry) {
	if root == nil {
		return
	}
	// Lift CodeGroups before Pill/Card/Callout passes so tablist controls are not stripped as plain chrome.
	liftCodeGroups(root, pageURL, store, tel)
	liftCompactPillLists(root, store, false)
	liftCardGridsAndBlockAnchors(root, pageURL, store, tel)
	liftCallouts(root, store, tel)
	liftSteps(root, store, tel)
	liftAccordions(root, store, tel)
	cleanupUnconsumedTabControls(root)
}

func liftCompactPillLists(root *html.Node, store *liftStore, insideCard bool) {
	if root == nil {
		return
	}
	var lists []*html.Node
	var collect func(*html.Node)
	collect = func(n *html.Node) {
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "opengits-lift" || tag == "pre" || tag == "code" {
				return
			}
			if tag == "ul" || tag == "ol" {
				if isCompactPillList(n, insideCard) {
					lists = append(lists, n)
					return
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collect(c)
		}
	}
	collect(root)

	for _, list := range lists {
		if list.Parent == nil {
			continue
		}
		pills := renderCompactPillList(list)
		if pills != "" {
			replaceNodeWithLift(list, pills, store)
		}
	}
}

func isCompactPillList(listNode *html.Node, insideCard bool) bool {
	if listNode == nil || listNode.Type != html.ElementNode {
		return false
	}
	if strings.EqualFold(getNodeAttr(listNode, "role"), "tablist") || isExplicitStepsContainer(listNode) {
		return false
	}
	tag := strings.ToLower(listNode.Data)
	if !insideCard {
		if hasClassSubstring(listNode, "border-y", "divide-y") {
			return false
		}
		isExplicitPill := hasClassSubstring(listNode, "pill", "chip", "tag", "badge", "inline")
		if !isExplicitPill {
			if isVerticalStackContainer(listNode) {
				return false
			}
			if tag == "ol" && !hasClassSubstring(listNode, "list-none") {
				return false
			}
			if !hasHorizontalFlexOrGridHint(listNode) {
				return false
			}
		}
	}

	var items []*html.Node
	for c := listNode.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode && strings.TrimSpace(c.Data) == "" {
			continue
		}
		if c.Type == html.CommentNode {
			continue
		}
		if c.Type != html.ElementNode || !strings.EqualFold(c.Data, "li") {
			return false
		}
		if strings.EqualFold(getNodeAttr(c, "role"), "tab") {
			return false
		}
		items = append(items, c)
	}
	if len(items) < 2 || len(items) > 24 {
		return false
	}

	for _, li := range items {
		if hasBlockDescendant(li) || hasTagDescendant(li, "a") || hasTagDescendant(li, "img") {
			return false
		}
		txt := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(li), " "))
		runes := utf8.RuneCountInString(txt)
		if runes < 1 || runes > 32 || strings.Contains(txt, "\n") {
			return false
		}
		lastR, _ := utf8.DecodeLastRuneInString(txt)
		switch lastR {
		case '.', '!', '?', '。', '！', '？', ':', '：', ';', '；', ',', '，':
			return false
		}
	}
	return true
}

func renderCompactPillList(listNode *html.Node) string {
	var parts []string
	for c := listNode.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && strings.EqualFold(c.Data, "li") {
			txt := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(c), " "))
			if txt != "" {
				parts = append(parts, formatInlineCodePill(txt))
			}
		}
	}
	return strings.Join(parts, " · ")
}

func formatInlineCodePill(s string) string {
	if !strings.Contains(s, "`") {
		return "`" + s + "`"
	}
	return "`` " + s + " ``"
}

func liftCodeGroups(root *html.Node, pageURL string, store *liftStore, tel *ContentLiftTelemetry) {
	var tablists []*html.Node
	var collect func(*html.Node)
	collect = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if strings.EqualFold(n.Data, "opengits-lift") {
				return
			}
			if strings.EqualFold(getNodeAttr(n, "role"), "tablist") {
				tablists = append(tablists, n)
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collect(c)
		}
	}
	collect(root)

	for _, tablist := range tablists {
		if tablist.Parent == nil {
			continue
		}
		tabs := findDescendantsByAttr(tablist, "role", "tab")
		if len(tabs) == 0 {
			continue
		}

		container := tablist.Parent
		var panels []*html.Node
		for depth := 0; depth < 2 && container != nil; depth++ {
			panels = matchTabPanels(container, root, tabs)
			if len(panels) == len(tabs) {
				break
			}
			if container == root {
				break
			}
			container = container.Parent
		}
		if len(panels) != len(tabs) || container == nil {
			continue
		}

		type tabEntry struct {
			title  string
			lang   string
			code   string
			isCode bool
			bodyMD string
		}
		entries := make([]tabEntry, 0, len(tabs))
		allCode := true
		for i, tab := range tabs {
			tabTitle := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(tab), " "))
			if tabTitle == "" {
				tabTitle = fmt.Sprintf("Tab %d", i+1)
			}
			panel := panels[i]
			clearHiddenAttrs(panel)
			lang, code, okCode := extractPureCodePanel(panel)
			if okCode {
				entries = append(entries, tabEntry{title: tabTitle, lang: lang, code: code, isCode: true})
			} else {
				allCode = false
				liftCompactPillLists(panel, store, false)
				liftCardGridsAndBlockAnchors(panel, pageURL, store, tel)
				liftCallouts(panel, store, tel)
				liftSteps(panel, store, tel)
				liftAccordions(panel, store, tel)
				bodyMD := renderChildListToMarkdown(allChildNodes(panel), store)
				entries = append(entries, tabEntry{title: tabTitle, bodyMD: bodyMD})
			}
		}

		var mdxBuf strings.Builder
		if allCode {
			mdxBuf.WriteString("<CodeGroup>\n")
			for _, e := range entries {
				fence := fenceForCode(e.code)
				mdxBuf.WriteString(fmt.Sprintf(`<CodeGroupItem title="%s">`, formatJSXAttr(e.title)))
				mdxBuf.WriteString("\n\n")
				mdxBuf.WriteString(fence)
				if e.lang != "" {
					mdxBuf.WriteString(e.lang)
				}
				mdxBuf.WriteString("\n")
				mdxBuf.WriteString(e.code)
				if !strings.HasSuffix(e.code, "\n") {
					mdxBuf.WriteString("\n")
				}
				mdxBuf.WriteString(fence)
				mdxBuf.WriteString("\n\n</CodeGroupItem>\n")
			}
			mdxBuf.WriteString("</CodeGroup>")
			if tel != nil {
				tel.CodeGroupsLifted++
			}
		} else {
			for idx, e := range entries {
				if idx > 0 {
					mdxBuf.WriteString("\n\n")
				}
				mdxBuf.WriteString("#### " + e.title + "\n\n")
				if e.isCode {
					fence := fenceForCode(e.code)
					mdxBuf.WriteString(fence)
					if e.lang != "" {
						mdxBuf.WriteString(e.lang)
					}
					mdxBuf.WriteString("\n" + e.code)
					if !strings.HasSuffix(e.code, "\n") {
						mdxBuf.WriteString("\n")
					}
					mdxBuf.WriteString(fence)
				} else if e.bodyMD != "" {
					mdxBuf.WriteString(e.bodyMD)
				}
			}
		}

		if canReplaceWholeTabContainer(container, root, tablist, panels) {
			replaceNodeWithLift(container, strings.TrimSpace(mdxBuf.String()), store)
		} else {
			replaceNodeWithLift(tablist, strings.TrimSpace(mdxBuf.String()), store)
			for _, p := range panels {
				if p.Parent != nil {
					p.Parent.RemoveChild(p)
				}
			}
		}
	}
}

func matchTabPanels(scope, root *html.Node, tabs []*html.Node) []*html.Node {
	var matched []*html.Node
	used := make(map[*html.Node]bool)
	for _, tab := range tabs {
		ctrl := strings.TrimSpace(getNodeAttr(tab, "aria-controls"))
		if ctrl != "" {
			if p := findUniqueElementByID(root, ctrl); p != nil && !used[p] {
				used[p] = true
				matched = append(matched, p)
				continue
			}
		}
	}
	if len(matched) == len(tabs) {
		return matched
	}
	panels := findDescendantsByAttr(scope, "role", "tabpanel")
	if len(panels) == len(tabs) {
		return panels
	}
	return nil
}

func canReplaceWholeTabContainer(container, root, tablist *html.Node, panels []*html.Node) bool {
	if container == nil || container == root || container.Parent == nil {
		return false
	}
	panelSet := make(map[*html.Node]bool, len(panels))
	for _, p := range panels {
		panelSet[p] = true
	}
	var hasExtraText func(*html.Node) bool
	hasExtraText = func(n *html.Node) bool {
		if n == tablist || panelSet[n] {
			return false
		}
		if n.Type == html.TextNode {
			return strings.TrimSpace(n.Data) != ""
		}
		if n.Type == html.ElementNode {
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if hasExtraText(c) {
					return true
				}
			}
		}
		return false
	}
	for c := container.FirstChild; c != nil; c = c.NextSibling {
		if hasExtraText(c) {
			return false
		}
	}
	return true
}

func extractPureCodePanel(panel *html.Node) (lang string, code string, ok bool) {
	var pres []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && strings.EqualFold(n.Data, "pre") {
			pres = append(pres, n)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(panel)
	if len(pres) != 1 {
		return "", "", false
	}
	pre := pres[0]
	var nonPreText strings.Builder
	var checkOutside func(*html.Node) bool
	checkOutside = func(n *html.Node) bool {
		if n == pre {
			return true
		}
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			switch tag {
			case "img", "table", "ul", "ol", "blockquote",
				"p", "h1", "h2", "h3", "h4", "h5", "h6",
				"aside", "details", "figure", "figcaption", "dl", "a":
				return false
			}
		}
		if n.Type == html.TextNode {
			nonPreText.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if !checkOutside(c) {
				return false
			}
		}
		return true
	}
	if !checkOutside(panel) {
		return "", "", false
	}
	extra := strings.TrimSpace(reMultiSpaces.ReplaceAllString(nonPreText.String(), " "))
	if extra != "" {
		// Treat tabs with >24 runes, >2 words, or sentence punctuation as rich mixed panels so prose is never dropped.
		if utf8.RuneCountInString(extra) > 24 || len(strings.Fields(extra)) > 2 || endsWithSentencePunct(extra) || strings.HasSuffix(extra, ":") {
			return "", "", false
		}
	}

	codeNode := findFirstElementByTag(pre, "code")
	if codeNode == nil {
		codeNode = pre
	}
	lang = detectCodeLanguage(pre, codeNode)
	code = strings.TrimRight(extractRawNodeText(codeNode), "\r\n")
	if strings.TrimSpace(code) == "" {
		return "", "", false
	}
	return lang, code, true
}

func detectCodeLanguage(pre, codeNode *html.Node) string {
	for _, n := range []*html.Node{codeNode, pre} {
		if n == nil {
			continue
		}
		if lang := strings.TrimSpace(getNodeAttr(n, "data-language")); lang != "" {
			return lang
		}
		cls := getNodeAttr(n, "class")
		for _, f := range strings.Fields(cls) {
			if strings.HasPrefix(f, "language-") {
				return strings.TrimPrefix(f, "language-")
			}
			if strings.HasPrefix(f, "lang-") {
				return strings.TrimPrefix(f, "lang-")
			}
		}
	}
	return ""
}

func fenceForCode(code string) string {
	maxRun := 2
	cur := 0
	for _, r := range code {
		if r == '`' {
			cur++
			if cur > maxRun {
				maxRun = cur
			}
		} else {
			cur = 0
		}
	}
	return strings.Repeat("`", maxRun+1)
}

func clearHiddenAttrs(root *html.Node) {
	if root == nil {
		return
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			filtered := make([]html.Attribute, 0, len(n.Attr))
			for _, a := range n.Attr {
				kl := strings.ToLower(a.Key)
				if kl == "hidden" || kl == "inert" || (kl == "aria-hidden" && strings.EqualFold(a.Val, "true")) {
					continue
				}
				filtered = append(filtered, a)
			}
			n.Attr = filtered
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
}

func liftAccordions(root *html.Node, store *liftStore, tel *ContentLiftTelemetry) {
	var detailsList []*html.Node
	var collectDetails func(*html.Node)
	collectDetails = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if strings.EqualFold(n.Data, "opengits-lift") {
				return
			}
			if strings.EqualFold(n.Data, "details") {
				detailsList = append(detailsList, n)
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collectDetails(c)
		}
	}
	collectDetails(root)

	type accItem struct {
		node  *html.Node
		title string
		body  string
	}
	var liftedNodes []*html.Node

	for _, det := range detailsList {
		if det.Parent == nil {
			continue
		}
		var sumNode *html.Node
		var bodyNodes []*html.Node
		for c := det.FirstChild; c != nil; c = c.NextSibling {
			if sumNode == nil && c.Type == html.ElementNode && strings.EqualFold(c.Data, "summary") {
				sumNode = c
				continue
			}
			bodyNodes = append(bodyNodes, c)
		}
		if sumNode == nil {
			continue
		}
		title := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(sumNode), " "))
		body := renderChildListToMarkdown(bodyNodes, store)
		if title == "" || body == "" {
			continue
		}
		mdx := fmt.Sprintf("<Accordion title=\"%s\">\n\n%s\n\n</Accordion>", formatJSXAttr(title), body)
		replaceNodeWithLift(det, mdx, store)
		liftedNodes = append(liftedNodes, det)
		if tel != nil {
			tel.AccordionsLifted++
		}
	}
	_ = liftedNodes

	// Require explicit aria-controls panel match for button accordions; never guess sibling DOM elements.
	var triggers []*html.Node
	var collectTriggers func(*html.Node)
	collectTriggers = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if strings.EqualFold(n.Data, "opengits-lift") {
				return
			}
			if !strings.EqualFold(getNodeAttr(n, "role"), "tab") &&
				hasAttr(n, "aria-expanded") &&
				strings.TrimSpace(getNodeAttr(n, "aria-controls")) != "" {
				triggers = append(triggers, n)
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collectTriggers(c)
		}
	}
	collectTriggers(root)

	ctrlRefCount := make(map[string]int, len(triggers))
	for _, trig := range triggers {
		if ctrlID := strings.TrimSpace(getNodeAttr(trig, "aria-controls")); ctrlID != "" {
			ctrlRefCount[ctrlID]++
		}
	}

	consumedTargets := make(map[*html.Node]bool)
	demoteAccordionButton := func(trig *html.Node) {
		if strings.EqualFold(trig.Data, "button") && trig.Parent != nil {
			txt := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(trig), " "))
			if txt != "" {
				trig.Parent.InsertBefore(&html.Node{Type: html.TextNode, Data: txt}, trig)
			}
			trig.Parent.RemoveChild(trig)
		}
	}
	for _, trig := range triggers {
		if trig.Parent == nil {
			continue
		}
		ctrlID := strings.TrimSpace(getNodeAttr(trig, "aria-controls"))
		if ctrlRefCount[ctrlID] != 1 {
			demoteAccordionButton(trig)
			continue
		}
		target := findUniqueElementByID(root, ctrlID)
		if target == nil || consumedTargets[target] || isAncestor(target, trig) || isAncestor(trig, target) {
			demoteAccordionButton(trig)
			continue
		}
		title := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(trig), " "))
		clearHiddenAttrs(target)
		body := renderChildListToMarkdown(allChildNodes(target), store)
		if title == "" || body == "" {
			demoteAccordionButton(trig)
			continue
		}
		consumedTargets[target] = true
		mdx := fmt.Sprintf("<Accordion title=\"%s\">\n\n%s\n\n</Accordion>", formatJSXAttr(title), body)
		replaceTarget := trig
		if trig.Parent != nil && trig.Parent != root && isHeadingTag(trig.Parent) && singleMeaningfulChild(trig.Parent, trig) {
			replaceTarget = trig.Parent
		}
		replaceNodeWithLift(replaceTarget, mdx, store)
		if target.Parent != nil {
			target.Parent.RemoveChild(target)
		}
		if tel != nil {
			tel.AccordionsLifted++
		}
	}

	groupConsecutiveLifts(root, store, "<Accordion ", "<AccordionGroup>\n", "\n</AccordionGroup>")
}

func groupConsecutiveLifts(root *html.Node, store *liftStore, prefix, openTag, closeTag string) {
	if root == nil {
		return
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type != html.ElementNode {
			return
		}
		var run []*html.Node
		flush := func() {
			if len(run) < 2 {
				run = nil
				return
			}
			var parts []string
			for _, node := range run {
				id, err := strconv.Atoi(getNodeAttr(node, "data-lift-id"))
				if err == nil && id >= 0 && id < len(store.blocks) {
					parts = append(parts, store.blocks[id])
				}
			}
			if len(parts) >= 2 {
				merged := openTag + strings.Join(parts, "\n") + closeTag
				newID := store.add(merged)
				first := run[0]
				setNodeAttr(first, "data-lift-id", strconv.Itoa(newID))
				for _, extra := range run[1:] {
					if extra.Parent != nil {
						extra.Parent.RemoveChild(extra)
					}
				}
			}
			run = nil
		}

		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.TextNode && strings.TrimSpace(c.Data) == "" {
				continue
			}
			if c.Type == html.ElementNode && strings.EqualFold(c.Data, "opengits-lift") {
				id, err := strconv.Atoi(getNodeAttr(c, "data-lift-id"))
				if err == nil && id >= 0 && id < len(store.blocks) && strings.HasPrefix(store.blocks[id], prefix) {
					run = append(run, c)
					continue
				}
			}
			flush()
		}
		flush()
	}
	walk(root)
}

func liftCallouts(root *html.Node, store *liftStore, tel *ContentLiftTelemetry) {
	var callouts []*html.Node
	var collect func(*html.Node)
	collect = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if strings.EqualFold(n.Data, "opengits-lift") {
				return
			}
			if _, ok := classifyCalloutNode(n, root); ok {
				callouts = append(callouts, n)
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collect(c)
		}
	}
	collect(root)

	for _, co := range callouts {
		if co.Parent == nil {
			continue
		}
		cType, ok := classifyCalloutNode(co, root)
		if !ok {
			continue
		}
		title, bodyNodes := extractCalloutTitleAndBody(co)
		body := renderChildListToMarkdown(bodyNodes, store)
		if body == "" && title != "" {
			body = title
			title = ""
		}
		if body == "" {
			continue
		}
		origText := extractNodeText(co)
		if !passesNormalizedTextConservation(origText, title+" "+body) {
			continue
		}

		var mdx string
		if title != "" {
			mdx = fmt.Sprintf("<Callout type=\"%s\" title=\"%s\">\n\n%s\n\n</Callout>",
				formatJSXAttr(cType), formatJSXAttr(title), body)
		} else {
			mdx = fmt.Sprintf("<Callout type=\"%s\">\n\n%s\n\n</Callout>",
				formatJSXAttr(cType), body)
		}
		replaceNodeWithLift(co, mdx, store)
		if tel != nil {
			tel.CalloutsLifted++
		}
	}
}

func classifyCalloutNode(n *html.Node, root *html.Node) (string, bool) {
	if n == nil || n.Type != html.ElementNode || n == root {
		return "", false
	}
	tag := strings.ToLower(n.Data)
	role := strings.ToLower(strings.TrimSpace(getNodeAttr(n, "role")))
	dataCallout := strings.ToLower(strings.TrimSpace(getNodeAttr(n, "data-callout")))
	dataCalloutType := strings.ToLower(strings.TrimSpace(getNodeAttr(n, "data-callout-type")))
	dataAdmonition := strings.ToLower(strings.TrimSpace(getNodeAttr(n, "data-admonition")))
	cls := strings.ToLower(getNodeAttr(n, "class"))

	hasExplicitSignal := role == "alert" || role == "note" ||
		hasAttr(n, "data-callout") || dataCalloutType != "" || dataAdmonition != "" ||
		strings.Contains(cls, "admonition") ||
		strings.Contains(cls, "callout") ||
		strings.Contains(cls, "custom-block") ||
		strings.Contains(cls, "starlight-aside") ||
		strings.Contains(cls, "markdown-alert")

	if !hasExplicitSignal && tag != "aside" {
		return "", false
	}
	if strings.Contains(cls, "custom-block") && strings.Contains(cls, "details") {
		return "", false
	}
	if tag == "aside" {
		if hasClassSubstring(n, "sidebar", "toc", "table-of-contents") || hasTagDescendant(n, "nav") {
			return "", false
		}
		if !hasExplicitSignal {
			if root != nil && strings.EqualFold(root.Data, "body") {
				return "", false
			}
			if len(findDescendantsByTag(n, "a")) >= 3 {
				return "", false
			}
		}
	}
	if role == "navigation" || hasClassSubstring(n, "pagination", "breadcrumb", "toc") {
		return "", false
	}

	rawKind := strings.Join([]string{dataCalloutType, dataCallout, dataAdmonition, cls, role, getNodeAttr(n, "aria-label")}, " ")
	return mapCalloutType(rawKind), true
}

func mapCalloutType(signal string) string {
	s := strings.ToLower(signal)
	switch {
	case strings.Contains(s, "danger"), strings.Contains(s, "caution"), strings.Contains(s, "error"),
		strings.Contains(s, "destructive"), strings.Contains(s, "critical"):
		return "danger"
	case strings.Contains(s, "warning"), strings.Contains(s, "warn"), strings.Contains(s, "attention"):
		return "warning"
	case strings.Contains(s, "important"):
		return "important"
	case strings.Contains(s, "check"), strings.Contains(s, "success"), strings.Contains(s, "done"):
		return "check"
	case strings.Contains(s, "tip"), strings.Contains(s, "hint"):
		return "tip"
	case strings.Contains(s, "note"):
		return "note"
	default:
		return "info"
	}
}

func extractCalloutTitleAndBody(co *html.Node) (string, []*html.Node) {
	children := meaningfulChildNodes(co)
	if len(children) == 0 {
		return "", nil
	}
	if explicit := strings.TrimSpace(getNodeAttr(co, "data-title")); explicit != "" {
		return reMultiSpaces.ReplaceAllString(explicit, " "), children
	}

	first := children[0]
	if first.Type == html.ElementNode {
		cls := strings.ToLower(getNodeAttr(first, "class"))
		if strings.Contains(cls, "admonition-heading") || strings.Contains(cls, "admonition-title") ||
			strings.Contains(cls, "custom-block-title") || strings.Contains(cls, "callout-title") ||
			strings.Contains(cls, "markdown-alert-title") || strings.Contains(cls, "aside-title") ||
			hasAttr(first, "data-callout-title") || isHeadingTag(first) {
			t := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(first), " "))
			if t != "" && utf8.RuneCountInString(t) <= 80 && len(children) > 1 {
				return t, children[1:]
			}
		}
		if strings.EqualFold(first.Data, "p") && len(children) > 1 {
			sub := meaningfulChildNodes(first)
			if len(sub) == 1 && sub[0].Type == html.ElementNode && (strings.EqualFold(sub[0].Data, "strong") || strings.EqualFold(sub[0].Data, "b")) {
				t := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(sub[0]), " "))
				if t != "" && utf8.RuneCountInString(t) <= 60 {
					return t, children[1:]
				}
			}
		}
	}
	return "", children
}

func liftSteps(root *html.Node, store *liftStore, tel *ContentLiftTelemetry) {
	var containers []*html.Node
	var collect func(*html.Node)
	collect = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if strings.EqualFold(n.Data, "opengits-lift") {
				return
			}
			if isExplicitStepsContainer(n) {
				containers = append(containers, n)
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collect(c)
		}
	}
	collect(root)

	for _, cont := range containers {
		if cont.Parent == nil {
			continue
		}
		items := meaningfulChildNodes(cont)
		if len(items) < 2 {
			continue
		}
		type stepSpec struct {
			title string
			body  string
		}
		var steps []stepSpec
		valid := true
		for i, item := range items {
			if item.Type != html.ElementNode {
				valid = false
				break
			}
			t, bodyNodes := extractStepTitleAndBody(item, i+1)
			body := renderChildListToMarkdown(bodyNodes, store)
			if body == "" || (t == "" && len(bodyNodes) == 0) {
				valid = false
				break
			}
			if !passesNormalizedTextConservation(extractNodeText(item), t+" "+body) {
				if !passesNormalizedTextConservation(stripLeadingStepIndex(extractNodeText(item), i+1), t+" "+body) {
					valid = false
					break
				}
			}
			steps = append(steps, stepSpec{title: t, body: body})
		}
		if !valid || len(steps) < 2 {
			continue
		}

		var mdx strings.Builder
		mdx.WriteString("<Steps>\n")
		for _, s := range steps {
			if s.title != "" {
				mdx.WriteString(fmt.Sprintf("<Step title=\"%s\">\n\n%s\n\n</Step>\n", formatJSXAttr(s.title), s.body))
			} else {
				mdx.WriteString(fmt.Sprintf("<Step>\n\n%s\n\n</Step>\n", s.body))
			}
		}
		mdx.WriteString("</Steps>")
		replaceNodeWithLift(cont, mdx.String(), store)
		if tel != nil {
			tel.StepsLifted++
		}
	}
}

func isExplicitStepsContainer(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	if hasAttr(n, "data-steps") {
		return true
	}
	return hasClassToken(n, "steps", "fd-steps", "nextra-steps", "sl-steps", "step-list")
}

func extractStepTitleAndBody(item *html.Node, index int) (string, []*html.Node) {
	children := meaningfulChildNodes(item)
	if len(children) > 1 && children[0].Type == html.ElementNode {
		badgeTxt := strings.TrimSpace(extractNodeText(children[0]))
		if badgeTxt == strconv.Itoa(index) &&
			(strings.EqualFold(getNodeAttr(children[0], "aria-hidden"), "true") ||
				hasClassSubstring(children[0], "step-number", "step-index", "step-badge")) {
			children = children[1:]
		}
	}
	if len(children) == 0 {
		return "", nil
	}
	first := children[0]
	if first.Type == html.ElementNode {
		if isHeadingTag(first) || hasClassSubstring(first, "step-title") {
			t := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(first), " "))
			if t != "" && len(children) > 1 {
				return t, children[1:]
			}
		}
		if strings.EqualFold(first.Data, "p") && len(children) > 1 {
			sub := meaningfulChildNodes(first)
			if len(sub) == 1 && sub[0].Type == html.ElementNode && (strings.EqualFold(sub[0].Data, "strong") || strings.EqualFold(sub[0].Data, "b")) {
				t := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(sub[0]), " "))
				if t != "" && utf8.RuneCountInString(t) <= 80 {
					return t, children[1:]
				}
			}
		}
	}
	return "", children
}

func stripLeadingStepIndex(s string, idx int) string {
	trimmed := strings.TrimSpace(s)
	num := strconv.Itoa(idx)
	if strings.HasPrefix(trimmed, num) {
		return strings.TrimSpace(strings.TrimPrefix(trimmed, num))
	}
	return trimmed
}
