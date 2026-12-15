package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengits/worker-sidecar/internal/search"
)

// recordingRepoViews remembers what the server asked the MCP read path to drop.
type recordingRepoViews struct {
	mu      sync.Mutex
	repos   []string
	users   []string
	bundles int
	auth    []string
}

func (r *recordingRepoViews) InvalidateAuth(userID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.auth = append(r.auth, userID)
}

func (r *recordingRepoViews) InvalidateRepo(repoID, owner, repo string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.repos = append(r.repos, repoID+"|"+owner+"|"+repo)
}

func (r *recordingRepoViews) InvalidateUserBookshelf(userID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.users = append(r.users, userID)
}

func (r *recordingRepoViews) InvalidateBundles() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bundles++
}

// namedSearchStore answers the repository-name lookup of the search index.
type namedSearchStore struct {
	*search.FakeIndexStore
	err error
}

func (s *namedSearchStore) RepoMetaForIndex(ctx context.Context, repoId string) (*search.OGISRepoMeta, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.FakeIndexStore.RepoMetaForIndex(ctx, repoId)
}

func (s *namedSearchStore) SearchRepositoryChunks(context.Context, search.SearchChunksRequest) ([]search.SearchChunkHit, error) {
	return nil, nil
}

func (s *namedSearchStore) SearchGlobalChunks(context.Context, search.SearchChunksRequest) ([]search.SearchChunkHit, error) {
	return nil, nil
}

func (s *namedSearchStore) SearchUnified(context.Context, search.UnifiedSearchRequest) ([]search.UnifiedSearchHit, error) {
	return nil, nil
}

