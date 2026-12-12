package webdoc

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	sidebarTrackMinOverlap     = 2
	sidebarTrackMaxOverlap     = 4
	sidebarTrackOverlapPercent = 30

	navBlockMinLinks        = 4
	navBlockMaxBlocks       = 6
	navBlockMaxSampleLinks  = 15
	navBlockMaxAvgTextChars = 48
)

func ExtractLandingTopology(rawHtml string, entryURL string) *LandingTopology {
	doc, err := html.Parse(strings.NewReader(rawHtml))
	if err != nil {
		return &LandingTopology{
			EntryURL:          entryURL,
			SiteTitle:         "Documentation",
			HeaderLinks:       []HeaderLink{},
			CandidatePrefixes: []string{},
		}
	}
	return extractTopologyFromDoc(doc, entryURL, "", false)
}

func ExtractSidebarSectionsFromDocWithHints(doc *html.Node, pageURL string, siteTitle string, hints *SidebarTrackHints) []WebDocSection {
	if doc == nil {
		return nil
	}
	topo := extractTopologyFromDoc(doc, pageURL, siteTitle, true)
	if topo == nil {
		return nil
	}

	if hints != nil && len(hints.AnchorHrefs) >= sidebarTrackMinOverlap {
		parsedBase, err := url.Parse(strings.TrimSpace(pageURL))
		if err == nil && parsedBase.Scheme != "" && parsedBase.Host != "" {
			baseOrigin := fmt.Sprintf("%s://%s", parsedBase.Scheme, parsedBase.Host)
			linkAssetRe := currentPatterns().LinkAsset

			anchorSet := make(map[string]bool, len(hints.AnchorHrefs))
			for _, h := range hints.AnchorHrefs {
				if nh := normNavHref(h); nh != "" {
					anchorSet[nh] = true
				}
			}
			requiredOverlap := (len(anchorSet) * sidebarTrackOverlapPercent) / 100
			if requiredOverlap < sidebarTrackMinOverlap {
				requiredOverlap = sidebarTrackMinOverlap
			}
			if requiredOverlap > sidebarTrackMaxOverlap {
				requiredOverlap = sidebarTrackMaxOverlap
			}
			if requiredOverlap > len(anchorSet) {
				requiredOverlap = len(anchorSet)
			}

			var bestNode *html.Node
			bestOverlap := 0
			for _, blk := range topo.NavBlocks {
				if blk.RegionHint == "header" || blk.node == nil {
					continue
				}
				hrefs := collectBlockDocHrefs(blk.node, parsedBase, baseOrigin, linkAssetRe)
				overlap := 0
				for _, href := range hrefs {
					if anchorSet[normNavHref(href)] {
						overlap++
					}
				}
				if overlap > bestOverlap {
					bestOverlap = overlap
					bestNode = blk.node
				}
			}
			if bestNode != nil && bestOverlap >= requiredOverlap {
				sections := extractSidebarSectionsFromNodes([]*html.Node{bestNode}, parsedBase, baseOrigin, linkAssetRe, topo.SiteTitle, nil)
				if len(sections) > 0 {
					return sections
				}
			}
		}
	}

	return topo.SidebarSections
}

