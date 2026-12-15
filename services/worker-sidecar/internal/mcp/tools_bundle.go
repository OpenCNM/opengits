package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/opengits/worker-sidecar/internal/search"
)

func (s *server) cachedLookupBundle(ctx context.Context, bundleID string) (*BundleMeta, error) {
	v, err := s.bundleCache.getOrLoadWithCustomTTL(bundleID, func() (any, time.Duration, error) {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		meta, qerr := s.store.LookupBundle(loadCtx, bundleID)
		if qerr != nil {
			return nil, 0, qerr
		}
		if meta == nil {

			return (*BundleMeta)(nil), 10 * time.Second, nil
		}
		return meta, 60 * time.Second, nil
	})
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, nil
	}
	meta, ok := v.(*BundleMeta)
	if !ok || meta == nil {
		return nil, nil
	}
	return meta, nil
}

func runBundleListResources(bundle *BundleMeta) readResult {
	var b strings.Builder
	slugOrID := bundle.ID
	if bundle.Slug != nil && *bundle.Slug != "" {
		slugOrID = *bundle.Slug
	}
	fmt.Fprintf(&b, "Repositories included in bundle \"%s\" (%s):\n\n", bundle.Title, slugOrID)
	for _, r := range bundle.Repositories {
		cat := "General"
		if r.Category != nil && *r.Category != "" {
			cat = *r.Category
		}
		verified := "No"
		if r.IsVerified {
			verified = "Yes"
		}
		fmt.Fprintf(&b, "- %s/%s [Category: %s, Stars: %d, Verified: %s]\n",
			r.Owner, r.Repo, cat, r.StarCount, verified)
	}
	return readResult{Text: b.String()}
}

func findBundleRepoMeta(bundle *BundleMeta, repoRef string) (*BundleRepoMeta, string, *readResult) {
	clean := strings.TrimSpace(repoRef)
	if clean == "" {
		res := readResult{Text: `Error: "repository" cannot be empty.`, IsError: true}
		return nil, "", &res
	}
	base, edition := parseHubRef(clean)
	for i := range bundle.Repositories {
		rp := &bundle.Repositories[i]
		ownerRepo := rp.Owner + "/" + rp.Repo
		if strings.EqualFold(ownerRepo, base) || strings.EqualFold(rp.ID, base) {
			return rp, edition, nil
		}
	}
	res := readResult{Text: fmt.Sprintf("Error: Repository %q is not included in this bundle.", repoRef), IsError: true}
	return nil, "", &res
}

func (s *server) resolveBundleTargetRepo(ctx context.Context, bundle *BundleMeta, repoRef, explicitEdition, userID string) (*ResolvedRepo, *readResult) {
	rp, refEdition, errRes := findBundleRepoMeta(bundle, repoRef)
	if errRes != nil {
		return nil, errRes
	}
	edition := strings.TrimSpace(explicitEdition)
	if edition == "" {
		edition = refEdition
	}

	var resolved *ResolvedRepo
	var err error
	if edition == "" {
		if byID, ok := s.store.(RepoByIDResolver); ok {
			resolved, err = byID.ResolveRepoByID(ctx, rp.ID, userID)
		}
	}
	if resolved == nil && err == nil {
		if rs, ok := s.store.(ReadStore); ok {
			resolved, err = rs.ResolveSingleRepo(ctx, rp.Owner, rp.Repo, defaultBranchFromEnv(), edition, userID)
		}
	}
	if errors.Is(err, ErrEditionNotFound) {
		res := readResult{Text: fmt.Sprintf("Error: Edition %q not found for %s/%s.", edition, rp.Owner, rp.Repo), IsError: true}
		return nil, &res
	}
	if err != nil {
		res := readResult{Text: fmt.Sprintf("Error resolving repository %s/%s: %v", rp.Owner, rp.Repo, err), IsError: true}
		return nil, &res
	}
	if resolved == nil {
		res := readResult{Text: fmt.Sprintf("Error: Repository %s/%s is currently unavailable.", rp.Owner, rp.Repo), IsError: true}
		return nil, &res
	}
	if resolved.Repository.McpStatus == "PAUSED" {
		res := readResult{Text: fmt.Sprintf("Error: MCP service for %s/%s is currently paused by administrator.", rp.Owner, rp.Repo), IsError: true}
		return nil, &res
	}
	if !resolved.Repository.IsPublic {
		res := readResult{Text: fmt.Sprintf("Error: Repository %s/%s is not publicly accessible in this bundle.", rp.Owner, rp.Repo), IsError: true}
		return nil, &res
	}
	return resolved, nil
}

