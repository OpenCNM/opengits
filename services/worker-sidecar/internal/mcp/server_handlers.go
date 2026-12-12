package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

func standardCapabilities() ServerCapabilities {
	return ServerCapabilities{
		Tools:       ToolsCapability{ListChanged: false},
		Resources:   ResourcesCapability{Subscribe: false, ListChanged: false},
		Prompts:     PromptsCapability{ListChanged: false},
		Completions: &CompletionsCapability{},
	}
}

func (s *server) handleServerDiscover(w http.ResponseWriter, id json.RawMessage, era eraInfo) {
	res := DiscoverResult{
		SupportedVersions: []string{modernProtocolVersion},
		Capabilities:      standardCapabilities(),
	}
	res.setModernEnvelope(era, true)
	writeJSONRPCResponse(w, id, res)
}

func (s *server) handleNativeInitialize(w http.ResponseWriter, body []byte, id json.RawMessage) {
	writeJSONRPCResponse(w, id, InitializeResult{
		ProtocolVersion: negotiateLegacyVersion(body),
		Capabilities:    standardCapabilities(),
		ServerInfo: ServerInfo{
			Name:    "opengits-mcp-sidecar",
			Version: "1.0.0",
		},
	})
}

func (s *server) handleNativeToolsList(w http.ResponseWriter, id json.RawMessage, era eraInfo) {
	writePrecomputedList(w, id, era, nativeToolsListCache)
}

func (s *server) handleHubInitialize(w http.ResponseWriter, body []byte, id json.RawMessage) {
	writeJSONRPCResponse(w, id, InitializeResult{
		ProtocolVersion: negotiateLegacyVersion(body),
		Capabilities:    standardCapabilities(),
		ServerInfo: ServerInfo{
			Name:    "opengits-user-hub",
			Version: "1.0.0",
		},
	})
}

func (s *server) handleHubToolsList(w http.ResponseWriter, id json.RawMessage, era eraInfo) {
	writePrecomputedList(w, id, era, hubToolsListCache)
}

func (s *server) handleHubResourcesList(w http.ResponseWriter, id json.RawMessage, era eraInfo) {
	res := ResourcesListResult{
		Resources: NativeHubResourcesList,
	}
	res.setModernEnvelope(era, true)
	writeJSONRPCResponse(w, id, res)
}

func (s *server) handleNativePromptsList(w http.ResponseWriter, id json.RawMessage, era eraInfo) {
	res := PromptsListResult{
		Prompts: NativePromptsList,
	}
	res.setModernEnvelope(era, true)
	writeJSONRPCResponse(w, id, res)
}

