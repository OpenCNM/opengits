package webdoc

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

func SynthesizeWebDocBlueprint(
	ctx context.Context,
	llm LLMGenerator,
	topology *LandingTopology,
	userId *string,
) []WebDocSection {
	if topology == nil || len(topology.SidebarSections) > 1 || llm == nil {
		if topology != nil {
			return topology.SidebarSections
		}
		return nil
	}

	totalItems := 0
	for _, sec := range topology.SidebarSections {
		totalItems += len(sec.Items)
	}
	if totalItems < 8 {
		return topology.SidebarSections
	}

	whitelist := make(map[string]WebDocNavItem)
	var linksTextBuilder strings.Builder
	for _, sec := range topology.SidebarSections {
		for _, it := range sec.Items {
			if it.Href != "" {
				whitelist[it.Href] = it
				linksTextBuilder.WriteString(fmt.Sprintf("- [%s](%s)\n", it.Title, it.Href))
			}
			for _, ch := range it.Children {
				if ch.Href != "" {
					whitelist[ch.Href] = ch
					linksTextBuilder.WriteString(fmt.Sprintf("  - [%s](%s)\n", ch.Title, ch.Href))
				}
			}
		}
	}
	if len(whitelist) < 8 {
		return topology.SidebarSections
	}

	llmCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	variables := map[string]any{
		"entryUrl":         topology.EntryURL,
		"siteTitle":        topology.SiteTitle,
		"sidebarLinksText": linksTextBuilder.String(),
	}

	type llmSectionItem struct {
		Title string `json:"title"`
		Href  string `json:"href"`
	}
	type llmSection struct {
		Title string           `json:"title"`
		Items []llmSectionItem `json:"items"`
	}
	type llmResponse struct {
		Sections []llmSection `json:"sections"`
	}

	var resp llmResponse
	err := llm.Generate(llmCtx, "webdoc_outline_synthesizer", variables, userId, &resp)
	if err != nil || len(resp.Sections) == 0 {
		log.Printf("[webdoc-topology] LLM outline synthesizer fallback (fail-closed to flat sections): %v", err)
		return topology.SidebarSections
	}

	placedHrefs := make(map[string]bool)
	var outSections []WebDocSection

	for _, sec := range resp.Sections {
		secTitle := strings.TrimSpace(sec.Title)
		if secTitle == "" {
			continue
		}
		var validItems []WebDocNavItem
		for _, it := range sec.Items {
			href := strings.TrimSpace(it.Href)
			if origItem, ok := whitelist[href]; ok && !placedHrefs[href] {
				placedHrefs[href] = true
				itemTitle := strings.TrimSpace(it.Title)
				if itemTitle == "" {
					itemTitle = origItem.Title
				}
				validItems = append(validItems, WebDocNavItem{
					Title:    itemTitle,
					Href:     origItem.Href,
					Order:    len(validItems) + 1,
					Children: origItem.Children,
				})
			}
		}
		if len(validItems) > 0 {
			outSections = append(outSections, WebDocSection{
				Title: secTitle,
				Order: len(outSections) + 1,
				Items: validItems,
			})
		}
	}

	var unplacedItems []WebDocNavItem
	for _, sec := range topology.SidebarSections {
		for _, it := range sec.Items {
			if it.Href != "" && !placedHrefs[it.Href] {
				placedHrefs[it.Href] = true
				for _, ch := range it.Children {
					if ch.Href != "" {
						placedHrefs[ch.Href] = true
					}
				}
				unplacedItems = append(unplacedItems, it)
			} else {
				for _, ch := range it.Children {
					if ch.Href != "" && !placedHrefs[ch.Href] {
						placedHrefs[ch.Href] = true
						unplacedItems = append(unplacedItems, ch)
					}
				}
			}
		}
	}

	if len(unplacedItems) > 0 {
		if len(outSections) > 0 {
			last := &outSections[len(outSections)-1]
			for _, it := range unplacedItems {
				it.Order = len(last.Items) + 1
				last.Items = append(last.Items, it)
			}
		} else {
			return topology.SidebarSections
		}
	}

	if len(outSections) > 0 {
		return outSections
	}
	return topology.SidebarSections
}