func (s *server) runBundleReadDocument(ctx context.Context, bundle *BundleMeta, repoRef, path, userID string, quota UserQuota) readResult {
	if strings.TrimSpace(repoRef) == "" || strings.TrimSpace(path) == "" {
		return readResult{Text: "Error: Repository and path cannot be empty.", IsError: true}
	}
	parts := strings.Split(strings.TrimSpace(repoRef), "/")
	base, _ := parseHubRef(strings.TrimSpace(repoRef))
	if len(strings.Split(base, "/")) != 2 && len(parts) != 2 {
		return readResult{Text: "Error: repository must be in \"owner/repo\" format.", IsError: true}
	}
	resolved, errRes := s.resolveBundleTargetRepo(ctx, bundle, repoRef, "", userID)
	if errRes != nil {
		return *errRes
	}

	rs, ok := s.store.(ReadStore)
	if !ok {
		return readResult{Text: "Internal error: store does not support document reading", IsError: true}
	}

	title, docPath, content, found, err := rs.FindBundleDoc(ctx, resolved.Repository.ID, path)
	if err != nil {
		return readResult{Text: fmt.Sprintf("Error reading document %q in %s/%s: %v", path, resolved.Repository.Owner, resolved.Repository.Repo, err), IsError: true}
	}
	if !found || content == "" {
		// Fall back to single-repo read pipeline when only standard Documents are resolved.
		if s.reader != nil {
			for _, dm := range resolved.Documents {
				if strings.EqualFold(dm.Path, path) || strings.EqualFold(dm.Path, path+".md") || strings.EqualFold(dm.Path, path+".mdx") {
					return s.reader.runRead(ctx, resolved, userID, "", path, "", quota)
				}
			}
		}
		return readResult{Text: fmt.Sprintf("Error: Document %q not found in %s.", path, repoRef), IsError: true}
	}

	docTitle := title
	if docTitle == "" {
		docTitle = docPath
	}
	formatted := fmt.Sprintf("# %s\nRepository: %s/%s\nSource Path: %s\n\n%s", docTitle, resolved.Repository.Owner, resolved.Repository.Repo, docPath, capFullDocText(content))
	return readResult{Text: formatted}
}

type rankedHit struct {
	owner      string
	repo       string
	title      string
	path       string
	heading    string
	content    string
	similarity float64
	combined   float64
	repoID     string
}

// mergeScopedBundleHits keeps every repository with at least one hit in the ranking: each
// contributes at most search.ScopedChunkPerRepoHitCap candidates, scored per repository via RRF
// (1/(60+rank)), so a strong repository does not crowd the others out. The stable sort keeps the
// deterministic arrival order on tied combined scores.
func mergeScopedBundleHits(rawHits []LocatorHit, repoMetaByID map[string]BundleRepoMeta) []rankedHit {
	perRepoRank := make(map[string]int, len(repoMetaByID))
	allHits := make([]rankedHit, 0, len(rawHits))
	for _, h := range rawHits {
		meta := repoMetaByID[h.RepositoryID]
		owner, repoName := meta.Owner, meta.Repo
		if owner == "" {
			owner = h.Owner
		}
		if repoName == "" {
			repoName = h.Repo
		}
		perRepoRank[h.RepositoryID]++
		if perRepoRank[h.RepositoryID] > search.ScopedChunkPerRepoHitCap {
			continue
		}
		rrf := 1.0 / (60.0 + float64(perRepoRank[h.RepositoryID]))
		heading := ""
		if h.Heading != nil {
			heading = *h.Heading
		}
		allHits = append(allHits, rankedHit{
			owner:      owner,
			repo:       repoName,
			title:      h.Title,
			path:       h.Path,
			heading:    heading,
			content:    h.Snippet,
			similarity: h.Similarity,
			combined:   h.Similarity + rrf,
			repoID:     h.RepositoryID,
		})
	}

	sort.SliceStable(allHits, func(i, j int) bool {
		return allHits[i].combined > allHits[j].combined
	})
	return allHits
}