func extractTopologyFromDoc(doc *html.Node, entryURL string, siteTitleOverride string, sidebarOnly bool) *LandingTopology {
	parsedBase, err := url.Parse(strings.TrimSpace(entryURL))
	if err != nil || parsedBase.Scheme == "" || parsedBase.Host == "" {
		return &LandingTopology{
			EntryURL:          entryURL,
			SiteTitle:         "Documentation",
			HeaderLinks:       []HeaderLink{},
			CandidatePrefixes: []string{},
		}
	}
	baseOrigin := fmt.Sprintf("%s://%s", parsedBase.Scheme, parsedBase.Host)

	siteTitle := siteTitleOverride
	if siteTitle == "" {
		siteTitle = ExtractWebPageTitle(doc)
	}
	if siteTitle == "" || siteTitle == "Untitled" {
		siteTitle = parsedBase.Host
	}

	linkAssetRe := currentPatterns().LinkAsset

	// Classify DOM links into top-nav vs sidebar buckets so sidebar entries never leak into top moduleTabs.
	type topoRegion int
	const (
		regionContent topoRegion = iota
		regionTop
		regionSidebar
	)

	// Prefer explicit aria/class/role hints over DOM position because frameworks put both navbar and sidebar in <nav>.
	navHintRegion := func(n *html.Node) (topoRegion, bool) {
		hint := ""
		for _, a := range n.Attr {
			key := strings.ToLower(a.Key)
			if key == "class" || key == "aria-label" || key == "role" {
				hint += " " + strings.ToLower(a.Val)
			}
		}
		switch {
		case strings.Contains(hint, "sidebar"),
			strings.Contains(hint, "table-of-contents"),
			strings.Contains(hint, "toc"):
			return regionSidebar, true
		case strings.Contains(hint, "pagination"),
			strings.Contains(hint, "breadcrumb"),
			strings.Contains(hint, "footer"):
			return regionContent, true
		}
		return regionContent, false
	}

	var headerLinks []HeaderLink
	headerVisited := make(map[string]bool)

	var sidebarLinks []HeaderLink
	sidebarVisited := make(map[string]bool)

	var headerRawPaths []string
	var sidebarRoots []*html.Node
	var blockedNodes []*html.Node

	// Treat only the first pre-main <nav> as top bar so subsequent pre-main navs (e.g. Docusaurus sidebar) stay sidebar.
	seenMain := false
	firstTopNavSeen := false

	var walk func(*html.Node, topoRegion, bool)
	walk = func(n *html.Node, region topoRegion, inMainOrArticle bool) {
		childRegion := region
		childInMain := inMainOrArticle

		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			switch tag {
			case "header":
				childRegion = regionTop
				blockedNodes = append(blockedNodes, n)
			case "aside":
				childRegion = regionSidebar
				blockedNodes = append(blockedNodes, n)
			case "footer":
				childRegion = regionContent
				blockedNodes = append(blockedNodes, n)
			case "main", "article":
				seenMain = true
				childRegion = regionContent
				childInMain = true
				blockedNodes = append(blockedNodes, n)
			case "nav":
				if r, hinted := navHintRegion(n); hinted {
					childRegion = r
				} else if region == regionTop {
					childRegion = regionTop
				} else if region == regionSidebar {
					childRegion = regionSidebar
				} else if !seenMain && !firstTopNavSeen {
					firstTopNavSeen = true
					childRegion = regionTop
				} else if inMainOrArticle {
					childRegion = regionSidebar
				} else if seenMain {
					childRegion = regionContent
				} else {
					childRegion = regionSidebar
				}
				blockedNodes = append(blockedNodes, n)
			}

			if childRegion == regionSidebar && region != regionSidebar {
				sidebarRoots = append(sidebarRoots, n)
			}

			if tag == "a" {
				for _, a := range n.Attr {
					if !strings.EqualFold(a.Key, "href") || a.Val == "" {
						continue
					}
					u, err := url.Parse(a.Val)
					if err != nil {
						continue
					}
					resolved := parsedBase.ResolveReference(u)
					rOrigin := fmt.Sprintf("%s://%s", resolved.Scheme, resolved.Host)
					if rOrigin != baseOrigin || isLinkAssetPath(linkAssetRe, resolved.Path) {
						continue
					}

					if region == regionTop {
						headerRawPaths = append(headerRawPaths, resolved.Path)
					}

					text := strings.TrimSpace(extractNodeText(n))
					if text != "" && len(text) <= 50 {
						linkPath := resolved.Path
						if linkPath == "" {
							linkPath = "/"
						}
						if region == regionTop {
							if !headerVisited[linkPath] {
								headerVisited[linkPath] = true
								headerLinks = append(headerLinks, HeaderLink{
									Text: text,
									Href: linkPath,
								})
							}
						} else if region == regionSidebar {
							if !sidebarVisited[linkPath] {
								sidebarVisited[linkPath] = true
								sidebarLinks = append(sidebarLinks, HeaderLink{
									Text: text,
									Href: linkPath,
								})
							}
						}
					}
				}
			}
		}

		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, childRegion, childInMain)
		}
	}

	walk(doc, regionContent, false)

	if len(headerLinks) > 12 {
		headerLinks = headerLinks[:12]
	}

	candidatePrefixes := deriveCandidatePrefixesFromPaths(headerRawPaths)
	if len(candidatePrefixes) > 10 {
		candidatePrefixes = candidatePrefixes[:10]
	}

	if mainContent := findMainContentNode(doc); mainContent != nil &&
		!strings.EqualFold(mainContent.Data, "body") &&
		!strings.EqualFold(mainContent.Data, "html") {
		blockedNodes = append(blockedNodes, mainContent)
	}

	sidebarHeadings := make([]string, 0, len(sidebarLinks))
	headingVisited := make(map[string]bool, len(sidebarLinks))
	for _, sl := range sidebarLinks {
		h := sl.Text
		if len(h) > 120 {
			h = h[:120]
		}
		if h != "" && !headingVisited[h] {
			headingVisited[h] = true
			sidebarHeadings = append(sidebarHeadings, h)
		}
		if len(sidebarHeadings) >= 10 {
			break
		}
	}

	sidebarSections := extractSidebarSectionsFromNodes(sidebarRoots, parsedBase, baseOrigin, linkAssetRe, siteTitle, sidebarLinks)
	navBlocks := extractCandidateNavBlocks(doc, parsedBase, baseOrigin, linkAssetRe, headerLinks, sidebarRoots, blockedNodes)

	return &LandingTopology{
		EntryURL:          entryURL,
		SiteTitle:         siteTitle,
		HeaderLinks:       headerLinks,
		CandidatePrefixes: candidatePrefixes,
		NavBlocks:         navBlocks,
		SidebarHeadings:   sidebarHeadings,
		SidebarSections:   sidebarSections,
	}
}

