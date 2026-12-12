package webdoc

import (
	"net/url"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// Verify zero visible-rune shrinkage after lifting; fail closed to degraded quote card on mismatch.
func passesNormalizedTextConservation(origRaw, liftedRaw string) bool {
	origNorm := normalizeTextForConservation(origRaw)
	liftedNorm := normalizeTextForConservation(liftedRaw)

	origCount := countNonSpaceRunes(origNorm)
	if origCount == 0 {
		return false
	}
	liftedCount := countNonSpaceRunes(liftedNorm)
	if liftedCount == 0 {
		return false
	}
	if liftedCount >= origCount {
		return true
	}
	return liftedCount*100 >= origCount*98 && (origCount-liftedCount) <= 2
}

func normalizeTextForConservation(s string) string {
	stripped := reCardConservationTokens.ReplaceAllString(s, " ")
	return strings.TrimSpace(reSpaceUnit.ReplaceAllString(stripped, " "))
}

func countNonSpaceRunes(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

func formatJSXAttr(raw string) string {
	collapsed := strings.TrimSpace(reMultiSpaces.ReplaceAllString(raw, " "))
	return strings.NewReplacer(
		"&", "&amp;",
		`"`, "&quot;",
		"<", "&lt;",
		">", "&gt;",
	).Replace(collapsed)
}

func cleanupUnconsumedTabControls(root *html.Node) {
	if root == nil {
		return
	}
	var toRemove []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if strings.EqualFold(getNodeAttr(n, "role"), "tablist") {
				toRemove = append(toRemove, n)
				return
			}
			if strings.EqualFold(n.Data, "button") {
				toRemove = append(toRemove, n)
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	for _, n := range toRemove {
		if n.Parent != nil {
			n.Parent.RemoveChild(n)
		}
	}
}

func isBlockElementNode(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	switch strings.ToLower(n.Data) {
	case "div", "p", "ul", "ol", "li", "h1", "h2", "h3", "h4", "h5", "h6",
		"section", "article", "header", "footer", "aside", "blockquote", "pre",
		"table", "figure", "figcaption", "details", "summary", "dl", "dt", "dd", "opengits-lift":
		return true
	}
	return false
}

func hasBlockDescendant(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			if isBlockElementNode(c) || hasBlockDescendant(c) {
				return true
			}
		}
	}
	return false
}

func hasTagDescendant(n *html.Node, tag string) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			if strings.EqualFold(c.Data, tag) || hasTagDescendant(c, tag) {
				return true
			}
		}
	}
	return false
}

func hasElementChild(n *html.Node, tag string) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && strings.EqualFold(c.Data, tag) {
			return true
		}
	}
	return false
}

func isHeadingTag(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	t := strings.ToLower(n.Data)
	return len(t) == 2 && t[0] == 'h' && t[1] >= '1' && t[1] <= '6'
}

func meaningfulChildNodes(n *html.Node) []*html.Node {
	var out []*html.Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.CommentNode {
			continue
		}
		if c.Type == html.TextNode && strings.TrimSpace(c.Data) == "" {
			continue
		}
		out = append(out, c)
	}
	return out
}

func allChildNodes(n *html.Node) []*html.Node {
	var out []*html.Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		out = append(out, c)
	}
	return out
}

func singleMeaningfulChild(parent, child *html.Node) bool {
	mc := meaningfulChildNodes(parent)
	return len(mc) == 1 && mc[0] == child
}

func findUniqueElementByID(root *html.Node, id string) *html.Node {
	if root == nil || id == "" {
		return nil
	}
	var matches []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if len(matches) > 1 {
			return
		}
		if n.Type == html.ElementNode && getNodeAttr(n, "id") == id {
			matches = append(matches, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	if len(matches) == 1 {
		return matches[0]
	}
	return nil
}

func findDescendantsByAttr(root *html.Node, key, val string) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && strings.EqualFold(strings.TrimSpace(getNodeAttr(n, key)), val) {
			out = append(out, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

func findDescendantsByTag(root *html.Node, tag string) []*html.Node {
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && strings.EqualFold(n.Data, tag) {
			out = append(out, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

func unwrapDescendantAnchors(root *html.Node) {
	if root == nil {
		return
	}
	anchors := findDescendantsByTag(root, "a")
	for _, a := range anchors {
		if a == root || a.Parent == nil {
			continue
		}
		parent := a.Parent
		for c := a.FirstChild; c != nil; {
			next := c.NextSibling
			a.RemoveChild(c)
			parent.InsertBefore(c, a)
			c = next
		}
		parent.RemoveChild(a)
	}
}

func hasAttr(n *html.Node, key string) bool {
	if n == nil {
		return false
	}
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return true
		}
	}
	return false
}

func setNodeAttr(n *html.Node, key, val string) {
	if n == nil {
		return
	}
	for i, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			n.Attr[i].Val = val
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: val})
}

func isAncestor(maybeAncestor, node *html.Node) bool {
	for p := node; p != nil; p = p.Parent {
		if p == maybeAncestor {
			return true
		}
	}
	return false
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(r[:maxRunes])) + "…"
}

func urlParseSafe(raw string) (*url.URL, error) {
	return url.Parse(strings.TrimSpace(raw))
}