func (s *server) runBundleSearch(ctx context.Context, bundle *BundleMeta, query, dimension string) readResult {
	if strings.TrimSpace(query) == "" {
		return readResult{Text: "Error: Query cannot be empty.", IsError: true}
	}
	if s.reader == nil {
		return readResult{Text: fmt.Sprintf("No relevant knowledge chunks found across the bundle for query: \"%s\". Try list_repositories to see included packages.", query)}
	}

	var contentTypes []string
	var gotchasOnly bool
	var snippetMaxLen int
	switch dimension {
	case "architecture":
		contentTypes = []string{"prose", "architecture", "module_overview", "architecture_diagram"}
	case "code":
		contentTypes = []string{"code", "api_reference", "function_impl", "type_definition", "entry_point"}
	case "gotcha", "gotchas", "warning":
		gotchasOnly = true
		snippetMaxLen = 320
	default:
		contentTypes = nil
	}

	// Use single batched SearchScopedChunks query across all bundle repos instead of N separate per-repo fanouts.
	repoIDs := make([]string, 0, len(bundle.Repositories))
	repoMetaByID := make(map[string]BundleRepoMeta, len(bundle.Repositories))
	for _, r := range bundle.Repositories {
		if r.ID == "" {
			continue
		}
		repoIDs = append(repoIDs, r.ID)
		repoMetaByID[r.ID] = r
	}

	var firstSearchErr error
	tctx, cancel := context.WithTimeout(ctx, hubFanoutTimeoutMs*time.Millisecond)
	defer cancel()

	p := SearchChunksRequest{
		RepositoryIDs: repoIDs,
		Query:         query,
		RawQuery:      query,
		ContentTypes:  contentTypes,
		GotchasOnly:   gotchasOnly,
		SnippetMaxLen: snippetMaxLen,
		// The scoped search caps each repo at ScopedChunkPerRepoHitCap rows per stage and keeps every
		// repo's best hits when the caller's bound trims the pool, so the bound only sets pool size.
		Limit:          len(repoIDs) * search.ScopedChunkPerRepoHitCap,
		IncludeContent: false,
	}
	rawHits, herr := s.reader.locateScopedSections(tctx, p, p.Limit)
	if herr != nil {
		firstSearchErr = herr
	}
	if gotchasOnly {
		rawHits = filterGotchaLocatorHits(rawHits)
	}
	if errors.Is(tctx.Err(), context.DeadlineExceeded) {
		log.Printf("[bundle-search] scoped search timed out (%dms) across %d repos", hubFanoutTimeoutMs, len(repoIDs))
	}
	allHits := mergeScopedBundleHits(rawHits, repoMetaByID)

	repoCounts := make(map[string]int)
	var finalHits []rankedHit
	for _, h := range allHits {
		if repoCounts[h.repoID] >= 3 {
			continue
		}
		repoCounts[h.repoID]++
		finalHits = append(finalHits, h)
		if len(finalHits) >= 10 {
			break
		}
	}

	if len(finalHits) == 0 {
		if firstSearchErr != nil {
			return readResult{
				Text:    fmt.Sprintf("Error searching bundle %q for %q: %v", bundle.Title, query, firstSearchErr),
				IsError: true,
			}
		}
		return readResult{
			Text: fmt.Sprintf("No relevant knowledge chunks found across the bundle for query: \"%s\". Try browse() to see included packages.", query),
		}
	}

	var b strings.Builder
	dimStr := ""
	if dimension != "" && dimension != "all" {
		dimStr = fmt.Sprintf(" [%s]", dimension)
	}
	fmt.Fprintf(&b, "Bundle Search Results for \"%s\"%s across %s:\n\n", query, dimStr, bundle.Title)
	for i, h := range finalHits {
		fmt.Fprintf(&b, "--- Result %d (%s/%s | Score: %.1f%%) ---\n", i+1, h.owner, h.repo, h.similarity*100)
		docTitle := h.title
		if docTitle == "" {
			docTitle = h.path
		}
		fmt.Fprintf(&b, "Document: %s [Path: %s]\n", docTitle, h.path)
		if h.heading != "" {
			fmt.Fprintf(&b, "Section Heading: %s\n", h.heading)
		}
		fmt.Fprintf(&b, "\n%s\n\n", h.content)
	}

	return readResult{Text: b.String()}
}

