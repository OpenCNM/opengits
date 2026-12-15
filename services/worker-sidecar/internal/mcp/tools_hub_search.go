package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/opengits/worker-sidecar/internal/rsg"
)

const (
	hubSearchTopHitsLimit       = 10
	hubSearchMaxHitsPerRepo     = 3
	hubAffinityExactRepoBonus   = 0.25
	hubAffinityMetaTokenBonus   = 0.10
	hubAffinityMaxBonus         = 0.30
	hubAffinityRecentReadBonus  = 0.02
	hubAffinityRecentReadWindow = 7 * 24 * time.Hour
)

type FanoutLocatorHit struct {
	LocatorHit
	RepositoryID string
	Owner        string
	Repo         string
	Edition      string
}

func formatFanoutLocatorOutput(header string, hits []FanoutLocatorHit) string {
	var b strings.Builder
	b.WriteString(header + "\n\n")
	for i, h := range hits {
		sourceRef := h.Owner + "/" + h.Repo
		if h.Edition != "" {
			sourceRef += "@" + h.Edition
		}
		editionPart := ""
		if h.EditionLabel != "" {
			editionPart = " · 讲法: " + h.EditionLabel
		}
		addrHeading := deref(h.HeadingPath)
		if addrHeading == "" {
			addrHeading = deref(h.Heading)
		}
		addr := h.Path
		if addrHeading != "" {
			addr = buildCleanSectionAddress(h.Path, addrHeading)
		}
		fmt.Fprintf(&b, "--- Result %d (Score: %s%%) [Source: %s%s] ---\n", i+1, formatScore(h.Similarity), sourceRef, editionPart)
		fmt.Fprintf(&b, "Document: %s [Path: %s]\n", titleOr(h.Title, h.Path), h.Path)
		fmt.Fprintf(&b, "Address: %s\n", addr)
		fmt.Fprintf(&b, "Snippet: %s\n\n", h.Snippet)
	}
	b.WriteString(hintHubReadSectionByTarget)
	return b.String()
}

func hubScopeRequiredError() readResult {
	return readResult{
		Text:    `Error: "repository" is required on your OpenGits Hub. Specify which tutorial (e.g. "owner/repo", see browse).`,
		IsError: true,
	}
}

func hubRefNotFoundError(ref string) readResult {
	return readResult{
		Text:    fmt.Sprintf(`Error: Repository "%s" not found in your OpenGits Hub. Try browse to see available tutorials.`, ref),
		IsError: true,
	}
}

func hubEmptyBookshelfError() readResult {
	return readResult{
		Text:    `Your OpenGits Hub has no tutorials yet. Add tutorials to your bookshelf on the web to enable cross-tutorial search.`,
		IsError: true,
	}
}

func extractAffinityTokens(query string) []string {
	raw := locatorKeywords(query)
	out := make([]string, 0, len(raw))
	for _, tok := range raw {
		if len([]rune(tok)) >= 2 {
			out = append(out, strings.ToLower(tok))
		}
	}
	return out
}

// Boost repo-level semantic affinity so generic terms are not diluted on large bookshelves.
func computeRepoAffinityBoost(queryTokens []string, row BookshelfRepoRow) float64 {
	var boost float64
	if len(queryTokens) > 0 {
		repoLow := strings.ToLower(row.Repo)
		ownerLow := strings.ToLower(row.Owner)
		displayLow := strings.ToLower(resolveRepoDisplayName(row.Owner, row.Repo, row.RepoProfile))
		categoryLow := strings.ToLower(row.Category)
		techLow := strings.ToLower(formatTechStack(row.RepoProfile))
		tagsLow := make([]string, 0, len(row.Tags))
		for _, t := range row.Tags {
			if tl := strings.ToLower(strings.TrimSpace(t)); tl != "" {
				tagsLow = append(tagsLow, tl)
			}
		}

		exactMatched := false
		var tokenBonus float64
		for _, qt := range queryTokens {
			if !exactMatched && (repoLow == qt || displayLow == qt) {
				exactMatched = true
				boost += hubAffinityExactRepoBonus
				continue
			}
			matchedMeta := strings.Contains(repoLow, qt) ||
				strings.Contains(ownerLow, qt) ||
				strings.Contains(displayLow, qt) ||
				strings.Contains(categoryLow, qt) ||
				strings.Contains(techLow, qt)
			if !matchedMeta {
				for _, tag := range tagsLow {
					if strings.Contains(tag, qt) {
						matchedMeta = true
						break
					}
				}
			}
			if matchedMeta {
				tokenBonus += hubAffinityMetaTokenBonus
			}
		}
		if boost+tokenBonus > hubAffinityMaxBonus {
			boost = hubAffinityMaxBonus
		} else {
			boost += tokenBonus
		}
	}
	if !row.LastReadAt.IsZero() && time.Since(row.LastReadAt) <= hubAffinityRecentReadWindow {
		boost += hubAffinityRecentReadBonus
	}
	return boost
}

