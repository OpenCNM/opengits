package webdoc

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

func getNodeAttr(n *html.Node, key string) string {
	if n == nil {
		return ""
	}
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func isAllDigitsOrPunctuation(s string) bool {
	hasLetter := false
	for _, r := range s {
		if unicode.IsLetter(r) {
			hasLetter = true
			break
		}
	}
	return !hasLetter
}

func hasDocLinkDescendants(n *html.Node, parsedBase *url.URL, baseOrigin string, linkAssetRe *regexp.Regexp) bool {
	var check func(*html.Node) bool
	check = func(curr *html.Node) bool {
		if curr.Type == html.ElementNode && strings.ToLower(curr.Data) == "a" {
			for _, a := range curr.Attr {
				if strings.EqualFold(a.Key, "href") && a.Val != "" {
					val := strings.TrimSpace(a.Val)
					if !strings.HasPrefix(val, "#") && !strings.HasPrefix(val, "javascript:") && !strings.HasPrefix(val, "mailto:") {
						u, err := url.Parse(val)
						if err == nil {
							resolved := parsedBase.ResolveReference(u)
							rOrigin := fmt.Sprintf("%s://%s", resolved.Scheme, resolved.Host)
							if rOrigin == baseOrigin && !isLinkAssetPath(linkAssetRe, resolved.Path) {
								return true
							}
						}
					}
				}
			}
		}
		for c := curr.FirstChild; c != nil; c = c.NextSibling {
			if check(c) {
				return true
			}
		}
		return false
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if check(c) {
			return true
		}
	}
	return false
}

func hasCollapsibleControl(n *html.Node) bool {
	var check func(*html.Node) bool
	check = func(curr *html.Node) bool {
		if curr.Type == html.ElementNode {
			if strings.EqualFold(curr.Data, "button") {
				return true
			}
			if getNodeAttr(curr, "aria-expanded") != "" || getNodeAttr(curr, "aria-controls") != "" {
				return true
			}
		}
		for c := curr.FirstChild; c != nil; c = c.NextSibling {
			if check(c) {
				return true
			}
		}
		return false
	}
	return check(n)
}

func hasSubListDescendant(n *html.Node) bool {
	var check func(*html.Node) bool
	check = func(curr *html.Node) bool {
		if curr.Type == html.ElementNode {
			tag := strings.ToLower(curr.Data)
			if tag == "ul" || tag == "ol" {
				return true
			}
		}
		for c := curr.FirstChild; c != nil; c = c.NextSibling {
			if check(c) {
				return true
			}
		}
		return false
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if check(c) {
			return true
		}
	}
	return false
}

func isStructuralSectionHeaderLi(li *html.Node, parsedBase *url.URL, baseOrigin string, linkAssetRe *regexp.Regexp) bool {
	if li == nil || li.Type != html.ElementNode || !strings.EqualFold(li.Data, "li") {
		return false
	}
	if li.Parent == nil || li.Parent.Type != html.ElementNode {
		return false
	}
	pTag := strings.ToLower(li.Parent.Data)
	if pTag != "ul" && pTag != "ol" {
		return false
	}
	if hasDocLinkDescendants(li, parsedBase, baseOrigin, linkAssetRe) || hasCollapsibleControl(li) || hasSubListDescendant(li) {
		return false
	}
	text := strings.TrimSpace(extractNodeText(li))
	if len(text) < 1 || len(text) > 80 || isAllDigitsOrPunctuation(text) {
		return false
	}
	for sib := li.Parent.FirstChild; sib != nil; sib = sib.NextSibling {
		if sib != li && sib.Type == html.ElementNode && strings.EqualFold(sib.Data, "li") {
			if hasDocLinkDescendants(sib, parsedBase, baseOrigin, linkAssetRe) {
				return true
			}
		}
	}
	return false
}

func isSectionHeaderNode(n *html.Node, parsedBase *url.URL, baseOrigin string, linkAssetRe *regexp.Regexp) bool {
	if n.Type != html.ElementNode {
		return false
	}
	tag := strings.ToLower(n.Data)
	switch tag {
	case "a", "script", "style", "svg", "path", "img", "input", "select", "option", "code":
		return false
	}

	if hasDocLinkDescendants(n, parsedBase, baseOrigin, linkAssetRe) {
		return false
	}

	text := strings.TrimSpace(extractNodeText(n))
	if len(text) < 1 || len(text) > 80 || isAllDigitsOrPunctuation(text) {
		return false
	}

	switch tag {
	case "h1", "h2", "h3", "h4", "h5", "h6", "summary":
		return true
	}

	class := strings.ToLower(getNodeAttr(n, "class"))
	role := strings.ToLower(getNodeAttr(n, "role"))
	id := strings.ToLower(getNodeAttr(n, "id"))
	ariaLabel := strings.ToLower(getNodeAttr(n, "aria-label"))
	attrText := class + " " + role + " " + id + " " + ariaLabel

	if role == "heading" || role == "separator" {
		return true
	}

	headerKeywords := []string{
		"menu__list-item--header",
		"sidebar-group-header",
		"sidebar__heading",
		"sidebar-heading",
		"sidebar-header",
		"group-header",
		"category-header",
		"section-header",
		"section-title",
		"sidebar-label",
		"sidebar-title",
		"menu-label",
		"group-label",
		"group-title",
		"caption",
		"separator",
		"sidebar-separator",
		"category-title",
		"category-label",
		"sidebar-category",
	}
	for _, kw := range headerKeywords {
		if strings.Contains(attrText, kw) {
			return true
		}
	}

	if (strings.Contains(class, "uppercase") || strings.Contains(class, "tracking-wider") || strings.Contains(class, "tracking-widest")) &&
		(strings.Contains(class, "font-semibold") || strings.Contains(class, "font-bold") || strings.Contains(class, "font-medium") || strings.Contains(class, "text-xs") || strings.Contains(class, "text-sm")) {
		return true
	}

	if tag == "button" &&
		getNodeAttr(n, "aria-expanded") == "" &&
		getNodeAttr(n, "aria-controls") == "" &&
		(strings.Contains(attrText, "collapse") || strings.Contains(attrText, "group") || strings.Contains(attrText, "category")) {
		return true
	}

	return false
}

func extractLinkItem(aNode *html.Node, parsedBase *url.URL, baseOrigin string, linkAssetRe *regexp.Regexp) (string, string, bool) {
	if aNode.Type != html.ElementNode || strings.ToLower(aNode.Data) != "a" {
		return "", "", false
	}
	for _, a := range aNode.Attr {
		if strings.EqualFold(a.Key, "href") && a.Val != "" {
			val := strings.TrimSpace(a.Val)
			if strings.HasPrefix(val, "#") || strings.HasPrefix(val, "javascript:") || strings.HasPrefix(val, "mailto:") {
				return "", "", false
			}
			u, err := url.Parse(val)
			if err != nil {
				return "", "", false
			}
			resolved := parsedBase.ResolveReference(u)
			rOrigin := fmt.Sprintf("%s://%s", resolved.Scheme, resolved.Host)
			if rOrigin != baseOrigin || isLinkAssetPath(linkAssetRe, resolved.Path) {
				return "", "", false
			}
			title := strings.TrimSpace(extractNodeText(aNode))
			cleanPath := resolved.Path
			if cleanPath == "" {
				cleanPath = "/"
			}
			if len(cleanPath) > 1 && strings.HasSuffix(cleanPath, "/") {
				cleanPath = strings.TrimSuffix(cleanPath, "/")
			}
			if title == "" {
				parts := strings.Split(strings.Trim(cleanPath, "/"), "/")
				if len(parts) > 0 {
					title = parts[len(parts)-1]
				}
			}
			return title, cleanPath, true
		}
	}
	return "", "", false
}

func findPrimaryLinkAndChildList(liNode *html.Node) (*html.Node, *html.Node) {
	var primaryLink *html.Node
	var childList *html.Node

	var walk func(*html.Node)
	walk = func(curr *html.Node) {
		for c := curr.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}
			tag := strings.ToLower(c.Data)
			if tag == "ul" || tag == "ol" {
				if childList == nil {
					childList = c
				}
				continue
			}
			if tag == "a" {
				if primaryLink == nil {
					primaryLink = c
				}
				continue
			}
			walk(c)
		}
	}
	walk(liNode)
	return primaryLink, childList
}