func (s *server) runBundleBreakingChanges(ctx context.Context, bundle *BundleMeta, query string) readResult {
	if strings.TrimSpace(query) == "" {
		return readResult{Text: "Error: Query cannot be empty.", IsError: true}
	}
	return s.runBundleSearch(ctx, bundle, query, "gotcha")
}

func (s *server) runBundleBrowseConcepts(ctx context.Context, bundle *BundleMeta) readResult {
	if s.reader == nil || s.reader.store == nil {
		return readResult{Text: "Error: store does not support concept inspection.", IsError: true}
	}
	repoIDs := make([]string, len(bundle.Repositories))
	for i, rp := range bundle.Repositories {
		repoIDs[i] = rp.ID
	}
	taxByRepoID := loadTaxonomyByRepoIDs(ctx, s.reader.store, repoIDs, 13)

	var b strings.Builder
	fmt.Fprintf(&b, "Concepts across bundle %q (%d repositories):\n\n", bundle.Title, len(bundle.Repositories))
	totalConcepts := 0
	for _, rp := range bundle.Repositories {
		nodes := taxByRepoID[rp.ID]
		if len(nodes) == 0 {
			continue
		}
		limit := minInt(12, len(nodes))
		fmt.Fprintf(&b, "### %s/%s (%d)\n", rp.Owner, rp.Repo, len(nodes))
		for i := 0; i < limit; i++ {
			n := nodes[i]
			totalConcepts++
			fmt.Fprintf(&b, "- `%s` (%s)", n.ConceptName, n.Category)
			if p := deref(n.DocumentPath); p != "" {
				addr := p
				if hp := deref(n.HeadingPath); hp != "" {
					addr = buildCleanSectionAddress(p, hp)
				}
				fmt.Fprintf(&b, " — [Address: %s]", addr)
			}
			b.WriteString("\n")
		}
		if len(nodes) > limit {
			fmt.Fprintf(&b, "  … and %d more. Call `browse(view=\"concepts\", repository=\"%s/%s\")` for full taxonomy.\n", len(nodes)-limit, rp.Owner, rp.Repo)
		}
		b.WriteString("\n")
	}
	if totalConcepts == 0 {
		return readResult{
			Text: fmt.Sprintf("No concept nodes indexed yet across bundle %q. Try `browse(repository=\"owner/repo\")` or `search(query=...)`.", bundle.Title),
		}
	}
	return readResult{Text: strings.TrimRight(b.String(), "\n")}
}

