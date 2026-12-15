package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/opengits/worker-sidecar/internal/platform/authtoken"
	"github.com/opengits/worker-sidecar/internal/platform/metrics"
)

type requestAuthContext struct {
	userID       string
	role         string
	quotaChecked bool
	rec          *TokenRecord
}

func (s *server) isValidInternalTokenHeader(r *http.Request) bool {
	if s == nil || authtoken.RefuseInsecureDefault(s.cfg.InternalToken, s.cfg.AppEnv) {
		return false
	}
	return tokenEquals(r.Header.Get("x-internal-token"), s.cfg.InternalToken)
}

func extractSessionCookie(r *http.Request) string {
	raw := r.Header.Get("Cookie")
	if raw != "" && (strings.Contains(raw, "next-auth.session-token") || strings.Contains(raw, "__Secure-next-auth.session-token")) {
		return raw
	}
	var parts []string
	for _, c := range r.Cookies() {
		if strings.HasPrefix(c.Name, "next-auth.session-token") || strings.HasPrefix(c.Name, "__Secure-next-auth.session-token") {
			parts = append(parts, c.Name+"="+c.Value)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "; ")
	}
	return ""
}

type verifySessionResponse struct {
	Valid  bool    `json:"valid"`
	UserID string  `json:"userId"`
	Error  *string `json:"error,omitempty"`
}

func (s *server) verifySessionWithWeb(ctx context.Context, rawCookie string) (string, error) {
	if authtoken.RefuseInsecureDefault(s.cfg.InternalToken, s.cfg.AppEnv) || strings.TrimSpace(s.cfg.InternalToken) == "" {
		return "", fmt.Errorf("internal token unavailable for session verification")
	}
	targetURL := s.cfg.webBaseURL() + "/api/internal/auth/verify-session"
	bodyBytes, _ := json.Marshal(map[string]string{"cookie": rawCookie})
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-internal-token", s.cfg.InternalToken)

	client := s.proxy
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("verify session request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("verify session status %d", resp.StatusCode)
	}
	var result verifySessionResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&result); err != nil {
		return "", fmt.Errorf("failed to decode verify-session response: %w", err)
	}
	if !result.Valid || strings.TrimSpace(result.UserID) == "" {
		return "", fmt.Errorf("session invalid")
	}
	return strings.TrimSpace(result.UserID), nil
}

func (s *server) resolveSessionCookieUserID(ctx context.Context, r *http.Request) (string, bool) {
	rawCookie := extractSessionCookie(r)
	if rawCookie == "" {
		return "", false
	}
	cookieHash := sha256Hex(rawCookie)
	if s.sessionAuthCache != nil {
		v, err := s.sessionAuthCache.getOrLoadWithCustomTTL(cookieHash, func() (any, time.Duration, error) {
			loadCtx, cancel := detachedCacheCtx(ctx, 5*time.Second)
			defer cancel()
			uid, verr := s.verifySessionWithWeb(loadCtx, rawCookie)
			if verr != nil {
				return nil, 0, verr
			}
			if uid == "" {
				return nil, 10 * time.Second, nil
			}
			return uid, 5 * time.Minute, nil
		})
		if err == nil {
			if uid, ok := v.(string); ok && uid != "" {
				return uid, true
			}
		}
		return "", false
	}
	uid, err := s.verifySessionWithWeb(ctx, rawCookie)
	return uid, err == nil && uid != ""
}