func extractListChildren(listNode *html.Node, parsedBase *url.URL, baseOrigin string, linkAssetRe *regexp.Regexp) []WebDocNavItem {
	var children []WebDocNavItem
	childOrder := 0

	var walkList func(*html.Node)
	walkList = func(curr *html.Node) {
		for c := curr.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}
			tag := strings.ToLower(c.Data)
			if tag == "li" {
				if nested, _, ok := extractNestedListItem(c, parsedBase, baseOrigin, linkAssetRe); ok {
					childOrder++
					nested.Order = childOrder
					children = append(children, *nested)
					continue
				}
				if pLink, _ := findPrimaryLinkAndChildList(c); pLink != nil {
					if cTitle, cHref, ok := extractLinkItem(pLink, parsedBase, baseOrigin, linkAssetRe); ok {
						childOrder++
						children = append(children, WebDocNavItem{
							Title: cTitle,
							Href:  cHref,
							Order: childOrder,
						})
					}
				} else if !hasDocLinkDescendants(c, parsedBase, baseOrigin, linkAssetRe) && hasCollapsibleControl(c) {
					btnTitle := strings.TrimSpace(extractNodeText(c))
					if btnTitle != "" && len(btnTitle) <= 80 && !isAllDigitsOrPunctuation(btnTitle) {
						childOrder++
						children = append(children, WebDocNavItem{
							Title: btnTitle,
							Href:  "",
							Order: childOrder,
						})
					}
				}
				continue
			}
			if tag == "a" {
				if cTitle, cHref, ok := extractLinkItem(c, parsedBase, baseOrigin, linkAssetRe); ok {
					childOrder++
					children = append(children, WebDocNavItem{
						Title: cTitle,
						Href:  cHref,
						Order: childOrder,
					})
				}
				continue
			}
			walkList(c)
		}
	}
	walkList(listNode)
	return children
}