func (s *server) runBundleSearchSymbols(ctx context.Context, bundle *BundleMeta, query, fileFilter, roleFilter string, limitPtr *int) readResult {
	if s.reader == nil {
		return readResult{Text: "Error: symbol search service unavailable.", IsError: true}
	}
	limit := 10
	if limitPtr != nil && *limitPtr > 0 {
		limit = minInt(30, *limitPtr)
	}
	opts := rsg.SearchSymbolsOptions{
		Query:      strings.TrimSpace(query),
		PreferFile: strings.TrimSpace(fileFilter),
		RoleFilter: strings.TrimSpace(roleFilter),
		Limit:      limit,
	}
	type bundleSymHit struct {
		repoRef string
		sym     *rsg.SymbolLookupDetail
	}
	var all []bundleSymHit
	for _, rp := range bundle.Repositories {
		var repoRow RepoRow
		if rs, ok := s.store.(ReadStore); ok {
			if resolved, rerr := rs.ResolveSingleRepo(ctx, rp.Owner, rp.Repo, defaultBranchFromEnv(), "", ""); rerr == nil && resolved != nil {
				repoRow = resolved.Repository
			}
		}
		if repoRow.ID == "" {
			repoRow = RepoRow{ID: rp.ID, Owner: rp.Owner, Repo: rp.Repo, Branch: defaultBranchFromEnv(), IsPublic: true}
		}
		var found []*rsg.SymbolLookupDetail
		if artifact := s.reader.loadRepoSemanticGraph(ctx, repoRow); artifact != nil {
			found = rsg.SearchSymbols(artifact, opts)
		}
		if len(found) == 0 && len(repoRow.RepoProfile) > 0 {
			var profile map[string]json.RawMessage
			if json.Unmarshal(repoRow.RepoProfile, &profile) == nil {
				if raw, ok := profile["codeClusters"]; ok && len(raw) > 0 {
					found = rsg.FallbackSearchClusters(raw, opts)
				}
			}
		}
		ref := rp.Owner + "/" + rp.Repo
		for _, sym := range found {
			all = append(all, bundleSymHit{repoRef: ref, sym: sym})
		}
	}
	if len(all) == 0 {
		return readResult{
			Text: fmt.Sprintf("No AST symbols found matching %q across bundle %q. Try `search(query=..., filter=\"symbols\", repository=\"owner/repo\")`.", opts.Query, bundle.Title),
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].sym.PageRank != all[j].sym.PageRank {
			return all[i].sym.PageRank > all[j].sym.PageRank
		}
		return all[i].sym.Name < all[j].sym.Name
	})
	if len(all) > limit {
		all = all[:limit]
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Bundle AST Symbol Search across %s (%d matches) — inspect via `read_code(symbol=..., repository=\"owner/repo\")`:\n\n", bundle.Title, len(all))
	for _, h := range all {
		kind := h.sym.Kind
		if kind == "" {
			kind = "symbol"
		}
		fmt.Fprintf(&b, "- [%s] `%s` (%s | role: %s) in `%s`", h.repoRef, h.sym.Name, kind, roleDisplayLabel(h.sym.Role), h.sym.File)
		if h.sym.StartLine > 0 && h.sym.EndLine >= h.sym.StartLine {
			fmt.Fprintf(&b, " (L%d-L%d)", h.sym.StartLine, h.sym.EndLine)
		}
		b.WriteString("\n")
	}
	return readResult{Text: strings.TrimRight(b.String(), "\n")}
}

