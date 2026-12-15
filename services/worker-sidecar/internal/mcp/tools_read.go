package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opengits/worker-sidecar/internal/platform/contracts"
	"github.com/opengits/worker-sidecar/internal/rsg"
	"golang.org/x/sync/singleflight"
)

const mcpDocFullMaxChars = 16000

func capFullDocText(text string) string {
	if utf8.RuneCountInString(text) <= mcpDocFullMaxChars {
		return text
	}
	runes := []rune(text)
	cut := mcpDocFullMaxChars
	// Prefer breaking at a paragraph or newline boundary within the last 12% of the budget so markdown/headings stay intact.
	minCut := mcpDocFullMaxChars * 88 / 100
	window := string(runes[:cut])
	if idx := strings.LastIndex(window, "\n\n"); idx > 0 && utf8.RuneCountInString(window[:idx]) >= minCut {
		window = window[:idx]
	} else if idx := strings.LastIndex(window, "\n"); idx > 0 && utf8.RuneCountInString(window[:idx]) >= minCut {
		window = window[:idx]
	}
	// Close any unclosed code fence so truncated markdown remains syntactically well-formed for Agents.
	if hasUnclosedFence(window) {
		window = strings.TrimRight(window, "\n") + "\n```"
	}
	return window + "\n\n---\n\n... [Truncated for context limit. Use browse for the table of contents, or pass target with an Address (path#heading) to read a specific section.]"
}

func hasUnclosedFence(md string) bool {
	inFence := false
	for _, line := range strings.Split(md, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
		}
	}
	return inFence
}

const readMissingTargetMsg = `Error: "target" is required. Pass a document path (e.g. "README.md") or section address (e.g. "README.md#Usage"). Use browse to see available documents.`

func readDocNotFoundMsg(docPath, owner, repo string) string {
	return fmt.Sprintf("Error: Document %q not found in %s/%s. Call browse to view valid document paths.", docPath, owner, repo)
}

func readNoContentMsg(docPath string) string {
	return fmt.Sprintf("Error: Document %q has no readable content.", docPath)
}

const tokenTruncateSuffix = DefaultTruncateSuffix

func estimateTokens(text string) int {
	return EstimateTokens(text)
}

func truncateToTokenBudget(text string, maxTokens int) string {
	return TruncateWithSuffix(text, maxTokens, tokenTruncateSuffix)
}

const (
	maxNeighborShow  = 12
	maxCoLocatedShow = 4
	coLocatedWeight  = 0.5
)

type neighborItem struct {
	conceptID     string
	conceptName   string
	canonicalKey  *string
	canonicalName string
	category      string
	docPath       string
	address       string
	relationType  string
	direction     string
	weight        float64
	source        string
}

func neighborRelationTag(relationType, direction string) string {
	switch relationType {
	case "prerequisite":
		if direction == "outgoing" {
			return "⇢[后学]"
		}
		return "⇠[前置]"
	case "successor":
		if direction == "outgoing" {
			return "⇢[后继]"
		}
		return "⇠[先学]"
	case "part_of":
		if direction == "outgoing" {
			return "⇢[含部分]"
		}
		return "⇠[组成部分]"
	case "co_located":
		return "⇋[同篇]"
	default:
		return "⇋[相关]"
	}
}

func sourceScore(src string) int {
	switch src {
	case "code_dep":
		return 3
	case "curriculum_order", "manual":
		return 2
	case "cooccurrence":
		return 0
	default:
		return 1
	}
}