func extractNestedListItem(liNode *html.Node, parsedBase *url.URL, baseOrigin string, linkAssetRe *regexp.Regexp) (*WebDocNavItem, *html.Node, bool) {
	if liNode.Type != html.ElementNode {
		return nil, nil, false
	}
	primaryLink, childList := findPrimaryLinkAndChildList(liNode)
	if childList == nil {
		return nil, nil, false
	}

	var title, href string
	if primaryLink != nil {
		t, h, ok := extractLinkItem(primaryLink, parsedBase, baseOrigin, linkAssetRe)
		if ok {
			title = t
			href = h
		}
	}
	if title == "" {
		for c := liNode.FirstChild; c != nil && c != childList; c = c.NextSibling {
			if c.Type == html.ElementNode && strings.ToLower(c.Data) != "ul" && strings.ToLower(c.Data) != "ol" {
				txt := strings.TrimSpace(extractNodeText(c))
				if txt != "" && len(txt) <= 80 {
					title = txt
					break
				}
			}
		}
	}
	if title == "" {
		return nil, nil, false
	}

	children := extractListChildren(childList, parsedBase, baseOrigin, linkAssetRe)
	if len(children) == 0 && href == "" {
		return nil, nil, false
	}

	item := &WebDocNavItem{
		Title:    title,
		Href:     href,
		Children: children,
	}
	return item, childList, true
}

