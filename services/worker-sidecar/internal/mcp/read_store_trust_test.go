package mcp

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/platform/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func resolvedHasDoc(resolved *ResolvedRepo, docID string) bool {
	if resolved == nil {
		return false
	}
	for _, d := range resolved.Documents {
		if d.ID == docID {
			return true
		}
	}
	return false
}

func publicRepoFixture(edition string) repoFixture {
	return repoFixture{id: "repo-1", owner: "acme", repo: "lib", branch: "main", edition: edition, mcpStatus: "ACTIVE", isPublic: true, updatedAt: time.Now().UTC()}
}

func publicDocRows() []db.MCPListRepoDocumentsRow {
	return []db.MCPListRepoDocumentsRow{{ID: "doc-public", Path: "docs/public.md"}}
}

// A public repository is shared across users through one cache entry, which is only safe when the
// entry holds public documents. The owner of a private document must always get it and nobody else
// ever may, whichever resolver and whichever lookup state produced the entry.
func TestPgxStore_ResolveNeverSharesPrivateDocs(t *testing.T) {
	public := publicRepoFixture("")
	resolvers := []struct {
		name    string
		resolve func(ctx context.Context, s *pgxStore, userID string) (*ResolvedRepo, error)
	}{
		{name: "by owner and repo", resolve: func(ctx context.Context, s *pgxStore, userID string) (*ResolvedRepo, error) {
			return s.ResolveSingleRepo(ctx, "acme", "lib", "main", "", userID)
		}},
		{name: "by repository id", resolve: func(ctx context.Context, s *pgxStore, userID string) (*ResolvedRepo, error) {
			return s.ResolveRepoByID(ctx, "repo-1", userID)
		}},
	}
	lookups := []struct {
		name     string
		ownerErr error
	}{
		{name: "healthy lookup"},
		{name: "lookup failing during the owner's cold load", ownerErr: context.DeadlineExceeded},
	}

	for _, r := range resolvers {
		for _, lk := range lookups {
			t.Run(r.name+"/"+lk.name, func(t *testing.T) {
				q := newFakeRepoQuerier(t, public)
				q.docsByRepoID[public.id] = publicDocRows()
				q.addPrivateDoc(t, "userA", public.id)
				s := newPgxRepoTestStore(t, q)
				ctx := context.Background()

				q.privateDocsErr = lk.ownerErr
				owner, err := r.resolve(ctx, s, "userA")
				require.NoError(t, err)
				require.True(t, resolvedHasDoc(owner, "doc-private-userA"), "the owner must read their own private document")

				q.privateDocsErr = nil
				for _, caller := range []struct{ name, userID string }{{"anonymous caller", ""}, {"another user", "userB"}} {
					res, err := r.resolve(ctx, s, caller.userID)
					require.NoError(t, err)
					assert.False(t, resolvedHasDoc(res, "doc-private-userA"), "%s must not receive userA's private document", caller.name)
					assert.True(t, resolvedHasDoc(res, "doc-public"))
				}

				again, err := r.resolve(ctx, s, "userA")
				require.NoError(t, err)
				assert.True(t, resolvedHasDoc(again, "doc-private-userA"), "the owner's own entry must survive other callers")
			})
		}
	}
}

// A crafted edition is caller-supplied text that lands in a cache key. A user's entry is keyed by
// (owner, repo, branch, edition, user), so a separator-joined key with an edition ending in the
// user's ID would reproduce it and hand the user's entry to anyone. None of the editions below names a real row: anything a
// caller receives for them can only have come from the user's entry.
func TestPgxStore_ResolveSingleRepo_CraftedEditionNeverAliasesUserEntry(t *testing.T) {
	tests := []struct {
		name          string
		repoEdition   string
		userEdition   string
		attackEdition string
	}{
		{name: "separator then user id", userEdition: "", attackEdition: "|cm_victim"},
		{name: "real edition, separator, then user id", repoEdition: "ed_1", userEdition: "ed_1", attackEdition: "ed_1|cm_victim"},
		{name: "length-prefixed lookalike", userEdition: "", attackEdition: "0:|9:cm_victim"},
		{name: "repeated separators", userEdition: "", attackEdition: "|||cm_victim"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			public := publicRepoFixture(tt.repoEdition)
			q := newFakeRepoQuerier(t, public)
			q.docsByRepoID[public.id] = publicDocRows()
			q.addPrivateDoc(t, "cm_victim", public.id)
			s := newPgxRepoTestStore(t, q)
			ctx := context.Background()

			victim, err := s.ResolveSingleRepo(ctx, "acme", "lib", "main", tt.userEdition, "cm_victim")
			require.NoError(t, err)
			require.True(t, resolvedHasDoc(victim, "doc-private-cm_victim"))

			for _, caller := range []string{"", "attacker"} {
				got, err := s.ResolveSingleRepo(ctx, "acme", "lib", "main", tt.attackEdition, caller)
				assert.ErrorIs(t, err, ErrEditionNotFound, "caller %q", caller)
				assert.Nil(t, got, "caller %q", caller)
			}
		})
	}
}

