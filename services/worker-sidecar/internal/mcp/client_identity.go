package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

const metaKeyClientInfo = "io.modelcontextprotocol/clientInfo"

type resolvedClientIdentity struct {
	Name    string
	Version string
	Known   bool
}

type resolvedClientCtxKey struct{}

func withResolvedClient(ctx context.Context, name, ver string) context.Context {
	return context.WithValue(ctx, resolvedClientCtxKey{}, resolvedClientIdentity{
		Name:    name,
		Version: ver,
		Known:   name != "",
	})
}

func resolvedClientFromContext(ctx context.Context) (name, ver string, ok bool) {
	if ctx == nil {
		return "", "", false
	}
	v, ok := ctx.Value(resolvedClientCtxKey{}).(resolvedClientIdentity)
	if !ok || !v.Known || v.Name == "" {
		return "", "", false
	}
	return v.Name, v.Version, true
}

func isGenericTransportUA(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "" {
		return true
	}
	switch lower {
	case "unknown client", "unknown-client", "node", "undici", "fetch":
		return true
	}
	genericPrefixes := []string{
		"go-http-client/",
		"node-fetch/",
		"undici/",
		"python-httpx/",
		"python-requests/",
		"aiohttp/",
		"axios/",
		"okhttp/",
		"curl/",
		"java/",
	}
	for _, p := range genericPrefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

func defaultGenericClientNames(extraRawUA string) []string {
	base := []string{
		"Go-http-client/2.0",
		"Go-http-client/1.1",
		"Unknown Client",
		"unknown-client",
		"node",
		"undici",
	}
	extra := strings.TrimSpace(extraRawUA)
	if extra == "" || !isGenericTransportUA(extra) {
		return base
	}
	for _, existing := range base {
		if existing == extra {
			return base
		}
	}
	return append(base, extra)
}

func extractRPCClientInfo(rpc jsonRpcBody) (name, version string) {
	if rpc.Method == "initialize" && len(rpc.Params) > 0 {
		var initParams struct {
			ClientInfo struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		}
		if err := json.Unmarshal(rpc.Params, &initParams); err == nil {
			name = strings.TrimSpace(initParams.ClientInfo.Name)
			version = strings.TrimSpace(initParams.ClientInfo.Version)
		}
	}
	if name == "" && len(rpc.Meta) > 0 {
		if raw, ok := rpc.Meta[metaKeyClientInfo]; ok && len(raw) > 0 {
			var info struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			}
			if err := json.Unmarshal(raw, &info); err == nil {
				name = strings.TrimSpace(info.Name)
				if version == "" {
					version = strings.TrimSpace(info.Version)
				}
			}
		}
	}
	return name, version
}

func (s *server) lookupCachedClientIdentity(key string) (resolvedClientIdentity, bool) {
	if s.clientIdentityCache == nil || key == "" {
		return resolvedClientIdentity{}, false
	}
	v, ok := s.clientIdentityCache.get(key)
	if !ok {
		return resolvedClientIdentity{}, false
	}
	id, ok := v.(resolvedClientIdentity)
	return id, ok
}

func (s *server) storeClientIdentity(rec *TokenRecord, rawUA, sid string, id resolvedClientIdentity) {
	if s.clientIdentityCache == nil || !id.Known || id.Name == "" {
		return
	}
	if rec != nil && rec.TokenID != "" {
		s.clientIdentityCache.set("ua:"+rec.TokenID+"|"+rawUA, id, 0)
		s.clientIdentityCache.set("tok:"+rec.TokenID, id, 0)
	}
	if rec != nil && rec.UserID != "" {
		s.clientIdentityCache.set("db:"+rec.UserID, id, 0)
	}
	if sid != "" {
		s.clientIdentityCache.set("sid:"+sid, id, 0)
	}
}

func (s *server) resolveClientIdentity(ctx context.Context, rec *TokenRecord, r *http.Request, rpc jsonRpcBody) (name, ver string, explicitUpgrade bool) {
	hdrVer := strings.TrimSpace(firstNonEmpty(r.Header.Get("X-Client-Version"), r.Header.Get("Mcp-Client-Version")))
	rawUA := strings.TrimSpace(r.Header.Get("User-Agent"))
	sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))

	if rpcName, rpcVer := extractRPCClientInfo(rpc); rpcName != "" && !isGenericTransportUA(rpcName) {
		name = normalizeClientName(rpcName)
		ver = firstNonEmpty(rpcVer, hdrVer)
		s.storeClientIdentity(rec, rawUA, sid, resolvedClientIdentity{Name: name, Version: ver, Known: true})
		return name, ver, true
	}

	if hdrName := strings.TrimSpace(firstNonEmpty(r.Header.Get("X-Mcp-Client-Name"), r.Header.Get("Mcp-Client-Name"))); hdrName != "" && !isGenericTransportUA(hdrName) {
		name = normalizeClientName(hdrName)
		ver = hdrVer
		if ver == "" && rec != nil && rec.TokenID != "" {
			if cached, ok := s.lookupCachedClientIdentity("tok:" + rec.TokenID); ok && cached.Known && cached.Name == name {
				ver = cached.Version
			}
		}
		s.storeClientIdentity(rec, rawUA, sid, resolvedClientIdentity{Name: name, Version: ver, Known: true})
		return name, ver, true
	}

	if sid != "" {
		if cached, ok := s.lookupCachedClientIdentity("sid:" + sid); ok && cached.Known {
			return cached.Name, firstNonEmpty(hdrVer, cached.Version), false
		}
	}
	if rec != nil && rec.TokenID != "" {
		if cached, ok := s.lookupCachedClientIdentity("ua:" + rec.TokenID + "|" + rawUA); ok && cached.Known {
			return cached.Name, firstNonEmpty(hdrVer, cached.Version), false
		}
		if isGenericTransportUA(rawUA) {
			if cached, ok := s.lookupCachedClientIdentity("tok:" + rec.TokenID); ok && cached.Known {
				return cached.Name, firstNonEmpty(hdrVer, cached.Version), false
			}
		}
	}

	if isGenericTransportUA(rawUA) && rec != nil && rec.UserID != "" {
		if upg, ok := s.store.(PresenceUpgradeStore); ok {
			dbKey := "db:" + rec.UserID
			if cached, hit := s.lookupCachedClientIdentity(dbKey); hit {
				if cached.Known {
					return cached.Name, firstNonEmpty(hdrVer, cached.Version), false
				}
			} else {
				qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				dbName, dbVer, err := upg.FindRecentKnownClient(qctx, rec.UserID, defaultGenericClientNames(rawUA))
				cancel()
				if err == nil && dbName != "" && !isGenericTransportUA(dbName) {
					id := resolvedClientIdentity{Name: dbName, Version: dbVer, Known: true}
					s.storeClientIdentity(rec, rawUA, sid, id)
					return dbName, firstNonEmpty(hdrVer, dbVer), false
				}
				if s.clientIdentityCache != nil {
					s.clientIdentityCache.set(dbKey, resolvedClientIdentity{Known: false}, 60*time.Second)
				}
			}
		}
	}

	return normalizeClientName(firstNonEmpty(rawUA, "Unknown Client")), hdrVer, false
}