func filterVisitedNavItems(items []WebDocNavItem, visitedHrefs map[string]bool) []WebDocNavItem {
	var clean []WebDocNavItem
	for _, it := range items {
		if it.Href != "" {
			if visitedHrefs[it.Href] {
				if len(it.Children) == 0 {
					continue
				}
			} else {
				visitedHrefs[it.Href] = true
			}
		}
		if len(it.Children) > 0 {
			it.Children = filterVisitedNavItems(it.Children, visitedHrefs)
		}
		if it.Href != "" || len(it.Children) > 0 {
			it.Order = len(clean) + 1
			clean = append(clean, it)
		}
	}
	return clean
}

func extractSidebarSectionsFromNodes(
	roots []*html.Node,
	parsedBase *url.URL,
	baseOrigin string,
	linkAssetRe *regexp.Regexp,
	siteTitle string,
	sidebarLinks []HeaderLink,
) []WebDocSection {
	if len(roots) == 0 {
		if len(sidebarLinks) == 0 {
			return nil
		}
		items := make([]WebDocNavItem, len(sidebarLinks))
		for i, sl := range sidebarLinks {
			items[i] = WebDocNavItem{
				Title: sl.Text,
				Href:  sl.Href,
				Order: i + 1,
			}
		}
		t := siteTitle
		if t == "" {
			t = "Documentation"
		}
		return []WebDocSection{{
			Title: t,
			Order: 1,
			Items: items,
		}}
	}

	type rawSec struct {
		title string
		items []WebDocNavItem
	}
	var rawSections []*rawSec
	current := &rawSec{title: ""}
	visitedHrefs := make(map[string]bool)
	visitedPlaceholders := make(map[string]bool)

	ensureCurrent := func(title string) {
		if current.title == "" && len(current.items) == 0 {
			current.title = title
			rawSections = append(rawSections, current)
		} else if current.title != title {
			if len(current.items) > 0 {
				current = &rawSec{title: title}
				rawSections = append(rawSections, current)
			} else {
				current.title = title
			}
		}
	}

	ensureInitSection := func() {
		if current.title == "" {
			initTitle := siteTitle
			if initTitle == "" {
				initTitle = "Introduction"
			}
			ensureCurrent(initTitle)
		}
	}

	for _, root := range roots {
		hint := getNodeAttr(root, "class") + " " + getNodeAttr(root, "aria-label")
		hintLower := strings.ToLower(hint)
		if (strings.Contains(hintLower, "table-of-contents") || strings.Contains(hintLower, "toc")) && len(roots) > 1 {
			continue
		}

		skipSubtree := make(map[*html.Node]bool)

		var walkNode func(*html.Node)
		walkNode = func(n *html.Node) {
			if skipSubtree[n] {
				return
			}

			if n.Type == html.ElementNode {
				tag := strings.ToLower(n.Data)

				if isSectionHeaderNode(n, parsedBase, baseOrigin, linkAssetRe) ||
					isStructuralSectionHeaderLi(n, parsedBase, baseOrigin, linkAssetRe) {
					secTitle := strings.TrimSpace(extractNodeText(n))
					if secTitle != "" {
						ensureCurrent(secTitle)
						return
					}
				}

				if tag == "li" {
					if nestedItem, childList, ok := extractNestedListItem(n, parsedBase, baseOrigin, linkAssetRe); ok {
						if childList != nil {
							skipSubtree[childList] = true
						}
						ensureInitSection()
						if nestedItem.Href != "" && visitedHrefs[nestedItem.Href] && len(nestedItem.Children) == 0 {
							return
						}
						if nestedItem.Href != "" {
							visitedHrefs[nestedItem.Href] = true
						}
						nestedItem.Children = filterVisitedNavItems(nestedItem.Children, visitedHrefs)
						if nestedItem.Href != "" || len(nestedItem.Children) > 0 {
							nestedItem.Order = len(current.items) + 1
							current.items = append(current.items, *nestedItem)
						}
						return
					}

					// Preserve empty expandable <button aria-expanded> items as folder placeholders for site-wide sidebar merge.
					if !hasDocLinkDescendants(n, parsedBase, baseOrigin, linkAssetRe) &&
						!hasSubListDescendant(n) &&
						hasCollapsibleControl(n) {
						btnTitle := strings.TrimSpace(extractNodeText(n))
						if btnTitle != "" && len(btnTitle) <= 80 && !isAllDigitsOrPunctuation(btnTitle) {
							ensureInitSection()
							phKey := strings.ToLower(current.title) + "\x00" + strings.ToLower(btnTitle)
							if !visitedPlaceholders[phKey] {
								visitedPlaceholders[phKey] = true
								current.items = append(current.items, WebDocNavItem{
									Title: btnTitle,
									Href:  "",
									Order: len(current.items) + 1,
								})
							}
							return
						}
					}
				}

				if tag == "a" {
					title, href, ok := extractLinkItem(n, parsedBase, baseOrigin, linkAssetRe)
					if ok {
						if !visitedHrefs[href] {
							visitedHrefs[href] = true
							ensureInitSection()
							item := WebDocNavItem{
								Title: title,
								Href:  href,
								Order: len(current.items) + 1,
							}
							current.items = append(current.items, item)
						}
						return
					}
				}
			}

			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walkNode(c)
			}
		}

		walkNode(root)
	}

	var finalSections []WebDocSection
	for _, rs := range rawSections {
		if len(rs.items) > 0 {
			t := rs.title
			if t == "" {
				t = siteTitle
			}
			if t == "" {
				t = "Documentation"
			}
			finalSections = append(finalSections, WebDocSection{
				Title: t,
				Order: len(finalSections) + 1,
				Items: rs.items,
			})
		}
	}

	if len(finalSections) == 0 && len(sidebarLinks) > 0 {
		fallbackItems := make([]WebDocNavItem, 0, len(sidebarLinks))
		for i, sl := range sidebarLinks {
			fallbackItems = append(fallbackItems, WebDocNavItem{
				Title: sl.Text,
				Href:  sl.Href,
				Order: i + 1,
			})
		}
		t := siteTitle
		if t == "" {
			t = "Documentation"
		}
		finalSections = []WebDocSection{{
			Title: t,
			Order: 1,
			Items: fallbackItems,
		}}
	}

	return finalSections
}