func (s *server) tryNativeBundle(w http.ResponseWriter, r *http.Request, _ []byte, rpc jsonRpcBody, bundleID, userID string, quota UserQuota, era eraInfo) bool {
	if rpc.Method != "tools/call" {
		return false
	}
	call, invalidParams, unknownTool := parseToolCall(rpc)
	if invalidParams {
		writeJSONRPCError(w, http.StatusOK, -32602, "Invalid tools/call params", rpc.ID)
		return true
	}
	if unknownTool != "" {
		writeJSONRPCError(w, http.StatusOK, -32602, "Unknown tool: "+unknownTool, rpc.ID)
		return true
	}
	args := call.Args
	canonical := call.Canonical
	isReadDocumentFacade := call.IsReadDocumentFacade

	ctx := r.Context()
	bundle, err := s.cachedLookupBundle(ctx, bundleID)
	if err != nil || bundle == nil {
		writeJSONRPCError(w, http.StatusNotFound, -32000, "McpBundle not found", rpc.ID)
		return true
	}

	// Enforce GlobalMcpToolPolicy & tier gates BEFORE execution or bundle use-count metering.
	if !s.guardToolEnabled(ctx, w, rpc.ID, canonical, quota, era) {
		return true
	}

	go func(bID string) {
		bctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.store.IncrementBundleUseCount(bctx, bID)
	}(bundle.ID)

	clientName := clientNameFromRequest(r)
	repoRef := strings.TrimSpace(deref(args.Repository))
	edition := strings.TrimSpace(deref(args.Edition))
	target := call.Target

	var result readResult
	switch canonical {
	case "browse":
		view := strings.ToLower(strings.TrimSpace(deref(args.View)))
		if repoRef != "" {
			resolved, errRes := s.resolveBundleTargetRepo(ctx, bundle, repoRef, edition, userID)
			if errRes != nil {
				result = *errRes
				break
			}
			result = s.toolRegistry.Dispatch(ctx, s.reader, ToolExecutionContext{
				Resolved:             resolved,
				UserID:               userID,
				ClientName:           clientName,
				Args:                 args,
				Quota:                quota,
				Target:               target,
				Canonical:            canonical,
				IsReadDocumentFacade: isReadDocumentFacade,
			})
			break
		}
		switch view {
		case "", "resources", "outline":
			result = runBundleListResources(bundle)
		case "concepts":
			result = s.runBundleBrowseConcepts(ctx, bundle)
		default:
			result = readResult{
				Text:    fmt.Sprintf(`Error: Pass "repository" (one of the bundle's repositories, see browse()) to view %q.`, view),
				IsError: true,
			}
		}

	case "read":
		hasConcept := args.Concept != nil && strings.TrimSpace(*args.Concept) != ""
		hasAspect := args.Aspect != nil && strings.TrimSpace(*args.Aspect) != ""
		hasAnchor := strings.Contains(target, "#")
		if hasConcept || hasAspect || hasAnchor || (args.Action != nil && strings.TrimSpace(*args.Action) != "") {
			if repoRef == "" {
				result = readResult{Text: `Error: "repository" is required for read in a bundle.`, IsError: true}
				break
			}
			resolved, errRes := s.resolveBundleTargetRepo(ctx, bundle, repoRef, edition, userID)
			if errRes != nil {
				result = *errRes
				break
			}
			result = s.toolRegistry.Dispatch(ctx, s.reader, ToolExecutionContext{
				Resolved:             resolved,
				UserID:               userID,
				ClientName:           clientName,
				Args:                 args,
				Quota:                quota,
				Target:               target,
				Canonical:            canonical,
				IsReadDocumentFacade: isReadDocumentFacade,
			})
		} else {
			result = s.runBundleReadDocument(ctx, bundle, repoRef, target, userID, quota)
		}

	case "read_code":
		if repoRef == "" {
			result = readResult{Text: `Error: "repository" is required for read_code in a bundle.`, IsError: true}
			break
		}
		resolved, errRes := s.resolveBundleTargetRepo(ctx, bundle, repoRef, edition, userID)
		if errRes != nil {
			result = *errRes
			break
		}
		result = s.toolRegistry.Dispatch(ctx, s.reader, ToolExecutionContext{
			Resolved:             resolved,
			UserID:               userID,
			ClientName:           clientName,
			Args:                 args,
			Quota:                quota,
			Target:               target,
			Canonical:            canonical,
			IsReadDocumentFacade: isReadDocumentFacade,
		})

	case "search":
		filter := strings.ToLower(strings.TrimSpace(firstNonEmptyPtr(args.Filter, args.Mode, args.Dimension)))
		if repoRef != "" {
			resolved, errRes := s.resolveBundleTargetRepo(ctx, bundle, repoRef, edition, userID)
			if errRes != nil {
				result = *errRes
				break
			}
			result = s.toolRegistry.Dispatch(ctx, s.reader, ToolExecutionContext{
				Resolved:             resolved,
				UserID:               userID,
				ClientName:           clientName,
				Args:                 args,
				Quota:                quota,
				Target:               target,
				Canonical:            canonical,
				IsReadDocumentFacade: isReadDocumentFacade,
			})
			break
		}
		query := strings.TrimSpace(deref(args.Query))
		switch filter {
		case "symbols", "symbol":
			result = s.runBundleSearchSymbols(ctx, bundle, query, firstNonEmptyPtr(args.File, args.Path), deref(args.Role), args.Limit)
		case "gotchas", "gotcha", "warning":
			result = s.runBundleBreakingChanges(ctx, bundle, query)
		default:
			if query == "" {
				result = readResult{Text: "Error: Query cannot be empty.", IsError: true}
			} else {
				result = s.runBundleSearch(ctx, bundle, query, filter)
			}
		}

	default:
		result = readResult{Text: fmt.Sprintf("Error: Unsupported tool %q in bundle mode.", canonical), IsError: true}
	}

	s.finalizeToolCall(ctx, w, rpc.ID, call, result, quota, era, nil)
	return true
}

