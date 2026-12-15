package webdoc

import (
	"bytes"
	"encoding/base64"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

func processContentSVGs(root *html.Node, tel *ContentLiftTelemetry) {
	if root == nil {
		return
	}
	var svgs []*html.Node
	var collect func(*html.Node)
	collect = func(n *html.Node) {
		if n.Type == html.ElementNode && strings.EqualFold(n.Data, "svg") {
			svgs = append(svgs, n)
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			collect(c)
		}
	}
	collect(root)

	for _, svg := range svgs {
		if svg.Parent == nil {
			continue
		}
		if shouldAssetizeSVG(svg, root) {
			alt := extractSVGAltText(svg, root)
			sanitizeSVGNode(svg)
			var buf bytes.Buffer
			if err := html.Render(&buf, svg); err == nil && buf.Len() > 0 {
				b64 := base64.StdEncoding.EncodeToString(buf.Bytes())
				imgNode := &html.Node{
					Type:     html.ElementNode,
					Data:     "img",
					DataAtom: atom.Img,
					Attr: []html.Attribute{
						{Key: "src", Val: "data:image/svg+xml;base64," + b64},
						{Key: "alt", Val: alt},
					},
				}
				svg.Parent.InsertBefore(imgNode, svg)
				svg.Parent.RemoveChild(svg)
				if tel != nil {
					tel.SvgsAssetized++
				}
				continue
			}
		}
		svg.Parent.RemoveChild(svg)
		if tel != nil {
			tel.SvgsStripped++
		}
	}
}

func shouldAssetizeSVG(svg *html.Node, root *html.Node) bool {
	if strings.EqualFold(strings.TrimSpace(getNodeAttr(svg, "aria-hidden")), "true") {
		return false
	}

	large := hasExplicitLargeSVGSize(svg)
	inFigure := isInsideFigure(svg, root)

	// Strip SVGs inside icon contexts unless >=100px inside <figure>; never exempt small icons via viewBox.
	if isInIconContext(svg, root) {
		return large && inFigure
	}

	return large || inFigure
}

func hasExplicitLargeSVGSize(svg *html.Node) bool {
	w := parseSVGDimension(getNodeAttr(svg, "width"))
	h := parseSVGDimension(getNodeAttr(svg, "height"))
	return w >= 100 || h >= 100
}

func parseSVGDimension(raw string) float64 {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" || s == "auto" || strings.HasSuffix(s, "%") {
		return 0
	}
	s = strings.TrimSuffix(s, "px")
	s = strings.TrimSpace(s)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v
}

func isInsideFigure(n *html.Node, root *html.Node) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.Type == html.ElementNode && strings.EqualFold(p.Data, "figure") {
			return true
		}
		if p == root {
			break
		}
	}
	return false
}

func isInIconContext(n *html.Node, root *html.Node) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.Type == html.ElementNode {
			tag := strings.ToLower(p.Data)
			switch tag {
			case "a", "button", "li", "h1", "h2", "h3", "h4", "h5", "h6", "summary", "label":
				return true
			}
			role := strings.ToLower(strings.TrimSpace(getNodeAttr(p, "role")))
			if role == "button" || role == "tab" {
				return true
			}
			if hasClassToken(p, "icon", "icons", "pill", "badge", "chip", "avatar", "btn") {
				return true
			}
		}
		if p == root {
			break
		}
	}
	return false
}

func hasClassToken(n *html.Node, targets ...string) bool {
	cls := strings.ToLower(getNodeAttr(n, "class"))
	if cls == "" {
		return false
	}
	fields := strings.Fields(cls)
	for _, f := range fields {
		for _, t := range targets {
			if f == t {
				return true
			}
		}
	}
	return false
}

func hasClassSubstring(n *html.Node, subs ...string) bool {
	cls := strings.ToLower(getNodeAttr(n, "class"))
	if cls == "" {
		return false
	}
	for _, s := range subs {
		if strings.Contains(cls, s) {
			return true
		}
	}
	return false
}