func (s *readService) buildGraphPositionText(ctx context.Context, repositoryID, documentID, headingPath string) string {
	compute := func(loadCtx context.Context) (string, error) {
		concept, err := s.store.FindConceptForDoc(loadCtx, repositoryID, documentID, &headingPath)
		if err != nil {
			return "", err
		}
		if concept == nil {
			return "", nil
		}
		// buildGraphPositionText only renders up to 4 neighbors and already knows documentID,
		// so skip GetConceptDocumentID and skip CoLocatedNodes whenever >= 4 edge neighbors exist.
		neighbors, err := s.conceptNeighbors(loadCtx, repositoryID, concept.ID, documentID, 4)
		if err != nil {
			return "", err
		}
		if len(neighbors) == 0 {
			return "", nil
		}
		var tagged []string
		for i, n := range neighbors {
			if i >= 4 {
				break
			}
			tagged = append(tagged, neighborRelationTag(n.relationType, n.direction)+n.conceptName)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "🧭 图位置 (Graph Position): 本节属于「%s」(%s)\n", concept.ConceptName, concept.Category)
		b.WriteString("- 直接邻居: ")
		b.WriteString(strings.Join(tagged, "、"))
		b.WriteString(" (⇠=我依赖它 ⇢=它依赖我 ⇋=无向关联)")
		b.WriteString("\n\n")
		return b.String(), nil
	}

	if s.graphPosCache == nil {
		text, _ := compute(ctx)
		return text
	}
	cacheKey := joinCacheKey("graph-pos", repositoryID, documentID, headingPath)
	v, err := s.graphPosCache.getOrLoad(cacheKey, func() (any, error) {
		loadCtx, cancel := detachedCacheCtx(ctx, 10*time.Second)
		defer cancel()
		// A failed lookup is returned as an error so it is retried instead of being cached as "no position".
		text, err := compute(loadCtx)
		if err != nil {
			return nil, err
		}
		return text, nil
	})
	if err != nil {
		return ""
	}
	text, _ := v.(string)
	return text
}

func (s *readService) getConceptNeighbors(ctx context.Context, repositoryID, conceptID string) []neighborItem {
	return s.getConceptNeighborsLimited(ctx, repositoryID, conceptID, "", 0)
}

// getConceptNeighborsLimited is conceptNeighbors for callers that only render whatever is available.
func (s *readService) getConceptNeighborsLimited(ctx context.Context, repositoryID, conceptID, knownDocID string, maxTotal int) []neighborItem {
	neighbors, _ := s.conceptNeighbors(ctx, repositoryID, conceptID, knownDocID, maxTotal)
	return neighbors
}

