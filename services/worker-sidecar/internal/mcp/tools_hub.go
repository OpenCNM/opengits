package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/platform/storeutil"
)

const (

	// Keep 10s per-repo fanout timeout so multi-stage queries are not prematurely aborted.
	hubFanoutConcurrency = 3
	hubFanoutTimeoutMs   = 10_000
	webDocPrefix         = "web-"

	hubOverviewFullMaxRepos       = 15
	hubOverviewCompactMaxRepos    = 80
	hubOverviewActiveSummaryLimit = 20
	hubListResourcesFullMaxRepos  = 25
	hubListResourcesMaxEntries    = 60
	hubCompactSummaryMaxRunes     = 100
	hubListTopicsLimit            = 5
	hubSkillCoverageTaxonomyTake  = 200
	thematicEditionPrefix         = "ed_fq_"
	thematicIntentMode            = "thematic_slice"
)

type ScopeGroup struct {
	Key       string
	Preferred BookshelfRepoRow
	Rows      []BookshelfRepoRow
}

func isThematicSliceEdition(edition string, repoProfile json.RawMessage) bool {
	return strings.HasPrefix(edition, thematicEditionPrefix) ||
		getProfileString(repoProfile, "intentMode", "") == thematicIntentMode
}

func scopeGroupKey(r BookshelfRepoRow) string {
	base := strings.ToLower(r.Owner) + "/" + strings.ToLower(r.Repo) + "@" + r.Branch
	// Preserve distinct keys for thematic slices so orthogonal custom topics stay independently searchable.
	if isThematicSliceEdition(r.Edition, r.RepoProfile) {
		return base + "#" + r.Edition
	}
	return base
}

func foldScopeRows(rows []BookshelfRepoRow) []ScopeGroup {
	buckets := make(map[string][]BookshelfRepoRow)
	var order []string
	for _, r := range rows {
		k := scopeGroupKey(r)
		if _, exists := buckets[k]; !exists {
			order = append(order, k)
		}
		buckets[k] = append(buckets[k], r)
	}

	groups := make([]ScopeGroup, 0, len(buckets))
	for _, k := range order {
		b := buckets[k]
		if len(b) == 1 {
			groups = append(groups, ScopeGroup{Key: k, Preferred: b[0], Rows: b})
			continue
		}
		sorted := make([]BookshelfRepoRow, len(b))
		copy(sorted, b)
		sort.SliceStable(sorted, func(i, j int) bool {
			ti, tj := sorted[i].LastReadAt, sorted[j].LastReadAt
			if !ti.Equal(tj) {
				return ti.After(tj)
			}
			ei, ej := sorted[i].Edition, sorted[j].Edition
			if (ei == "") != (ej == "") {
				return ei == ""
			}
			return ei < ej
		})
		groups = append(groups, ScopeGroup{Key: k, Preferred: sorted[0], Rows: sorted})
	}
	return groups
}

type chapterLite struct {
	Title   string
	Summary string
}

var (
	hubOverviewCache  = newTTLCache(60*time.Second, 256)
	hubManifestsCache = newTTLCache(60*time.Second, 256)
)

func hubOverviewKey(userID string) string  { return "hub-overview:" + userID }
func hubManifestsKey(userID string) string { return "hub-manifests:" + userID }

func (s *readService) runHubOverview(ctx context.Context, userID string) string {
	// The builder turns a failed lookup into an empty hub, so the shared load must not inherit the
	// first caller's cancellation: that would cache "0 tutorials" for every waiter.
	if v, err := hubOverviewCache.getOrLoad(hubOverviewKey(userID), func() (any, error) {
		loadCtx, cancel := detachedCacheCtx(ctx, 8*time.Second)
		defer cancel()
		return s.buildHubOverview(loadCtx, userID), nil
	}); err == nil {
		if text, ok := v.(string); ok {
			return text
		}
	}
	return s.buildHubOverview(ctx, userID)
}