func normNavHref(href string) string {
	trimmed := strings.TrimSpace(href)
	if trimmed == "" || trimmed == "/" {
		return trimmed
	}
	return strings.TrimSuffix(trimmed, "/")
}

func cloneNavItem(it WebDocNavItem) WebDocNavItem {
	cp := WebDocNavItem{
		Title: it.Title,
		Href:  it.Href,
		Order: it.Order,
	}
	if len(it.Children) > 0 {
		cp.Children = make([]WebDocNavItem, len(it.Children))
		for i, ch := range it.Children {
			cp.Children[i] = cloneNavItem(ch)
		}
	}
	return cp
}

func collectKnownNavHrefs(items []WebDocNavItem, out map[string]bool) {
	for _, it := range items {
		if nh := normNavHref(it.Href); nh != "" {
			out[nh] = true
		}
		if len(it.Children) > 0 {
			collectKnownNavHrefs(it.Children, out)
		}
	}
}

func cloneUnseenNavItem(it WebDocNavItem, knownHrefs map[string]bool) (WebDocNavItem, bool) {
	nh := normNavHref(it.Href)
	keepSelfHref := ""
	if nh != "" && !knownHrefs[nh] {
		knownHrefs[nh] = true
		keepSelfHref = it.Href
	}
	var keptChildren []WebDocNavItem
	for _, ch := range it.Children {
		if kept, ok := cloneUnseenNavItem(ch, knownHrefs); ok {
			keptChildren = append(keptChildren, kept)
		}
	}
	if keepSelfHref == "" && len(keptChildren) == 0 {
		if it.Href == "" && strings.TrimSpace(it.Title) != "" {
			return WebDocNavItem{Title: it.Title, Href: "", Order: it.Order}, true
		}
		return WebDocNavItem{}, false
	}
	return WebDocNavItem{
		Title:    it.Title,
		Href:     keepSelfHref,
		Order:    it.Order,
		Children: keptChildren,
	}, true
}