// conceptNeighbors surfaces store errors so a caller that caches the result never stores a failed lookup
// as "no neighbors".
func (s *readService) conceptNeighbors(ctx context.Context, repositoryID, conceptID, knownDocID string, maxTotal int) ([]neighborItem, error) {
	memberIDs, err := s.store.CanonicalMemberIDs(ctx, repositoryID, conceptID)
	if err != nil {
		return nil, err
	}
	memberSet := make(map[string]bool, len(memberIDs))
	for _, id := range memberIDs {
		memberSet[id] = true
	}

	edges, err := s.store.EdgesTouching(ctx, repositoryID, memberIDs)
	if err != nil {
		return nil, err
	}

	type rel struct {
		direction string
		typ       string
		source    string
		weight    float64
	}
	byID := map[string][]rel{}
	for _, e := range edges {
		sourceIn := memberSet[e.SourceID]
		targetIn := memberSet[e.TargetID]
		switch {
		case sourceIn && targetIn:
			continue
		case targetIn:
			byID[e.SourceID] = append(byID[e.SourceID], rel{"incoming", e.Type, e.Source, e.Weight})
		case sourceIn:
			byID[e.TargetID] = append(byID[e.TargetID], rel{"outgoing", e.Type, e.Source, e.Weight})
		}
	}

	var neighborIDs []string
	for id := range byID {
		neighborIDs = append(neighborIDs, id)
	}
	if len(neighborIDs) == 0 {
		return nil, nil
	}

	nodes, err := s.store.NodesByIDs(ctx, repositoryID, neighborIDs)
	if err != nil {
		return nil, err
	}
	nodeByID := make(map[string]ConceptNodeLite, len(nodes))
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}

	var edgeNeighbors []neighborItem
	for _, id := range neighborIDs {
		node, ok := nodeByID[id]
		if !ok {
			continue
		}
		rels := byID[id]
		if len(rels) == 0 {
			continue
		}

		best := rels[0]
		for _, r := range rels[1:] {
			if r.weight > best.weight {
				best = r
			}
		}
		item := neighborItem{
			conceptID: id, conceptName: node.ConceptName, canonicalKey: node.CanonicalKey,
			canonicalName: deref(node.CanonicalName),
			category:      node.Category, docPath: deref(node.DocumentPath),
			relationType: best.typ, direction: best.direction, weight: best.weight, source: best.source,
		}
		if item.docPath != "" && deref(node.HeadingPath) != "" {
			item.address = buildCleanSectionAddress(item.docPath, deref(node.HeadingPath))
		}
		edgeNeighbors = append(edgeNeighbors, item)
	}

	// Pre-sort by conceptID before comparator sorting because Go map iteration order is non-deterministic.
	sort.Slice(edgeNeighbors, func(i, j int) bool {
		si, sj := sourceScore(edgeNeighbors[i].source), sourceScore(edgeNeighbors[j].source)
		if si != sj {
			return si > sj
		}
		if edgeNeighbors[i].weight != edgeNeighbors[j].weight {
			return edgeNeighbors[i].weight > edgeNeighbors[j].weight
		}
		return edgeNeighbors[i].conceptID < edgeNeighbors[j].conceptID
	})

	var deduped []neighborItem
	seenKeys := map[string]bool{}
	for _, n := range edgeNeighbors {
		if n.canonicalKey == nil {
			deduped = append(deduped, n)
			continue
		}
		if seenKeys[*n.canonicalKey] {
			continue
		}
		seenKeys[*n.canonicalKey] = true
		deduped = append(deduped, n)
	}
	if len(deduped) > maxNeighborShow {
		deduped = deduped[:maxNeighborShow]
	}

	if maxTotal > 0 && len(deduped) >= maxTotal {
		return deduped[:maxTotal], nil
	}

	var coLocated []neighborItem
	docIDVal := knownDocID
	if docIDVal == "" {
		docID, err := s.store.GetConceptDocumentID(ctx, repositoryID, conceptID)
		if err != nil {
			return nil, err
		}
		if docID != nil {
			docIDVal = *docID
		}
	}
	if docIDVal != "" {
		var excludeIDs []string
		excludeIDs = append(excludeIDs, memberIDs...)
		for _, n := range deduped {
			excludeIDs = append(excludeIDs, n.conceptID)
		}
		nodes, err := s.store.CoLocatedNodes(ctx, repositoryID, docIDVal, excludeIDs, maxCoLocatedShow*3)
		if err != nil {
			return nil, err
		}
		shownKeys := map[string]bool{}
		for _, n := range deduped {
			if n.canonicalKey != nil {
				shownKeys[*n.canonicalKey] = true
			}
		}
		for _, node := range nodes {
			if node.CanonicalKey != nil && shownKeys[*node.CanonicalKey] {
				continue
			}
			clItem := neighborItem{
				conceptID: node.ID, conceptName: node.ConceptName, canonicalKey: node.CanonicalKey,
				canonicalName: deref(node.CanonicalName),
				category:      node.Category, docPath: deref(node.DocumentPath),
				relationType: "co_located", direction: "undirected", weight: coLocatedWeight, source: "cooccurrence",
			}
			if clItem.docPath != "" && deref(node.HeadingPath) != "" {
				clItem.address = buildCleanSectionAddress(clItem.docPath, deref(node.HeadingPath))
			}
			coLocated = append(coLocated, clItem)
			if len(coLocated) >= maxCoLocatedShow {
				break
			}
		}
	}
	return append(deduped, coLocated...), nil
}

type readService struct {
	store            ReadStore
	policyCache      *ttlCache
	workerSidecarURL string
	internalToken    string
	graphLoadSF      singleflight.Group
	latestGraphCache *ttlCache
	graphPosCache    *ttlCache
	graphBackfiller  func(ctx context.Context, owner, repo, sha string) *rsg.SemanticGraphArtifact
}