func ResolveSiteTopologyIntent(
	ctx context.Context,
	llm LLMGenerator,
	topology *LandingTopology,
	userId *string,
) *SiteTopologyDecision {
	natural := "/"
	if topology != nil && topology.EntryURL != "" {
		natural = DeriveNaturalPrefix(topology.EntryURL)
	}

	if topology == nil {
		return &SiteTopologyDecision{
			PrimaryDocPrefix: natural,
			ExcludePrefixes:  []string{},
			ModuleTabs:       []ModuleTab{},
		}
	}

	fallbackPrimary := deriveFallbackPrimaryPrefix(topology, natural)
	fallbackTabs := fallbackModuleTabsFromHeaders(topology)
	fallbackDecision := &SiteTopologyDecision{
		PrimaryDocPrefix: fallbackPrimary,
		ExcludePrefixes:  []string{},
		ModuleTabs:       fallbackTabs,
	}

	hasOutsideMainBlocks := false
	for _, blk := range topology.NavBlocks {
		if blk.RegionHint == "outside_main" {
			hasOutsideMainBlocks = true
			break
		}
	}
	canShortCircuitLLM := len(topology.CandidatePrefixes) <= 1 && (len(topology.SidebarSections) > 0 || !hasOutsideMainBlocks)
	if canShortCircuitLLM || llm == nil {
		materializeFrame0Sidebar(topology, fallbackDecision)
		return fallbackDecision
	}

	llmCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	headerLinksPayload := make([]map[string]string, len(topology.HeaderLinks))
	for i, h := range topology.HeaderLinks {
		headerLinksPayload[i] = map[string]string{
			"text": h.Text,
			"href": h.Href,
		}
	}

	navBlocksPayload := make([]map[string]any, 0, len(topology.NavBlocks))
	for _, blk := range topology.NavBlocks {
		samples := make([]map[string]string, 0, len(blk.SampleLinks))
		for _, sl := range blk.SampleLinks {
			samples = append(samples, map[string]string{"text": sl.Text, "href": sl.Href})
		}
		navBlocksPayload = append(navBlocksPayload, map[string]any{
			"id":          blk.ID,
			"regionHint":  blk.RegionHint,
			"linkCount":   blk.LinkCount,
			"sampleLinks": samples,
		})
	}

	variables := map[string]any{
		"entryUrl":          topology.EntryURL,
		"siteTitle":         topology.SiteTitle,
		"headerLinks":       headerLinksPayload,
		"candidatePrefixes": topology.CandidatePrefixes,
		"navBlocks":         navBlocksPayload,
	}

	var decision SiteTopologyDecision
	err := llm.Generate(llmCtx, "webdoc_topology_scout", variables, userId, &decision)
	if err != nil {
		log.Printf("[webdoc-topology] LLM topology scout fallback (to %s, %d header tabs): %v", fallbackPrimary, len(fallbackTabs), err)
		materializeFrame0Sidebar(topology, fallbackDecision)
		return fallbackDecision
	}

	if decision.PrimaryDocPrefix == "" {
		decision.PrimaryDocPrefix = fallbackPrimary
	}
	if !strings.HasPrefix(decision.PrimaryDocPrefix, "/") {
		decision.PrimaryDocPrefix = "/" + decision.PrimaryDocPrefix
	}
	if len(decision.PrimaryDocPrefix) > 1 {
		decision.PrimaryDocPrefix = strings.TrimSuffix(decision.PrimaryDocPrefix, "/")
	}

	cleanExcludes := make([]string, 0, len(decision.ExcludePrefixes))
	for _, ex := range decision.ExcludePrefixes {
		trimmed := strings.TrimSpace(ex)
		if trimmed == "" || trimmed == "/" {
			continue
		}
		if !strings.HasPrefix(trimmed, "/") {
			trimmed = "/" + trimmed
		}
		cleanExcludes = append(cleanExcludes, strings.TrimSuffix(trimmed, "/"))
	}
	decision.ExcludePrefixes = cleanExcludes

	decision.ModuleTabs = sanitizeModuleTabs(decision.ModuleTabs)
	if len(decision.ModuleTabs) == 0 && len(fallbackTabs) > 0 {
		decision.ModuleTabs = fallbackTabs
	}
	decision.SidebarBlockID = strings.TrimSpace(decision.SidebarBlockID)

	materializeFrame0Sidebar(topology, &decision)
	return &decision
}