func extractSVGAltText(svg *html.Node, root *html.Node) string {
	if aria := strings.TrimSpace(getNodeAttr(svg, "aria-label")); aria != "" {
		return reMultiSpaces.ReplaceAllString(aria, " ")
	}
	var titleText string
	var walk func(*html.Node)
	walk = func(curr *html.Node) {
		if titleText != "" {
			return
		}
		if curr.Type == html.ElementNode && strings.EqualFold(curr.Data, "title") {
			t := strings.TrimSpace(extractRawNodeText(curr))
			if t != "" {
				titleText = reMultiSpaces.ReplaceAllString(t, " ")
				return
			}
		}
		for c := curr.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(svg)
	if titleText != "" {
		return titleText
	}
	return "diagram"
}

func extractRawNodeText(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(curr *html.Node) {
		if curr.Type == html.TextNode {
			sb.WriteString(curr.Data)
			return
		}
		if curr.Type == html.ElementNode {
			tag := strings.ToLower(curr.Data)
			if tag == "br" {
				sb.WriteByte('\n')
				return
			}
			isLineBlock := tag == "div" || tag == "p" || tag == "li" || tag == "tr"
			if isLineBlock && sb.Len() > 0 {
				cur := sb.String()
				if cur[len(cur)-1] != '\n' {
					sb.WriteByte('\n')
				}
			}
			for c := curr.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
			if isLineBlock && sb.Len() > 0 {
				cur := sb.String()
				if cur[len(cur)-1] != '\n' {
					sb.WriteByte('\n')
				}
			}
			return
		}
		for c := curr.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return sb.String()
}

// Strip dangerous SVG elements/events and <title>/<desc> to prevent XSS and duplicate text extraction.
func sanitizeSVGNode(svg *html.Node) {
	if svg == nil {
		return
	}
	hasXmlns := false
	for _, a := range svg.Attr {
		if strings.EqualFold(a.Key, "xmlns") {
			hasXmlns = true
			break
		}
	}
	if !hasXmlns {
		svg.Attr = append(svg.Attr, html.Attribute{Key: "xmlns", Val: "http://www.w3.org/2000/svg"})
	}

	var clean func(*html.Node)
	clean = func(n *html.Node) {
		if n.Type == html.ElementNode {
			cleanAttrs := make([]html.Attribute, 0, len(n.Attr))
			for _, a := range n.Attr {
				kl := strings.ToLower(strings.TrimSpace(a.Key))
				if strings.HasPrefix(kl, "on") && len(kl) > 2 {
					continue
				}
				if kl == "href" || kl == "xlink:href" || kl == "src" {
					vl := strings.Map(func(r rune) rune {
						if unicode.IsSpace(r) || unicode.IsControl(r) {
							return -1
						}
						return unicode.ToLower(r)
					}, a.Val)
					if strings.HasPrefix(vl, "javascript:") || strings.HasPrefix(vl, "vbscript:") || strings.HasPrefix(vl, "data:text/html") {
						continue
					}
				}
				cleanAttrs = append(cleanAttrs, a)
			}
			n.Attr = cleanAttrs
		}
		var next *html.Node
		for c := n.FirstChild; c != nil; c = next {
			next = c.NextSibling
			if c.Type == html.ElementNode {
				tag := strings.ToLower(c.Data)
				if tag == "script" || tag == "foreignobject" || tag == "iframe" ||
					tag == "object" || tag == "embed" || tag == "title" || tag == "desc" {
					n.RemoveChild(c)
					continue
				}
			}
			clean(c)
		}
	}
	clean(svg)
}

func sanitizeSVGBytes(raw []byte) ([]byte, bool) {
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return nil, false
	}
	svg := findFirstElementByTag(doc, "svg")
	if svg == nil {
		return nil, false
	}
	sanitizeSVGNode(svg)
	var buf bytes.Buffer
	if err := html.Render(&buf, svg); err != nil || buf.Len() == 0 {
		return nil, false
	}
	return buf.Bytes(), true
}

func pruneAnchorChrome(root *html.Node, pageURL string) {
	if root == nil {
		return
	}
	var baseOrigin string
	if pageURL != "" {
		if u, err := urlParseSafe(pageURL); err == nil && u != nil && u.Scheme != "" && u.Host != "" {
			baseOrigin = u.Scheme + "://" + u.Host
		}
	}

	var candidates []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && strings.EqualFold(n.Data, "a") {
			if isVerifiedChromeAnchor(n, pageURL, baseOrigin) {
				candidates = append(candidates, n)
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)

	for _, a := range candidates {
		parent := a.Parent
		if parent == nil {
			continue
		}
		parent.RemoveChild(a)
		pruneEmptyChromeWrapper(parent, root)
	}
}

func isVerifiedChromeAnchor(a *html.Node, pageURL, baseOrigin string) bool {
	href := strings.TrimSpace(getNodeAttr(a, "href"))
	if href == "" || strings.HasPrefix(href, "#") {
		return false
	}

	// Never prune same-origin document links so related-guide cards are not accidentally stripped.
	if baseOrigin != "" {
		if baseU, err := urlParseSafe(pageURL); err == nil && baseU != nil {
			if refU, err := urlParseSafe(href); err == nil && refU != nil {
				resolved := baseU.ResolveReference(refU)
				if resolved.Scheme+"://"+resolved.Host == baseOrigin {
					return false
				}
			}
		}
	} else if strings.HasPrefix(href, "/") || strings.HasPrefix(href, ".") {
		return false
	}

	if hasBlockDescendant(a) {
		return false
	}

	text := strings.TrimSpace(reMultiSpaces.ReplaceAllString(extractNodeText(a), " "))
	if utf8.RuneCountInString(text) > 48 {
		return false
	}
	lowerText := strings.ToLower(text)
	lowerHref := strings.ToLower(href)

	if a.Parent != nil && strings.EqualFold(a.Parent.Data, "p") {
		totalParent := utf8.RuneCountInString(strings.TrimSpace(extractNodeText(a.Parent)))
		if totalParent-utf8.RuneCountInString(text) > 40 {
			return false
		}
	}

	isEditHref := (strings.Contains(lowerHref, "github.com/") && strings.Contains(lowerHref, "/edit/")) ||
		(strings.Contains(lowerHref, "gitlab") && strings.Contains(lowerHref, "/-/edit/")) ||
		(strings.Contains(lowerHref, "bitbucket.org/") && strings.Contains(lowerHref, "mode=edit"))
	isEditText := lowerText == "edit this page" ||
		lowerText == "edit this page on github" ||
		lowerText == "edit this page on gitlab" ||
		lowerText == "edit on github" ||
		lowerText == "edit on gitlab" ||
		lowerText == "suggest an edit" ||
		lowerText == "improve this page" ||
		lowerText == "编辑此页" ||
		lowerText == "在 github 上编辑"
	if isEditHref && (isEditText || strings.Contains(lowerText, "edit")) {
		return true
	}

	isFeedbackHref := (strings.Contains(lowerHref, "github.com/") && strings.Contains(lowerHref, "/issues/new")) ||
		strings.Contains(lowerHref, "forms.gle/") ||
		strings.Contains(lowerHref, "typeform.com/") ||
		strings.Contains(lowerHref, "tally.so/") ||
		strings.Contains(lowerHref, "canny.io/")
	isFeedbackText := lowerText == "give feedback" ||
		lowerText == "leave feedback" ||
		lowerText == "send feedback" ||
		lowerText == "feedback" ||
		lowerText == "report an issue" ||
		lowerText == "report a bug"
	if isFeedbackHref && isFeedbackText {
		return true
	}

	attrHint := strings.ToLower(getNodeAttr(a, "class") + " " + getNodeAttr(a, "data-testid") + " " + getNodeAttr(a, "aria-label"))
	if strings.Contains(attrHint, "edit-this-page") || strings.Contains(attrHint, "theme-edit-this-page") ||
		strings.Contains(attrHint, "page-feedback") || strings.Contains(attrHint, "doc-feedback") {
		return isEditText || isFeedbackText || strings.Contains(lowerText, "edit") || strings.Contains(lowerText, "feedback")
	}
	return false
}

func pruneEmptyChromeWrapper(node *html.Node, root *html.Node) {
	if node == nil || node == root || node.Parent == nil {
		return
	}
	tag := strings.ToLower(node.Data)
	if tag == "main" || tag == "article" || tag == "body" {
		return
	}
	for c := node.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			return
		}
		if c.Type == html.TextNode {
			t := strings.TrimSpace(c.Data)
			if t != "" && t != "·" && t != "|" && t != "/" && t != "•" {
				return
			}
		}
	}
	parent := node.Parent
	parent.RemoveChild(node)
	pruneEmptyChromeWrapper(parent, root)
}