func (s *server) resolveRequestAuth(ctx context.Context, r *http.Request) (*requestAuthContext, int, string) {
	if s.isValidInternalTokenHeader(r) {
		if forwardedUID := strings.TrimSpace(r.Header.Get("x-mcp-user-id")); forwardedUID != "" {
			rec := &TokenRecord{UserID: forwardedUID}
			if token := extractBearerToken(r); token != "" {
				if tokRec, err := s.cachedLookupToken(ctx, sha256Hex(token)); err == nil && tokRec != nil && tokRec.UserID == forwardedUID {
					rec = tokRec
				}
			}
			return &requestAuthContext{
				userID:       forwardedUID,
				role:         strings.TrimSpace(r.Header.Get("x-mcp-user-role")),
				quotaChecked: strings.TrimSpace(r.Header.Get(s.cfg.UpstreamSkipHeader)) == "1" || strings.TrimSpace(r.Header.Get("x-mcp-quota-checked")) == "1",
				rec:          rec,
			}, http.StatusOK, ""
		}
	}

	if token := extractBearerToken(r); token != "" {
		rec, err := s.cachedLookupToken(ctx, sha256Hex(token))
		if err != nil || rec == nil {
			return nil, http.StatusUnauthorized, "Unauthorized: invalid or revoked API token"
		}
		return &requestAuthContext{
			userID: rec.UserID,
			rec:    rec,
		}, http.StatusOK, ""
	}

	if uid, ok := s.resolveSessionCookieUserID(ctx, r); ok {
		return &requestAuthContext{
			userID: uid,
			rec:    &TokenRecord{UserID: uid},
		}, http.StatusOK, ""
	}

	return nil, http.StatusUnauthorized, "Unauthorized: authentication required"
}

func (s *server) cachedLookupToken(ctx context.Context, tokenHash string) (*TokenRecord, error) {
	v, err := s.tokenCache.getOrLoadWithCustomTTL(tokenHash, func() (any, time.Duration, error) {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		rec, qerr := s.store.LookupToken(loadCtx, tokenHash)
		if qerr != nil {
			return nil, 0, qerr
		}
		if rec == nil {

			return nil, 10 * time.Second, nil
		}

		return rec, 5 * time.Minute, nil
	})
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, nil
	}
	rec, ok := v.(*TokenRecord)
	if !ok || rec == nil {
		return nil, nil
	}
	return rec, nil
}

func (s *server) cachedGetUserQuota(ctx context.Context, userID string) (UserQuota, error) {
	v, err := s.userQuotaCache.getOrLoad(userID, func() (any, error) {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		quota, qerr := s.store.GetUserQuota(loadCtx, userID)
		if qerr != nil {
			return nil, qerr
		}
		return quota, nil
	})
	if err != nil {
		return UserQuota{}, err
	}
	if q, ok := v.(UserQuota); ok {
		return q, nil
	}
	return UserQuota{}, fmt.Errorf("unexpected quota type in cache")
}

func (s *server) cachedDefaultBranchRepo(ctx context.Context, owner, repo string) *RepoRow {
	rs, ok := s.store.(ReadStore)
	if !ok {
		return nil
	}
	v, err := s.routeCheckCache.getOrLoad(joinCacheKey("route", strings.ToLower(owner), strings.ToLower(repo)), func() (any, error) {
		loadCtx, cancel := detachedCacheCtx(ctx, 5*time.Second)
		defer cancel()
		row, qerr := rs.FindDefaultBranchRepo(loadCtx, owner, repo, defaultBranchFromEnv())
		if qerr != nil {
			// Return error without caching so transient DB/cancellation failures never poison valid repos as 60s 404s.
			fmt.Fprintf(os.Stderr, "[mcp-sidecar] FindDefaultBranchRepo(%s/%s) error: %v\n", owner, repo, qerr)
			return nil, qerr
		}
		return row, nil
	})
	if err != nil {
		return nil
	}
	row, _ := v.(*RepoRow)
	return row
}

func (s *server) checkRepoGate(w http.ResponseWriter, r *http.Request, owner, repo, userID string, id json.RawMessage) (*RepoRow, bool) {
	rs, ok := s.store.(ReadStore)
	if !ok {
		return nil, false
	}
	repoRow := s.cachedDefaultBranchRepo(r.Context(), owner, repo)
	if repoRow == nil {
		writeJSONRPCError(w, http.StatusNotFound, -32000, "Repository not found", id)
		return nil, true
	}
	if repoRow.McpStatus == "PAUSED" {
		writeJSONRPCError(w, http.StatusServiceUnavailable, -32000,
			"MCP service for this repository is currently paused by administrator", id)
		return repoRow, true
	}
	if !repoRow.IsPublic {
		allowed, _ := rs.HasSavedRepoAccess(r.Context(), repoRow.ID, userID)
		if !allowed {
			writeJSONRPCError(w, http.StatusForbidden, -32001, "Forbidden: Repository is private", id)
			return repoRow, true
		}
	}
	return repoRow, false
}