// The edition is stored as the caller supplied it, so characters that also appear in a key encoding
// must stay addressable: the key encoder, not an input whitelist, is what keeps entries apart.
func TestPgxStore_ResolveSingleRepo_EditionWithKeyCharactersResolves(t *testing.T) {
	tests := []struct {
		name    string
		edition string
	}{
		{name: "separator inside the edition", edition: "v2|beta"},
		{name: "length-prefixed lookalike", edition: "4:main"},
		{name: "whitespace inside the edition", edition: "v2 beta"},
		{name: "non-ascii edition", edition: "第二版"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			public := publicRepoFixture(tt.edition)
			q := newFakeRepoQuerier(t, public)
			q.docsByRepoID[public.id] = publicDocRows()
			s := newPgxRepoTestStore(t, q)

			res, err := s.ResolveSingleRepo(context.Background(), "acme", "lib", "main", tt.edition, "")
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.Equal(t, "repo-1", res.Repository.ID)
			assert.True(t, resolvedHasDoc(res, "doc-public"))
		})
	}
}

// A cached "is public" is an access grant. Once the repository flips to private, the grant must be
// gone as soon as the write is announced, by every identifier the announcement may carry.
func TestNativeRead_RepoViewsDroppedOnVisibilityFlip(t *testing.T) {
	public := publicRepoFixture("")
	tests := []struct {
		name   string
		repoID string
		owner  string
		repo   string
	}{
		{name: "by owner and repo", owner: "acme", repo: "lib"},
		{name: "by repository id", repoID: "repo-1"},
		{name: "by repository id, owner and repo", repoID: "repo-1", owner: "acme", repo: "lib"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := newFakeRepoQuerier(t, public)
			q.docsByRepoID[public.id] = []db.MCPListRepoDocumentsRow{
				{ID: "doc-1", Path: "README.md", Title: pgtype.Text{String: "Lib Architecture", Valid: true}},
			}
			ts, srv, _ := newPgxBackedReadServerWithServer(t, q)

			resp, body := callRead(t, ts, "/api/mcp/acme/lib", "browse", `{}`)
			defer resp.Body.Close()
			require.Equal(t, http.StatusOK, resp.StatusCode, "unexpected body: %s", body)
			text, isErr := parseResultText(t, body)
			require.False(t, isErr)
			assert.Contains(t, text, "Lib Architecture")
			_, resolveWarm := resolveCache.get(joinCacheKey("repo", "acme", "lib", "main", ""))
			require.True(t, resolveWarm, "the public resolve entry must be warm before the flip")
			_, routeWarm := srv.routeCheckCache.get(joinCacheKey("route", "acme", "lib"))
			require.True(t, routeWarm, "the public route entry must be warm before the flip")

			q.repos[0].isPublic = false
			srv.invalidateRepoViews(tt.repoID, tt.owner, tt.repo)

			respAfter, bodyAfter := callRead(t, ts, "/api/mcp/acme/lib", "browse", `{}`)
			defer respAfter.Body.Close()
			assert.Equal(t, http.StatusForbidden, respAfter.StatusCode, "unexpected body: %s", bodyAfter)
			errMsg, _ := parseResultText(t, bodyAfter)
			assert.Equal(t, "Forbidden: Repository is private", errMsg)
		})
	}
}

func TestNativeRead_EditionParameter(t *testing.T) {
	t.Run("crafted edition never yields another user's entry", func(t *testing.T) {
		public := publicRepoFixture("")
		q := newFakeRepoQuerier(t, public)
		q.docsByRepoID[public.id] = publicDocRows()
		q.addPrivateDoc(t, "cm_victim", public.id)
		ts, _, wrapped := newPgxBackedReadServerWithServer(t, q)

		victim, err := wrapped.pgx.ResolveSingleRepo(context.Background(), "acme", "lib", "main", "", "cm_victim")
		require.NoError(t, err)
		require.True(t, resolvedHasDoc(victim, "doc-private-cm_victim"))

		resp, body := callRead(t, ts, "/api/mcp/acme/lib?edition="+url.QueryEscape("|cm_victim"), "browse", `{}`)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, "unexpected body: %s", body)
		errMsg, _ := parseResultText(t, body)
		assert.Equal(t, `Edition "|cm_victim" not found for acme/lib`, errMsg)
		assert.NotContains(t, body, "cm_victim.md")
	})

	t.Run("edition holding key characters stays addressable", func(t *testing.T) {
		repo := publicRepoFixture("v2|beta")
		q := newFakeRepoQuerier(t, repo)
		q.docsByRepoID[repo.id] = []db.MCPListRepoDocumentsRow{
			{ID: "doc-1", Path: "README.md", Title: pgtype.Text{String: "Lib Architecture", Valid: true}},
		}
		ts := newPgxBackedReadServer(t, q)

		resp, body := callRead(t, ts, "/api/mcp/acme/lib?edition="+url.QueryEscape(repo.edition), "browse", `{}`)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "unexpected body: %s", body)
		text, isErr := parseResultText(t, body)
		require.False(t, isErr)
		assert.Contains(t, text, "Lib Architecture")
	})
}