func (s *server) handleNativePromptsGet(w http.ResponseWriter, params json.RawMessage, id json.RawMessage, era eraInfo) {
	var req struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	_ = json.Unmarshal(params, &req)
	name := strings.TrimSpace(req.Name)
	args := make(map[string]string)
	for k, v := range req.Arguments {
		if v != nil {
			args[k] = fmt.Sprint(v)
		}
	}

	repoSuffix := ""
	if repo, ok := args["repository"]; ok && strings.TrimSpace(repo) != "" {
		repoSuffix = fmt.Sprintf(", repository=\"%s\"", strings.TrimSpace(repo))
	}

	var res GetPromptResult
	switch name {
	case "deep_dive", "explain-architecture":
		topic := "this repository"
		if t, ok := args["topic"]; ok && strings.TrimSpace(t) != "" {
			topic = strings.TrimSpace(t)
		}
		summaryPart := "concise 3-5 bullet architectural summary"
		if args["detail"] != "brief" {
			summaryPart = "layered architecture diagram, ExecutionSpine call chains, core contracts, invariants/gotchas, and trade-offs"
		}
		text := fmt.Sprintf(`Analyze the architecture of %q with minimal token overhead:
1. Call browse(view="architecture"%s) to get the C4 topology & cross-file ExecutionSpine.
2. Call search(query=%q, filter="all", detail="locator"%s) to locate matching sections, AST symbols, and gotchas.
3. Drill into key symbols via read_code(symbol=..., aspect="architecture"%s) for 2-hop blast radius (or symbol+to_symbol to trace call paths) and read(target="path#heading"%s) for design rationale.
4. Synthesize a grounded %s citing exact file#Symbol anchors.`, topic, repoSuffix, topic, repoSuffix, repoSuffix, repoSuffix, summaryPart)

		res = GetPromptResult{
			Description: "Deep dive into architecture and core implementation",
			Messages: []PromptMessage{
				{Role: "user", Content: PromptContent{Type: "text", Text: text}},
			},
		}

	case "code_review", "scaffold-project":
		goal := "target feature"
		if g, ok := args["goal"]; ok && strings.TrimSpace(g) != "" {
			goal = strings.TrimSpace(g)
		}
		text := fmt.Sprintf(`Plan or review implementation for %q:
1. Call search(query=%q, filter="all"%s) and search(query=%q, filter="gotchas"%s) to collect matching APIs, AST contracts, and migration pitfalls.
2. For each modified or depended symbol, inspect read_code(symbol=..., aspect="contract"%s) and aspect="architecture" to verify signatures, 2-hop callers/callees, and behavioral test contracts.
3. Read only the relevant sections via read(target="path#heading"%s).
4. Produce a grounded implementation/review checklist with BLOCKER/MAJOR/MINOR risks and exact file#Symbol references.`, goal, goal, repoSuffix, goal, repoSuffix, repoSuffix, repoSuffix)

		res = GetPromptResult{
			Description: "Scaffold project or review implementation",
			Messages: []PromptMessage{
				{Role: "user", Content: PromptContent{Type: "text", Text: text}},
			},
		}

	case "breaking_changes", "audit-breaking-changes":
		target := "upgrade / migration"
		if t, ok := args["target"]; ok && strings.TrimSpace(t) != "" {
			target = strings.TrimSpace(t)
		}
		text := fmt.Sprintf(`Audit breaking changes & gotchas for %q:
1. Call search(query=%q, filter="gotchas", detail="locator"%s).
2. Verify affected API signatures and 2-hop blast radius via read_code(symbol=..., aspect="architecture"%s).
3. Read targeted warning sections via read(target="path#heading"%s).
4. Output affected APIs, breaking invariants, migration steps, and BLOCKER/MAJOR/MINOR severity.`, target, target, repoSuffix, repoSuffix, repoSuffix)

		res = GetPromptResult{
			Description: "Audit breaking changes & migration risks",
			Messages: []PromptMessage{
				{Role: "user", Content: PromptContent{Type: "text", Text: text}},
			},
		}

	case "explore_concept", "learn-path":
		concept := "core concept"
		if c, ok := args["concept"]; ok && strings.TrimSpace(c) != "" {
			concept = strings.TrimSpace(c)
		}
		text := fmt.Sprintf(`Progressively master %q:
1. Call read(concept=%q, action="path"%s) for the prerequisite chain.
2. Inspect key nodes with read(concept=..., action="details"%s), then ground each mechanism in physical source via read_code(symbol=..., aspect="contract"%s).
3. Summarize the mental model, key invariants, and exact file#Symbol pointers.`, concept, concept, repoSuffix, repoSuffix, repoSuffix)

		res = GetPromptResult{
			Description: "Master concept progressively",
			Messages: []PromptMessage{
				{Role: "user", Content: PromptContent{Type: "text", Text: text}},
			},
		}

	case "replicate_architecture", "design-blueprint":
		goal := "target system architecture"
		if g, ok := args["goal"]; ok && strings.TrimSpace(g) != "" {
			goal = strings.TrimSpace(g)
		}
		text := fmt.Sprintf(`Design an implementation-ready architecture blueprint for %q grounded in real reference code:
1. Call browse(view="architecture"%s) on each reference repository to map subsystem boundaries, C4 topology, and Core Contracts.
2. For each core state/protocol type (e.g., Session, Engine, State, Op, Event), call read_code(symbol=..., aspect="contract"%s) and aspect="architecture" to collect exact type fields, co-located methods, upstream importers, and embedded Gotcha invariants.
3. Call search(query=%q, filter="gotchas", detail="locator"%s) to surface concurrency, lifecycle, and failure-mode invariants that must not be violated.
4. Trace critical end-to-end execution paths via read_code(symbol=<entry>, to_symbol=<sink>%s).
5. Deliver a concise engineering blueprint: (a) directory & module layout, (b) core data contracts & state transitions, (c) mandatory invariants & edge cases, and (d) minimal incremental implementation loops citing exact reference file#Symbol anchors.`, goal, repoSuffix, repoSuffix, goal, repoSuffix, repoSuffix)

		res = GetPromptResult{
			Description: "Extract implementation-ready architecture blueprint from reference repositories",
			Messages: []PromptMessage{
				{Role: "user", Content: PromptContent{Type: "text", Text: text}},
			},
		}

	default:
		writeJSONRPCError(w, http.StatusOK, -32602, "Prompt not found: "+name, id)
		return
	}

	res.setModernEnvelope(era, true)
	writeJSONRPCResponse(w, id, res)
}

func buildSingleRepoResourceList(repo *RepoRow, owner, repoName string) []ResourceDefinition {
	base := ""
	if repo != nil && repo.Owner != "" && repo.Repo != "" {
		base = openGitsRepoSegment(*repo)
	} else {
		base = fmt.Sprintf("opengits://%s/%s", owner, repoName)
		repo = &RepoRow{Owner: owner, Repo: repoName}
	}
	return []ResourceDefinition{
		{URI: base + "/toc", Name: "repo_toc", Title: "Table of Contents", MimeType: "text/markdown"},
		{URI: base + "/architecture", Name: "repo_architecture", Title: "Architecture & ExecutionSpine", MimeType: "text/markdown"},
		{URI: base + "/gotchas", Name: "repo_gotchas", Title: "Breaking Changes & Gotchas", MimeType: "text/markdown"},
	}
}

