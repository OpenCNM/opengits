package webdoc

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

type cardCandidate struct {
	rootNode   *html.Node
	anchorNode *html.Node
	href       string
	eyebrow    string
	title      string
	body       string
	origText   string
	isComplex  bool
	passesGate bool
}

func liftCardGridsAndBlockAnchors(root *html.Node, pageURL string, store *liftStore, tel *ContentLiftTelemetry) {
	if root == nil {
		return
	}

	var containers []*html.Node
	var collectContainers func(*html.Node)
	collectContainers = func(n *html.Node) {
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "opengits-lift" || tag == "pre" || tag == "code" || tag == "table" {
				return
			}
			if looksLikeCardGridContainer(n) {
				containers = append(containers, n)
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collectContainers(c)
		}
	}
	collectContainers(root)

	for _, cont := range containers {
		if cont.Parent == nil {
			continue
		}
		children := meaningfulChildNodes(cont)
		if len(children) < 2 {
			continue
		}

		cards := make([]cardCandidate, 0, len(children))
		allAreCards := true
		for _, ch := range children {
			cand, ok := extractCardCandidate(ch, pageURL, store)
			if !ok {
				allAreCards = false
				break
			}
			cards = append(cards, cand)
		}
		if !allAreCards || len(cards) < 2 {
			continue
		}

		groupValid := true
		for _, c := range cards {
			if c.isComplex || !c.passesGate {
				groupValid = false
				break
			}
		}

		if groupValid {
			cols := mapCardGridCols(len(cards))
			var mdx strings.Builder
			mdx.WriteString(fmt.Sprintf("<CardGroup cols=\"%s\">\n", cols))
			for _, c := range cards {
				mdx.WriteString(renderCardJSX(c))
				mdx.WriteString("\n")
			}
			mdx.WriteString("</CardGroup>")
			replaceNodeWithLift(cont, mdx.String(), store)
			if tel != nil {
				tel.CardGroupsLifted++
				tel.CardsLifted += len(cards)
			}
		} else {
			if tel != nil {
				tel.CardGateFailures++
			}
			for _, c := range cards {
				if c.anchorNode != nil && c.anchorNode.Parent != nil {
					md := degradeBlockAnchorToQuoteCard(c.anchorNode, store)
					replaceNodeWithLift(c.anchorNode, md, store)
					if tel != nil {
						tel.AnchorDegradations++
					}
				}
			}
		}
	}

	var anchors []*html.Node
	var collectAnchors func(*html.Node)
	collectAnchors = func(n *html.Node) {
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "opengits-lift" || tag == "pre" || tag == "code" {
				return
			}
			if tag == "a" && isBlockAnchor(n) {
				anchors = append(anchors, n)
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collectAnchors(c)
		}
	}
	collectAnchors(root)

	for _, a := range anchors {
		if a.Parent == nil {
			continue
		}
		cand, ok := extractCardCandidate(a, pageURL, store)
		if ok && !cand.isComplex && cand.passesGate {
			replaceNodeWithLift(a, renderCardJSX(cand), store)
			if tel != nil {
				tel.CardsLifted++
			}
		} else {
			md := degradeBlockAnchorToQuoteCard(a, store)
			replaceNodeWithLift(a, md, store)
			if tel != nil {
				if ok && !cand.passesGate {
					tel.CardGateFailures++
				}
				tel.AnchorDegradations++
			}
		}
	}
}

func looksLikeCardGridContainer(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	if strings.EqualFold(n.Data, "details") || isExplicitStepsContainer(n) {
		return false
	}
	if _, isCallout := classifyCalloutNode(n, nil); isCallout {
		return false
	}
	children := meaningfulChildNodes(n)
	if len(children) < 2 {
		return false
	}
	blockAnchorCount := 0
	cardShellCount := 0
	for _, ch := range children {
		if ch.Type != html.ElementNode {
			return false
		}
		if strings.EqualFold(ch.Data, "a") && isBlockAnchor(ch) {
			blockAnchorCount++
			continue
		}
		if findWrappedBlockAnchor(ch) != nil {
			blockAnchorCount++
			continue
		}
		if isCardShellCandidate(ch) {
			cardShellCount++
		}
	}
	if blockAnchorCount == len(children) {
		return true
	}
	if cardShellCount == len(children) && (hasHorizontalFlexOrGridHint(n) || hasClassSubstring(n, "grid", "cards", "card-group", "bento")) {
		return true
	}
	return false
}

func isBlockAnchor(a *html.Node) bool {
	if a == nil || a.Type != html.ElementNode || !strings.EqualFold(a.Data, "a") {
		return false
	}
	return hasBlockDescendant(a)
}