func deriveCandidatePrefixesFromPaths(rawPaths []string) []string {
	if len(rawPaths) == 0 {
		return []string{}
	}

	distinctSet := make(map[string]bool, len(rawPaths))
	var parsedParts [][]string
	for _, rp := range rawPaths {
		clean := strings.Trim(strings.TrimSpace(rp), "/")
		if clean == "" {
			continue
		}
		parts := strings.Split(clean, "/")
		if len(parts) == 0 || parts[0] == "" || strings.Contains(parts[0], ".") {
			continue
		}
		norm := "/" + clean
		parsedParts = append(parsedParts, parts)
		distinctSet[norm] = true
	}

	shareCommonMountRoot := false
	if len(distinctSet) >= 2 && len(parsedParts) >= 2 {
		commonFirst := strings.ToLower(parsedParts[0][0])
		allMatch := commonFirst != ""
		hasNested := false
		for _, parts := range parsedParts {
			if strings.ToLower(parts[0]) != commonFirst {
				allMatch = false
				break
			}
			if len(parts) > 1 && parts[1] != "" {
				hasNested = true
			}
		}
		shareCommonMountRoot = allMatch && hasNested
	}

	var candidates []string
	visited := make(map[string]bool, len(parsedParts))
	for _, parts := range parsedParts {
		candidate := "/" + parts[0]
		firstLower := strings.ToLower(parts[0])
		if (shareCommonMountRoot || isLocalePrefix(firstLower)) && len(parts) > 1 && parts[1] != "" {
			candidate = "/" + parts[0] + "/" + parts[1]
		}
		if !strings.Contains(candidate, ".") && !visited[candidate] {
			visited[candidate] = true
			candidates = append(candidates, candidate)
		}
	}
	if candidates == nil {
		return []string{}
	}
	return candidates
}

func collectBlockDocHrefs(root *html.Node, parsedBase *url.URL, baseOrigin string, linkAssetRe *regexp.Regexp) []string {
	links := collectBlockSampleLinks(root, parsedBase, baseOrigin, linkAssetRe, 0)
	out := make([]string, 0, len(links))
	for _, l := range links {
		out = append(out, l.Href)
	}
	return out
}

