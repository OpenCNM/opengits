package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

var toolCanonicalName = func() map[string]string {
	merged := make(map[string]string, len(toolCanonicalNameGen)+4)
	for k, v := range toolCanonicalNameGen {
		merged[k] = v
	}
	merged["list_repositories"] = "browse"
	merged["list_repos"] = "browse"
	merged["read_document"] = "read"
	return merged
}()

func strPtr(s string) *string { return &s }

func normalizeLegacyCall(rawName, canonical string, args *readCallArgs) (effectiveCanonical string, isReadDocFacade bool) {
	effectiveCanonical = canonical
	norm := strings.ToLower(strings.TrimSpace(rawName))

	if norm == "read_document" && args.Path == nil && args.Section == nil && args.Target == nil {
		return "browse", true
	}

	if norm == "explore_concept" || norm == "course_map" || norm == "skill_coverage" || norm == "recommend_tutorial" {
		act := strings.ToLower(strings.TrimSpace(deref(args.Action)))
		switch norm {
		case "course_map":
			act = "course_map"
		case "skill_coverage":
			act = "coverage"
		case "recommend_tutorial":
			act = "recommend"
		}
		if act == "course_map" || act == "architecture" || act == "coverage" || act == "recommend" {
			effectiveCanonical = "browse"
			args.View = strPtr(act)
			if act == "architecture" && args.Concept != nil && *args.Concept != "" && args.Path == nil {
				args.Path = args.Concept
			}
			if (act == "coverage" || act == "recommend") && args.Concept != nil && *args.Concept != "" && args.Query == nil {
				args.Query = args.Concept
			}
			return effectiveCanonical, false
		}
	}

	switch effectiveCanonical {
	case "browse":
		if (norm == "list_resources" || norm == "list_repositories" || norm == "list_repos" ||
			norm == "list_tutorials" || norm == "list_tutorial") && args.View == nil && args.Path == nil {
			args.View = strPtr("resources")
		}
	case "read":
		if args.Action == nil {
			switch norm {
			case "concept_neighbors":
				args.Action = strPtr("neighbors")
			case "learning_path":
				args.Action = strPtr("path")
			case "explore_concept", "concept_details", "get_concept_details":
				args.Action = strPtr("details")
			}
		}
	case "search":
		if args.Filter == nil && args.Mode != nil {
			args.Filter = args.Mode
		}
		if args.Filter == nil && args.Dimension != nil {
			dim := strings.ToLower(strings.TrimSpace(*args.Dimension))
			if dim == "gotcha" || dim == "warning" {
				args.Filter = strPtr("gotchas")
			} else {
				args.Filter = args.Dimension
			}
		}
		if args.Filter != nil {
			f := strings.ToLower(strings.TrimSpace(*args.Filter))
			switch f {
			case "gotcha", "warning":
				args.Filter = strPtr("gotchas")
			case "symbol":
				args.Filter = strPtr("symbols")
			}
		}
		switch norm {
		case "check_breaking_changes", "breaking_changes", "breaking_change", "check_breaking_change":
			args.Filter = strPtr("gotchas")
		case "search_symbols", "find_symbols", "symbol_search", "search_symbol", "find_symbol":
			args.Filter = strPtr("symbols")
		case "search_architecture":
			if args.Filter == nil {
				args.Filter = strPtr("architecture")
			}
		case "search_code_examples":
			if args.Filter == nil {
				args.Filter = strPtr("code")
			}
		case "concept_search":
			if args.Filter == nil {
				args.Filter = strPtr("concept")
			}
		case "search_docs", "search_doc":
			if args.Filter == nil {
				args.Filter = strPtr("docs")
			}
		}
	}
	return effectiveCanonical, false
}

func combineRepoEdition(repoRef, edition string) string {
	repoRef = strings.TrimSpace(repoRef)
	edition = strings.TrimSpace(edition)
	if repoRef == "" {
		return ""
	}
	if edition != "" && !strings.Contains(repoRef, "@") {
		return repoRef + "@" + edition
	}
	return repoRef
}

type toolsCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type readCallArgs struct {
	Repository     *string  `json:"repository"`
	Edition        *string  `json:"edition"`
	Category       *string  `json:"category"`
	Target         *string  `json:"target"`
	Path           *string  `json:"path"`
	Section        *string  `json:"section"`
	View           *string  `json:"view"`
	Action         *string  `json:"action"`
	Query          *string  `json:"query"`
	Title          *string  `json:"title"`
	Insight        *string  `json:"insight"`
	Context        *string  `json:"context"`
	Tags           []string `json:"tags"`
	Concept        *string  `json:"concept"`
	Filter         *string  `json:"filter"`
	Mode           *string  `json:"mode"`
	Dimension      *string  `json:"dimension"`
	Detail         *string  `json:"detail"`
	TokenBudget    *float64 `json:"token_budget"`
	Limit          *int     `json:"limit"`
	Symbol         *string  `json:"symbol"`
	ToSymbol       *string  `json:"to_symbol"`
	File           *string  `json:"file"`
	IncludeCode    *bool    `json:"include_code"`
	IncludeCallers *bool    `json:"include_callers"`
	Aspect         *string  `json:"aspect"`
	Role           *string  `json:"role"`
	StartLine      *int     `json:"start_line"`
	EndLine        *int     `json:"end_line"`
}

type rpcParams struct {
	Params *toolsCallParams `json:"params"`
}

// Lowercase owner/repo once at ingress so routing gates, caches, and DB queries remain case-insensitive.
func singleRepoSegments(path string) (owner, repo string, ok bool) {
	trimmed := strings.Trim(path, "/")
	parts := strings.Split(trimmed, "/")

	if len(parts) != 4 || parts[0] != "api" || parts[1] != "mcp" || parts[2] == "" || parts[3] == "" {
		return "", "", false
	}
	owner, repo = strings.ToLower(parts[2]), strings.ToLower(parts[3])
	// Check reserved route names after lowercasing so /Hub or /Bundle cannot hit single-repo handling.
	if owner == "bundle" || owner == "hub" || owner == "tokens" || owner == "active-clients" {
		return "", "", false
	}
	return owner, repo, true
}

func bundleSegments(path string) (bundleID string, ok bool) {
	trimmed := strings.Trim(path, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) == 4 && parts[0] == "api" && parts[1] == "mcp" && parts[2] == "bundle" && parts[3] != "" {
		return parts[3], true
	}
	return "", false
}

func isHubPath(path string) bool {
	trimmed := strings.Trim(path, "/")
	return trimmed == "api/mcp/hub"
}

type preparedToolCall struct {
	Params               toolsCallParams
	Args                 readCallArgs
	Canonical            string
	IsReadDocumentFacade bool
	Target               string
}

func resolveToolCallTarget(args readCallArgs) string {
	if args.Target != nil {
		return *args.Target
	}
	if args.Path != nil {
		if args.Section != nil && strings.TrimSpace(*args.Section) != "" {
			return strings.TrimSpace(*args.Path) + "#" + strings.TrimSpace(*args.Section)
		}
		return *args.Path
	}
	if args.Section != nil && *args.Section != "" {
		return *args.Section
	}
	return ""
}

// Shared pre-dispatch pipeline for Single-Repo, Hub, and Bundle MCP endpoints.
func parseToolCall(rpc jsonRpcBody) (call *preparedToolCall, invalidParams bool, unknownTool string) {
	var params toolsCallParams
	if err := json.Unmarshal(rpc.Params, &params); err != nil {
		return nil, true, ""
	}
	rawCanonical, ok := toolCanonicalName[params.Name]
	if !ok {
		return nil, false, params.Name
	}
	var args readCallArgs
	if len(params.Arguments) > 0 {
		_ = json.Unmarshal(params.Arguments, &args)
	}
	canonical, isReadDocFacade := normalizeLegacyCall(params.Name, rawCanonical, &args)
	return &preparedToolCall{
		Params:               params,
		Args:                 args,
		Canonical:            canonical,
		IsReadDocumentFacade: isReadDocFacade,
		Target:               resolveToolCallTarget(args),
	}, false, ""
}

func (s *server) guardToolEnabled(ctx context.Context, w http.ResponseWriter, rpcID json.RawMessage, canonical string, quota UserQuota, era eraInfo) bool {
	if s.reader != nil && !s.reader.toolEnabled(ctx, canonical, quota) {
		writeCallToolResult(w, rpcID, readResult{
			Text:    fmt.Sprintf("Error: Tool %q is disabled by policy or requires a higher plan tier.", canonical),
			IsError: true,
		}, era)
		return false
	}
	return true
}