func selectDiverseTopHits(hits []FanoutLocatorHit, maxTotal, maxPerRepo int) []FanoutLocatorHit {
	if len(hits) <= maxTotal || maxPerRepo <= 0 {
		if len(hits) > maxTotal {
			return hits[:maxTotal]
		}
		return hits
	}
	perRepoCount := make(map[string]int)
	selected := make([]FanoutLocatorHit, 0, maxTotal)
	var overflow []FanoutLocatorHit

	for _, h := range hits {
		key := strings.ToLower(h.Owner + "/" + h.Repo)
		if h.Edition != "" {
			key += "@" + strings.ToLower(h.Edition)
		}
		if perRepoCount[key] < maxPerRepo {
			perRepoCount[key]++
			selected = append(selected, h)
			if len(selected) >= maxTotal {
				return selected
			}
		} else {
			overflow = append(overflow, h)
		}
	}
	for _, h := range overflow {
		selected = append(selected, h)
		if len(selected) >= maxTotal {
			break
		}
	}
	return selected
}

func (s *readService) executeScopedHubSearch(
	ctx context.Context,
	targets []ScopeGroup,
	userID, searchQuery, rawQuery string,
	contentTypes []string,
) ([]FanoutLocatorHit, error) {
	return s.executeScopedHubSearchWithOpts(ctx, targets, userID, searchQuery, rawQuery, contentTypes, false)
}

func (s *readService) executeScopedHubSearchWithOpts(
	ctx context.Context,
	targets []ScopeGroup,
	userID, searchQuery, rawQuery string,
	contentTypes []string,
	gotchasOnly bool,
) ([]FanoutLocatorHit, error) {
	allHits, err := s.collectScopedHubHitsWithOpts(ctx, targets, userID, searchQuery, rawQuery, contentTypes, gotchasOnly)
	if err != nil {
		return nil, err
	}
	if len(allHits) == 0 {
		return nil, nil
	}
	return selectDiverseTopHits(allHits, hubSearchTopHitsLimit, hubSearchMaxHitsPerRepo), nil
}

func (s *readService) collectScopedHubHits(
	ctx context.Context,
	targets []ScopeGroup,
	userID, searchQuery, rawQuery string,
	contentTypes []string,
) ([]FanoutLocatorHit, error) {
	return s.collectScopedHubHitsWithOpts(ctx, targets, userID, searchQuery, rawQuery, contentTypes, false)
}

func (s *readService) collectScopedHubHitsWithOpts(
	ctx context.Context,
	targets []ScopeGroup,
	userID, searchQuery, rawQuery string,
	contentTypes []string,
	gotchasOnly bool,
) ([]FanoutLocatorHit, error) {
	if len(targets) == 0 || strings.TrimSpace(searchQuery) == "" {
		return nil, nil
	}
	repoIDs := make([]string, 0, len(targets))
	groupByRepoID := make(map[string]ScopeGroup, len(targets))
	groupByOwnerRepo := make(map[string]ScopeGroup, len(targets))
	for _, g := range targets {
		repoIDs = append(repoIDs, g.Preferred.ID)
		groupByRepoID[g.Preferred.ID] = g
		ownerRepoKey := strings.ToLower(g.Preferred.Owner + "/" + g.Preferred.Repo)
		if _, exists := groupByOwnerRepo[ownerRepoKey]; !exists {
			groupByOwnerRepo[ownerRepoKey] = g
		}
	}

	tctx, cancel := context.WithTimeout(ctx, hubFanoutTimeoutMs*time.Millisecond)
	defer cancel()

	var uidPtr *string
	if userID != "" {
		uidPtr = &userID
	}
	p := SearchChunksRequest{
		RepositoryIDs:  repoIDs,
		Query:          searchQuery,
		RawQuery:       rawQuery,
		ContentTypes:   contentTypes,
		GotchasOnly:    gotchasOnly,
		UserID:         uidPtr,
		IncludeContent: false,
	}
	rawHits, err := s.locateScopedSections(tctx, p, scopedLocatorCandidateLimit)
	if err != nil {
		return nil, err
	}
	if len(rawHits) == 0 {
		return nil, nil
	}

	queryTokens := extractAffinityTokens(rawQuery)
	// Precompute per-repo boost and edition label once per repo instead of per search hit.
	type repoHitMeta struct {
		boost        float64
		editionLabel string
	}
	hitMetaByRepoID := make(map[string]repoHitMeta, len(groupByRepoID))
	for id, grp := range groupByRepoID {
		lbl := ""
		if grp.Preferred.Edition != "" {
			lbl = deriveRepoEditionLabel(grp.Preferred.RepoRow)
		}
		hitMetaByRepoID[id] = repoHitMeta{
			boost:        computeRepoAffinityBoost(queryTokens, grp.Preferred),
			editionLabel: lbl,
		}
	}

	allHits := make([]FanoutLocatorHit, 0, len(rawHits))
	for _, h := range rawHits {
		repoID := h.RepositoryID
		owner := h.Owner
		repoName := h.Repo
		var edition string
		var boost float64

		var grp *ScopeGroup
		if g, ok := groupByRepoID[repoID]; ok {
			gCopy := g
			grp = &gCopy
		} else if owner != "" && repoName != "" {
			if g, ok := groupByOwnerRepo[strings.ToLower(owner+"/"+repoName)]; ok {
				gCopy := g
				grp = &gCopy
			}
		}
		if grp != nil {
			repoID = grp.Preferred.ID
			owner = grp.Preferred.Owner
			repoName = grp.Preferred.Repo
			edition = grp.Preferred.Edition
			if meta, ok := hitMetaByRepoID[grp.Preferred.ID]; ok {
				boost = meta.boost
				if meta.editionLabel != "" {
					h.EditionLabel = meta.editionLabel
				}
			}
		}

		h.Similarity = clampF(h.Similarity+boost, 0, 1)
		allHits = append(allHits, FanoutLocatorHit{
			LocatorHit:   h,
			RepositoryID: repoID,
			Owner:        owner,
			Repo:         repoName,
			Edition:      edition,
		})
	}

	sort.SliceStable(allHits, func(i, j int) bool {
		if allHits[i].Similarity != allHits[j].Similarity {
			return allHits[i].Similarity > allHits[j].Similarity
		}
		return allHits[i].Path < allHits[j].Path
	})

	return allHits, nil
}