func isSpacelessScriptRune(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r) ||
		unicode.Is(unicode.Bopomofo, r) ||
		unicode.Is(unicode.Thai, r) ||
		unicode.Is(unicode.Lao, r) ||
		unicode.Is(unicode.Khmer, r) ||
		unicode.Is(unicode.Myanmar, r) ||
		unicode.Is(unicode.Tibetan, r)
}

func injectScriptAwareSpacing(root *html.Node) {
	if root == nil {
		return
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "pre" || tag == "code" || tag == "script" || tag == "style" || tag == "svg" {
				return
			}
		}

		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}

		if n.Type != html.ElementNode {
			return
		}

		var cur *html.Node = n.FirstChild
		for cur != nil {
			next := nextVisibleSibling(cur)
			if next == nil {
				break
			}
			if hasInterveningTextNode(cur, next) {
				cur = next
				continue
			}
			if shouldInjectSpaceBetween(n, cur, next) {
				space := &html.Node{Type: html.TextNode, Data: " "}
				n.InsertBefore(space, next)
			}
			cur = next
		}
	}
	walk(root)
}

func nextVisibleSibling(n *html.Node) *html.Node {
	for s := n.NextSibling; s != nil; s = s.NextSibling {
		if s.Type == html.CommentNode {
			continue
		}
		if s.Type == html.TextNode && s.Data == "" {
			continue
		}
		if s.Type == html.ElementNode && strings.TrimSpace(extractNodeText(s)) == "" && !hasVisualMediaChild(s) {
			continue
		}
		return s
	}
	return nil
}