func newReadService(store ReadStore) *readService {
	return &readService{
		store:            store,
		policyCache:      newTTLCache(60*time.Second, 16),
		latestGraphCache: newTTLCache(2*time.Minute, 64),
		graphPosCache:    newTTLCache(60*time.Second, 512),
	}
}

func newReadServiceWithConfig(store ReadStore, cfg Config) *readService {
	rs := newReadService(store)
	rs.workerSidecarURL = strings.TrimRight(strings.TrimSpace(cfg.WorkerSidecarURL), "/")
	rs.internalToken = cfg.InternalToken
	return rs
}

func (s *readService) toolEnabled(ctx context.Context, toolName string, quota UserQuota) bool {
	policies := s.policyMap(ctx)
	policy, ok := policies[toolName]
	if !ok {
		return true
	}
	if !policy.IsEnabled {
		return false
	}
	return meetsTierRequirement(quota.Effective().Tier, policy.TierRequirement)
}

func (s *readService) readPolicyTokenBudget(ctx context.Context, toolName string) int {
	policies := s.policyMap(ctx)
	if policy, ok := policies[toolName]; ok {
		return policy.TokenBudget
	}
	return 0
}

func (s *readService) policyMap(ctx context.Context) map[string]ToolPolicy {
	v, err := s.policyCache.getOrLoad("global", func() (any, error) {
		// Detached: the policy map is shared by every caller, so one caller's disconnect must not
		// turn the load into an empty map for all of them.
		loadCtx, cancel := detachedCacheCtx(ctx, 5*time.Second)
		defer cancel()
		return s.store.ToolPolicyMap(loadCtx)
	})
	if err != nil {
		return nil
	}
	policies, _ := v.(map[string]ToolPolicy)
	return policies
}

func meetsTierRequirement(userTier, requiredTier string) bool {
	req, ok := contracts.TierLimits[requiredTier]
	if !ok {
		return true
	}
	user, ok := contracts.TierLimits[userTier]
	if !ok {
		user = contracts.TierLimits[contracts.DefaultTier]
	}
	return user.Rank >= req.Rank
}

// ResourceLink maps to MCP 2025-06-18 PR #603 type="resource_link" content items.
type ResourceLink struct {
	URI         string
	Name        string
	Description string
	MimeType    string
}

type readResult struct {
	Text          string
	IsError       bool
	ResourceLinks []ResourceLink
}

