package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cacheLen(c *ttlCache) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// cacheHas reports whether a key is present; a negative entry (nil value) counts as present.
func cacheHas(c *ttlCache, key string) bool {
	_, ok := c.get(key)
	return ok
}

func TestJoinCacheKey(t *testing.T) {
	t.Run("parts containing a separator never alias another tuple", func(t *testing.T) {
		tests := []struct {
			name string
			a, b []string
		}{
			{name: "separator inside a part", a: []string{"a|b", "c"}, b: []string{"a", "b|c"}},
			{name: "edition carrying a user suffix", a: []string{"repo", "o", "r", "main", "x|u2"}, b: []string{"repo", "o", "r", "main|x", "u2"}},
			{name: "empty trailing part", a: []string{"a", ""}, b: []string{"a"}},
			{name: "length prefix inside a part", a: []string{"1:a", "b"}, b: []string{"1", "a:b"}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				assert.NotEqual(t, joinCacheKey(tt.a...), joinCacheKey(tt.b...))
			})
		}
	})

	t.Run("prefix of the leading parts scopes to exactly those parts", func(t *testing.T) {
		ownerRepo := joinCacheKey("octo", "alpha")
		assert.True(t, strings.HasPrefix(joinCacheKey("octo", "alpha", "main", ""), ownerRepo))
		assert.False(t, strings.HasPrefix(joinCacheKey("octo", "alphabeta", "main", ""), ownerRepo))
		assert.False(t, strings.HasPrefix(joinCacheKey("octopus", "alpha", "main", ""), ownerRepo))
	})
}

func TestTTLCache_DeleteIf(t *testing.T) {
	t.Run("removes only the matching entries", func(t *testing.T) {
		c := newTTLCache(time.Minute, 16)
		c.set("a:1", 1, 0)
		c.set("a:2", 2, 0)
		c.set("b:1", 3, 0)

		assert.Equal(t, 2, c.deleteIf(func(key string, _ any) bool { return strings.HasPrefix(key, "a:") }))
		assert.Equal(t, 1, cacheLen(c))
		assert.True(t, cacheHas(c, "b:1"))
	})

	t.Run("nil cache is a no-op", func(t *testing.T) {
		var c *ttlCache
		assert.Equal(t, 0, c.deleteIf(dropAll))
	})

	t.Run("a stored entry is not served afterwards", func(t *testing.T) {
		c := newTTLCache(time.Minute, 16)
		c.set("k", "public", 0)
		c.deleteIf(dropAll)
		assert.False(t, cacheHas(c, "k"))
	})

	t.Run("a load in flight is served to its waiter but never stored", func(t *testing.T) {
		c := newTTLCache(time.Minute, 16)
		started, release := make(chan struct{}), make(chan struct{})
		waiter := make(chan any, 1)
		go func() {
			v, err := c.getOrLoad("k", func() (any, error) {
				close(started)
				<-release
				return "pre-write", nil
			})
			if assert.NoError(t, err) {
				waiter <- v
			}
		}()
		<-started

		c.deleteIf(dropAll)
		close(release)
		assert.Equal(t, "pre-write", <-waiter)
		assert.Equal(t, 0, cacheLen(c), "a load that straddled an invalidation must not be cached")
	})

	t.Run("a caller arriving after the invalidation does not join the older load", func(t *testing.T) {
		c := newTTLCache(time.Minute, 16)
		started, release := make(chan struct{}), make(chan struct{})
		waiter := make(chan any, 1)
		go func() {
			v, err := c.getOrLoad("k", func() (any, error) {
				close(started)
				<-release
				return "pre-write", nil
			})
			if assert.NoError(t, err) {
				waiter <- v
			}
		}()
		<-started

		c.deleteIf(dropAll)
		v, err := c.getOrLoad("k", func() (any, error) { return "post-write", nil })
		require.NoError(t, err)
		assert.Equal(t, "post-write", v)
		close(release)
		assert.Equal(t, "pre-write", <-waiter)

		v, err = c.getOrLoad("k", func() (any, error) { return "reloaded", nil })
		require.NoError(t, err)
		assert.Equal(t, "post-write", v, "the older load must not overwrite the entry stored after the invalidation")
	})
}