func hasVisualMediaChild(n *html.Node) bool {
	if n.Type == html.ElementNode && strings.EqualFold(n.Data, "img") {
		return true
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if hasVisualMediaChild(c) {
			return true
		}
	}
	return false
}

func hasInterveningTextNode(left, right *html.Node) bool {
	for s := left.NextSibling; s != nil && s != right; s = s.NextSibling {
		if s.Type == html.TextNode && s.Data != "" {
			return true
		}
	}
	return false
}

func shouldInjectSpaceBetween(parent, left, right *html.Node) bool {
	if left.Type != html.ElementNode && right.Type != html.ElementNode {
		return false
	}

	rawL := extractNodeText(left)
	rawR := extractNodeText(right)
	if rawL == "" || rawR == "" {
		return false
	}
	lastRawL, _ := utf8.DecodeLastRuneInString(rawL)
	firstRawR, _ := utf8.DecodeRuneInString(rawR)
	if unicode.IsSpace(lastRawL) || unicode.IsSpace(firstRawR) {
		return false
	}

	trimL := strings.TrimSpace(rawL)
	trimR := strings.TrimSpace(rawR)
	if trimL == "" || trimR == "" {
		return false
	}

	cL, _ := utf8.DecodeLastRuneInString(trimL)
	cR, _ := utf8.DecodeRuneInString(trimR)
	if cL == utf8.RuneError || cR == utf8.RuneError {
		return false
	}

	// Never inject spaces between spaceless scripts (CJK) or Digit<->Letter boundaries (e.g. <span>3</span><span>D</span>).
	if isSpacelessScriptRune(cL) || isSpacelessScriptRune(cR) {
		return false
	}

	if (unicode.IsDigit(cL) && unicode.IsLetter(cR)) || (unicode.IsLetter(cL) && unicode.IsDigit(cR)) {
		return false
	}

	if unicode.IsPunct(cL) || unicode.IsSymbol(cL) || unicode.IsPunct(cR) || unicode.IsSymbol(cR) {
		return false
	}

	hasBlockBoundary := isBlockElementNode(left) || isBlockElementNode(right)
	if !hasBlockBoundary {
		if utf8.RuneCountInString(trimL) < 2 || utf8.RuneCountInString(trimR) < 2 {
			return false
		}
		if !hasLayoutSpacingSignal(parent, left, right) {
			return false
		}
	}
	return true
}

func hasLayoutSpacingSignal(parent, left, right *html.Node) bool {
	if hasFlexGridGapHint(parent) {
		return true
	}
	if hasMarginSpacingHint(left) || hasMarginSpacingHint(right) {
		return true
	}
	if hasBlockDisplayHint(left) || hasBlockDisplayHint(right) {
		return true
	}
	tag := strings.ToLower(parent.Data)
	return tag == "ul" || tag == "ol"
}