func (s *readService) runRead(ctx context.Context, resolved *ResolvedRepo, userID, clientName, target, aspect string, quota UserQuota) readResult {
	startTime := time.Now()
	repo := resolved.Repository

	rawTarget := trimSpace(target)
	if rawTarget == "" {
		return readResult{Text: readMissingTargetMsg, IsError: true}
	}

	docPath, headingPath := parseSectionAddress(rawTarget)
	doc := findDocInContext(resolved.Documents, docPath)
	if doc == nil {
		s.recordTelemetry(ctx, CallLogEntry{
			ToolName: "read", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
			Dimension: "documents", Status: "BLIND_SPOT", ResultCount: 0,
			ResponseTimeMs: time.Since(startTime).Milliseconds(),
		})
		return readResult{Text: readDocNotFoundMsg(docPath, repo.Owner, repo.Repo), IsError: true}
	}

	isWeb := isWebDocRepository(repo)
	liveURL := ""
	if isWeb {
		originalURL := parseRepoProfileCached(repo).OriginalURL
		s.hydrateNavTreeFromOutline(ctx, &repo, false)
		liveURL = resolveDocLiveURL(repo.NavTree, doc.Path, originalURL)
	}
	liveURLLine := ""
	if liveURL != "" {
		liveURLLine = "Live URL: " + liveURL + "\n"
	}

	title := doc.Title
	if title == "" {
		title = doc.Path
	}

	if headingPath != "" {
		chunks, chunkErr := s.store.ListChunksByDoc(ctx, doc.ID)
		if chunkErr != nil {
			s.recordTelemetry(ctx, CallLogEntry{
				ToolName: "read", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
				Dimension: "documents", Status: "BACKEND_ERROR", ResultCount: 0,
				ResponseTimeMs: time.Since(startTime).Milliseconds(),
				QuerySnippet:   NormalizeTelemetryQuery(docPath + "#" + headingPath),
			})
			return readResult{
				Text:    fmt.Sprintf("Error loading sections for %q: %v", doc.Path, chunkErr),
				IsError: true,
			}
		}

		var targetChunk *Chunk
		var exactMatches []Chunk
		for _, c := range chunks {
			if deref(c.HeadingPath) == headingPath || deref(c.Heading) == headingPath {
				exactMatches = append(exactMatches, c)
			}
		}
		if len(exactMatches) > 0 {
			targetChunk = &exactMatches[0]
			for i := range exactMatches {
				if exactMatches[i].SemVerLabel != nil && resolved.TargetVersionLabel != nil &&
					*exactMatches[i].SemVerLabel == *resolved.TargetVersionLabel {
					targetChunk = &exactMatches[i]
					break
				}
			}
		} else {
			for i := range chunks {
				if strings.Contains(deref(chunks[i].HeadingPath), headingPath) {
					targetChunk = &chunks[i]
					break
				}
			}
		}

		if targetChunk == nil {
			available := collectAvailableSectionHeadings(ctx, s.store, doc.ID, chunks)
			s.recordTelemetry(ctx, CallLogEntry{
				ToolName: "read", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
				Dimension: "documents", Status: "BLIND_SPOT", ResultCount: 0,
				ResponseTimeMs: time.Since(startTime).Milliseconds(),
				QuerySnippet:   NormalizeTelemetryQuery(docPath + "#" + headingPath),
			})
			var msg strings.Builder
			fmt.Fprintf(&msg, "Error: Section %q not found in %s.", headingPath, doc.Path)
			if len(available) > 0 {
				msg.WriteString("\nAvailable sections:\n")
				for _, h := range available {
					fmt.Fprintf(&msg, "- %s#%s\n", doc.Path, h)
				}
			}
			fmt.Fprintf(&msg, "\nUse `read(target=%q)` for the document overview or pick one of the headings above.", doc.Path)
			return readResult{Text: msg.String(), IsError: true}
		}

		graphPos := s.buildGraphPositionText(ctx, repo.ID, doc.ID, headingPath)
		watermark := formatRepoFreshnessWatermark(repo, s.resolveRepoSha(ctx, repo))

		sectionName := deref(targetChunk.Heading)
		if sectionName == "" {
			sectionName = headingPath
		}
		filtered := filterDocByAspect(targetChunk.Content, aspect)
		anchorFooter := FormatAnchoredSymbolsFooter(targetChunk.Content, 8)
		outText := fmt.Sprintf("%s%s# %s\nSource Path: %s\n%sSection: %s\n\n%s%s",
			watermark, graphPos, title, doc.Path, liveURLLine, sectionName, capFullDocText(filtered), anchorFooter)

		s.recordTelemetry(ctx, CallLogEntry{
			ToolName: "read", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
			Dimension: "documents", Status: "SUCCESS", ResultCount: 1,
			ResponseTimeMs: time.Since(startTime).Milliseconds(),
			ResponseTokens: EstimateTokens(outText),
			QuerySnippet:   NormalizeTelemetryQuery(docPath + "#" + headingPath),
		})
		return readResult{Text: outText}
	}

	docContent, contentErr := s.store.FindDocContent(ctx, repo.ID, doc.ID, userID)
	if contentErr != nil {
		s.recordTelemetry(ctx, CallLogEntry{
			ToolName: "read", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
			Dimension: "documents", Status: "BACKEND_ERROR", ResultCount: 0,
			ResponseTimeMs: time.Since(startTime).Milliseconds(),
			QuerySnippet:   NormalizeTelemetryQuery(doc.Path),
		})
		return readResult{
			Text:    fmt.Sprintf("Error loading document %q: %v", doc.Path, contentErr),
			IsError: true,
		}
	}
	if docContent == nil {
		return readResult{Text: readNoContentMsg(docPath), IsError: true}
	}
	watermark := formatRepoFreshnessWatermark(repo, s.resolveRepoSha(ctx, repo))
	var outText string
	// Progressive disclosure for oversized structured chapters when aspect is omitted:
	// emit high-SNR digest (TOC addresses + gotchas + anchored symbols + intro) instead of flooding context.
	if strings.TrimSpace(aspect) == "" && utf8.RuneCountInString(*docContent) > 8000 {
		if digest, ok := buildProgressiveDocDigest(title, doc.Path, *docContent); ok {
			outText = fmt.Sprintf("%s# %s\nSource Path: %s\n%s\n%s", watermark, title, doc.Path, liveURLLine, digest)
		}
	}
	if outText == "" {
		filtered := filterDocByAspect(*docContent, aspect)
		anchorFooter := FormatAnchoredSymbolsFooter(*docContent, 8)
		outText = fmt.Sprintf("%s# %s\nSource Path: %s\n%s\n%s%s", watermark, title, doc.Path, liveURLLine, capFullDocText(filtered), anchorFooter)
	}
	s.recordTelemetry(ctx, CallLogEntry{
		ToolName: "read", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
		Dimension: "documents", Status: "SUCCESS", ResultCount: 1,
		ResponseTimeMs: time.Since(startTime).Milliseconds(),
		ResponseTokens: EstimateTokens(outText),
		QuerySnippet:   NormalizeTelemetryQuery(doc.Path),
	})
	return readResult{Text: outText}
}