func findWrappedBlockAnchor(n *html.Node) *html.Node {
	if n == nil || n.Type != html.ElementNode {
		return nil
	}
	sub := meaningfulChildNodes(n)
	if len(sub) == 1 && sub[0].Type == html.ElementNode && strings.EqualFold(sub[0].Data, "a") && isBlockAnchor(sub[0]) {
		return sub[0]
	}
	return nil
}

func isCardShellCandidate(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	if isExplicitStepsContainer(n) {
		return false
	}
	if _, isCallout := classifyCalloutNode(n, nil); isCallout {
		return false
	}
	tag := strings.ToLower(n.Data)
	if tag != "div" && tag != "li" && tag != "article" && tag != "section" {
		return false
	}
	links := findDescendantsByTag(n, "a")
	if len(links) != 1 {
		return false
	}
	if tag == "li" {
		if n.Parent != nil && (hasClassSubstring(n.Parent, "border-y", "divide-y") || isVerticalStackContainer(n.Parent)) && !hasClassSubstring(n, "card", "tile", "bento") {
			return false
		}
		if isInlineSentenceLinkInBlock(links[0]) && !hasClassSubstring(n, "card", "tile", "bento") {
			return false
		}
	}
	return hasBlockDescendant(n)
}

func isInlineSentenceLinkInBlock(a *html.Node) bool {
	if a == nil || a.Parent == nil {
		return false
	}
	pTag := strings.ToLower(a.Parent.Data)
	if pTag != "p" && !(pTag == "span" && !hasBlockDescendant(a.Parent)) {
		return false
	}
	totalRunes := countNonSpaceRunes(extractNodeText(a.Parent))
	linkRunes := countNonSpaceRunes(extractNodeText(a))
	return totalRunes-linkRunes > 16
}

func extractCardCandidate(node *html.Node, _ string, store *liftStore) (cardCandidate, bool) {
	if node == nil || node.Type != html.ElementNode {
		return cardCandidate{}, false
	}

	var cand cardCandidate
	cand.rootNode = node

	var targetContentNode *html.Node
	if strings.EqualFold(node.Data, "a") && isBlockAnchor(node) {
		cand.anchorNode = node
		cand.href = strings.TrimSpace(getNodeAttr(node, "href"))
		targetContentNode = node
	} else if wrapped := findWrappedBlockAnchor(node); wrapped != nil {
		cand.anchorNode = wrapped
		cand.href = strings.TrimSpace(getNodeAttr(wrapped, "href"))
		targetContentNode = wrapped
	} else if isCardShellCandidate(node) {
		links := findDescendantsByTag(node, "a")
		if len(links) == 1 {
			cand.href = strings.TrimSpace(getNodeAttr(links[0], "href"))
		}
		targetContentNode = node
	} else {
		return cardCandidate{}, false
	}

	cand.origText = extractNodeText(targetContentNode)

	if hasComplexCardBlock(targetContentNode, cand.anchorNode != nil) {
		cand.isComplex = true
		return cand, true
	}

	work := cloneHTMLNode(targetContentNode)
	liftCompactPillLists(work, store, true)
	// Strip nested <a> inside lifted wrapper cards to prevent invalid nested-anchor React hydration errors.
	if cand.anchorNode == nil && cand.href != "" {
		unwrapDescendantAnchors(work)
	}

	eyebrow, title, bodyNodes := extractCardSlots(work)
	cand.eyebrow = eyebrow
	cand.title = title
	cand.body = renderChildListToMarkdown(bodyNodes, store)

	if strings.TrimSpace(cand.title) != "" &&
		strings.TrimSpace(cand.body) != "" &&
		passesNormalizedTextConservation(cand.origText, cand.eyebrow+" "+cand.title+" "+cand.body) {
		cand.passesGate = true
	}
	return cand, true
}

func hasComplexCardBlock(n *html.Node, isAnchorCard bool) bool {
	nestedLinks := 0
	complex := false
	var walk func(*html.Node, bool)
	walk = func(curr *html.Node, isRoot bool) {
		if complex {
			return
		}
		if curr.Type == html.ElementNode && !isRoot {
			tag := strings.ToLower(curr.Data)
			switch tag {
			case "table", "pre", "form", "input", "select", "textarea", "iframe", "blockquote", "dl":
				complex = true
				return
			case "a":
				nestedLinks++
				if isAnchorCard || nestedLinks > 1 {
					complex = true
					return
				}
			}
			if strings.EqualFold(getNodeAttr(curr, "role"), "button") {
				complex = true
				return
			}
		}
		for c := curr.FirstChild; c != nil; c = c.NextSibling {
			walk(c, false)
		}
	}
	walk(n, true)
	return complex
}