func collectBlockSampleLinks(root *html.Node, parsedBase *url.URL, baseOrigin string, linkAssetRe *regexp.Regexp, limit int) []HeaderLink {
	if root == nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []HeaderLink
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "script" || tag == "style" || tag == "noscript" || tag == "svg" {
				return
			}
			if tag == "a" {
				if title, href, ok := extractLinkItem(n, parsedBase, baseOrigin, linkAssetRe); ok {
					if !seen[href] {
						seen[href] = true
						out = append(out, HeaderLink{Text: title, Href: href})
					}
				}
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	if limit > 0 && len(out) > limit {
		return out[:limit]
	}
	return out
}

func measureBlockLinkMetrics(root *html.Node, parsedBase *url.URL, baseOrigin string, linkAssetRe *regexp.Regexp) (linkCount int, linkRunes int, totalRunes int, allLinks []HeaderLink) {
	if root == nil {
		return 0, 0, 0, nil
	}
	seen := make(map[string]bool)
	var walk func(*html.Node, bool)
	walk = func(n *html.Node, insideAnchor bool) {
		if n.Type == html.TextNode {
			trimmed := strings.TrimSpace(n.Data)
			if trimmed != "" {
				rCount := utf8.RuneCountInString(trimmed)
				totalRunes += rCount
				if insideAnchor {
					linkRunes += rCount
				}
			}
			return
		}
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if tag == "script" || tag == "style" || tag == "noscript" || tag == "svg" {
				return
			}
			nextInsideAnchor := insideAnchor
			if tag == "a" {
				nextInsideAnchor = true
				if title, href, ok := extractLinkItem(n, parsedBase, baseOrigin, linkAssetRe); ok {
					if !seen[href] {
						seen[href] = true
						allLinks = append(allLinks, HeaderLink{Text: title, Href: href})
					}
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c, nextInsideAnchor)
			}
		}
	}
	walk(root, false)
	return len(allLinks), linkRunes, totalRunes, allLinks
}

func extractCandidateNavBlocks(
	doc *html.Node,
	parsedBase *url.URL,
	baseOrigin string,
	linkAssetRe *regexp.Regexp,
	headerLinks []HeaderLink,
	sidebarRoots []*html.Node,
	blockedNodes []*html.Node,
) []CandidateNavBlock {
	var blocks []CandidateNavBlock
	nextBlockID := func() string {
		return fmt.Sprintf("b%d", len(blocks)+1)
	}

	if len(headerLinks) > 0 {
		samples := headerLinks
		if len(samples) > navBlockMaxSampleLinks {
			samples = samples[:navBlockMaxSampleLinks]
		}
		blocks = append(blocks, CandidateNavBlock{
			ID:          nextBlockID(),
			RegionHint:  "header",
			LinkCount:   len(headerLinks),
			SampleLinks: append([]HeaderLink(nil), samples...),
		})
	}

	for _, sr := range sidebarRoots {
		if len(blocks) >= navBlockMaxBlocks {
			break
		}
		links := collectBlockSampleLinks(sr, parsedBase, baseOrigin, linkAssetRe, 0)
		if len(links) == 0 {
			continue
		}
		samples := links
		if len(samples) > navBlockMaxSampleLinks {
			samples = samples[:navBlockMaxSampleLinks]
		}
		blocks = append(blocks, CandidateNavBlock{
			ID:          nextBlockID(),
			RegionHint:  "sidebar_std",
			LinkCount:   len(links),
			SampleLinks: samples,
			node:        sr,
		})
	}

	isBlocked := make(map[*html.Node]bool, len(blockedNodes))
	containsBlocked := make(map[*html.Node]bool, len(blockedNodes)*4)
	for _, bn := range blockedNodes {
		if bn == nil {
			continue
		}
		isBlocked[bn] = true
		for p := bn; p != nil; p = p.Parent {
			containsBlocked[p] = true
		}
	}

	var scanOutsideMain func(*html.Node)
	scanOutsideMain = func(n *html.Node) {
		if n == nil || len(blocks) >= navBlockMaxBlocks {
			return
		}
		if n.Type == html.ElementNode {
			tag := strings.ToLower(n.Data)
			if isBlocked[n] || tag == "script" || tag == "style" || tag == "noscript" || tag == "svg" {
				return
			}
			if !containsBlocked[n] && tag != "html" && tag != "body" && tag != "head" {
				linkCount, linkRunes, totalRunes, allLinks := measureBlockLinkMetrics(n, parsedBase, baseOrigin, linkAssetRe)
				if linkCount < navBlockMinLinks {
					return
				}
				avgLen := linkRunes / linkCount
				nonLinkRunes := totalRunes - linkRunes
				if avgLen <= navBlockMaxAvgTextChars && (nonLinkRunes <= linkCount*32 || linkRunes*2 >= totalRunes) {
					samples := allLinks
					if len(samples) > navBlockMaxSampleLinks {
						samples = samples[:navBlockMaxSampleLinks]
					}
					blocks = append(blocks, CandidateNavBlock{
						ID:          nextBlockID(),
						RegionHint:  "outside_main",
						LinkCount:   linkCount,
						SampleLinks: samples,
						node:        n,
					})
					return
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			scanOutsideMain(c)
		}
	}
	scanOutsideMain(doc)

	return blocks
}