func (s *readService) runHubSearch(ctx context.Context, userID, clientName string, args searchCallArgs) readResult {
	query := strings.TrimSpace(deref(args.Query))
	if query == "" {
		return readResult{Text: `Error: "query" is required and must be a non-empty string.`, IsError: true}
	}
	filter := deref(args.Filter)
	if filter == "" {
		filter = "all"
	}

	if filter == "gotchas" {
		limit := 5
		return s.runHubBreakingChanges(ctx, userID, clientName, breakingArgs{
			Query: args.Query, Limit: &limit, Detail: args.Detail, RepoRef: args.Repository,
		})
	}

	if filter == "concept" && deref(args.Repository) == "" {
		hits, gcMap, err := s.store.FindConceptAcrossBookshelf(ctx, userID, query, 30)
		if err != nil {
			return readResult{Text: "Error: failed to search concepts across bookshelf", IsError: true}
		}
		text := formatCrossRepoConceptSearch(query, hits, gcMap)
		return readResult{Text: text}
	}

	rawRepoArg := strings.TrimSpace(deref(args.Repository))
	var multiRepoFilter []string
	if rawRepoArg != "" {
		if strings.Contains(rawRepoArg, ",") {
			for _, part := range strings.Split(rawRepoArg, ",") {
				if p := strings.TrimSpace(part); p != "" {
					multiRepoFilter = append(multiRepoFilter, p)
				}
			}
		} else {
			resolved, err := s.store.ResolveBookshelfRepo(ctx, userID, rawRepoArg, deref(args.Edition))
			if err != nil || resolved == nil {
				return hubRefNotFoundError(rawRepoArg)
			}
			return s.runSearch(ctx, resolved, userID, clientName, args)
		}
	}

	fanoutCfg := searchKinds["docs"]
	if kcfg, ok := searchKinds[filter]; ok {
		fanoutCfg = kcfg
	}
	startTime := time.Now()
	repos, err := s.store.ListUserBookshelfRepos(ctx, userID)
	if err == nil {
		repos = excludeTranslatedBookshelfRepos(repos)
	}
	if err != nil && len(multiRepoFilter) == 0 {
		return hubEmptyBookshelfError()
	}

	targets := foldScopeRows(repos)
	if len(multiRepoFilter) > 0 {
		targets = s.resolveMultiRepoScopeGroups(ctx, userID, targets, multiRepoFilter)
		if len(targets) == 0 {
			return hubRefNotFoundError(rawRepoArg)
		}
	} else if len(targets) == 0 {
		return hubEmptyBookshelfError()
	}
	allHits, searchErr := s.executeScopedHubSearch(ctx, targets, userID, query, query, fanoutCfg.contentTypes)

	cfg := fanoutCfg
	if searchErr != nil {
		s.recordTelemetry(ctx, CallLogEntry{
			ToolName: "search", UserID: userID, ClientName: clientName,
			RepositoryID: targets[0].Preferred.ID, Dimension: cfg.dimension,
			Status: "BACKEND_ERROR", ResultCount: 0,
			ResponseTimeMs: time.Since(startTime).Milliseconds(),
			QuerySnippet:   NormalizeTelemetryQuery(query),
		})
		return readResult{
			Text:    fmt.Sprintf("Error searching OpenGits Hub for %q: %v", query, searchErr),
			IsError: true,
		}
	}

	var hubSymBlock string
	var hubSymCount int
	if filter == "all" {
		hubSymBlock, hubSymCount = s.resolveHubSymbolMatchesBlockWithHits(ctx, targets, query, allHits, 5)
	}

	if len(allHits) == 0 {
		if hubSymBlock != "" {
			s.recordTelemetry(ctx, CallLogEntry{
				ToolName: "search", UserID: userID, ClientName: clientName,
				RepositoryID: targets[0].Preferred.ID, Dimension: cfg.dimension,
				Status: "SUCCESS", ResultCount: hubSymCount,
				ResponseTimeMs: time.Since(startTime).Milliseconds(),
			})
			return readResult{Text: hubSymBlock}
		}
		text := fmt.Sprintf(`No relevant %s found across your OpenGits Hub for: "%s". Try search with different wording, or pass "repository" to scope into one tutorial.`, cfg.noun, query)
		return readResult{Text: text}
	}

	hintTexts := s.enrichHubConceptHints(ctx, allHits, query)
	fanoutHints := strings.Join(hintTexts, "\n")
	if fanoutHints != "" {
		fanoutHints = "\n" + fanoutHints
	}

	header := fmt.Sprintf(`%s for "%s" across your OpenGits Hub [Locator Mode]`, cfg.fanoutHeader, query)
	if len(multiRepoFilter) > 0 {
		header = fmt.Sprintf(`%s for "%s" across [%s] [Locator Mode]`, cfg.fanoutHeader, query, strings.Join(multiRepoFilter, ", "))
	}
	fanoutText := formatFanoutLocatorOutput(header, allHits) + fanoutHints
	if len(multiRepoFilter) >= 2 && len(targets) >= 2 {
		if patternBlock := s.buildCrossRepoPhysicalPatternBlock(ctx, targets, query, allHits); patternBlock != "" {
			if nl := strings.IndexByte(fanoutText, '\n'); nl > 0 {
				fanoutText = fanoutText[:nl+1] + "\n" + patternBlock + "\n" + fanoutText[nl+1:]
			} else {
				fanoutText = patternBlock + "\n\n" + fanoutText
			}
		}
	}
	if hubSymBlock != "" {
		fanoutText += "\n\n" + hubSymBlock
	}

	multiEditionCount := 0
	for _, g := range targets {
		if len(g.Rows) > 1 {
			multiEditionCount++
		}
	}
	editionHint := ""
	if multiEditionCount > 0 {
		editionHint = "\n\n(部分仓库存在多种转录讲法，已按你在读的讲法检索；可用 \"owner/repo@edition\" 形式的 repository 参数指定其他讲法，讲法 key 见 browse。)"
	}

	detail := deref(args.Detail)
	detailHint := ""
	if detail != "" && detail != "locator" {
		detailHint = fmt.Sprintf("\n\n(Hub-wide search always returns locator mode; pass \"repository\" to scope into one tutorial for %s content.)", detail)
	}

	outputText := fanoutText + editionHint + detailHint

	telemetryRepoID := targets[0].Preferred.ID
	if allHits[0].RepositoryID != "" {
		telemetryRepoID = allHits[0].RepositoryID
	}
	s.recordTelemetry(ctx, CallLogEntry{
		ToolName: "search", UserID: userID, ClientName: clientName,
		RepositoryID: telemetryRepoID, Dimension: cfg.dimension,
		Status: "SUCCESS", ResultCount: len(allHits),
		ResponseTimeMs: time.Since(startTime).Milliseconds(),
		ResponseTokens: EstimateTokens(outputText),
		QuerySnippet:   NormalizeTelemetryQuery(query),
	})

	return readResult{Text: outputText}
}