func postInternal(handler http.Handler, token, path string, body any) *httptest.ResponseRecorder {
	raw, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("content-type", "application/json")
	req.Header.Set("x-internal-token", token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// A write handled in this process must reach the cached read views of what it changed: a repository
// write drops that repository's views, a shelf write drops the user's shelf, a bundle write drops
// the bundle index, a revocation drops what the gateway cached about the user's right to call, and a
// bookkeeping write drops nothing.
func TestServer_WritesReachMcpCacheInvalidator(t *testing.T) {
	const token = "test-internal-token-12345"
	tests := []struct {
		name        string
		path        string
		body        any
		wantRepos   []string
		wantUsers   []string
		wantBundles int
		wantAuth    []string
	}{
		{
			name:     "a token revocation drops what the gateway cached about that user",
			path:     "/v1/mcp/tokens/revoke",
			body:     map[string]string{"userId": "user-1", "id": "tok-1"},
			wantAuth: []string{"user-1"},
		},
		{
			name:     "revoking every token of a user drops what the gateway cached about them",
			path:     "/v1/mcp/tokens/revoke",
			body:     map[string]any{"userId": "user-1", "all": true},
			wantAuth: []string{"user-1"},
		},
		{
			name:     "a ban drops what the gateway cached about the user",
			path:     "/v1/user/update",
			body:     map[string]any{"id": "user-1", "isBanned": true},
			wantAuth: []string{"user-1"},
		},
		{
			name:     "a deletion drops what the gateway cached about the user",
			path:     "/v1/user/delete",
			body:     map[string]string{"id": "user-1"},
			wantAuth: []string{"user-1"},
		},
		{
			name: "a profile write neither bans nor deletes and drops nothing",
			path: "/v1/user/update",
			body: map[string]any{"id": "user-1", "name": "Ada"},
		},
		{
			name:      "unsave drops the repository views and the user's shelf",
			path:      "/v1/repos/unsave",
			body:      map[string]string{"userId": "user-1", "repositoryId": "repo-1"},
			wantRepos: []string{"repo-1||"},
			wantUsers: []string{"user-1"},
		},
		{
			name:      "a preferences write drops the user's shelf views",
			path:      "/v1/user/preferences/set",
			body:      map[string]any{"userId": "user-1", "disabledMcpRepoIds": []string{"repo-9"}, "hasDisabledRepos": true},
			wantUsers: []string{"user-1"},
		},
		{
			name:      "unpublish drops the repository views",
			path:      "/v1/repos/unpublish",
			body:      map[string]string{"id": "repo-1", "userId": "user-1"},
			wantRepos: []string{"repo-1||"},
		},
		{
			name:      "publish drops the repository views",
			path:      "/v1/repos/publish",
			body:      map[string]string{"id": "repo-1", "publisherUserId": "user-1"},
			wantRepos: []string{"repo-1||"},
		},
		{
			name:      "promote edition drops the promoted repository views",
			path:      "/v1/repos/promote-edition",
			body:      map[string]string{"id": "repo-1", "userId": "user-1"},
			wantRepos: []string{"repo-1||"},
		},
		{
			name:      "a patch of the MCP status drops the repository views",
			path:      "/v1/repos/patch",
			body:      map[string]any{"id": "repo-1", "mcpStatus": "PAUSED"},
			wantRepos: []string{"repo-1||"},
		},
		{
			name: "a bookkeeping patch drops nothing",
			path: "/v1/repos/patch",
			body: map[string]any{"id": "repo-1", "touchUpstreamCheckedAt": true},
		},
		{
			name:      "a batch patch of the MCP status drops every repository's views",
			path:      "/v1/repos/batch-patch",
			body:      map[string]any{"ids": []string{"repo-1", "repo-2"}, "mcpStatus": "ACTIVE"},
			wantRepos: []string{"repo-1||", "repo-2||"},
		},
		{
			name: "a bookkeeping batch patch drops nothing",
			path: "/v1/repos/batch-patch",
			body: map[string]any{"ids": []string{"repo-1", "repo-2"}, "touchUpstreamCheckedAt": true},
		},
		{
			name:      "delete by owner and repo names the pair",
			path:      "/v1/repos/delete",
			body:      map[string]string{"owner": "octo", "repo": "kit"},
			wantRepos: []string{"|octo|kit"},
		},
		{
			name:      "delete by id names the repository",
			path:      "/v1/repos/delete",
			body:      map[string]string{"id": "repo-1"},
			wantRepos: []string{"repo-1||"},
		},
		{
			name:        "bundle create drops the bundle index",
			path:        "/v1/mcp/bundles/create",
			body:        map[string]string{"title": "Go", "slug": "go"},
			wantBundles: 1,
		},
		{
			name:        "bundle update drops the bundle index",
			path:        "/v1/mcp/bundles/update",
			body:        map[string]string{"id": "b-1", "title": "Go"},
			wantBundles: 1,
		},
		{
			name:        "bundle delete drops the bundle index",
			path:        "/v1/mcp/bundles/delete",
			body:        map[string]string{"id": "b-1"},
			wantBundles: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			views := &recordingRepoViews{}
			s := newServer(Config{InternalToken: token, ArchiveRoot: t.TempDir()}, nil, nil, nil, nil)
			s.SetUserInteractionStore(&mockUserInteractionStore{})
			s.SetMcpCacheInvalidator(views)
			handler := s.routes()

			rec := postInternal(handler, token, tt.path, tt.body)
			require.Equal(t, http.StatusOK, rec.Code, "unexpected body: %s", rec.Body.String())

			assert.Equal(t, tt.wantRepos, views.repos)
			assert.Equal(t, tt.wantUsers, views.users)
			assert.Equal(t, tt.wantBundles, views.bundles)
			assert.Equal(t, tt.wantAuth, views.auth)
		})
	}
}

// A finished job drops the cached views of the repository it wrote, named by owner/repo when the
// lookup succeeds and by ID alone when it does not.
func TestServer_OnRepoContentChanged(t *testing.T) {
	tests := []struct {
		name      string
		known     bool
		lookupErr error
		wantRepo  string
	}{
		{name: "repository name resolved", known: true, wantRepo: "repo-1|octo|kit"},
		{name: "failing lookup falls back to the id", lookupErr: errors.New("db unavailable"), wantRepo: "repo-1||"},
		{name: "unknown repository falls back to the id", wantRepo: "repo-1||"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			views := &recordingRepoViews{}
			store := &namedSearchStore{FakeIndexStore: search.NewFakeIndexStore(), err: tt.lookupErr}
			if tt.known {
				store.AddRepo(search.OGISRepoMeta{ID: "repo-1", Owner: "octo", Repo: "kit"})
			}
			s := newServer(Config{ArchiveRoot: t.TempDir()}, nil, nil, store, nil)
			s.SetMcpCacheInvalidator(views)
			webRevalidated := make(chan string, 1)
			s.SetWebRevalidate(func(_ context.Context, repoID string) error {
				webRevalidated <- repoID
				return nil
			})

			s.onRepoContentChanged("repo-1")

			assert.Equal(t, []string{tt.wantRepo}, views.repos)
			select {
			case got := <-webRevalidated:
				assert.Equal(t, "repo-1", got, "the web pages are still revalidated")
			case <-time.After(2 * time.Second):
				t.Fatal("web revalidation was not fired")
			}
		})
	}

	t.Run("update handlers fan out from the same function", func(t *testing.T) {
		views := &recordingRepoViews{}
		store := &namedSearchStore{FakeIndexStore: search.NewFakeIndexStore()}
		store.AddRepo(search.OGISRepoMeta{ID: "repo-1", Owner: "octo", Repo: "kit"})
		s := newServer(Config{ArchiveRoot: t.TempDir()}, nil, nil, store, nil)
		s.SetMcpCacheInvalidator(views)

		s.buildUpdateIndexRefresher()("repo-1")

		assert.Equal(t, []string{"repo-1|octo|kit"}, views.repos)
	})
}