func (s *server) finalizeToolCall(ctx context.Context, w http.ResponseWriter, rpcID json.RawMessage, call *preparedToolCall, result readResult, quota UserQuota, era eraInfo, telemetrySlot *deferredTelemetrySlot) {
	finalTokens := EstimateTokens(result.Text)
	wasTruncated := false
	if !result.IsError && s.reader != nil {
		policyBudget := s.reader.readPolicyTokenBudget(ctx, call.Canonical)
		budgeted := s.reader.applyCognitiveBudgetWithStats(ctx, call.Canonical, result.Text, quota, policyBudget, call.Args.TokenBudget, call.Target)
		result.Text = budgeted.Text
		finalTokens = budgeted.FinalTokens
		wasTruncated = budgeted.WasTruncated
	}
	if s.reader != nil && telemetrySlot != nil {
		s.reader.flushDeferredTelemetry(ctx, telemetrySlot, finalTokens, wasTruncated)
	}
	writeCallToolResult(w, rpcID, result, era)
}

func (s *server) tryNativeHub(w http.ResponseWriter, r *http.Request, body []byte, rpc jsonRpcBody, userID string, quota UserQuota, era eraInfo) bool {
	if s.reader == nil || rpc.Method != "tools/call" {
		return false
	}
	call, invalidParams, unknownTool := parseToolCall(rpc)
	if invalidParams || unknownTool != "" {
		return false
	}
	ctx := r.Context()
	if !s.guardToolEnabled(ctx, w, rpc.ID, call.Canonical, quota, era) {
		return true
	}

	clientName := clientNameFromRequest(r)
	edition := deref(call.Args.Edition)
	repoRef := combineRepoEdition(deref(call.Args.Repository), edition)

	env := HubToolExecutionContext{
		UserID:               userID,
		ClientName:           clientName,
		Args:                 call.Args,
		Quota:                quota,
		Target:               call.Target,
		Canonical:            call.Canonical,
		IsReadDocumentFacade: call.IsReadDocumentFacade,
		RepoRef:              repoRef,
		Edition:              edition,
	}

	ctx, telemetrySlot := withDeferredTelemetry(ctx)
	result, ok := s.hubRegistry.Dispatch(ctx, s.reader, env)
	if !ok {
		return false
	}

	s.finalizeToolCall(ctx, w, rpc.ID, call, result, quota, era, telemetrySlot)
	return true
}

func (s *server) tryNativeRead(w http.ResponseWriter, r *http.Request, body []byte, rpc jsonRpcBody, userID string, quota UserQuota, era eraInfo) bool {
	if s.reader == nil || rpc.Method != "tools/call" {
		return false
	}
	owner, repo, ok := singleRepoSegments(r.URL.Path)
	if !ok {
		return false
	}
	call, invalidParams, unknownTool := parseToolCall(rpc)
	if invalidParams || unknownTool != "" {
		return false
	}
	ctx := r.Context()
	if !s.guardToolEnabled(ctx, w, rpc.ID, call.Canonical, quota, era) {
		return true
	}

	// The edition is caller-supplied and stored as given, so it may contain any character; it is only
	// ever a part of a length-prefixed cache key (joinCacheKey).
	edition := strings.TrimSpace(r.URL.Query().Get("edition"))

	if s.tryProjectionFastTrack(w, r, rpc.ID, owner, repo, edition, call.Canonical, userID, quota, call.Args, call.Target, call.IsReadDocumentFacade, era) {
		return true
	}

	repoRow, blocked := s.checkRepoGate(w, r, owner, repo, userID, rpc.ID)
	if blocked {
		return true
	}
	if repoRow == nil {
		return false
	}

	resolved, err := s.store.(ReadStore).ResolveSingleRepo(ctx, owner, repo, defaultBranchFromEnv(), edition, userID)
	if errors.Is(err, ErrEditionNotFound) {
		writeJSONRPCError(w, http.StatusNotFound, -32000, fmt.Sprintf("Edition %q not found for %s/%s", edition, owner, repo), rpc.ID)
		return true
	}
	if err != nil || resolved == nil {
		writeJSONRPCError(w, http.StatusNotFound, -32000, "Repository not found", rpc.ID)
		return true
	}

	var warmedProj *RepoStructuralProjection
	// Only build RepoStructuralProjection on browse views that actually consume it;
	// read, search, read_code, and path/architecture browse skip the 7-query projection build.
	if needsStructuralProjection(call) && s.projectionStore != nil && resolved.Repository.IsPublic && resolved.Repository.McpStatus != "PAUSED" && !s.hasUserPrivateDocs(ctx, resolved.Repository.ID, userID) {
		if proj, perr := s.projectionStore.GetOrBuild(ctx, s.store.(ReadStore), resolved, edition); perr == nil && proj != nil {
			warmedProj = proj
		}
	}

	clientName := clientNameFromRequest(r)

	env := ToolExecutionContext{
		Resolved:             resolved,
		UserID:               userID,
		ClientName:           clientName,
		Args:                 call.Args,
		Quota:                quota,
		Target:               call.Target,
		Canonical:            call.Canonical,
		IsReadDocumentFacade: call.IsReadDocumentFacade,
		WarmedProj:           warmedProj,
	}

	ctx, telemetrySlot := withDeferredTelemetry(ctx)
	result := s.toolRegistry.Dispatch(ctx, s.reader, env)
	s.finalizeToolCall(ctx, w, rpc.ID, call, result, quota, era, telemetrySlot)
	return true
}