// blockingOutlineStore holds the first projection build on its first store read until released.
type blockingOutlineStore struct {
	*readFakeStore
	started chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (s *blockingOutlineStore) GetActiveOutline(ctx context.Context, repositoryID string) (*ActiveOutlineInfo, error) {
	if s.calls.Add(1) == 1 {
		close(s.started)
		<-s.release
	}
	return s.readFakeStore.GetActiveOutline(ctx, repositoryID)
}

func TestProjectionStore_InvalidateRetiresInFlightBuild(t *testing.T) {
	repo := RepoRow{ID: "repo-a", Owner: "octo", Repo: "alpha", Branch: "main", GitSha: "sha-a", IsPublic: true}
	tests := []struct {
		name       string
		invalidate func(ps *ProjectionStore)
	}{
		{name: "by owner and repo", invalidate: func(ps *ProjectionStore) { ps.Invalidate("octo", "alpha") }},
		{name: "by repository id", invalidate: func(ps *ProjectionStore) { ps.InvalidateByID("repo-a") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ps := newProjectionStore()
			store := &blockingOutlineStore{readFakeStore: newReadFakeStore(), started: make(chan struct{}), release: make(chan struct{})}

			stale := make(chan error, 1)
			go func() {
				_, err := ps.GetOrBuild(context.Background(), store, &ResolvedRepo{Repository: repo, Documents: []DocMeta{{ID: "doc-old", Path: "old.md"}}}, "")
				stale <- err
			}()
			<-store.started

			tt.invalidate(ps)
			fresh, err := ps.GetOrBuild(context.Background(), store, &ResolvedRepo{Repository: repo, Documents: []DocMeta{{ID: "doc-new", Path: "new.md"}}}, "")
			require.NoError(t, err)
			require.NotNil(t, fresh)
			close(store.release)
			require.NoError(t, <-stale)

			cached, hit := ps.Get("octo", "alpha", "")
			require.True(t, hit)
			assert.Equal(t, "doc-new", cached.DocByPath["new.md"].ID, "a build that straddled an invalidation must not replace the fresh entry")
			assert.Empty(t, cached.DocByPath["old.md"])
		})
	}
}

const (
	viewRepoA = "repo-a"
	viewRepoB = "repo-b"
	viewUser1 = "user-1"
	viewUser2 = "user-2"
)

var (
	viewRowA = &RepoRow{ID: viewRepoA, Owner: "octo", Repo: "alpha", Branch: "main", IsPublic: true}
	viewRowB = &RepoRow{ID: viewRepoB, Owner: "octo", Repo: "beta", Branch: "main", IsPublic: true}
)

// isolateRepoViewCaches replaces every package-level view cache for the test's duration, so cases
// neither observe nor leave entries behind.
func isolateRepoViewCaches(t *testing.T) {
	t.Helper()
	type swapped struct {
		ptr   **ttlCache
		fresh *ttlCache
	}
	caches := []swapped{
		{&resolveCache, newTTLCache(60*time.Second, 1024)},
		{&resolveByIDCache, newTTLCache(60*time.Second, 512)},
		{&bookshelfListCache, newTTLCache(30*time.Second, 512)},
		{&bookshelfRepoCache, newTTLCache(45*time.Second, 512)},
		{&hubOverviewCache, newTTLCache(60*time.Second, 256)},
		{&hubManifestsCache, newTTLCache(60*time.Second, 256)},
	}
	undo := make([]swapped, 0, len(caches))
	for _, c := range caches {
		undo = append(undo, swapped{ptr: c.ptr, fresh: *c.ptr})
		*c.ptr = c.fresh
	}
	t.Cleanup(func() {
		for _, u := range undo {
			*u.ptr = u.fresh
		}
	})
}

func resolvedFor(row *RepoRow) *ResolvedRepo {
	return &ResolvedRepo{Repository: *row}
}

func seedRepoViews(t *testing.T, srv *server) {
	t.Helper()
	resolvedA, resolvedB := resolvedFor(viewRowA), resolvedFor(viewRowB)
	resolveCache.set(joinCacheKey("repo", "octo", "alpha", "main", ""), resolvedA, time.Minute)
	resolveCache.set(joinCacheKey("repo", "octo", "beta", "main", ""), nil, time.Minute)
	resolveByIDCache.set(joinCacheKey("repo-by-id", viewRepoA, ""), resolvedA, time.Minute)
	resolveByIDCache.set(joinCacheKey("repo-by-id", viewRepoB, ""), resolvedB, time.Minute)
	srv.routeCheckCache.set(joinCacheKey("route", "octo", "alpha"), viewRowA, time.Minute)
	srv.routeCheckCache.set(joinCacheKey("route", "octo", "beta"), viewRowB, time.Minute)
	srv.privateDocsCache.set(joinCacheKey("priv-docs", viewRepoA, viewUser1), true, time.Minute)
	srv.privateDocsCache.set(joinCacheKey("priv-docs", viewRepoB, viewUser1), false, time.Minute)
	srv.reader.graphPosCache.set(joinCacheKey("graph-pos", viewRepoA, "doc-1", "Intro"), "alpha position", time.Minute)
	srv.reader.graphPosCache.set(joinCacheKey("graph-pos", viewRepoB, "doc-1", "Intro"), "beta position", time.Minute)
	srv.projectionStore.Set(&RepoStructuralProjection{RepoID: viewRepoA, Owner: "octo", Repo: "alpha", ExpiresAt: time.Now().Add(time.Minute)})
	srv.projectionStore.Set(&RepoStructuralProjection{RepoID: viewRepoB, Owner: "octo", Repo: "beta", ExpiresAt: time.Now().Add(time.Minute)})
	bookshelfListCache.set(viewUser1, []BookshelfRepoRow{}, time.Minute)
	bookshelfListCache.set(viewUser2, []BookshelfRepoRow{}, time.Minute)
	bookshelfRepoCache.set(bookshelfRepoKey(viewUser1, "octo/alpha", ""), resolvedA, time.Minute)
	bookshelfRepoCache.set(bookshelfRepoKey(viewUser2, "octo/beta", ""), resolvedB, time.Minute)
	// Negative lookups carry no value, so they are only identifiable by the ref they were made with.
	bookshelfRepoCache.set(bookshelfRepoKey(viewUser2, viewRepoA, ""), nil, time.Minute)
	bookshelfRepoCache.set(bookshelfRepoKey(viewUser1, "octo/alpha", "ed_1"), nil, time.Minute)
	hubOverviewCache.set(hubOverviewKey(viewUser1), "overview-1", time.Minute)
	hubOverviewCache.set(hubOverviewKey(viewUser2), "overview-2", time.Minute)
	hubManifestsCache.set(hubManifestsKey(viewUser1), []map[string]any{}, time.Minute)
	hubManifestsCache.set(hubManifestsKey(viewUser2), []map[string]any{}, time.Minute)
	srv.bundleCache.set("bundle-1", &BundleMeta{ID: "bundle-1"}, time.Minute)
}

// snapshotRepoViews records which cached view of repository A (octo/alpha), repository B (octo/beta)
// and the two users is present.
func snapshotRepoViews(srv *server) map[string]bool {
	_, projA := srv.projectionStore.Get("octo", "alpha", "")
	_, projB := srv.projectionStore.Get("octo", "beta", "")
	return map[string]bool{
		"resolveA":          cacheHas(resolveCache, joinCacheKey("repo", "octo", "alpha", "main", "")),
		"resolveB":          cacheHas(resolveCache, joinCacheKey("repo", "octo", "beta", "main", "")),
		"resolveIDA":        cacheHas(resolveByIDCache, joinCacheKey("repo-by-id", viewRepoA, "")),
		"resolveIDB":        cacheHas(resolveByIDCache, joinCacheKey("repo-by-id", viewRepoB, "")),
		"routeA":            cacheHas(srv.routeCheckCache, joinCacheKey("route", "octo", "alpha")),
		"routeB":            cacheHas(srv.routeCheckCache, joinCacheKey("route", "octo", "beta")),
		"privateDocsA":      cacheHas(srv.privateDocsCache, joinCacheKey("priv-docs", viewRepoA, viewUser1)),
		"privateDocsB":      cacheHas(srv.privateDocsCache, joinCacheKey("priv-docs", viewRepoB, viewUser1)),
		"graphPosA":         cacheHas(srv.reader.graphPosCache, joinCacheKey("graph-pos", viewRepoA, "doc-1", "Intro")),
		"graphPosB":         cacheHas(srv.reader.graphPosCache, joinCacheKey("graph-pos", viewRepoB, "doc-1", "Intro")),
		"projA":             projA,
		"projB":             projB,
		"shelfList1":        cacheHas(bookshelfListCache, viewUser1),
		"shelfList2":        cacheHas(bookshelfListCache, viewUser2),
		"shelfRepo1":        cacheHas(bookshelfRepoCache, bookshelfRepoKey(viewUser1, "octo/alpha", "")),
		"shelfRepo2":        cacheHas(bookshelfRepoCache, bookshelfRepoKey(viewUser2, "octo/beta", "")),
		"shelfRepoMissByID": cacheHas(bookshelfRepoCache, bookshelfRepoKey(viewUser2, viewRepoA, "")),
		"shelfRepoMissName": cacheHas(bookshelfRepoCache, bookshelfRepoKey(viewUser1, "octo/alpha", "ed_1")),
		"hubOverview1":      cacheHas(hubOverviewCache, hubOverviewKey(viewUser1)),
		"hubOverview2":      cacheHas(hubOverviewCache, hubOverviewKey(viewUser2)),
		"hubManifests1":     cacheHas(hubManifestsCache, hubManifestsKey(viewUser1)),
		"hubManifests2":     cacheHas(hubManifestsCache, hubManifestsKey(viewUser2)),
		"bundle":            cacheHas(srv.bundleCache, "bundle-1"),
	}
}

func TestRepoCacheInvalidateEndpoint(t *testing.T) {
	const token = "secret-internal-token"
	// Per-user shelf views can mention any repository and the bundle index is not mapped from its
	// members, so every repository invalidation drops them whole.
	perUserShelf := []string{
		"shelfList1", "shelfList2", "hubOverview1", "hubOverview2", "hubManifests1", "hubManifests2", "bundle",
	}
	tests := []struct {
		name       string
		body       string
		token      string
		wantStatus int
		dropped    []string
	}{
		{
			name:       "request without token is rejected",
			body:       `{"repositoryId":"repo-a","owner":"octo","repo":"alpha"}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "request with a wrong token is rejected",
			body:       `{"repositoryId":"repo-a","owner":"octo","repo":"alpha"}`,
			token:      "wrong-token",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "malformed body is rejected",
			body:       `{"repositoryId":`,
			token:      token,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "body without identifiers is rejected",
			body:       `{}`,
			token:      token,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "owner and repo drop every view of that repository",
			body:       `{"repositoryId":"repo-a","owner":"octo","repo":"alpha"}`,
			token:      token,
			wantStatus: http.StatusOK,
			dropped: union([]string{"resolveA", "resolveIDA", "routeA", "privateDocsA", "graphPosA", "projA",
				"shelfRepo1", "shelfRepoMissByID", "shelfRepoMissName"}, perUserShelf),
		},
		{
			name:       "repository id alone drops every view identifiable by that id",
			body:       `{"repositoryId":"repo-a"}`,
			token:      token,
			wantStatus: http.StatusOK,
			dropped: union([]string{"resolveA", "resolveIDA", "routeA", "privateDocsA", "graphPosA", "projA",
				"shelfRepo1", "shelfRepoMissByID"}, perUserShelf),
		},
		{
			name:       "owner and repo without a name-keyed entry still drop the id-keyed views",
			body:       `{"owner":"octo","repo":"gamma"}`,
			token:      token,
			wantStatus: http.StatusOK,
			dropped:    union([]string{"resolveIDA", "resolveIDB", "privateDocsA", "privateDocsB", "graphPosA", "graphPosB"}, perUserShelf),
		},
		{
			name:       "user id alone drops only that user's shelf views",
			body:       `{"userId":"user-1"}`,
			token:      token,
			wantStatus: http.StatusOK,
			dropped:    []string{"shelfList1", "shelfRepo1", "shelfRepoMissName", "hubOverview1", "hubManifests1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateRepoViewCaches(t)
			srv := newServer(Config{InternalToken: token}, newReadFakeStore())
			seedRepoViews(t, srv)
			before := snapshotRepoViews(srv)
			for view, present := range before {
				require.True(t, present, "fixture must fill every view: %s", view)
			}

			ts := httptest.NewServer(srv.routes(http.HandlerFunc(srv.handleRoot)))
			defer ts.Close()
			req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/repo-cache/invalidate", strings.NewReader(tt.body))
			require.NoError(t, err)
			if tt.token != "" {
				req.Header.Set("x-internal-token", tt.token)
			}
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			assert.Equal(t, tt.wantStatus, resp.StatusCode)

			want := make(map[string]bool, len(before))
			for view := range before {
				want[view] = true
			}
			for _, view := range tt.dropped {
				want[view] = false
			}
			assert.Equal(t, want, snapshotRepoViews(srv))
		})
	}
}

func union(groups ...[]string) []string {
	var out []string
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

// What the gateway cached about a user's right to call must not outlive the write that ended it.
// Each case admits a request, which warms the token and the quota entry, applies the write to the
// store, announces it, and sends the same request again. An unknown tool answers from the gateway,
// so its reply proves the request passed the authentication, the ban check and the rate limit.
func TestInvalidateAuth_EndsCachedAccessAtOnce(t *testing.T) {
	const otherToken = "opgts_othertoken00000000000000000"
	allowed := UserQuota{Role: "USER", RpmLimit: 30, DailyLimit: 100, TokenCap: 4000}
	tests := []struct {
		name       string
		write      func(store *fakeStore)
		wantStatus int
		wantBanned string
	}{
		{
			name:       "a revoked token is refused",
			write:      func(store *fakeStore) { delete(store.tokens, sha256Hex(goodToken)) },
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "a deleted user's token is refused",
			write: func(store *fakeStore) {
				delete(store.tokens, sha256Hex(goodToken))
				delete(store.quotas, "u1")
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "a banned user is suspended",
			write: func(store *fakeStore) {
				store.quotas["u1"] = UserQuota{Role: "USER", IsBanned: true, RpmLimit: 30, DailyLimit: 100, TokenCap: 4000}
			},
			wantStatus: http.StatusForbidden,
			wantBanned: "true",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newFakeStore()
			store.tokens[sha256Hex(goodToken)] = &TokenRecord{TokenID: "t1", UserID: "u1"}
			store.tokens[sha256Hex(otherToken)] = &TokenRecord{TokenID: "t2", UserID: "u2"}
			store.quotas["u1"] = allowed
			store.quotas["u2"] = allowed

			cfg := Config{
				Addr:               "127.0.0.1:0",
				UpstreamURL:        "http://127.0.0.1:1",
				InternalToken:      "test-internal-token",
				UpstreamSkipHeader: "x-mcp-quota-checked",
				ProxyTimeoutMs:     2000,
			}
			srv := newServer(cfg, store)
			ts := httptest.NewServer(srv.routes(http.HandlerFunc(srv.handleRoot)))
			defer ts.Close()
			const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call"}`

			for _, token := range []string{goodToken, otherToken} {
				resp := post(t, ts.URL+"/api/mcp/o/r", token, call)
				body, status := readAll(t, resp.Body), resp.StatusCode
				resp.Body.Close()
				assert.Equal(t, http.StatusOK, status, "%s must be admitted before the write: %s", token, body)
				assert.Contains(t, body, "Unknown or unsupported tool", "the request must reach the dispatch")
			}
			for user, token := range map[string]string{"u1": goodToken, "u2": otherToken} {
				assert.True(t, cacheHas(srv.tokenCache, sha256Hex(token)), "the token entry of %s must be warm", user)
				assert.True(t, cacheHas(srv.userQuotaCache, user), "the quota entry of %s must be warm", user)
			}

			tt.write(store)
			(&MCPServer{server: srv}).InvalidateAuth("u1")

			respAfter := post(t, ts.URL+"/api/mcp/o/r", goodToken, call)
			defer respAfter.Body.Close()
			assert.Equal(t, tt.wantStatus, respAfter.StatusCode, "unexpected body: %s", readAll(t, respAfter.Body))
			if tt.wantBanned != "" {
				assert.Equal(t, tt.wantBanned, respAfter.Header.Get("x-ratelimit-banned"))
			}

			assert.True(t, cacheHas(srv.tokenCache, sha256Hex(otherToken)), "another user's token entry is not this write's target")
			assert.True(t, cacheHas(srv.userQuotaCache, "u2"), "another user's quota entry is not this write's target")
		})
	}

	t.Run("an empty user drops every token entry", func(t *testing.T) {
		srv := newServer(Config{}, newFakeStore())
		srv.tokenCache.set(sha256Hex(goodToken), &TokenRecord{TokenID: "t1", UserID: "u1"}, time.Minute)
		srv.tokenCache.set("unknown-hash", nil, 10*time.Second)

		(&MCPServer{server: srv}).InvalidateAuth("")

		assert.Equal(t, 0, cacheLen(srv.tokenCache))
	})
}