func extractCardSlots(work *html.Node) (eyebrow string, title string, bodyNodes []*html.Node) {
	blocks := flattenCardVisualBlocks(work)
	if len(blocks) == 0 {
		return "", "", nil
	}

	titleIdx := -1
	for i, b := range blocks {
		if isHeadingTag(b) {
			titleIdx = i
			break
		}
	}
	if titleIdx == -1 {
		for i, b := range blocks {
			if i <= 1 && isExplicitTitleClassBlock(b) {
				titleIdx = i
				break
			}
		}
	}
	if titleIdx == -1 {
		for i, b := range blocks {
			if i <= 1 && isBoldTitleBlock(b) {
				if i == 0 && len(blocks) >= 3 && looksLikeEyebrowBlock(b) && (isExplicitTitleClassBlock(blocks[1]) || isBoldTitleBlock(blocks[1])) {
					continue
				}
				titleIdx = i
				break
			}
		}
	}

	if titleIdx == 0 {
		title = cleanCardSlotText(blocks[0])
		bodyNodes = blocks[1:]
		return "", title, bodyNodes
	}

	if titleIdx == 1 && len(blocks) >= 3 {
		candEye := cleanCardSlotText(blocks[0])
		if candEye != "" && utf8.RuneCountInString(candEye) <= 40 && !endsWithSentencePunct(candEye) {
			eyebrow = candEye
			title = cleanCardSlotText(blocks[1])
			bodyNodes = blocks[2:]
			return eyebrow, title, bodyNodes
		}
	}

	if titleIdx > 0 {
		title = cleanCardSlotText(blocks[titleIdx])
		for i, b := range blocks {
			if i != titleIdx {
				bodyNodes = append(bodyNodes, b)
			}
		}
		return "", title, bodyNodes
	}

	if len(blocks) >= 3 {
		t0 := cleanCardSlotText(blocks[0])
		t1 := cleanCardSlotText(blocks[1])
		if t0 != "" && t1 != "" &&
			utf8.RuneCountInString(t0) <= 28 && !endsWithSentencePunct(t0) &&
			utf8.RuneCountInString(t1) <= 80 &&
			(looksLikeEyebrowBlock(blocks[0]) ||
				utf8.RuneCountInString(t0) < utf8.RuneCountInString(t1)) {
			return t0, t1, blocks[2:]
		}
	}

	title = cleanCardSlotText(blocks[0])
	if len(blocks) > 1 {
		bodyNodes = blocks[1:]
	}
	return "", title, bodyNodes
}

func flattenCardVisualBlocks(root *html.Node) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(curr *html.Node) {
		children := meaningfulChildNodes(curr)
		for _, c := range children {
			if c.Type == html.TextNode {
				t := strings.TrimSpace(c.Data)
				if t != "" {
					p := &html.Node{Type: html.ElementNode, Data: "p", DataAtom: atom.P}
					p.AppendChild(&html.Node{Type: html.TextNode, Data: t})
					out = append(out, p)
				}
				continue
			}
			if c.Type != html.ElementNode {
				continue
			}
			tag := strings.ToLower(c.Data)
			if tag == "opengits-lift" || tag == "ul" || tag == "ol" || tag == "p" || isHeadingTag(c) || tag == "img" {
				out = append(out, c)
				continue
			}
			if hasBlockDescendant(c) || hasElementChild(c, "opengits-lift") {
				walk(c)
			} else if strings.TrimSpace(extractNodeText(c)) != "" {
				out = append(out, c)
			}
		}
	}
	walk(root)
	return out
}

func isExplicitTitleClassBlock(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	// Match only semantic eyebrow classes so Tailwind color utilities like text-gray-1000 never shadow text-heading-*.
	if hasClassSubstring(n, "eyebrow", "kicker", "label", "badge", "subtitle", "sub-title", "caption") {
		return false
	}
	if hasClassSubstring(n, "text-heading", "card-title", "title", "heading") {
		txt := cleanCardSlotText(n)
		return txt != "" && utf8.RuneCountInString(txt) <= 90
	}
	return false
}

func looksLikeEyebrowBlock(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	if hasClassSubstring(n, "text-heading", "card-title", "title", "heading") {
		return false
	}
	if hasClassSubstring(n, "eyebrow", "kicker", "label", "muted", "text-xs", "text-sm", "text-copy-12", "text-copy-13", "uppercase") {
		return true
	}
	return hasClassToken(n, "text-gray-400", "text-gray-500", "text-gray-600", "text-gray-700", "text-gray-800", "text-gray-900")
}