// enrichHubConceptHints looks up a concept-dependency hint for every repository among the hits, so
// no hit goes without its hint. Concurrency is bounded (hubFanoutConcurrency); each result lands in
// its own slot, which keeps the output in hit-rank order, and a repository whose lookup fails
// contributes an empty hint rather than blocking the others.
func (s *readService) enrichHubConceptHints(ctx context.Context, hits []FanoutLocatorHit, query string) []string {
	type hintTarget struct {
		repositoryID string
		scope        string
	}
	var targets []hintTarget
	seenHintRepos := make(map[string]bool)
	for _, h := range hits {
		if h.RepositoryID == "" || seenHintRepos[h.RepositoryID] {
			continue
		}
		seenHintRepos[h.RepositoryID] = true
		scope := h.Owner + "/" + h.Repo
		if h.Edition != "" {
			scope += "@" + h.Edition
		}
		targets = append(targets, hintTarget{repositoryID: h.RepositoryID, scope: scope})
	}
	if len(targets) == 0 {
		return nil
	}

	hints := make([]string, len(targets))
	sem := make(chan struct{}, hubFanoutConcurrency)
	var wg sync.WaitGroup
	for i, target := range targets {
		sem <- struct{}{}
		wg.Add(1)
		go func(idx int, t hintTarget) {
			defer wg.Done()
			defer func() { <-sem }()
			hints[idx] = s.injectConceptDependencyHintHub(ctx, t.repositoryID, query, t.scope)
		}(i, target)
	}
	wg.Wait()

	var hintTexts []string
	for _, hint := range hints {
		if hint != "" {
			hintTexts = append(hintTexts, hint)
		}
	}
	return hintTexts
}