func (s *server) handleRepoResourcesList(w http.ResponseWriter, r *http.Request, id json.RawMessage, owner, repoName, userID string, era eraInfo) {
	var repoRow *RepoRow
	if s.reader != nil {
		var blocked bool
		repoRow, blocked = s.checkRepoGate(w, r, owner, repoName, userID, id)
		if blocked {
			return
		}
	}
	res := ResourcesListResult{
		Resources: buildSingleRepoResourceList(repoRow, owner, repoName),
	}
	res.setModernEnvelope(era, true)
	writeJSONRPCResponse(w, id, res)
}

func (s *server) handleBundleResourcesList(w http.ResponseWriter, r *http.Request, id json.RawMessage, bundleID string, era eraInfo) {
	bundle, err := s.cachedLookupBundle(r.Context(), bundleID)
	if err != nil || bundle == nil {
		writeJSONRPCError(w, http.StatusNotFound, -32000, "McpBundle not found", id)
		return
	}
	var resources []ResourceDefinition
	for _, rp := range bundle.Repositories {
		row := RepoRow{Owner: rp.Owner, Repo: rp.Repo}
		resources = append(resources, buildSingleRepoResourceList(&row, rp.Owner, rp.Repo)...)
	}
	if resources == nil {
		resources = []ResourceDefinition{}
	}
	res := ResourcesListResult{Resources: resources}
	res.setModernEnvelope(era, true)
	writeJSONRPCResponse(w, id, res)
}

func (s *server) handleRepoDiscovery(w http.ResponseWriter, r *http.Request, owner, repo string) {
	setMCPCors(w)
	repoRow := s.cachedDefaultBranchRepo(r.Context(), owner, repo)
	if repoRow == nil {
		writeRawJSON(w, http.StatusNotFound, `{"error":"Repository not found"}`)
		return
	}
	if repoRow.McpStatus == "PAUSED" {
		writeRawJSON(w, http.StatusServiceUnavailable, `{"error":"MCP service for this repository is currently paused by administrator"}`)
		return
	}

	var userID string
	hasAuthInput := extractBearerToken(r) != "" || extractSessionCookie(r) != "" || (s.isValidInternalTokenHeader(r) && strings.TrimSpace(r.Header.Get("x-mcp-user-id")) != "")
	if hasAuthInput {
		auth, status, msg := s.resolveRequestAuth(r.Context(), r)
		if auth == nil {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeRawJSON(w, status, fmt.Sprintf(`{"error":%s}`, jsonString(msg)))
			return
		}
		userID = auth.userID
		s.fireAndForgetDiscovery(auth.rec, r)
	}

	if !repoRow.IsPublic {
		if userID == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeRawJSON(w, http.StatusUnauthorized, `{"error":"Unauthorized: authentication required"}`)
			return
		}
		if rs, ok := s.store.(ReadStore); ok {
			allowed, _ := rs.HasSavedRepoAccess(r.Context(), repoRow.ID, userID)
			if !allowed {
				writeRawJSON(w, http.StatusNotFound, `{"error":"Repository not found"}`)
				return
			}
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	resp := map[string]any{
		"name":        fmt.Sprintf("opengits-%s-%s", owner, repo),
		"version":     "1.0.0",
		"description": fmt.Sprintf("MCP Server and Knowledge Hub for %s/%s", owner, repo),
		"status":      "READY",
		"endpoints": map[string]string{
			"rpc":     fmt.Sprintf("/api/mcp/%s/%s", owner, repo),
			"llmsTxt": fmt.Sprintf("/api/llms-txt/%s/%s", owner, repo),
		},
		"capabilities": map[string]any{
			"tools": NativeAllToolNames,
			"resources": []string{
				fmt.Sprintf("opengits://%s/%s/toc", owner, repo),
				fmt.Sprintf("opengits://%s/%s/architecture", owner, repo),
				fmt.Sprintf("opengits://%s/%s/gotchas", owner, repo),
				fmt.Sprintf("opengits://%s/%s/symbol/{symbol}", owner, repo),
			},
		},
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *server) handleHubDiscovery(w http.ResponseWriter, r *http.Request) {
	setMCPCors(w)
	auth, status, msg := s.resolveRequestAuth(r.Context(), r)
	if auth == nil {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeRawJSON(w, status, fmt.Sprintf(`{"error":%s}`, jsonString(msg)))
		return
	}
	s.fireAndForgetDiscovery(auth.rec, r)

	var manifests []map[string]any
	if s.reader != nil {
		manifests = s.reader.buildHubManifests(r.Context(), auth.userID)
	}
	if manifests == nil {
		manifests = []map[string]any{}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	resp := map[string]any{
		"name":           "opengits-user-hub",
		"version":        "1.0.0",
		"description":    fmt.Sprintf("Unified OpenGits Hub MCP. Contains %d tutorials with full Capability Manifests plus 4 orthogonal high-leverage engineering tools (browse, search, read, read_code) searchable per-tutorial or across the whole Hub.", len(manifests)),
		"tutorialsCount": len(manifests),
		"manifests":      manifests,
		"rpc":            "/api/mcp/hub",
		"tools":          NativeAllToolNames,
	}
	_ = json.NewEncoder(w).Encode(resp)
}