func deriveFallbackPrimaryPrefix(topology *LandingTopology, natural string) string {
	if topology == nil || topology.EntryURL == "" {
		return natural
	}
	u, err := url.Parse(strings.TrimSpace(topology.EntryURL))
	if err != nil {
		return natural
	}
	entryPath := u.Path
	if entryPath == "" {
		entryPath = "/"
	}
	best := natural
	for _, cand := range topology.CandidatePrefixes {
		if cand == "" || cand == "/" {
			continue
		}
		if HasPathPrefix(entryPath, cand) && (best == "/" || len(cand) > len(best)) {
			best = cand
		}
	}
	return best
}

func sanitizeModuleTabID(rawID, label, kind string) string {
	src := strings.ToLower(strings.TrimSpace(rawID))
	if src == "" {
		src = strings.ToLower(strings.TrimSpace(label))
	}
	var b strings.Builder
	prevDash := false
	for _, r := range src {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 64 {
			break
		}
	}
	id := strings.Trim(b.String(), "-")
	if id == "" {
		id = kind
	}
	if len(id) > 64 {
		id = id[:64]
	}
	return id
}

func sanitizeModuleTabPath(rawPath, kind string) (string, bool) {
	p := strings.TrimSpace(rawPath)
	if kind == "external" {
		if p == "" {
			return "", false
		}
		if len(p) > 200 {
			p = p[:200]
		}
		return p, true
	}
	if idx := strings.IndexAny(p, "?#"); idx >= 0 {
		p = p[:idx]
	}
	if p == "" {
		p = "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	if len(p) > 200 {
		return "", false
	}
	for _, r := range p {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '/' || r == '_' || r == '.' || r == '-') {
			return "", false
		}
	}
	return p, true
}

func sanitizeModuleTabs(raw []ModuleTab) []ModuleTab {
	const maxModuleTabs = 12
	cleanTabs := make([]ModuleTab, 0, len(raw))
	seenPaths := make(map[string]bool, len(raw))

	for _, t := range raw {
		if len(cleanTabs) >= maxModuleTabs {
			break
		}
		label := truncateRunes(strings.Join(strings.Fields(strings.TrimSpace(t.Label)), " "), 60)
		if label == "" {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(t.Kind))
		if kind != "doc" && kind != "api" && kind != "changelog" && kind != "external" {
			kind = "doc"
		}
		path, ok := sanitizeModuleTabPath(t.Path, kind)
		if !ok {
			continue
		}
		if kind != "external" {
			if seenPaths[path] {
				continue
			}
			seenPaths[path] = true
		}
		id := sanitizeModuleTabID(t.ID, label, kind)
		cleanTabs = append(cleanTabs, ModuleTab{
			ID:    id,
			Label: label,
			Path:  path,
			Kind:  kind,
		})
	}
	return cleanTabs
}