func collectAvailableSectionHeadings(ctx context.Context, store ReadStore, docID string, chunks []Chunk) []string {
	seen := make(map[string]bool)
	var out []string
	addHeading := func(h, hp string) {
		val := strings.TrimSpace(h)
		if val == "" {
			val = strings.TrimSpace(hp)
			if idx := strings.LastIndex(val, "#"); idx >= 0 {
				val = strings.TrimSpace(val[idx+1:])
			}
		}
		if val == "" || seen[val] {
			return
		}
		seen[val] = true
		out = append(out, val)
	}
	for _, c := range chunks {
		addHeading(deref(c.Heading), deref(c.HeadingPath))
		if len(out) >= 25 {
			return out
		}
	}
	if len(out) == 0 && store != nil {
		if headings, err := store.ListChunkHeadings(ctx, docID, 25); err == nil {
			for _, h := range headings {
				addHeading(deref(h.Heading), deref(h.HeadingPath))
			}
		}
	}
	return out
}

func buildProgressiveDocDigest(title, docPath, content string) (string, bool) {
	var b strings.Builder
	b.WriteString("*(Progressive Digest: document exceeds 8,000 chars. Pass `target=\"<Address>\"` below to read a specific section, or `aspect=\"full\"` for complete prose.)*\n\n")

	lines := strings.Split(content, "\n")
	var headings []string
	var introLines []string
	inFence := false
	seenHeading := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(trimmed, "## ") || strings.HasPrefix(trimmed, "### ") {
			seenHeading = true
			hText := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			if hText != "" && len(headings) < 18 {
				headings = append(headings, hText)
			}
			continue
		}
		if !seenHeading && !strings.HasPrefix(trimmed, "# ") && trimmed != "" && len(introLines) < 6 {
			introLines = append(introLines, trimmed)
		}
	}

	alerts := extractGotchaCallouts(content, 4)
	anchors := FormatAnchoredSymbolsFooter(content, 10)
	// Require actual structural sections or anchors before switching to digest mode.
	if len(headings) < 2 && len(alerts) == 0 && anchors == "" {
		return "", false
	}

	if len(introLines) > 0 {
		b.WriteString("## Overview\n")
		b.WriteString(strings.Join(introLines, "\n"))
		b.WriteString("\n\n")
	}

	if len(headings) > 0 {
		b.WriteString("## Sections (pass to `read`)\n")
		for _, h := range headings {
			fmt.Fprintf(&b, "- %s [`%s#%s`]\n", h, docPath, h)
		}
		b.WriteString("\n")
	}

	if len(alerts) > 0 {
		b.WriteString("## ⚠️ Key Gotchas & Invariants\n")
		for _, a := range alerts {
			fmt.Fprintf(&b, "- %s\n", a)
		}
	}

	if anchors != "" {
		b.WriteString(anchors)
	}
	return strings.TrimSpace(b.String()), true
}