func normalizeHubCategory(raw string) string {
	c := strings.TrimSpace(raw)
	if c == "" {
		return "General"
	}
	return c
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func excludeTranslatedBookshelfRepos(repos []BookshelfRepoRow) []BookshelfRepoRow {
	if len(repos) == 0 {
		return repos
	}
	filtered := make([]BookshelfRepoRow, 0, len(repos))
	for _, r := range repos {
		if storeutil.IsTranslatedRepoProfile(r.RepoProfile) {
			continue
		}
		filtered = append(filtered, r)
	}
	return filtered
}

func formatBookshelfRepoRef(r BookshelfRepoRow) string {
	ref := r.Owner + "/" + r.Repo
	if r.Edition != "" {
		ref += "@" + r.Edition
	}
	return ref
}

func formatEditionSuffix(r BookshelfRepoRow) string {
	if lbl := deriveRepoEditionLabel(r.RepoRow); lbl != "" {
		return " · " + lbl
	}
	if r.Edition != "" {
		return " · " + r.Edition
	}
	return ""
}

func (s *readService) hydrateBookshelfOutlines(ctx context.Context, repos []BookshelfRepoRow) {
	if s == nil || s.store == nil || len(repos) == 0 {
		return
	}
	missingIDs := make([]string, 0, len(repos))
	seen := make(map[string]bool, len(repos))
	for _, r := range repos {
		if r.ID == "" || seen[r.ID] || !isEmptyNavTreeJSON(r.NavTree) {
			continue
		}
		seen[r.ID] = true
		missingIDs = append(missingIDs, r.ID)
	}
	if len(missingIDs) == 0 {
		return
	}
	outlines, err := s.store.ListActiveOutlinesByRepoIDs(ctx, missingIDs)
	if err != nil || len(outlines) == 0 {
		return
	}
	for i := range repos {
		if !isEmptyNavTreeJSON(repos[i].NavTree) {
			continue
		}
		if info := outlines[repos[i].ID]; info != nil && !isEmptyNavTreeJSON(info.NavTree) {
			repos[i].NavTree = info.NavTree
		}
	}
}

func resolveBookshelfSummaryAndChapters(r BookshelfRepoRow) (preferredLang, focusSummary string, chapters []chapterLite) {
	chapters = extractTeachingChapters(r.NavTree)
	preferredLang = storeutil.ResolveProfileLanguage(r.RepoProfile, "")
	focusSummary = storeutil.ExtractRepositorySummaryWithOptions(r.RepoProfile, r.ReviewLlm, storeutil.SummaryProjectionOptions{
		Edition:       r.Edition,
		PreferredLang: preferredLang,
		ChapterTitles: extractTopicTitles(chapters, hubListTopicsLimit),
	})
	return preferredLang, focusSummary, chapters
}

func formatCompactRepoLine(r BookshelfRepoRow) string {
	isWeb := isWebDocRepo(r.Repo, r.RepoProfile)
	icon := "🐙"
	if isWeb {
		icon = "🌐"
	}
	displayName := resolveRepoDisplayName(r.Owner, r.Repo, r.RepoProfile)
	version := r.Branch
	if r.SemVerLabel != nil && *r.SemVerLabel != "" {
		version = *r.SemVerLabel
	}
	metaParts := make([]string, 0, 3)
	if lbl := deriveRepoEditionLabel(r.RepoRow); lbl != "" {
		metaParts = append(metaParts, lbl)
	}
	metaParts = append(metaParts, version)
	if ts := formatTechStack(r.RepoProfile); ts != "" {
		metaParts = append(metaParts, strings.TrimPrefix(ts, "Tech Stack: "))
	}
	repoRef := formatBookshelfRepoRef(r)
	_, summary, _ := resolveBookshelfSummaryAndChapters(r)
	if summary == "" {
		summary = getProfileString(r.RepoProfile, "description", "")
	}
	if summary == "" && len(r.BestUsedFor) > 0 && !isGenericBestUsedFor(r.BestUsedFor, displayName, r.Owner, r.Repo, isWeb) {
		summary = r.BestUsedFor[0]
	}
	if summary != "" {
		return fmt.Sprintf("- %s **%s** (`%s`) | %s | %s\n", icon, displayName, repoRef, strings.Join(metaParts, " | "), truncateRunes(summary, hubCompactSummaryMaxRunes))
	}
	return fmt.Sprintf("- %s **%s** (`%s`) | %s\n", icon, displayName, repoRef, strings.Join(metaParts, " | "))
}

func sortBookshelfByActivity(repos []BookshelfRepoRow) []BookshelfRepoRow {
	sorted := make([]BookshelfRepoRow, len(repos))
	copy(sorted, repos)
	sort.SliceStable(sorted, func(i, j int) bool {
		ti, tj := sorted[i].LastReadAt, sorted[j].LastReadAt
		if ti.IsZero() != tj.IsZero() {
			return !ti.IsZero()
		}
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		if !sorted[i].UpdatedAt.Equal(sorted[j].UpdatedAt) {
			return sorted[i].UpdatedAt.After(sorted[j].UpdatedAt)
		}
		return (sorted[i].Owner + "/" + sorted[i].Repo) < (sorted[j].Owner + "/" + sorted[j].Repo)
	})
	return sorted
}

func sortedCategoryEntries(repos []BookshelfRepoRow) (cats []string, byCat map[string][]BookshelfRepoRow) {
	byCat = make(map[string][]BookshelfRepoRow)
	for _, r := range repos {
		c := normalizeHubCategory(r.Category)
		byCat[c] = append(byCat[c], r)
	}
	cats = make([]string, 0, len(byCat))
	for c := range byCat {
		cats = append(cats, c)
	}
	sort.Strings(cats)
	return cats, byCat
}

func (s *readService) buildHubOverview(ctx context.Context, userID string) string {
	repos, err := s.store.ListUserBookshelfRepos(ctx, userID)
	if err == nil {
		repos = excludeTranslatedBookshelfRepos(repos)
	}
	if err != nil || len(repos) == 0 {
		return "# OpenGits Hub Capability Manifest Overview\n\nTotal Tutorials on Hub: 0\n\n"
	}
	s.hydrateBookshelfOutlines(ctx, repos)
	var b strings.Builder
	fmt.Fprintf(&b, "# OpenGits Hub Capability Manifest Overview\n\nTotal Tutorials on Hub: %d\n\n", len(repos))

	if len(repos) <= hubOverviewFullMaxRepos {
		for i, r := range repos {
			isWeb := isWebDocRepo(r.Repo, r.RepoProfile)
			icon := "🐙"
			sourceKind := "GitHub"
			if isWeb {
				icon = "🌐"
				sourceKind = "Web Docs"
			}
			displayName := resolveRepoDisplayName(r.Owner, r.Repo, r.RepoProfile)
			ingestMode := getProfileString(r.RepoProfile, "ingestMode", "hybrid")
			category := normalizeHubCategory(r.Category)
			version := r.Branch
			if r.SemVerLabel != nil && *r.SemVerLabel != "" {
				version = *r.SemVerLabel
			}
			sourceURL := resolveRepoSourceURL(r.Owner, r.Repo, r.RepoProfile, isWeb)
			lastSynced := r.UpdatedAt.Format("2006-01-02")
			repoRef := formatBookshelfRepoRef(r)
			editionSuffix := formatEditionSuffix(r)

			fmt.Fprintf(&b, "## %d. %s %s (%s | %s%s)\n", i+1, icon, displayName, sourceKind, ingestMode, editionSuffix)
			fmt.Fprintf(&b, "Repository Ref: `%s` | Category: %s | Version: %s\n", repoRef, category, version)
			fmt.Fprintf(&b, "Source: %s | Last Synced: %s\n", sourceURL, lastSynced)

			if ts := formatTechStack(r.RepoProfile); ts != "" {
				b.WriteString(ts + "\n")
			}
			preferredLang, focusSummary, chapters := resolveBookshelfSummaryAndChapters(r)
			b.WriteString("\n**Best Used For:**\n")
			bestUsed := projectBestUsedFor(r, displayName, isWeb, focusSummary, chapters, preferredLang)
			for _, pt := range bestUsed {
				fmt.Fprintf(&b, "- %s\n", pt)
			}
			fmt.Fprintf(&b, "\n**Teaching Chapters (%d chapters):**\n", len(chapters))
			for _, ch := range limitChapters(chapters, 8) {
				fmt.Fprintf(&b, "  - **%s**: %s\n", ch.Title, ch.Summary)
			}
			b.WriteString("\n---\n\n")
		}
		return b.String()
	}

	if len(repos) <= hubOverviewCompactMaxRepos {
		cats, byCat := sortedCategoryEntries(repos)
		for _, cat := range cats {
			list := byCat[cat]
			fmt.Fprintf(&b, "## %s (%d)\n", cat, len(list))
			for _, r := range list {
				b.WriteString(formatCompactRepoLine(r))
			}
			b.WriteString("\n")
		}
		b.WriteString(`(Compact mode: chapters omitted to stay within context budget. Pass repository="owner/repo" to browse or search(query=...) to drill down.)`)
		return b.String()
	}

	cats, byCat := sortedCategoryEntries(repos)
	b.WriteString("## Categories\n")
	for _, cat := range cats {
		fmt.Fprintf(&b, "- **%s**: %d tutorials\n", cat, len(byCat[cat]))
	}
	b.WriteString("\n## Recently Active Tutorials (Top 20)\n")
	active := sortBookshelfByActivity(repos)
	if len(active) > hubOverviewActiveSummaryLimit {
		active = active[:hubOverviewActiveSummaryLimit]
	}
	for _, r := range active {
		b.WriteString(formatCompactRepoLine(r))
	}
	fmt.Fprintf(&b, "\nYour Hub has %d tutorials. Use search(query=...) to find relevant tutorials and sections directly, or browse(category=..., query=...) to filter by domain.", len(repos))
	return b.String()
}

func (s *readService) buildHubManifests(ctx context.Context, userID string) []map[string]any {
	if v, err := hubManifestsCache.getOrLoad(hubManifestsKey(userID), func() (any, error) {
		loadCtx, cancel := detachedCacheCtx(ctx, 8*time.Second)
		defer cancel()
		return s.buildHubManifestsUncached(loadCtx, userID), nil
	}); err == nil {
		if ms, ok := v.([]map[string]any); ok {
			return ms
		}
	}
	return s.buildHubManifestsUncached(ctx, userID)
}

func (s *readService) buildHubManifestsUncached(ctx context.Context, userID string) []map[string]any {
	repos, err := s.store.ListUserBookshelfRepos(ctx, userID)
	if err == nil {
		repos = excludeTranslatedBookshelfRepos(repos)
	}
	if err != nil || len(repos) == 0 {
		return []map[string]any{}
	}
	s.hydrateBookshelfOutlines(ctx, repos)
	manifests := make([]map[string]any, 0, len(repos))
	for _, r := range repos {
		isWeb := isWebDocRepo(r.Repo, r.RepoProfile)
		displayName := resolveRepoDisplayName(r.Owner, r.Repo, r.RepoProfile)
		sourceURL := resolveRepoSourceURL(r.Owner, r.Repo, r.RepoProfile, isWeb)
		sourceType := "github"
		if isWeb {
			sourceType = "web"
		}
		version := r.Branch
		if r.SemVerLabel != nil && *r.SemVerLabel != "" {
			version = *r.SemVerLabel
		}
		category := r.Category
		if category == "" {
			category = "General"
		}
		lastSyncedAt := r.UpdatedAt.Format(time.RFC3339)
		preferredLang, focusSummary, chapters := resolveBookshelfSummaryAndChapters(r)
		bestUsed := projectBestUsedFor(r, displayName, isWeb, focusSummary, chapters, preferredLang)
		editionLabel := deriveRepoEditionLabel(r.RepoRow)
		identity := map[string]any{
			"id":           r.ID,
			"owner":        r.Owner,
			"repo":         r.Repo,
			"displayName":  displayName,
			"category":     category,
			"tags":         r.Tags,
			"version":      version,
			"verified":     r.IsVerified,
			"stars":        r.StarCount,
			"sourceType":   sourceType,
			"sourceUrl":    sourceURL,
			"lastSyncedAt": lastSyncedAt,
		}
		if r.Edition != "" {
			identity["edition"] = r.Edition
		}
		if editionLabel != "" {
			identity["editionLabel"] = editionLabel
		}
		manifest := map[string]any{
			"identity": identity,
			"teachingCapabilities": map[string]any{
				"chapters": limitChapters(chapters, 8),
			},
			"bestUsedFor": bestUsed,
			"mcpEndpoint": map[string]any{
				"url":            fmt.Sprintf("/api/mcp/%s/%s", r.Owner, r.Repo),
				"availableTools": NativeAllToolNames,
			},
		}
		manifests = append(manifests, manifest)
	}
	return manifests
}

func (s *readService) runHubListResources(ctx context.Context, userID string, category, query *string) readResult {
	repos, err := s.store.ListUserBookshelfRepos(ctx, userID)
	if err != nil {
		return readResult{Text: "Error: failed to fetch bookshelf", IsError: true}
	}
	repos = excludeTranslatedBookshelfRepos(repos)
	s.hydrateBookshelfOutlines(ctx, repos)

	var filtered []BookshelfRepoRow
	catFilter := strings.ToLower(deref(category))
	qFilter := strings.ToLower(deref(query))

	for _, r := range repos {
		if catFilter != "" {
			if !strings.Contains(strings.ToLower(r.Category), catFilter) {
				continue
			}
		}
		if qFilter != "" {
			displayName := strings.ToLower(resolveRepoDisplayName(r.Owner, r.Repo, r.RepoProfile))
			isWeb := isWebDocRepo(r.Repo, r.RepoProfile)
			preferredLang, focusSummary, chapters := resolveBookshelfSummaryAndChapters(r)
			matchName := strings.Contains(displayName, qFilter) ||
				strings.Contains(strings.ToLower(r.Owner+"/"+r.Repo), qFilter) ||
				strings.Contains(strings.ToLower(r.Edition), qFilter) ||
				strings.Contains(strings.ToLower(deriveRepoEditionLabel(r.RepoRow)), qFilter)
			matchDesc := strings.Contains(strings.ToLower(getProfileString(r.RepoProfile, "description", "")), qFilter) ||
				strings.Contains(strings.ToLower(focusSummary), qFilter)
			matchTopics := false
			for _, ch := range chapters {
				if strings.Contains(strings.ToLower(ch.Title), qFilter) || strings.Contains(strings.ToLower(ch.Summary), qFilter) {
					matchTopics = true
					break
				}
			}
			matchTags := false
			for _, t := range r.Tags {
				if strings.Contains(strings.ToLower(t), qFilter) {
					matchTags = true
					break
				}
			}
			matchBest := false
			bestUsed := r.BestUsedFor
			if isGenericBestUsedFor(bestUsed, displayName, r.Owner, r.Repo, isWeb) {
				if focusSummary != "" || len(chapters) > 0 {
					bestUsed = nil
				} else {
					bestUsed = defaultBestUsedForForLang(displayName, r.Owner, r.Repo, isWeb, preferredLang)
				}
			}
			for _, bu := range bestUsed {
				if strings.Contains(strings.ToLower(bu), qFilter) {
					matchBest = true
					break
				}
			}
			if !matchName && !matchDesc && !matchTopics && !matchTags && !matchBest {
				continue
			}
		}
		filtered = append(filtered, r)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "OpenGits Hub Bookshelf (%d tutorials found):\n\n", len(filtered))

	if len(filtered) > hubListResourcesFullMaxRepos {
		cats, byCat := sortedCategoryEntries(filtered)
		b.WriteString("Categories: ")
		catParts := make([]string, 0, len(cats))
		for _, cat := range cats {
			catParts = append(catParts, fmt.Sprintf("%s (%d)", cat, len(byCat[cat])))
		}
		b.WriteString(strings.Join(catParts, ", ") + "\n\n")

		ordered := sortBookshelfByActivity(filtered)
		shown := ordered
		if len(shown) > hubListResourcesMaxEntries {
			shown = shown[:hubListResourcesMaxEntries]
		}
		for _, r := range shown {
			b.WriteString(formatCompactRepoLine(r))
		}
		if len(filtered) > len(shown) {
			fmt.Fprintf(&b, "\n(Showing %d of %d tutorials. Filter with category=\"...\" or query=\"...\", or use search(query=...) to jump directly to relevant sections.)", len(shown), len(filtered))
		} else {
			b.WriteString("\n(Compact list mode. Pass repository=\"owner/repo\" to browse/read, or use search(query=...) to search across all tutorials.)")
		}
		return readResult{Text: b.String()}
	}

	for _, r := range filtered {
		isWeb := isWebDocRepo(r.Repo, r.RepoProfile)
		icon := "🐙"
		sourceKind := "GitHub"
		if isWeb {
			icon = "🌐"
			sourceKind = "Web Docs"
		}
		displayName := resolveRepoDisplayName(r.Owner, r.Repo, r.RepoProfile)
		category := r.Category
		if category == "" {
			category = "General"
		}
		sourceURL := resolveRepoSourceURL(r.Owner, r.Repo, r.RepoProfile, isWeb)
		lastSynced := r.UpdatedAt.Format("2006-01-02")

		fmt.Fprintf(&b, "### %s %s [%s%s]\n", icon, displayName, sourceKind, formatEditionSuffix(r))
		fmt.Fprintf(&b, "- Repository: `%s` | Ref: `%s` | Category: %s\n", r.ID, formatBookshelfRepoRef(r), category)
		fmt.Fprintf(&b, "- Source: %s | Last Synced: %s\n", sourceURL, lastSynced)
		if ts := formatTechStack(r.RepoProfile); ts != "" {
			b.WriteString("- " + ts + "\n")
		}
		preferredLang, focus, chapters := resolveBookshelfSummaryAndChapters(r)
		if focus != "" {
			fmt.Fprintf(&b, "- Focus: %s\n", focus)
		}
		topicTitles := extractTopicTitles(chapters, hubListTopicsLimit)
		if len(topicTitles) > 0 {
			fmt.Fprintf(&b, "- Topics: %s\n", strings.Join(topicTitles, " | "))
		}
		bestUsed := r.BestUsedFor
		hasContext := focus != "" || len(topicTitles) > 0
		// Suppress generic English/Chinese boilerplate once discriminative focus or topic headings exist.
		if isGenericBestUsedFor(bestUsed, displayName, r.Owner, r.Repo, isWeb) {
			if hasContext {
				bestUsed = nil
			} else {
				bestUsed = defaultBestUsedForForLang(displayName, r.Owner, r.Repo, isWeb, preferredLang)
			}
		}
		if len(bestUsed) > 0 {
			b.WriteString("- Best Used For:\n")
			for _, bu := range bestUsed {
				fmt.Fprintf(&b, "  * %s\n", bu)
			}
		}
		b.WriteString("\n")
	}
	return readResult{Text: b.String()}
}

func (s *readService) runHubRead(ctx context.Context, userID, clientName string, repoRef, edition, target, aspect string, quota UserQuota, isReadDocFacade bool) readResult {
	if repoRef == "" {
		return hubScopeRequiredError()
	}
	resolved, err := s.store.ResolveBookshelfRepo(ctx, userID, repoRef, edition)
	if err != nil || resolved == nil {
		return hubRefNotFoundError(repoRef)
	}
	if isReadDocFacade {
		return s.runOutline(ctx, resolved, userID, clientName, "")
	}
	return s.runRead(ctx, resolved, userID, clientName, target, aspect, quota)
}

func (s *readService) runHubOutline(ctx context.Context, userID, clientName string, repoRef, path string) readResult {
	if repoRef == "" {
		return hubScopeRequiredError()
	}
	resolved, err := s.store.ResolveBookshelfRepo(ctx, userID, repoRef, "")
	if err != nil || resolved == nil {
		return hubRefNotFoundError(repoRef)
	}
	return s.runOutline(ctx, resolved, userID, clientName, path)
}

func (s *readService) runHubOutlineConcepts(ctx context.Context, userID, clientName string, repoRef string) readResult {
	if repoRef == "" {
		return hubScopeRequiredError()
	}
	resolved, err := s.store.ResolveBookshelfRepo(ctx, userID, repoRef, "")
	if err != nil || resolved == nil {
		return hubRefNotFoundError(repoRef)
	}
	return s.runOutlineConcepts(ctx, resolved, userID, clientName)
}

func (s *readService) runHubExploreConcept(ctx context.Context, userID, clientName string, args exploreConceptArgs, repoRef string) readResult {
	action := deref(args.Action)
	if action == "" {
		action = "details"
	}

	if action == "coverage" {
		concept := deref(args.Concept)
		return s.runHubSkillCoverage(ctx, userID, concept)
	}

	if action == "recommend" {
		desc := deref(args.Concept)
		return s.runHubRecommend(ctx, userID, clientName, desc)
	}

	if strings.TrimSpace(repoRef) == "" && args.Concept != nil {
		scope, cleanConcept := concept.ParseScopedConcept(*args.Concept)
		if scope != "" {
			repoRef = scope
			args.Concept = &cleanConcept
		}
	}

	if repoRef == "" {
		return hubScopeRequiredError()
	}

	resolved, err := s.store.ResolveBookshelfRepo(ctx, userID, repoRef, "")
	if err != nil || resolved == nil {
		return hubRefNotFoundError(repoRef)
	}
	return s.runExploreConcept(ctx, resolved, userID, clientName, args)
}

type skillCovHit struct {
	repoRef      string
	canonicalRef string
	conceptName  string
	category     string
	address      string
	prereqCount  int
}

func formatSkillDepth(prereqCount int) string {
	if prereqCount > 0 {
		return fmt.Sprintf("%d 个前置概念", prereqCount)
	}
	return "入门级（无前置）"
}

func formatBookshelfRepoDisplayRef(r BookshelfRepoRow) string {
	ref := formatBookshelfRepoRef(r)
	if lbl := deriveRepoEditionLabel(r.RepoRow); lbl != "" {
		ref += " (" + lbl + ")"
	}
	return ref
}

func buildSkillCovHit(
	ctx context.Context,
	store ReadStore,
	r BookshelfRepoRow,
	nodeID, conceptName, category string,
	docPath, headingPath *string,
) skillCovHit {
	memberIDs, _ := store.CanonicalMemberIDs(ctx, r.ID, nodeID)
	edges, _ := store.ConceptDependencyEdges(ctx, r.ID, memberIDs)
	addr := ""
	if docPath != nil && headingPath != nil && *docPath != "" && *headingPath != "" {
		addr = buildCleanSectionAddress(*docPath, *headingPath)
	}
	return skillCovHit{
		repoRef:      formatBookshelfRepoDisplayRef(r),
		canonicalRef: strings.ToLower(formatBookshelfRepoRef(r)),
		conceptName:  conceptName,
		category:     category,
		address:      addr,
		prereqCount:  len(edges),
	}
}

func scoreTaxonomyMatch(n TaxonomyNode, kwLower, normKw string) int {
	nameLower := strings.ToLower(n.ConceptName)
	if nameLower == kwLower {
		return 3
	}
	if n.CanonicalName != nil && strings.ToLower(*n.CanonicalName) == kwLower {
		return 3
	}
	if n.CanonicalKey != nil {
		ckLower := strings.ToLower(*n.CanonicalKey)
		if ckLower == kwLower || (normKw != "" && ckLower == normKw) {
			return 3
		}
	}
	if strings.HasPrefix(nameLower, kwLower) || (n.CanonicalName != nil && strings.HasPrefix(strings.ToLower(*n.CanonicalName), kwLower)) {
		return 2
	}
	if strings.Contains(nameLower, kwLower) ||
		(n.CanonicalName != nil && strings.Contains(strings.ToLower(*n.CanonicalName), kwLower)) ||
		(n.CanonicalKey != nil && (strings.Contains(strings.ToLower(*n.CanonicalKey), kwLower) ||
			(normKw != "" && strings.Contains(strings.ToLower(*n.CanonicalKey), normKw)))) {
		return 1
	}
	return 0
}

func matchTaxonomyNode(nodes []TaxonomyNode, kw string) (TaxonomyNode, bool) {
	kwLower := strings.ToLower(strings.TrimSpace(kw))
	if kwLower == "" {
		return TaxonomyNode{}, false
	}
	normKw := normalizeHeadingKey(kwLower)
	bestScore := 0
	var best TaxonomyNode
	for _, n := range nodes {
		score := scoreTaxonomyMatch(n, kwLower, normKw)
		if score > bestScore {
			bestScore = score
			best = n
			if bestScore == 3 {
				return best, true
			}
		}
	}
	return best, bestScore > 0
}

func (s *readService) runHubSkillCoverage(ctx context.Context, userID, skill string) readResult {
	trimmed := strings.TrimSpace(skill)
	if trimmed == "" {
		return readResult{Text: `📊 技能覆盖：请指定要检索的技能或概念名称（例如 browse(view="coverage", query="React")）。`}
	}
	repos, err := s.store.ListUserBookshelfRepos(ctx, userID)
	if err == nil {
		repos = excludeTranslatedBookshelfRepos(repos)
	}
	if err != nil || len(repos) == 0 {
		return readResult{Text: fmt.Sprintf("📊 技能覆盖「%s」：书架内无教程覆盖该技能。可尝试 search(filter='concept') 查相关概念，或 browse 看可用教程。", trimmed)}
	}

	keywords := extractKeywords(trimmed)
	if len(keywords) < 2 {
		resolvedByRepo := resolveConceptsByRepoIDs(ctx, s.store, repos, trimmed)
		var hits []skillCovHit
		seenRefs := make(map[string]bool, len(repos))
		for _, r := range repos {
			node := resolvedByRepo[r.ID]
			if node == nil {
				continue
			}
			hit := buildSkillCovHit(ctx, s.store, r, node.ID, node.ConceptName, node.Category, node.DocumentPath, node.HeadingPath)
			if seenRefs[hit.canonicalRef] {
				continue
			}
			seenRefs[hit.canonicalRef] = true
			hits = append(hits, hit)
		}
		if len(hits) > 0 {
			sort.SliceStable(hits, func(i, j int) bool {
				return hits[i].prereqCount > hits[j].prereqCount
			})
			var b strings.Builder
			fmt.Fprintf(&b, "📊 技能覆盖「%s」（%d 仓覆盖）\n\n", trimmed, len(hits))
			for _, h := range hits {
				fmt.Fprintf(&b, "- %s: %s (%s) — 深度: %s", h.repoRef, h.conceptName, h.category, formatSkillDepth(h.prereqCount))
				if h.address != "" {
					fmt.Fprintf(&b, " [Address: %s]", h.address)
				}
				b.WriteString("\n")
			}
			b.WriteString("\n(对覆盖仓调用 read(concept=..., action=\"path\") 看完整前置链，read(target=Address, repository=...) 精读)")
			return readResult{Text: b.String()}
		}
	}

	return s.renderMultiKeywordSkillCoverage(ctx, trimmed, keywords, repos)
}

func (s *readService) renderMultiKeywordSkillCoverage(
	ctx context.Context,
	trimmed string,
	keywords []string,
	repos []BookshelfRepoRow,
) readResult {
	if len(keywords) == 0 {
		keywords = []string{strings.ToLower(trimmed)}
	}
	repoIDs := make([]string, len(repos))
	for i, r := range repos {
		repoIDs[i] = r.ID
	}
	taxByRepoID := loadTaxonomyByRepoIDs(ctx, s.store, repoIDs, hubSkillCoverageTaxonomyTake)

	type kwCoverage struct {
		keyword string
		hits    []skillCovHit
	}
	var covered []kwCoverage
	var gaps []string

	for _, kw := range keywords {
		seenRefs := make(map[string]bool)
		var kwHits []skillCovHit
		for _, r := range repos {
			node, ok := matchTaxonomyNode(taxByRepoID[r.ID], kw)
			if !ok {
				continue
			}
			hit := buildSkillCovHit(ctx, s.store, r, node.ID, node.ConceptName, node.Category, node.DocumentPath, node.HeadingPath)
			if seenRefs[hit.canonicalRef] {
				continue
			}
			seenRefs[hit.canonicalRef] = true
			kwHits = append(kwHits, hit)
		}
		if len(kwHits) == 0 {
			gaps = append(gaps, kw)
			continue
		}
		sort.SliceStable(kwHits, func(i, j int) bool {
			if kwHits[i].prereqCount != kwHits[j].prereqCount {
				return kwHits[i].prereqCount > kwHits[j].prereqCount
			}
			return kwHits[i].canonicalRef < kwHits[j].canonicalRef
		})
		covered = append(covered, kwCoverage{keyword: kw, hits: kwHits})
	}

	var b strings.Builder
	fmt.Fprintf(&b, "📊 技能覆盖矩阵「%s」（覆盖 %d/%d 项技能）\n\n", trimmed, len(covered), len(keywords))
	if len(covered) > 0 {
		fmt.Fprintf(&b, "### ✅ 已覆盖技能 (%d)\n", len(covered))
		for _, c := range covered {
			fmt.Fprintf(&b, "- **%s**（%d 仓覆盖）:\n", c.keyword, len(c.hits))
			for _, h := range c.hits {
				fmt.Fprintf(&b, "  • %s: %s (%s) — 深度: %s", h.repoRef, h.conceptName, h.category, formatSkillDepth(h.prereqCount))
				if h.address != "" {
					fmt.Fprintf(&b, " [Address: %s]", h.address)
				}
				b.WriteString("\n")
			}
		}
		b.WriteString("\n")
	}
	if len(gaps) > 0 {
		fmt.Fprintf(&b, "### ⚠️ 书架盲区 (%d)\n", len(gaps))
		for _, g := range gaps {
			fmt.Fprintf(&b, "- **%s**: 当前书架内无教程覆盖该技能。可尝试 `search(filter=\"concept\", query=%q)` 或 `browse` 查看可用教程。\n", g, g)
		}
		b.WriteString("\n")
	}
	b.WriteString(`(对覆盖仓调用 read(concept=..., action="path") 看完整前置链，read(target=Address, repository=...) 精读)`)
	return readResult{Text: b.String()}
}

func (s *readService) runHubRecommend(ctx context.Context, userID, clientName, description string) readResult {
	desc := strings.TrimSpace(description)
	if desc == "" {
		return readResult{
			Text:    `Error: pass a short project description as "concept" for recommendation (e.g. "Next.js 15 + Drizzle + auth 全栈项目").`,
			IsError: true,
		}
	}

	repos, err := s.store.ListUserBookshelfRepos(ctx, userID)
	if err == nil {
		repos = excludeTranslatedBookshelfRepos(repos)
	}
	if err != nil || len(repos) == 0 {
		return readResult{Text: fmt.Sprintf("🎓 教程推荐：书架内无教程覆盖项目描述「%s」中的概念。可尝试 browse 查看可用教程，或用更通用的技术词重试。", desc)}
	}

	keywords := extractKeywords(desc)
	if len(keywords) == 0 {
		return readResult{Text: fmt.Sprintf("🎓 教程推荐：书架内无教程覆盖项目描述「%s」中的概念。可尝试 browse 查看可用教程，或用更通用的技术词重试。", desc)}
	}

	type recScore struct {
		repoRef         string
		score           float64
		totalConcepts   int
		matchedConcepts []struct {
			name, category, address string
		}
	}

	repoIDs := make([]string, len(repos))
	for i, r := range repos {
		repoIDs[i] = r.ID
	}
	taxByRepoID := loadTaxonomyByRepoIDs(ctx, s.store, repoIDs, 100)

	var ranked []recScore
	for _, r := range repos {
		tax := taxByRepoID[r.ID]
		if len(tax) == 0 {
			continue
		}
		var matched []struct{ name, category, address string }
		seenName := map[string]bool{}
		for _, n := range tax {
			nLower := strings.ToLower(n.ConceptName)
			for _, kw := range keywords {
				if strings.Contains(nLower, kw) && !seenName[nLower] {
					seenName[nLower] = true
					matched = append(matched, struct{ name, category, address string }{
						name: n.ConceptName, category: n.Category,
					})
					break
				}
			}
		}
		if len(matched) == 0 {
			continue
		}
		score := float64(len(matched)) / float64(len(tax))
		ranked = append(ranked, recScore{
			repoRef: formatBookshelfRepoDisplayRef(r),
			score:   score, totalConcepts: len(tax),
			matchedConcepts: matched,
		})
	}

	if len(ranked) == 0 {
		return readResult{Text: fmt.Sprintf("🎓 教程推荐：书架内无教程覆盖项目描述「%s」中的概念。可尝试 browse 查看可用教程，或用更通用的技术词重试。", desc)}
	}

	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return len(ranked[i].matchedConcepts) > len(ranked[j].matchedConcepts)
	})
	if len(ranked) > 3 {
		ranked = ranked[:3]
	}

	var b strings.Builder
	fmt.Fprintf(&b, "🎓 教程推荐（按概念覆盖度排序，项目描述: %q）\n\n", desc)
	for i, r := range ranked {
		fmt.Fprintf(&b, "### %d. %s（覆盖分 %.0f%%，命中 %d/%d 概念）\n", i+1, r.repoRef, r.score*100, len(r.matchedConcepts), r.totalConcepts)
		b.WriteString("覆盖概念:\n")
		for _, m := range r.matchedConcepts[:minInt(12, len(r.matchedConcepts))] {
			fmt.Fprintf(&b, "- %s (%s)\n", m.name, m.category)
		}
		if len(r.matchedConcepts) > 12 {
			fmt.Fprintf(&b, "...（另有 %d 个）\n", len(r.matchedConcepts)-12)
		}
		b.WriteString("\n")
	}
	b.WriteString(`(对推荐教程调用 browse(view="course_map") 看结构，read(target=Address, repository=...) 精读覆盖概念)`)
	return readResult{Text: b.String()}
}