func isBoldTitleBlock(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	if hasClassSubstring(n, "font-semibold", "font-bold", "font-medium", "card-title", "title", "heading") {
		txt := cleanCardSlotText(n)
		return txt != "" && utf8.RuneCountInString(txt) <= 90
	}
	sub := meaningfulChildNodes(n)
	if len(sub) == 1 && sub[0].Type == html.ElementNode {
		tag := strings.ToLower(sub[0].Data)
		if tag == "strong" || tag == "b" {
			txt := cleanCardSlotText(n)
			return txt != "" && utf8.RuneCountInString(txt) <= 90
		}
	}
	return false
}

func cleanCardSlotText(n *html.Node) string {
	return strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(n), " "))
}

func endsWithSentencePunct(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(strings.TrimSpace(s))
	switch r {
	case '.', '!', '?', '。', '！', '？', ';', '；':
		return true
	}
	return false
}

func mapCardGridCols(n int) string {
	switch {
	case n == 2 || n == 4:
		return "2"
	case n%3 == 0:
		return "3"
	default:
		return "2"
	}
}

func renderCardJSX(c cardCandidate) string {
	var attrs strings.Builder
	attrs.WriteString(fmt.Sprintf(` title="%s"`, formatJSXAttr(c.title)))
	if c.eyebrow != "" {
		attrs.WriteString(fmt.Sprintf(` eyebrow="%s"`, formatJSXAttr(c.eyebrow)))
	}
	if c.href != "" {
		attrs.WriteString(fmt.Sprintf(` href="%s"`, formatJSXAttr(c.href)))
	}
	return fmt.Sprintf("<Card%s>\n\n%s\n\n</Card>", attrs.String(), strings.TrimSpace(c.body))
}

func degradeBlockAnchorToQuoteCard(a *html.Node, store *liftStore) string {
	href := strings.TrimSpace(getNodeAttr(a, "href"))
	work := cloneHTMLNode(a)
	liftCompactPillLists(work, store, true)

	title := ""
	var consumed *html.Node
	var findHeading func(*html.Node)
	findHeading = func(curr *html.Node) {
		if title != "" {
			return
		}
		for c := curr.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode {
				tag := strings.ToLower(c.Data)
				if tag == "table" || tag == "pre" || tag == "ul" || tag == "ol" || tag == "opengits-lift" {
					continue
				}
				if isHeadingTag(c) {
					t := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(c), " "))
					if t != "" && utf8.RuneCountInString(t) <= 100 {
						title = t
						consumed = c
						return
					}
				}
				findHeading(c)
				if title != "" {
					return
				}
			}
		}
	}
	findHeading(work)

	if title == "" {
		var findFallbackTitle func(*html.Node)
		findFallbackTitle = func(curr *html.Node) {
			if title != "" {
				return
			}
			for c := curr.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == html.ElementNode {
					tag := strings.ToLower(c.Data)
					if tag == "table" || tag == "pre" || tag == "ul" || tag == "ol" || tag == "opengits-lift" {
						continue
					}
					if (tag == "p" || tag == "div" || tag == "span") && !hasBlockDescendant(c) &&
						!hasClassSubstring(c, "eyebrow", "kicker", "label", "badge") {
						t := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(c), " "))
						if t != "" && utf8.RuneCountInString(t) <= 100 {
							title = t
							consumed = c
							return
						}
					}
					findFallbackTitle(c)
					if title != "" {
						return
					}
				}
			}
		}
		findFallbackTitle(work)
	}

	if consumed != nil && consumed.Parent != nil {
		consumed.Parent.RemoveChild(consumed)
	}
	if title == "" {
		raw := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(work), " "))
		title = truncateRunes(raw, 60)
		if title == "" {
			title = "Details"
		}
	}

	bodyMD := renderChildListToMarkdown(allChildNodes(work), store)
	return FormatDegradedQuoteCard(title, href, bodyMD)
}

func FormatDegradedQuoteCard(title, href, bodyMD string) string {
	cleanTitle := strings.TrimSpace(reMultiSpaces.ReplaceAllString(title, " "))
	if cleanTitle == "" {
		cleanTitle = "Details"
	}
	escapedLabel := strings.NewReplacer("[", `\[`, "]", `\]`).Replace(cleanTitle)
	var header string
	if href != "" {
		header = fmt.Sprintf("> **[%s →](%s)**", escapedLabel, strings.TrimSpace(href))
	} else {
		header = fmt.Sprintf("> **%s**", escapedLabel)
	}

	trimmedBody := strings.TrimSpace(bodyMD)
	if trimmedBody == "" {
		return header
	}
	lines := strings.Split(trimmedBody, "\n")
	var buf strings.Builder
	buf.WriteString(header)
	buf.WriteString("\n>")
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			buf.WriteString("\n>")
		} else {
			buf.WriteString("\n> ")
			buf.WriteString(line)
		}
	}
	return buf.String()
}