func (s *readService) injectConceptDependencyHintHub(ctx context.Context, repositoryID, query, sourceScope string) string {
	concept := s.matchConceptNode(ctx, repositoryID, query)
	if concept == nil {
		return ""
	}
	memberIDs, _ := s.store.CanonicalMemberIDs(ctx, repositoryID, concept.ID)
	edges, _ := s.store.ConceptDependencyEdges(ctx, repositoryID, memberIDs)
	if len(edges) == 0 {
		return ""
	}
	seenSources := map[string]bool{}
	var deduped []EdgeRef
	for _, e := range edges {
		if seenSources[e.SourceID] {
			continue
		}
		seenSources[e.SourceID] = true
		deduped = append(deduped, e)
		if len(deduped) >= 3 {
			break
		}
	}
	if len(deduped) == 0 {
		return ""
	}
	var nodes []ConceptNodeLite
	if ids := edgeSourceIDs(deduped); len(ids) > 0 {
		nodes, _ = s.store.NodesByIDs(ctx, repositoryID, ids)
	}
	nodeByID := map[string]ConceptNodeLite{}
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}
	var b strings.Builder
	fmt.Fprintf(&b, "- 理解「%s」建议先掌握 [Source: %s]:\n", concept.ConceptName, sourceScope)
	for _, e := range deduped {
		node, ok := nodeByID[e.SourceID]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "  • %s (%s)", node.ConceptName, node.Category)
		if p := deref(node.DocumentPath); p != "" {
			b.WriteString(" — " + p)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func (s *readService) runHubBreakingChanges(ctx context.Context, userID, clientName string, args breakingArgs) readResult {
	rawRepoRef := strings.TrimSpace(deref(args.RepoRef))
	var multiRepoFilter []string
	if rawRepoRef != "" {
		if strings.Contains(rawRepoRef, ",") {
			for _, part := range strings.Split(rawRepoRef, ",") {
				if p := strings.TrimSpace(part); p != "" {
					multiRepoFilter = append(multiRepoFilter, p)
				}
			}
		} else {
			resolved, err := s.store.ResolveBookshelfRepo(ctx, userID, rawRepoRef, "")
			if err != nil || resolved == nil {
				return hubRefNotFoundError(rawRepoRef)
			}
			return s.runBreakingChanges(ctx, resolved, userID, clientName, args)
		}
	}

	query := strings.TrimSpace(deref(args.Query))
	if query == "" {
		return readResult{Text: `Error: "query" is required and must be a non-empty string.`, IsError: true}
	}

	repos, err := s.store.ListUserBookshelfRepos(ctx, userID)
	if err == nil {
		repos = excludeTranslatedBookshelfRepos(repos)
	}
	if err != nil && len(multiRepoFilter) == 0 {
		return hubEmptyBookshelfError()
	}

	groups := foldScopeRows(repos)
	if len(multiRepoFilter) > 0 {
		groups = s.resolveMultiRepoScopeGroups(ctx, userID, groups, multiRepoFilter)
		if len(groups) == 0 {
			return hubRefNotFoundError(rawRepoRef)
		}
	} else if len(groups) == 0 {
		return hubEmptyBookshelfError()
	}

	startTime := time.Now()
	allHits, searchErr := s.executeScopedHubSearchWithOpts(ctx, groups, userID, query, query, nil, true)
	if searchErr != nil {
		s.recordTelemetry(ctx, CallLogEntry{
			ToolName: "check_breaking_changes", UserID: userID, ClientName: clientName,
			RepositoryID: groups[0].Preferred.ID, Dimension: "documents",
			Status: "BACKEND_ERROR", ResultCount: 0,
			ResponseTimeMs: time.Since(startTime).Milliseconds(),
			QuerySnippet:   NormalizeTelemetryQuery(query),
		})
		return readResult{
			Text:    fmt.Sprintf("Error searching OpenGits Hub gotchas for %q: %v", query, searchErr),
			IsError: true,
		}
	}

	scopeLabel := "your OpenGits Hub"
	if len(multiRepoFilter) > 0 {
		scopeLabel = "[" + strings.Join(multiRepoFilter, ", ") + "]"
	}
	var outText string
	if len(allHits) == 0 {
		outText = formatGotchaNoResult(query, scopeLabel)
	} else {
		header := fmt.Sprintf(`Breaking Changes Locator for "%s" across %s [Locator Mode]`, query, scopeLabel)
		outText = formatFanoutLocatorOutput(header, allHits)
	}
	telRepoID := groups[0].Preferred.ID
	if len(allHits) > 0 && allHits[0].RepositoryID != "" {
		telRepoID = allHits[0].RepositoryID
	}
	s.recordTelemetry(ctx, CallLogEntry{
		ToolName: "check_breaking_changes", UserID: userID, ClientName: clientName,
		RepositoryID: telRepoID, Dimension: "documents",
		Status: telemetryStatus(len(allHits)), ResultCount: len(allHits),
		ResponseTimeMs: time.Since(startTime).Milliseconds(),
		ResponseTokens: EstimateTokens(outText),
		QuerySnippet:   NormalizeTelemetryQuery(query),
	})
	return readResult{
		Text: outText,
	}
}

func formatCrossRepoConceptSearch(query string, hits []CrossRepoConceptHit, gcMap map[string]GlobalConceptMeta) string {
	if len(hits) == 0 {
		return fmt.Sprintf(`🔍 跨仓概念检索 "%s"：书架内无匹配概念。可尝试 browse 查看可用教程，或用 search(filter='concept') 做全文检索。`, query)
	}

	grouped := make(map[string][]CrossRepoConceptHit)
	var ungrouped []CrossRepoConceptHit

	for _, h := range hits {
		if h.GlobalConceptID != nil && *h.GlobalConceptID != "" {
			grouped[*h.GlobalConceptID] = append(grouped[*h.GlobalConceptID], h)
		} else {
			ungrouped = append(ungrouped, h)
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "🔍 跨仓概念检索 \"%s\"（%d 命中 / %d 全局概念 / %d 单仓）\n\n", query, len(hits), len(grouped), len(ungrouped))

	if len(grouped) > 0 {
		b.WriteString("🌐 跨仓归并概念（同义，多仓讲解）：\n")
		for gcID, grpHits := range grouped {
			canonical := grpHits[0].ConceptName
			aliasNote := ""
			if gc, ok := gcMap[gcID]; ok {
				if gc.CanonicalName != "" {
					canonical = gc.CanonicalName
				}
				if len(gc.Aliases) > 0 {
					aliasNote = fmt.Sprintf("（别名: %s）", strings.Join(gc.Aliases, "、"))
				}
			}
			fmt.Fprintf(&b, "- **%s**%s — 覆盖 %d 仓:\n", canonical, aliasNote, len(grpHits))
			for _, h := range grpHits {
				fmt.Fprintf(&b, "  • %s/%s: %s", h.RepoOwner, h.RepoName, h.ConceptName)
				if h.Address != "" {
					fmt.Fprintf(&b, " [Address: %s]", h.Address)
				}
				b.WriteString("\n")
			}
		}
		b.WriteString("\n")
	}

	if len(ungrouped) > 0 {
		b.WriteString("📚 单仓概念（未跨仓归并，仅出现在一个仓或尚未对齐）：\n")
		for _, h := range ungrouped {
			fmt.Fprintf(&b, "- %s/%s: %s (%s)", h.RepoOwner, h.RepoName, h.ConceptName, h.Category)
			if h.Address != "" {
				fmt.Fprintf(&b, " [Address: %s]", h.Address)
			}
			b.WriteString("\n")
		}
	}

	b.WriteString("\n(对任一命中调用 read(concept=..., action=\"details\", repository=...) 深入，read(target=Address, repository=...) 精读原文)")
	return b.String()
}

func filterScopeGroupsByRefs(targets []ScopeGroup, refs []string) []ScopeGroup {
	if len(refs) == 0 {
		return targets
	}
	want := make(map[string]bool, len(refs))
	for _, raw := range refs {
		r := strings.ToLower(strings.TrimSpace(raw))
		if r != "" {
			want[r] = true
		}
	}
	var out []ScopeGroup
	for _, g := range targets {
		p := g.Preferred
		ownerRepo := strings.ToLower(p.Owner + "/" + p.Repo)
		withEd := ownerRepo
		if p.Edition != "" {
			withEd = ownerRepo + "@" + strings.ToLower(p.Edition)
		}
		if want[ownerRepo] || want[withEd] || want[strings.ToLower(p.Repo)] || want[strings.ToLower(p.ID)] {
			out = append(out, g)
		}
	}
	return out
}

// Rank Hub symbol candidate targets by scoped chunk hits, repo affinity, and cached symbol hints
// before bounding scan width so relevant late-sorted bookshelf repos are never truncated out.
func prioritizeHubSymbolTargets(targets []ScopeGroup, query string, chunkHits []FanoutLocatorHit) []ScopeGroup {
	if len(targets) <= 1 {
		return targets
	}
	queryTokens := extractAffinityTokens(query)
	chunkBoostByRepoID := make(map[string]float64, len(chunkHits))
	chunkBoostByOwnerRepo := make(map[string]float64, len(chunkHits))
	for _, h := range chunkHits {
		score := h.Similarity + 0.15
		if h.RepositoryID != "" && score > chunkBoostByRepoID[h.RepositoryID] {
			chunkBoostByRepoID[h.RepositoryID] = score
		}
		if h.Owner != "" && h.Repo != "" {
			key := strings.ToLower(h.Owner + "/" + h.Repo)
			if score > chunkBoostByOwnerRepo[key] {
				chunkBoostByOwnerRepo[key] = score
			}
		}
	}

	type scoredGroup struct {
		group ScopeGroup
		score float64
		stars int
	}
	scored := make([]scoredGroup, len(targets))
	opts := rsg.SearchSymbolsOptions{Query: query, Limit: 1}
	for i, g := range targets {
		row := g.Preferred
		s := chunkBoostByRepoID[row.ID]
		ownerRepoKey := strings.ToLower(row.Owner + "/" + row.Repo)
		if ob := chunkBoostByOwnerRepo[ownerRepoKey]; ob > s {
			s = ob
		}
		s += computeRepoAffinityBoost(queryTokens, row)
		if len(row.RepoProfile) > 0 {
			var profile map[string]json.RawMessage
			if json.Unmarshal(row.RepoProfile, &profile) == nil {
				if raw, ok := profile["codeClusters"]; ok && len(raw) > 0 {
					if matches := rsg.FallbackSearchClusters(raw, opts); len(matches) > 0 {
						s += 0.35
					}
				}
			}
		}
		scored[i] = scoredGroup{group: g, score: s, stars: row.StarCount}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].stars > scored[j].stars
	})
	ranked := make([]ScopeGroup, len(scored))
	for i, item := range scored {
		ranked[i] = item.group
	}
	return ranked
}