func filterDocByAspect(text, aspect string) string {
	switch strings.ToLower(strings.TrimSpace(aspect)) {
	case "architecture":
		lines := strings.Split(text, "\n")
		var out []string
		inCodeBlock := false
		isMermaid := false
		var codeBlockLines []string
		codeBlockLang := ""

		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				if !inCodeBlock {
					inCodeBlock = true
					codeBlockLang = strings.TrimSpace(strings.TrimLeft(trimmed, "`~"))
					isMermaid = strings.EqualFold(codeBlockLang, "mermaid")
					codeBlockLines = []string{line}
				} else {
					inCodeBlock = false
					codeBlockLines = append(codeBlockLines, line)
					if isMermaid || len(codeBlockLines) <= 6 {
						out = append(out, codeBlockLines...)
					} else {

						out = append(out, "```"+codeBlockLang)
						out = append(out, fmt.Sprintf("// [Code implementation omitted in architecture mode (%d lines). Pass aspect=\"full\" or use read_code to view code.]", len(codeBlockLines)-2))
						out = append(out, "```")
					}
					codeBlockLines = nil
					isMermaid = false
					codeBlockLang = ""
				}
				continue
			}

			if inCodeBlock {
				codeBlockLines = append(codeBlockLines, line)
			} else {
				out = append(out, line)
			}
		}
		if inCodeBlock && len(codeBlockLines) > 0 {
			out = append(out, codeBlockLines...)
		}
		return strings.Join(out, "\n")

	case "contract":
		lines := strings.Split(text, "\n")
		var out []string
		inCodeBlock := false
		inTable := false

		for _, line := range lines {
			trimmed := strings.TrimSpace(line)

			if strings.HasPrefix(trimmed, "#") {
				out = append(out, line)
				continue
			}

			if strings.HasPrefix(trimmed, "|") {
				inTable = true
				out = append(out, line)
				continue
			} else if inTable {
				inTable = false
				out = append(out, "")
			}

			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				inCodeBlock = !inCodeBlock
				out = append(out, line)
				continue
			}
			if inCodeBlock {
				out = append(out, line)
				continue
			}

			if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
				if strings.Contains(trimmed, "`") || strings.Contains(trimmed, ":") {
					out = append(out, line)
				}
			}
		}
		return strings.Join(out, "\n")

	default:
		return text
	}
}

func (s *readService) applyCognitiveBudgetWithStats(ctx context.Context, canonical, text string, quota UserQuota, policyBudget int, userBudget *float64, target string) CognitiveBudgetResult {
	budget := ResolveCognitiveBudgetForTool(canonical, quota, policyBudget, userBudget)
	return ApplyCognitiveBudget(canonical, text, budget, target)
}

func (s *readService) applyCognitiveBudget(ctx context.Context, canonical, text string, quota UserQuota, policyBudget int, userBudget *float64, target string) string {
	return s.applyCognitiveBudgetWithStats(ctx, canonical, text, quota, policyBudget, userBudget, target).Text
}

func (s *readService) applyTokenBudget(ctx context.Context, text string, quota UserQuota, policyTokenCap int) string {
	return s.applyCognitiveBudget(ctx, "read", text, quota, policyTokenCap, nil, "")
}

type deferredTelemetryKey struct{}

type deferredTelemetrySlot struct {
	entries []CallLogEntry
}

func withDeferredTelemetry(ctx context.Context) (context.Context, *deferredTelemetrySlot) {
	slot := &deferredTelemetrySlot{}
	return context.WithValue(ctx, deferredTelemetryKey{}, slot), slot
}