func (s *server) handleBundleInitialize(w http.ResponseWriter, ctx context.Context, bundleID string, body []byte, id json.RawMessage) {
	bundle, err := s.cachedLookupBundle(ctx, bundleID)
	if err != nil || bundle == nil {
		writeJSONRPCError(w, http.StatusNotFound, -32000, "McpBundle not found", id)
		return
	}
	serverName := fmt.Sprintf("opengits-bundle-%s", bundle.ID)
	if bundle.Slug != nil && *bundle.Slug != "" {
		serverName = fmt.Sprintf("opengits-bundle-%s", *bundle.Slug)
	}
	writeJSONRPCResponse(w, id, InitializeResult{
		ProtocolVersion: negotiateLegacyVersion(body),
		Capabilities:    standardCapabilities(),
		ServerInfo: ServerInfo{
			Name:    serverName,
			Version: "1.0.0",
		},
	})
}

func (s *server) handleBundleToolsList(w http.ResponseWriter, id json.RawMessage, era eraInfo) {
	writePrecomputedList(w, id, era, bundleToolsListCache)
}

func (s *server) handleBundleDiscovery(w http.ResponseWriter, r *http.Request, bundleID string) {
	setMCPCors(w)
	auth, status, msg := s.resolveRequestAuth(r.Context(), r)
	if auth == nil {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeRawJSON(w, status, fmt.Sprintf(`{"error":%s}`, jsonString(msg)))
		return
	}
	s.fireAndForgetDiscovery(auth.rec, r)

	if strings.TrimSpace(bundleID) == "" {
		writeRawJSON(w, http.StatusBadRequest, `{"error":"Invalid bundleId"}`)
		return
	}

	bundle, err := s.cachedLookupBundle(r.Context(), bundleID)
	if err != nil || bundle == nil {
		writeRawJSON(w, http.StatusNotFound, `{"error":"McpBundle not found"}`)
		return
	}

	slugOrID := bundle.ID
	if bundle.Slug != nil && *bundle.Slug != "" {
		slugOrID = *bundle.Slug
	}

	desc := fmt.Sprintf("MCP Bundle containing %d verified repositories", len(bundle.Repositories))
	if bundle.Description != nil && *bundle.Description != "" {
		desc = *bundle.Description
	}

	repos := make([]string, len(bundle.Repositories))
	for i, rp := range bundle.Repositories {
		repos[i] = fmt.Sprintf("%s/%s", rp.Owner, rp.Repo)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	resp := map[string]any{
		"name":              fmt.Sprintf("opengits-bundle-%s", slugOrID),
		"version":           "1.0.0",
		"description":       desc,
		"status":            "READY",
		"repositoriesCount": len(bundle.Repositories),
		"repositories":      repos,
		"endpoints": map[string]string{
			"rpc": fmt.Sprintf("/api/mcp/bundle/%s", slugOrID),
		},
		"capabilities": map[string]any{
			"tools": NativeAllToolNames,
		},
	}
	_ = json.NewEncoder(w).Encode(resp)
}