func mergeNavItems(dst []WebDocNavItem, src []WebDocNavItem, knownHrefs map[string]bool) []WebDocNavItem {
	for _, s := range src {
		sHref := normNavHref(s.Href)
		sTitle := strings.ToLower(strings.TrimSpace(s.Title))
		matchIdx := -1
		for i := range dst {
			if sHref != "" && normNavHref(dst[i].Href) == sHref {
				matchIdx = i
				break
			}
			if sHref == "" && strings.ToLower(strings.TrimSpace(dst[i].Title)) == sTitle {
				matchIdx = i
				break
			}
		}
		if matchIdx >= 0 {
			if dst[matchIdx].Href == "" && sHref != "" && !knownHrefs[sHref] {
				dst[matchIdx].Href = s.Href
				knownHrefs[sHref] = true
			}
			if strings.TrimSpace(dst[matchIdx].Title) == "" && strings.TrimSpace(s.Title) != "" {
				dst[matchIdx].Title = s.Title
			}
			if len(s.Children) > 0 {
				dst[matchIdx].Children = mergeNavItems(dst[matchIdx].Children, s.Children, knownHrefs)
			}
			continue
		}

		if sHref != "" && sTitle != "" {
			for i := range dst {
				if dst[i].Href == "" && strings.ToLower(strings.TrimSpace(dst[i].Title)) == sTitle {
					matchIdx = i
					break
				}
			}
			if matchIdx >= 0 {
				if !knownHrefs[sHref] {
					dst[matchIdx].Href = s.Href
					knownHrefs[sHref] = true
				}
				if len(s.Children) > 0 {
					dst[matchIdx].Children = mergeNavItems(dst[matchIdx].Children, s.Children, knownHrefs)
				}
				continue
			}
		}

		if cloned, ok := cloneUnseenNavItem(s, knownHrefs); ok {
			cloned.Order = len(dst) + 1
			dst = append(dst, cloned)
		}
	}
	for i := range dst {
		dst[i].Order = i + 1
	}
	return dst
}

func MergeSidebarSections(base []WebDocSection, incoming []WebDocSection) []WebDocSection {
	if len(incoming) == 0 {
		if len(base) == 0 {
			return nil
		}
		out := make([]WebDocSection, len(base))
		for i, sec := range base {
			items := make([]WebDocNavItem, len(sec.Items))
			for j, it := range sec.Items {
				items[j] = cloneNavItem(it)
			}
			out[i] = WebDocSection{Title: sec.Title, Order: i + 1, Items: items}
		}
		return out
	}
	if len(base) == 0 {
		return MergeSidebarSections(incoming, nil)
	}

	merged := MergeSidebarSections(base, nil)
	knownHrefs := make(map[string]bool)
	for _, sec := range merged {
		collectKnownNavHrefs(sec.Items, knownHrefs)
	}

	for _, inSec := range incoming {
		inTitle := strings.ToLower(strings.TrimSpace(inSec.Title))
		secIdx := -1
		for i := range merged {
			if strings.ToLower(strings.TrimSpace(merged[i].Title)) == inTitle {
				secIdx = i
				break
			}
		}
		if secIdx >= 0 {
			merged[secIdx].Items = mergeNavItems(merged[secIdx].Items, inSec.Items, knownHrefs)
		} else {
			var newItems []WebDocNavItem
			for _, it := range inSec.Items {
				if cloned, ok := cloneUnseenNavItem(it, knownHrefs); ok {
					cloned.Order = len(newItems) + 1
					newItems = append(newItems, cloned)
				}
			}
			if len(newItems) > 0 {
				merged = append(merged, WebDocSection{
					Title: inSec.Title,
					Order: len(merged) + 1,
					Items: newItems,
				})
			}
		}
	}

	for i := range merged {
		merged[i].Order = i + 1
	}
	return merged
}