func (s *server) tryProjectionFastTrack(
	w http.ResponseWriter,
	r *http.Request,
	rpcID json.RawMessage,
	owner, repo, edition, canonical, userID string,
	quota UserQuota,
	args readCallArgs,
	target string,
	isReadDocumentFacade bool,
	era eraInfo,
) bool {
	view := strings.ToLower(strings.TrimSpace(deref(args.View)))
	hasPath := args.Path != nil && *args.Path != ""
	isListResourcesCandidate := canonical == "browse" && view == "resources" && !hasPath
	isCourseMapCandidate := canonical == "browse" && view == "course_map" && !hasPath
	isOutlineFastCandidate := (canonical == "browse" && !hasPath && (view == "" || view == "outline")) || isReadDocumentFacade
	isFastTrackEligible := isOutlineFastCandidate || isListResourcesCandidate || isCourseMapCandidate

	if !isFastTrackEligible || s.projectionStore == nil {
		return false
	}

	proj, hit := s.projectionStore.Get(owner, repo, edition)
	if !hit || proj == nil || !proj.IsPublic || proj.McpStatus == "PAUSED" {
		return false
	}

	if userID != "" && s.hasUserPrivateDocs(r.Context(), proj.RepoID, userID) {
		return false
	}

	var text string
	switch {
	case isListResourcesCandidate:
		text = proj.PreRenderedListResources
	case isOutlineFastCandidate:
		text = proj.PreRenderedOutline
	case isCourseMapCandidate:
		text = proj.PreRenderedCourseMap
	}

	policyBudget := s.reader.readPolicyTokenBudget(r.Context(), canonical)
	text = s.reader.applyCognitiveBudget(r.Context(), canonical, text, quota, policyBudget, args.TokenBudget, target)

	clientName := clientNameFromRequest(r)
	go func(repoID string, docCount int) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if isOutlineFastCandidate {
			s.reader.recordTelemetry(ctx, CallLogEntry{
				ToolName: "browse", UserID: userID, ClientName: clientName, RepositoryID: repoID,
				Dimension: "documents", Status: "SUCCESS",
				ResultCount: docCount, ResponseTimeMs: 0,
			})
		} else if isCourseMapCandidate {
			s.reader.recordTelemetry(ctx, CallLogEntry{
				ToolName: "browse", UserID: userID, ClientName: clientName, RepositoryID: repoID,
				Dimension: "all", Status: "SUCCESS", ResultCount: 1,
				ResponseTimeMs: 0,
			})
		}
	}(proj.RepoID, proj.DocCount)

	writeCallToolResult(w, rpcID, readResult{Text: text}, era)
	return true
}

func needsStructuralProjection(call *preparedToolCall) bool {
	if call == nil {
		return false
	}
	if call.IsReadDocumentFacade {
		return true
	}
	if call.Canonical != "browse" {
		return false
	}
	if call.Args.Path != nil && *call.Args.Path != "" {
		return false
	}
	view := strings.ToLower(strings.TrimSpace(deref(call.Args.View)))
	return view == "" || view == "outline" || view == "resources" || view == "course_map"
}

func (s *server) hasUserPrivateDocs(ctx context.Context, repoID, userID string) bool {
	if userID == "" || repoID == "" {
		return false
	}
	cacheTarget := s.privateDocsCache
	if cacheTarget == nil {
		cacheTarget = s.routeCheckCache
	}
	cacheKey := joinCacheKey("priv-docs", repoID, userID)
	v, err := cacheTarget.getOrLoad(cacheKey, func() (any, error) {
		loadCtx, cancel := detachedCacheCtx(ctx, 5*time.Second)
		defer cancel()
		if rs, ok := s.store.(ReadStore); ok {
			has, err := rs.HasPrivateDocs(loadCtx, repoID, userID)
			if err != nil {
				return nil, err
			}
			return has, nil
		}
		return false, nil
	})
	if err != nil {
		// An indeterminate answer must not route a private-docs owner to the public fast track.
		return true
	}
	has, _ := v.(bool)
	return has
}