func fallbackModuleTabsFromHeaders(topology *LandingTopology) []ModuleTab {
	if topology == nil || len(topology.HeaderLinks) == 0 {
		return []ModuleTab{}
	}

	type normalizedHeader struct {
		label string
		path  string
	}
	items := make([]normalizedHeader, 0, len(topology.HeaderLinks))
	for _, hl := range topology.HeaderLinks {
		p := strings.TrimSpace(hl.Href)
		if p == "" {
			p = "/"
		}
		if len(p) > 1 {
			p = strings.TrimRight(p, "/")
		}
		items = append(items, normalizedHeader{label: hl.Text, path: p})
	}

	var tabs []ModuleTab
	for i, item := range items {
		if item.path == "/" {
			if len(items) > 1 {
				continue
			}
		} else {
			isMountBrandAncestor := false
			for j, other := range items {
				if i != j && len(other.path) > len(item.path) && strings.HasPrefix(other.path, item.path+"/") {
					isMountBrandAncestor = true
					break
				}
			}
			if isMountBrandAncestor {
				continue
			}
		}

		tabPath := item.path
		for _, cand := range topology.CandidatePrefixes {
			if cand != "" && cand != "/" && HasPathPrefix(item.path, cand) && (tabPath == item.path || len(cand) > len(tabPath)) {
				tabPath = cand
			}
		}

		lowerLabel := strings.ToLower(item.label)
		lowerPath := strings.ToLower(tabPath)
		kind := "doc"
		if strings.Contains(lowerPath, "changelog") || strings.Contains(lowerLabel, "changelog") || strings.Contains(lowerLabel, "release") {
			kind = "changelog"
		} else if lowerPath == "/api" || lowerPath == "/api-reference" || strings.HasSuffix(lowerPath, "/api") || strings.Contains(lowerPath, "api-reference") || strings.Contains(lowerLabel, "api") {
			kind = "api"
		}

		tabs = append(tabs, ModuleTab{
			Label: item.label,
			Path:  tabPath,
			Kind:  kind,
		})
	}
	return sanitizeModuleTabs(tabs)
}

func collectSectionAnchorHrefs(sections []WebDocSection) []string {
	seen := make(map[string]bool)
	var out []string
	var walkItems func([]WebDocNavItem)
	walkItems = func(items []WebDocNavItem) {
		for _, it := range items {
			if it.Href != "" {
				if nh := normNavHref(it.Href); nh != "" && !seen[nh] {
					seen[nh] = true
					out = append(out, nh)
				}
			}
			if len(it.Children) > 0 {
				walkItems(it.Children)
			}
		}
	}
	for _, sec := range sections {
		walkItems(sec.Items)
	}
	return out
}

func materializeFrame0Sidebar(topology *LandingTopology, decision *SiteTopologyDecision) {
	if topology == nil || decision == nil {
		return
	}
	parsedBase, err := url.Parse(strings.TrimSpace(topology.EntryURL))
	if err != nil || parsedBase.Scheme == "" || parsedBase.Host == "" {
		if len(topology.SidebarSections) > 0 {
			decision.ResolvedSidebarSections = topology.SidebarSections
			decision.SidebarAnchorHrefs = collectSectionAnchorHrefs(topology.SidebarSections)
		}
		return
	}
	baseOrigin := fmt.Sprintf("%s://%s", parsedBase.Scheme, parsedBase.Host)
	linkAssetRe := currentPatterns().LinkAsset

	if decision.SidebarBlockID != "" {
		for _, blk := range topology.NavBlocks {
			if blk.ID == decision.SidebarBlockID && blk.RegionHint != "header" && blk.node != nil {
				sections := extractSidebarSectionsFromNodes([]*html.Node{blk.node}, parsedBase, baseOrigin, linkAssetRe, topology.SiteTitle, nil)
				if len(sections) > 0 {
					decision.ResolvedSidebarSections = sections
					decision.SidebarAnchorHrefs = collectSectionAnchorHrefs(sections)
					return
				}
			}
		}
	}

	if len(topology.SidebarSections) > 0 {
		decision.ResolvedSidebarSections = topology.SidebarSections
		decision.SidebarAnchorHrefs = collectSectionAnchorHrefs(topology.SidebarSections)
		return
	}

	var outsideBlocks []CandidateNavBlock
	for _, blk := range topology.NavBlocks {
		if blk.RegionHint == "outside_main" && blk.node != nil {
			outsideBlocks = append(outsideBlocks, blk)
		}
	}
	if len(outsideBlocks) == 1 {
		sections := extractSidebarSectionsFromNodes([]*html.Node{outsideBlocks[0].node}, parsedBase, baseOrigin, linkAssetRe, topology.SiteTitle, nil)
		if len(sections) > 0 {
			decision.ResolvedSidebarSections = sections
			decision.SidebarAnchorHrefs = collectSectionAnchorHrefs(sections)
		}
	}
}