func (s *readService) resolveHubSymbolMatchesBlock(ctx context.Context, targets []ScopeGroup, query string, maxTotal int) (string, int) {
	return s.resolveHubSymbolMatchesBlockWithHits(ctx, targets, query, nil, maxTotal)
}

func (s *readService) resolveHubSymbolMatchesBlockWithHits(ctx context.Context, targets []ScopeGroup, query string, chunkHits []FanoutLocatorHit, maxTotal int) (string, int) {
	if strings.TrimSpace(query) == "" || len(targets) == 0 || maxTotal <= 0 {
		return "", 0
	}
	targets = prioritizeHubSymbolTargets(targets, query, chunkHits)
	type hubSymHit struct {
		repoRef string
		sym     *rsg.SymbolLookupDetail
	}
	var hits []hubSymHit
	opts := rsg.SearchSymbolsOptions{Query: query, Limit: 3}

	// Scan top prioritized targets first (bounded to 6 once relevance-ranked).
	limitTargets := minInt(6, len(targets))
	for i := 0; i < limitTargets; i++ {
		repo := targets[i].Preferred.RepoRow
		var found []*rsg.SymbolLookupDetail
		if artifact := s.loadRepoSemanticGraph(ctx, repo); artifact != nil {
			found = rsg.SearchSymbols(artifact, opts)
		}
		if len(found) == 0 && len(repo.RepoProfile) > 0 {
			var profile map[string]json.RawMessage
			if json.Unmarshal(repo.RepoProfile, &profile) == nil {
				if raw, ok := profile["codeClusters"]; ok && len(raw) > 0 {
					found = rsg.FallbackSearchClusters(raw, opts)
				}
			}
		}
		ref := repo.Owner + "/" + repo.Repo
		if repo.Edition != "" {
			ref += "@" + repo.Edition
		}
		for _, sym := range found {
			hits = append(hits, hubSymHit{repoRef: ref, sym: sym})
		}
	}
	if len(hits) == 0 {
		return "", 0
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].sym.PageRank != hits[j].sym.PageRank {
			return hits[i].sym.PageRank > hits[j].sym.PageRank
		}
		return hits[i].sym.Name < hits[j].sym.Name
	})
	if len(hits) > maxTotal {
		hits = hits[:maxTotal]
	}

	var b strings.Builder
	fmt.Fprintf(&b, "### 🔍 Matching AST Code Symbols Across Hub (%d) — drill down via `read_code`\n", len(hits))
	for _, h := range hits {
		kind := h.sym.Kind
		if kind == "" {
			kind = "symbol"
		}
		fmt.Fprintf(&b, "- [%s] `%s` (%s) in `%s`", h.repoRef, h.sym.Name, kind, h.sym.File)
		if h.sym.StartLine > 0 && h.sym.EndLine >= h.sym.StartLine {
			fmt.Fprintf(&b, " (L%d-L%d)", h.sym.StartLine, h.sym.EndLine)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n"), len(hits)
}

// buildCrossRepoPhysicalPatternBlock projects side-by-side AST anchors and hit gotchas per repository
// for multi-repo queries, leaving architectural trade-off synthesis to the calling LLM.
func (s *readService) buildCrossRepoPhysicalPatternBlock(
	ctx context.Context,
	targets []ScopeGroup,
	query string,
	allHits []FanoutLocatorHit,
) string {
	if len(targets) < 2 {
		return ""
	}
	hitGotchaByRepo := make(map[string]string)
	for _, h := range allHits {
		if h.RepositoryID == "" {
			continue
		}
		if _, ok := hitGotchaByRepo[h.RepositoryID]; ok {
			continue
		}
		if len(filterGotchaLocatorHits([]LocatorHit{h.LocatorHit})) > 0 {
			hitGotchaByRepo[h.RepositoryID] = strings.TrimSpace(h.Snippet)
		}
	}

	var b strings.Builder
	b.WriteString("### 🌐 Cross-Repo Physical Pattern Anchors (Side-by-Side Ground Truth)\n")
	written := 0
	for _, g := range targets {
		repo := g.Preferred.RepoRow
		sha := s.resolveRepoSha(ctx, repo)
		ref := repo.Owner + "/" + repo.Repo
		if len(sha) >= 7 {
			ref += "@" + sha[:7]
		}
		var symParts []string
		if artifact := s.loadRepoSemanticGraph(ctx, repo); artifact != nil {
			syms := rsg.SearchSymbols(artifact, rsg.SearchSymbolsOptions{Query: query, Limit: 3})
			if len(syms) == 0 {
				syms = rsg.SearchSymbols(artifact, rsg.SearchSymbolsOptions{Query: "", Limit: 3})
			}
			for _, sym := range syms {
				symParts = append(symParts, fmt.Sprintf("`%s` (%s, `%s`)", sym.Name, sym.Kind, sym.File))
			}
		}
		gotcha := hitGotchaByRepo[repo.ID]
		if len(symParts) == 0 && gotcha == "" {
			continue
		}
		fmt.Fprintf(&b, "- **%s**", ref)
		if len(symParts) > 0 {
			fmt.Fprintf(&b, " · Key AST Anchors: %s", strings.Join(symParts, "; "))
		}
		if gotcha != "" {
			if len([]rune(gotcha)) > 110 {
				gotcha = string([]rune(gotcha)[:110]) + "…"
			}
			fmt.Fprintf(&b, "\n  - ⚠️ Invariant: %s", gotcha)
		}
		b.WriteString("\n")
		written++
	}
	if written == 0 {
		return ""
	}
	return strings.TrimRight(b.String(), "\n")
}

// resolveMultiRepoScopeGroups filters bookshelf groups by explicit multi-repo refs and resolves
// any remaining refs via the public approved catalog fallback (SSOT for runHubSearch & runHubBreakingChanges).
func (s *readService) resolveMultiRepoScopeGroups(
	ctx context.Context,
	userID string,
	bookshelfGroups []ScopeGroup,
	multiRepoFilter []string,
) []ScopeGroup {
	matched := filterScopeGroupsByRefs(bookshelfGroups, multiRepoFilter)
	seenID := make(map[string]bool, len(matched))
	seenKey := make(map[string]bool, len(matched))
	for _, g := range matched {
		seenID[g.Preferred.ID] = true
		seenKey[strings.ToLower(g.Preferred.Owner+"/"+g.Preferred.Repo)] = true
	}
	for _, ref := range multiRepoFilter {
		baseRef, refEd := parseHubRef(ref)
		normRef := strings.ToLower(strings.TrimSpace(baseRef))
		if seenKey[normRef] {
			continue
		}
		if resolved, err := s.store.ResolveBookshelfRepo(ctx, userID, ref, refEd); err == nil && resolved != nil {
			if !seenID[resolved.Repository.ID] {
				seenID[resolved.Repository.ID] = true
				seenKey[strings.ToLower(resolved.Repository.Owner+"/"+resolved.Repository.Repo)] = true
				row := BookshelfRepoRow{RepoRow: resolved.Repository}
				matched = append(matched, ScopeGroup{Preferred: row, Rows: []BookshelfRepoRow{row}})
			}
		}
	}
	return matched
}