func hasBlockDisplayHint(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	cls := strings.ToLower(getNodeAttr(n, "class"))
	for _, f := range strings.Fields(cls) {
		base := f
		if idx := strings.LastIndex(f, ":"); idx >= 0 {
			base = f[idx+1:]
		}
		switch base {
		case "block", "flex", "inline-flex", "grid", "inline-grid", "table":
			return true
		}
	}
	style := strings.ToLower(strings.ReplaceAll(getNodeAttr(n, "style"), " ", ""))
	return strings.Contains(style, "display:block") ||
		strings.Contains(style, "display:flex") ||
		strings.Contains(style, "display:grid")
}

func hasFlexGridGapHint(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	cls := strings.ToLower(getNodeAttr(n, "class"))
	for _, f := range strings.Fields(cls) {
		base := f
		if idx := strings.LastIndex(f, ":"); idx >= 0 {
			base = f[idx+1:]
		}
		if base == "flex" || base == "inline-flex" || base == "grid" || base == "inline-grid" ||
			strings.HasPrefix(base, "gap-") || strings.HasPrefix(base, "space-x-") ||
			strings.HasPrefix(base, "space-y-") || strings.HasPrefix(base, "divide-x-") ||
			base == "justify-between" || base == "justify-around" || base == "justify-evenly" {
			return true
		}
	}
	style := strings.ToLower(strings.ReplaceAll(getNodeAttr(n, "style"), " ", ""))
	return strings.Contains(style, "display:flex") || strings.Contains(style, "display:grid") || strings.Contains(style, "gap:")
}

// Exclude vertical stack containers so vertical lists are not misclassified as horizontal pill bars or card grids.
func isVerticalStackContainer(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	cls := strings.ToLower(getNodeAttr(n, "class"))
	if cls == "" {
		return false
	}
	hasFlexCol := false
	hasVerticalSpacing := false
	hasHorizontalOverride := false
	for _, f := range strings.Fields(cls) {
		base := f
		if idx := strings.LastIndex(f, ":"); idx >= 0 {
			base = f[idx+1:]
		}
		if base == "flex-col" || base == "flex-col-reverse" {
			hasFlexCol = true
		}
		if strings.HasPrefix(base, "space-y-") || strings.HasPrefix(base, "divide-y") || base == "border-y" {
			hasVerticalSpacing = true
		}
		if base == "grid" || base == "inline-grid" || base == "flex-row" || base == "inline-flex" ||
			base == "flex-wrap" || strings.HasPrefix(base, "grid-cols-") || strings.HasPrefix(base, "space-x-") ||
			strings.HasPrefix(base, "divide-x") {
			hasHorizontalOverride = true
		}
	}
	if hasVerticalSpacing && !hasHorizontalOverride {
		return true
	}
	return hasFlexCol && !hasHorizontalOverride
}

func hasHorizontalFlexOrGridHint(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	if isVerticalStackContainer(n) {
		return false
	}
	cls := strings.ToLower(getNodeAttr(n, "class"))
	for _, f := range strings.Fields(cls) {
		base := f
		if idx := strings.LastIndex(f, ":"); idx >= 0 {
			base = f[idx+1:]
		}
		if base == "flex" || base == "inline-flex" || base == "grid" || base == "inline-grid" ||
			base == "flex-row" || base == "flex-wrap" || strings.HasPrefix(base, "grid-cols-") ||
			strings.HasPrefix(base, "space-x-") || strings.HasPrefix(base, "divide-x-") ||
			base == "justify-between" || base == "justify-around" || base == "justify-evenly" {
			return true
		}
	}
	style := strings.ToLower(strings.ReplaceAll(getNodeAttr(n, "style"), " ", ""))
	if strings.Contains(style, "flex-direction:column") {
		return false
	}
	return strings.Contains(style, "display:flex") || strings.Contains(style, "display:inline-flex") || strings.Contains(style, "display:grid")
}

func hasMarginSpacingHint(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	cls := strings.ToLower(getNodeAttr(n, "class"))
	for _, f := range strings.Fields(cls) {
		base := f
		if idx := strings.LastIndex(f, ":"); idx >= 0 {
			base = f[idx+1:]
		}
		if strings.HasPrefix(base, "mr-") || strings.HasPrefix(base, "ml-") ||
			strings.HasPrefix(base, "mx-") || strings.HasPrefix(base, "me-") ||
			strings.HasPrefix(base, "ms-") {
			return true
		}
	}
	return false
}