func defaultBranchFromEnv() string {
	if v := os.Getenv("DEFAULT_BRANCH"); v != "" {
		return v
	}
	return "main"
}

func clientNameFromRequest(r *http.Request) string {
	if name, _, ok := resolvedClientFromContext(r.Context()); ok && name != "" {
		return name
	}
	name := firstNonEmpty(r.Header.Get("X-Mcp-Client-Name"), r.Header.Get("Mcp-Client-Name"), r.Header.Get("User-Agent"))
	if name == "" {
		return "Unknown Client"
	}
	return normalizeClientName(name)
}

func writeJSONRPCError(w http.ResponseWriter, status, code int, message string, id json.RawMessage) {
	setMCPCors(w)
	idStr := "null"
	if len(id) > 0 {
		idStr = string(id)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"jsonrpc":"2.0","error":{"code":%d,"message":%s},"id":%s}`,
		code, jsonString(message), idStr)
}

type callToolResultEnvelope struct {
	Content []callToolContent `json:"content"`
	IsError bool              `json:"isError,omitempty"`
	modernResultFields
}

type callToolContent struct {
	Type        string `json:"type"`
	Text        string `json:"text,omitempty"`
	URI         string `json:"uri,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

// Preserve struct field order (content before isError) for byte-identical legacy JSON-RPC wire output.
func writeCallToolResult(w http.ResponseWriter, id json.RawMessage, result readResult, era eraInfo) {
	setMCPCors(w)
	items := make([]callToolContent, 0, 1+len(result.ResourceLinks))
	items = append(items, callToolContent{Type: "text", Text: result.Text})
	if !result.IsError {
		for _, rl := range result.ResourceLinks {
			if strings.TrimSpace(rl.URI) == "" {
				continue
			}
			mime := rl.MimeType
			if mime == "" {
				mime = "text/markdown"
			}
			items = append(items, callToolContent{
				Type:        "resource_link",
				URI:         rl.URI,
				Name:        rl.Name,
				Description: rl.Description,
				MimeType:    mime,
			})
		}
	}
	envelope := callToolResultEnvelope{
		Content: items,
		IsError: result.IsError,
	}
	envelope.setModernEnvelope(era, false)
	writeJSONRPCResponse(w, id, envelope)
}

func writeJSONRPCResponse(w http.ResponseWriter, id json.RawMessage, result any) {
	setMCPCors(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	idVal := json.RawMessage("null")
	if len(id) > 0 && string(id) != "" {
		idVal = id
	}
	resp := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result"`
	}{
		JSONRPC: "2.0",
		ID:      idVal,
		Result:  result,
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func setMCPCors(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", corsAllowedOrigin())
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With, X-Mcp-Client-Name, Mcp-Client-Name, X-Client-Version, Mcp-Client-Version, Mcp-Session-Id, Mcp-Method, Mcp-Name, Mcp-Protocol-Version")
}

func corsAllowedOrigin() string {
	if v := os.Getenv("CORS_ALLOWED_ORIGIN"); v != "" {
		return v
	}
	return "*"
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Coalesce lastUsedAt/presence writes within 60s (under the 5m SSE window) to avoid per-request DB amplification.
type meterThrottle struct {
	mu        sync.Mutex
	last      map[string]time.Time
	lastPrune time.Time
}

const meterThrottleWindow = 60 * time.Second

func newMeterThrottle() *meterThrottle {
	return &meterThrottle{last: make(map[string]time.Time)}
}

func (t *meterThrottle) allow(key string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if v, ok := t.last[key]; ok && now.Sub(v) < meterThrottleWindow {
		return false
	}
	t.last[key] = now

	if len(t.last) > 4096 && now.Sub(t.lastPrune) >= meterThrottleWindow {
		t.lastPrune = now
		for k, v := range t.last {
			if now.Sub(v) >= meterThrottleWindow {
				delete(t.last, k)
			}
		}
	}
	return true
}

func (s *server) fireAndForgetDiscovery(rec *TokenRecord, r *http.Request) {
	clientName, clientVer, explicitUpgrade := s.resolveClientIdentity(r.Context(), rec, r, jsonRpcBody{})
	s.fireAndForget(rec, r, clientName, clientVer, explicitUpgrade)
}

func (s *server) fireAndForget(rec *TokenRecord, r *http.Request, clientName, clientVer string, explicitUpgrade bool) {
	if rec == nil || rec.UserID == "" {
		return
	}
	if clientName == "" {
		clientName = clientNameFromRequest(r)
	}
	tokenID := rec.TokenID
	userID := rec.UserID
	if clientVer == "" {
		clientVer = firstNonEmpty(r.Header.Get("X-Client-Version"), r.Header.Get("Mcp-Client-Version"))
	}
	ip := clientIP(r)
	rawUA := r.Header.Get("User-Agent")
	now := time.Now()
	touchOK := tokenID != "" && s.meterThrottle.allow("tok:"+tokenID, now)
	presenceOK := s.meterThrottle.allow("usr:"+userID+"|"+clientName, now)
	upgradeOK := explicitUpgrade && !isGenericTransportUA(clientName) && s.meterThrottle.allow("upg:"+userID+"|"+clientName, now)
	if !touchOK && !presenceOK && !upgradeOK {
		metrics.Inc("mcp.meter_throttle_saved_writes")
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if touchOK {
			_ = s.store.TouchTokenLastUsed(ctx, tokenID)
		}
		if presenceOK || upgradeOK {
			_ = s.store.UpsertPresence(ctx, userID, clientName, clientVer, ip)
		}
		if upgradeOK {
			if upg, ok := s.store.(PresenceUpgradeStore); ok {
				_ = upg.UpgradeClientIdentity(ctx, userID, clientName, defaultGenericClientNames(rawUA))
			}
		}
	}()
}

func (s *server) proxyRequest(w http.ResponseWriter, r *http.Request, body []byte, opts ...proxyOpt) {
	if r.Header.Get("x-mcp-upstream-hop") != "" {
		writeRawJSON(w, http.StatusBadGateway, `{"error":"mcp-sidecar: circular proxy loop detected"}`)
		return
	}
	target := s.cfg.UpstreamURL + r.URL.RequestURI()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, reader)
	if err != nil {
		writeRawJSON(w, http.StatusBadGateway, `{"error":"mcp-sidecar: failed to build upstream request"}`)
		return
	}
	for k, vs := range r.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if name, ver, ok := resolvedClientFromContext(r.Context()); ok && name != "" {
		if req.Header.Get("X-Mcp-Client-Name") == "" {
			req.Header.Set("X-Mcp-Client-Name", name)
		}
		if ver != "" && req.Header.Get("X-Client-Version") == "" {
			req.Header.Set("X-Client-Version", ver)
		}
	}
	req.Header.Set("x-mcp-upstream-hop", "1")
	for _, opt := range opts {
		opt(req, s.cfg)
	}
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := s.proxy.Do(req)
	if err != nil {
		writeRawJSON(w, http.StatusBadGateway, `{"error":"mcp-sidecar: upstream unreachable"}`)
		return
	}
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

type proxyOpt func(*http.Request, Config)

func withQuotaSkip() proxyOpt {
	return func(req *http.Request, cfg Config) {
		req.Header.Set(cfg.UpstreamSkipHeader, "1")
		req.Header.Set("x-internal-token", cfg.InternalToken)
	}
}

func extractBearerToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		if token := strings.TrimSpace(auth[len("Bearer "):]); token != "" {
			return token
		}
	}
	if token := strings.TrimSpace(r.URL.Query().Get("token")); token != "" {
		return token
	}
	if token := strings.TrimSpace(r.URL.Query().Get("apiKey")); token != "" {
		return token
	}
	return ""
}

func clientIP(r *http.Request) string {

	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.SplitN(xff, ",", 2)
		return strings.TrimSpace(parts[0])
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func writeRawJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprint(w, body)
}
