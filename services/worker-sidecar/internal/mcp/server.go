package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/opengits/worker-sidecar/internal/rsg"
)

// Handshake/discovery methods are quota-free; resources/read intentionally consumes quota.
var freeProtocolMethods = map[string]bool{
	"initialize":                true,
	"tools/list":                true,
	"prompts/list":              true,
	"resources/list":            true,
	"resources/templates/list":  true,
	"prompts/get":               true,
	"completion/complete":       true,
	"ping":                      true,
	"notifications/initialized": true,
	"notifications/cancelled":   true,
	"server/discover":           true,
}

func isFreeMethod(method string) bool {
	if freeProtocolMethods[method] {
		return true
	}
	return strings.HasPrefix(method, "notifications/")
}

type jsonRpcBody struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`

	Meta map[string]json.RawMessage `json:"-"`
}

func (b *jsonRpcBody) UnmarshalJSON(data []byte) error {
	type alias struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	b.JSONRPC, b.ID, b.Method, b.Params = a.JSONRPC, a.ID, a.Method, a.Params
	if len(a.Params) > 0 {
		var probe struct {
			Meta map[string]json.RawMessage `json:"_meta"`
		}
		if err := json.Unmarshal(a.Params, &probe); err == nil {
			b.Meta = probe.Meta
		}
	}
	return nil
}

type server struct {
	cfg     Config
	store   Store
	limiter *RateLimiter
	proxy   *http.Client

	reader *readService

	routeCheckCache  *ttlCache
	privateDocsCache *ttlCache

	tokenCache       *ttlCache
	sessionAuthCache *ttlCache
	userQuotaCache   *ttlCache

	bundleCache *ttlCache

	projectionStore *ProjectionStore

	toolRegistry *ToolRegistry
	hubRegistry  *HubToolRegistry

	meterThrottle       *meterThrottle
	clientIdentityCache *ttlCache
}

type MCPServer struct {
	HttpServer *http.Server
	server     *server
}

// SetGraphBackfiller registers an in-process RSG builder so the unified sidecar avoids
// loopback HTTP self-calls on cold MCP symbol graph misses.
func (m *MCPServer) SetGraphBackfiller(fn func(ctx context.Context, owner, repo, sha string) *rsg.SemanticGraphArtifact) {
	if m != nil && m.server != nil && m.server.reader != nil {
		m.server.reader.graphBackfiller = fn
	}
}

func (m *MCPServer) Shutdown(ctx context.Context) error {
	if m == nil || m.server == nil {
		return nil
	}
	if st, ok := m.server.store.(interface{ StopTelemetryBatcher() }); ok {
		st.StopTelemetryBatcher()
	}

	m.server.limiter.FlushPending()
	if m.HttpServer == nil {
		return nil
	}
	return m.HttpServer.Shutdown(ctx)
}

func NewMCPServer(cfg Config, pool *pgxpool.Pool, searchEngine SearchEngine) *MCPServer {
	var store *pgxStore
	if pool != nil {
		store = NewPgxStoreWithPool(pool, cfg, searchEngine)
	} else if cfg.DatabaseURL != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		var err error
		store, err = newPgxStore(ctx, cfg)
		cancel()
		if err != nil {
			log.Fatalf("[mcp-sidecar] failed to init pgx pool: %v", err)
		}
		if searchEngine != nil {
			store.searchEngine = searchEngine
		}
	}

	srv := newServer(cfg, store)

	httpServer := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.routes(http.HandlerFunc(srv.handleRoot)),
		ReadHeaderTimeout: 10 * time.Second,
	}

	return &MCPServer{
		HttpServer: httpServer,
		server:     srv,
	}
}

func newServer(cfg Config, store Store) *server {
	s := &server{
		cfg:                 cfg,
		store:               store,
		limiter:             NewRateLimiter(store),
		routeCheckCache:     newTTLCache(60*time.Second, 512),
		privateDocsCache:    newTTLCache(60*time.Second, 1024),
		tokenCache:          newTTLCache(5*time.Minute, 2048),
		sessionAuthCache:    newTTLCache(5*time.Minute, 2048),
		userQuotaCache:      newTTLCache(60*time.Second, 2048),
		bundleCache:         newTTLCache(60*time.Second, 256),
		projectionStore:     newProjectionStore(),
		toolRegistry:        defaultToolRegistry(),
		hubRegistry:         defaultHubToolRegistry(),
		meterThrottle:       newMeterThrottle(),
		clientIdentityCache: newTTLCache(24*time.Hour, 4096),
		proxy: &http.Client{
			Timeout: time.Duration(cfg.ProxyTimeoutMs) * time.Millisecond,
			Transport: &http.Transport{
				MaxIdleConns:          16,
				MaxIdleConnsPerHost:   16, // Override default MaxIdleConnsPerHost=2 so upstream keep-alive pooling works for single-host proxying.
				IdleConnTimeout:       90 * time.Second,
				ResponseHeaderTimeout: time.Duration(cfg.ProxyTimeoutMs) * time.Millisecond,
			},
		},
	}
	if rs, ok := store.(ReadStore); ok {
		s.reader = newReadServiceWithConfig(rs, cfg)
	}
	return s
}

func (s *server) routes(root http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeRawJSON(w, http.StatusOK, `{"status":"ok"}`)
	})
	mux.HandleFunc("POST /v1/repo-cache/invalidate", s.handleRepoCacheInvalidate)

	mux.Handle("/", root)
	return mux
}

type repoCacheInvalidateReq struct {
	RepositoryID string `json:"repositoryId"`
	Owner        string `json:"owner"`
	Repo         string `json:"repo"`
	UserID       string `json:"userId"`
}

func (s *server) handleRepoCacheInvalidate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("x-internal-token")
	if token == "" {
		if auth := r.Header.Get("authorization"); strings.HasPrefix(auth, "Bearer ") {
			token = strings.TrimPrefix(auth, "Bearer ")
		}
	}
	if !tokenEquals(token, s.cfg.InternalToken) {
		writeRawJSON(w, http.StatusUnauthorized, `{"error":"unauthorized"}`)
		return
	}

	var req repoCacheInvalidateReq
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeRawJSON(w, http.StatusBadRequest, `{"error":"invalid json"}`)
			return
		}
	}
	if req.RepositoryID == "" && (req.Owner == "" || req.Repo == "") && req.UserID == "" {
		writeRawJSON(w, http.StatusBadRequest, `{"error":"repositoryId, owner/repo or userId is required"}`)
		return
	}

	s.invalidateRepoViews(req.RepositoryID, req.Owner, req.Repo)
	s.invalidateUserBookshelf(req.UserID)

	writeRawJSON(w, http.StatusOK, `{"ok":true}`)
}

func (s *server) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		setMCPCors(w)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if r.Method == http.MethodGet {
		owner, repo, isSingleRepo := singleRepoSegments(r.URL.Path)
		isHub := isHubPath(r.URL.Path)
		bundleID, isBundle := bundleSegments(r.URL.Path)

		switch {
		case isSingleRepo:
			s.handleRepoDiscovery(w, r, owner, repo)
			return
		case isHub:
			s.handleHubDiscovery(w, r)
			return
		case isBundle:
			s.handleBundleDiscovery(w, r, bundleID)
			return
		default:
			writeRawJSON(w, http.StatusNotFound, `{"error":"MCP route not found"}`)
			return
		}
	}

	if r.Method != http.MethodPost {
		writeRawJSON(w, http.StatusMethodNotAllowed, `{"error":"Method not allowed"}`)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		writeRawJSON(w, http.StatusBadRequest, `{"error":"failed to read request body"}`)
		return
	}

	ctx := r.Context()
	auth, authStatus, authMsg := s.resolveRequestAuth(ctx, r)
	if auth == nil {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSONRPCError(w, authStatus, -32000, authMsg, nil)
		return
	}
	rec := auth.rec

	var rpc jsonRpcBody
	_ = json.Unmarshal(body, &rpc)
	method := rpc.Method

	clientName, clientVer, explicitUpgrade := s.resolveClientIdentity(ctx, rec, r, rpc)
	r = r.WithContext(withResolvedClient(ctx, clientName, clientVer))
	ctx = r.Context()

	s.fireAndForget(rec, r, clientName, clientVer, explicitUpgrade)

	owner, repo, isSingleRepo := singleRepoSegments(r.URL.Path)
	isHub := isHubPath(r.URL.Path)
	bundleID, isBundle := bundleSegments(r.URL.Path)

	era := detectEra(rpc.Meta)
	switch {
	case isHub:
		era.ServerName = "opengits-user-hub"
	case isBundle:
		era.ServerName = "opengits-mcp-bundle"
	default:
		era.ServerName = "opengits-mcp-sidecar"
	}
	if !validateModernEra(w, rpc.ID, rpc.Meta, era) {
		return
	}
	if era.Modern {

		// Reject legacy handshake, ping, and logging methods in the stateless modern era per MCP spec.
		switch method {
		case "initialize", "ping", "logging/setLevel":
			writeJSONRPCError(w, http.StatusOK, -32601,
				"Method not found: "+method+" was removed in protocol "+modernProtocolVersion, rpc.ID)
			return
		}
	}

	if method == "server/discover" {
		s.handleServerDiscover(w, rpc.ID, era)
		return
	}

	switch {
	case method == "ping":
		setMCPCors(w)

		// Echo the JSON-RPC request id (defaulting to null literal) because MCP clients treat id:null mismatches as timeouts.
		id := []byte("null")
		if len(rpc.ID) > 0 {
			id = rpc.ID
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(id) + `,"result":{}}`))
		return
	case strings.HasPrefix(method, "notifications/"):
		setMCPCors(w)
		w.WriteHeader(http.StatusAccepted)
		return
	}

	if method == "prompts/list" {
		s.handleNativePromptsList(w, rpc.ID, era)
		return
	}
	if method == "prompts/get" {
		s.handleNativePromptsGet(w, rpc.Params, rpc.ID, era)
		return
	}
	if method == "resources/templates/list" {
		s.handleResourceTemplatesList(w, rpc.ID, era)
		return
	}
	if method == "completion/complete" {
		s.handleCompletionComplete(ctx, w, rpc.Params, rpc.ID, rec.UserID, era)
		return
	}

	if isSingleRepo && (method == "initialize" || method == "tools/list" || method == "resources/list") {
		if method == "resources/list" {
			s.handleRepoResourcesList(w, r, rpc.ID, owner, repo, rec.UserID, era)
			return
		}
		if _, blocked := s.checkRepoGate(w, r, owner, repo, rec.UserID, rpc.ID); blocked {
			return
		}
		if method == "initialize" {
			s.handleNativeInitialize(w, body, rpc.ID)
		} else {
			s.handleNativeToolsList(w, rpc.ID, era)
		}
		return
	}

	if isHub && (method == "initialize" || method == "tools/list" || method == "resources/list") {
		switch method {
		case "initialize":
			s.handleHubInitialize(w, body, rpc.ID)
		case "tools/list":
			s.handleHubToolsList(w, rpc.ID, era)
		case "resources/list":
			s.handleHubResourcesList(w, rpc.ID, era)
		}
		return
	}

	if isBundle && (method == "initialize" || method == "tools/list" || method == "resources/list") {
		switch method {
		case "initialize":
			s.handleBundleInitialize(w, r.Context(), bundleID, body, rpc.ID)
		case "tools/list":
			s.handleBundleToolsList(w, rpc.ID, era)
		case "resources/list":
			s.handleBundleResourcesList(w, r, rpc.ID, bundleID, era)
		}
		return
	}

	if isFreeMethod(method) {
		writeJSONRPCError(w, http.StatusOK, -32601, "Method not found: "+method, rpc.ID)
		return
	}

	quota, err := s.cachedGetUserQuota(ctx, rec.UserID)
	if err != nil {
		quota = UserQuota{Role: "USER", RpmLimit: 30, DailyLimit: 100, TokenCap: 4000}
	}
	if auth.role != "" {
		quota.Role = auth.role
	}
	quota = quota.Effective()
	if !auth.quotaChecked {
		result := s.limiter.Check(ctx, rec.UserID, quota, time.Now())
		if !result.Allowed {
			for k, v := range result.Headers {
				w.Header().Set(k, v)
			}
			writeRawJSON(w, result.Status, result.ErrorFmt)
			return
		}
	}

	if isBundle {
		if s.tryNativeBundle(w, r, body, rpc, bundleID, rec.UserID, quota, era) {
			return
		}
	}

	if isHub {
		if method == "resources/read" {
			var rParams struct {
				URI string `json:"uri"`
			}
			_ = json.Unmarshal(rpc.Params, &rParams)
			if rParams.URI == "hub://overview" {
				text := s.reader.runHubOverview(ctx, rec.UserID)
				setMCPCors(w)
				result := map[string]any{
					"contents": []map[string]any{
						{
							"uri":      "hub://overview",
							"mimeType": "text/markdown",
							"text":     text,
						},
					},
				}
				if era.Modern {

					result["resultType"] = resultTypeComplete
					result["ttlMs"] = modernListTTLMs
					result["cacheScope"] = modernCacheScope
					result["_meta"] = map[string]any{
						metaKeyServerInfo: ServerInfo{Name: era.ServerName, Version: "1.0.0"},
					}
				}
				writeJSONRPCResponse(w, rpc.ID, result)
				return
			}
			if s.handleOpenGitsResourceRead(ctx, w, rpc.ID, rec.UserID, clientNameFromRequest(r), rParams.URI, quota, era) {
				return
			}
			writeJSONRPCError(w, http.StatusOK, -32602, "Resource not found: "+rParams.URI, rpc.ID)
			return
		}
		if s.tryNativeHub(w, r, body, rpc, rec.UserID, quota, era) {
			return
		}
	}

	if method == "resources/read" {
		var rParams struct {
			URI string `json:"uri"`
		}
		_ = json.Unmarshal(rpc.Params, &rParams)
		if s.handleOpenGitsResourceRead(ctx, w, rpc.ID, rec.UserID, clientNameFromRequest(r), rParams.URI, quota, era) {
			return
		}
		writeJSONRPCError(w, http.StatusOK, -32602, "Resource not found: "+rParams.URI, rpc.ID)
		return
	}

	if s.tryNativeRead(w, r, body, rpc, rec.UserID, quota, era) {
		return
	}

	if method == "tools/call" {
		var params toolsCallParams
		_ = json.Unmarshal(rpc.Params, &params)
		writeJSONRPCError(w, http.StatusOK, -32602, "Unknown or unsupported tool: "+params.Name, rpc.ID)
		return
	}
	writeJSONRPCError(w, http.StatusOK, -32601, "Method not found: "+method, rpc.ID)
}