func extractKeywords(description string) []string {
	stopWords := map[string]bool{
		"the": true, "a": true, "an": true, "for": true, "and": true, "with": true,
		"using": true, "use": true, "to": true, "of": true, "in": true, "on": true,
		"我": true, "要": true, "想": true, "一个": true, "项目": true, "应用": true,
	}
	var out []string
	seen := map[string]bool{}
	rawTokens := queryTokenRE.FindAllString(strings.ToLower(description), -1)
	for _, tok := range rawTokens {
		t := strings.TrimSpace(tok)
		if len([]rune(t)) < 2 || stopWords[t] || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func isWebDocRepo(repo string, repoProfile json.RawMessage) bool {
	if strings.HasPrefix(repo, webDocPrefix) {
		return true
	}
	return getProfileString(repoProfile, "repoType", "") == "web-docs"
}

func resolveRepoDisplayName(owner, repo string, repoProfile json.RawMessage) string {
	if custom := getProfileString(repoProfile, "customDisplayName", ""); custom != "" {
		return custom
	}
	if strings.HasPrefix(repo, webDocPrefix) {
		name := strings.TrimPrefix(repo, webDocPrefix)
		name = strings.ReplaceAll(name, "-", " ")
		if len(name) > 0 {
			runes := []rune(name)
			runes[0] = []rune(strings.ToUpper(string(runes[0])))[0]
			return string(runes)
		}
		return name
	}
	return owner + "/" + repo
}

func resolveRepoSourceURL(owner, repo string, repoProfile json.RawMessage, isWeb bool) string {
	if orig := getProfileString(repoProfile, "originalUrl", ""); orig != "" {
		return orig
	}
	if isWeb {
		clean := strings.TrimPrefix(repo, webDocPrefix)
		return "https://" + clean
	}
	return "https://github.com/" + owner + "/" + repo
}

func loadTaxonomyByRepoIDs(ctx context.Context, store ReadStore, repoIDs []string, takePerRepo int) map[string][]TaxonomyNode {
	if batch, ok := store.(BatchTaxonomyLoader); ok {
		if res, err := batch.TaxonomyNodesByRepoIDs(ctx, repoIDs, takePerRepo); err == nil {
			return res
		}
	}
	out := make(map[string][]TaxonomyNode, len(repoIDs))
	for _, id := range repoIDs {
		tax, _ := store.TaxonomyNodes(ctx, id, takePerRepo)
		out[id] = tax
	}
	return out
}

func resolveConceptsByRepoIDs(ctx context.Context, store ReadStore, repos []BookshelfRepoRow, concept string) map[string]*ConceptRichNode {
	if batch, ok := store.(BatchConceptResolver); ok {
		repoIDs := make([]string, len(repos))
		for i, r := range repos {
			repoIDs[i] = r.ID
		}
		if res, err := batch.ResolveConceptNodesByRepoIDs(ctx, repoIDs, concept); err == nil {
			return res
		}
	}
	out := make(map[string]*ConceptRichNode, len(repos))
	for _, r := range repos {
		if node, err := store.ResolveConceptNode(ctx, r.ID, concept); err == nil && node != nil {
			out[r.ID] = node
		}
	}
	return out
}

func formatTechStack(repoProfile json.RawMessage) string {
	if len(repoProfile) == 0 {
		return ""
	}
	p := parseRepoProfileBytes(repoProfile)
	langs := strings.Join(p.CodebaseProfile.PrimaryLanguages, ", ")
	if langs == "" {
		return ""
	}
	fw := "No framework"
	if p.CodebaseProfile.Framework != nil && *p.CodebaseProfile.Framework != "" {
		fw = *p.CodebaseProfile.Framework
	}
	return fmt.Sprintf("Tech Stack: %s (%s)", langs, fw)
}

func isZhLanguage(lang string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "zh")
}

type bestUsedForTemplateSpec struct {
	pattern string
	argKind string
	isZh    bool
	isWeb   bool
}

var bestUsedForTemplates = []bestUsedForTemplateSpec{
	{pattern: "Consult official %s API reference, configuration, and guides", argKind: "display", isWeb: true},
	{pattern: "Verify accurate usage patterns and official best practices for %s", argKind: "display", isWeb: true},
	{pattern: "Search documentation and tutorials for %s", argKind: "display", isWeb: true},
	{pattern: "Learn %s architectural patterns and concepts", argKind: "ownerRepo"},
	{pattern: "Reference code examples and API usage for %s", argKind: "repo"},
	{pattern: "Understand project structure and key features", argKind: "none"},
	{pattern: "查阅 %s 官方 API 参考、配置说明与开发指南", argKind: "display", isZh: true, isWeb: true},
	{pattern: "核对 %s 的标准用法与官方最佳实践", argKind: "display", isZh: true, isWeb: true},
	{pattern: "检索 %s 相关官方文档与教程章节", argKind: "display", isZh: true, isWeb: true},
	{pattern: "学习 %s 的核心架构设计与基本概念", argKind: "ownerRepo", isZh: true},
	{pattern: "参考 %s 的代码示例与 API 使用方法", argKind: "repo", isZh: true},
	{pattern: "了解 %s 的模块结构与项目配置", argKind: "ownerRepo", isZh: true},
}

func defaultBestUsedFor(displayName, owner, repo string, isWeb bool) []string {
	return defaultBestUsedForForLang(displayName, owner, repo, isWeb, "")
}

func defaultBestUsedForForLang(displayName, owner, repo string, isWeb bool, preferredLang string) []string {
	isZh := isZhLanguage(preferredLang)
	out := make([]string, 0, 3)
	for _, spec := range bestUsedForTemplates {
		if spec.isWeb != isWeb || spec.isZh != isZh {
			continue
		}
		switch spec.argKind {
		case "display":
			out = append(out, fmt.Sprintf(spec.pattern, displayName))
		case "ownerRepo":
			out = append(out, fmt.Sprintf(spec.pattern, owner+"/"+repo))
		case "repo":
			out = append(out, fmt.Sprintf(spec.pattern, repo))
		default:
			out = append(out, spec.pattern)
		}
	}
	return out
}

func projectBestUsedFor(r BookshelfRepoRow, displayName string, isWeb bool, focusSummary string, chapters []chapterLite, preferredLang string) []string {
	if len(r.BestUsedFor) > 0 && !isGenericBestUsedFor(r.BestUsedFor, displayName, r.Owner, r.Repo, isWeb) {
		return r.BestUsedFor
	}
	var projected []string
	if focusSummary != "" {
		projected = append(projected, truncateRunes(focusSummary, 140))
	}
	titles := extractTopicTitles(chapters, 4)
	if len(titles) > 0 && focusSummary != strings.Join(titles, " → ") {
		if isZhLanguage(preferredLang) {
			projected = append(projected, "核心章节涵盖："+strings.Join(titles, "、"))
		} else {
			projected = append(projected, "Covers key topics: "+strings.Join(titles, ", "))
		}
	}
	for _, ch := range chapters {
		if len(projected) >= 3 {
			break
		}
		if s := strings.TrimSpace(ch.Summary); s != "" && s != focusSummary {
			projected = append(projected, ch.Title+": "+truncateRunes(s, 90))
		}
	}
	if len(projected) > 0 {
		return projected
	}
	return defaultBestUsedForForLang(displayName, r.Owner, r.Repo, isWeb, preferredLang)
}

func extractTeachingChapters(navTree json.RawMessage) []chapterLite {
	if isEmptyNavTreeJSON(navTree) {
		return nil
	}
	type navNodeRaw struct {
		Type     string       `json:"type"`
		Kind     string       `json:"kind"`
		Title    string       `json:"title"`
		Summary  string       `json:"summary"`
		Children []navNodeRaw `json:"children"`
	}
	var nodes []navNodeRaw
	if err := json.Unmarshal(navTree, &nodes); err != nil {
		return nil
	}
	var chapters []chapterLite
	var walk func(ns []navNodeRaw)
	walk = func(ns []navNodeRaw) {
		for _, n := range ns {
			switch n.Kind {
			case "part":
				if len(n.Children) > 0 {
					walk(n.Children)
				}
			case "chapter":
				if n.Title != "" {
					chapters = append(chapters, chapterLite{Title: n.Title, Summary: n.Summary})
				}
			default:
				if n.Title != "" {
					chapters = append(chapters, chapterLite{Title: n.Title, Summary: n.Summary})
				}
				for _, c := range n.Children {
					if c.Title != "" {
						chapters = append(chapters, chapterLite{Title: c.Title, Summary: c.Summary})
					}
				}
			}
		}
	}
	walk(nodes)
	return chapters
}

func extractTopicTitles(chapters []chapterLite, limit int) []string {
	var titles []string
	for _, ch := range chapters {
		if t := strings.TrimSpace(ch.Title); t != "" {
			titles = append(titles, t)
			if limit > 0 && len(titles) >= limit {
				break
			}
		}
	}
	return titles
}

func matchesTemplatePattern(itemLower, patternLower string) bool {
	prefix, suffix, hasPlaceholder := strings.Cut(patternLower, "%s")
	if !hasPlaceholder {
		return itemLower == patternLower
	}
	return strings.HasPrefix(itemLower, prefix) &&
		strings.HasSuffix(itemLower, suffix) &&
		len(itemLower) >= len(prefix)+len(suffix)
}

func isBoilerplateBestUsedForItem(item string) bool {
	trimmed := strings.TrimSpace(item)
	if trimmed == "" {
		return true
	}
	lower := strings.ToLower(trimmed)
	for _, spec := range bestUsedForTemplates {
		if matchesTemplatePattern(lower, strings.ToLower(spec.pattern)) {
			return true
		}
	}
	return false
}

func isGenericBestUsedFor(items []string, _, _, _ string, _ bool) bool {
	if len(items) == 0 {
		return true
	}
	for _, it := range items {
		if !isBoilerplateBestUsedForItem(it) {
			return false
		}
	}
	return true
}

func limitChapters(chs []chapterLite, n int) []chapterLite {
	if len(chs) <= n {
		return chs
	}
	return chs[:n]
}

func getProfileString(profile json.RawMessage, key, fallback string) string {
	if len(profile) == 0 {
		return fallback
	}
	if v, known := parseRepoProfileBytes(profile).StringField(key); known {
		if v != "" {
			return v
		}
		return fallback
	}
	var m map[string]any
	if err := json.Unmarshal(profile, &m); err != nil {
		return fallback
	}
	if v, ok := m[key].(string); ok && v != "" {
		return v
	}
	return fallback
}