func (s *readService) recordTelemetry(ctx context.Context, e CallLogEntry) {
	if s == nil || s.store == nil {
		return
	}
	if slot, ok := ctx.Value(deferredTelemetryKey{}).(*deferredTelemetrySlot); ok && slot != nil {
		slot.entries = append(slot.entries, e)
		return
	}
	_ = s.store.InsertCallLog(ctx, e)
}

func (s *readService) flushDeferredTelemetry(ctx context.Context, slot *deferredTelemetrySlot, finalTokens int, wasTruncated bool) {
	if s == nil || s.store == nil || slot == nil || len(slot.entries) == 0 {
		return
	}
	for _, e := range slot.entries {
		if finalTokens > 0 {
			e.ResponseTokens = finalTokens
		}
		if wasTruncated {
			e.Truncated = true
		}
		_ = s.store.InsertCallLog(ctx, e)
	}
	slot.entries = nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func deref2(s *string, err error) string {
	if s == nil || err != nil {
		return ""
	}
	return *s
}

func parseSectionAddress(address string) (docPath, headingPath string) {
	value := trimSpace(address)
	idx := strings.Index(value, "#")
	if idx < 0 {
		return value, ""
	}
	return trimSpace(value[:idx]), trimSpace(value[idx+1:])
}

func findDocInContext(docs []DocMeta, docPath string) *DocMeta {
	norm := strings.ToLower(trimSpace(docPath))
	for i := range docs {
		p := strings.ToLower(docs[i].Path)
		if p == norm || p == norm+".md" || p == norm+".mdx" {
			return &docs[i]
		}
	}
	return nil
}

func isWebDocRepository(repo RepoRow) bool {
	if strings.ToLower(repo.Owner) == "web-docs" {
		return true
	}
	if repo.Category == "Web Docs" {
		return true
	}
	return parseRepoProfileCached(repo).SourceType == "web"
}

type navTreeNode struct {
	Title     string        `json:"title"`
	Path      string        `json:"path"`
	SourceURL string        `json:"sourceUrl"`
	Children  []navTreeNode `json:"children"`
}

func normalizeDocURLPath(p string) string {
	norm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(p), "/"))
	norm = strings.TrimSuffix(strings.TrimSuffix(norm, ".mdx"), ".md")
	return norm
}

func parseNavTreeRoots(navTree json.RawMessage) []navTreeNode {
	if isEmptyNavTreeJSON(navTree) {
		return nil
	}
	var nodes []navTreeNode
	if err := json.Unmarshal(navTree, &nodes); err == nil {
		return nodes
	}
	var wrapper struct {
		navTreeNode
		Nodes   []navTreeNode `json:"nodes"`
		NavTree []navTreeNode `json:"navTree"`
		Items   []navTreeNode `json:"items"`
	}
	if err := json.Unmarshal(navTree, &wrapper); err != nil {
		return nil
	}
	switch {
	case len(wrapper.Nodes) > 0:
		return wrapper.Nodes
	case len(wrapper.NavTree) > 0:
		return wrapper.NavTree
	case len(wrapper.Items) > 0:
		return wrapper.Items
	default:
		return []navTreeNode{wrapper.navTreeNode}
	}
}

func resolveDocLiveURL(navTree json.RawMessage, docPath, fallbackRootURL string) string {
	roots := parseNavTreeRoots(navTree)
	if len(roots) == 0 || strings.TrimSpace(docPath) == "" {
		return fallbackRootURL
	}
	target := normalizeDocURLPath(docPath)
	var walk func(nodes []navTreeNode) string
	walk = func(nodes []navTreeNode) string {
		for _, node := range nodes {
			if node.Path != "" && normalizeDocURLPath(node.Path) == target && strings.TrimSpace(node.SourceURL) != "" {
				return strings.TrimSpace(node.SourceURL)
			}
			if len(node.Children) > 0 {
				if hit := walk(node.Children); hit != "" {
					return hit
				}
			}
		}
		return ""
	}
	if found := walk(roots); found != "" {
		return found
	}
	return fallbackRootURL
}
