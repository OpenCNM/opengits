package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/platform/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type repoFixture struct {
	id          string
	owner       string
	repo        string
	branch      string
	edition     string
	semVerLabel string
	mcpStatus   string
	category    string
	isPublic    bool
	updatedAt   time.Time
}

type fakeRepoQuerier struct {
	db.Querier

	repos        []repoFixture
	docsByRepoID map[string][]db.MCPListRepoDocumentsRow
	// privateDocsByUser mirrors "Document"."ownerUserId": user ID -> repository ID -> owns a private doc.
	privateDocsByUser map[string]map[string]bool
	privateDocsErr    error
	privateDocsHits   int
	savedAccess       map[string]bool
	defaultBranchErr  error
	// defaultBranchHits counts lookups, so a test can tell a cached view from a fresh one.
	defaultBranchHits int
	branchEditionHits int
	editionHits       int
	outlinesByRepo    []db.MCPListActiveOutlinesByRepoIDsRow
}

func newFakeRepoQuerier(t *testing.T, repos ...repoFixture) *fakeRepoQuerier {
	t.Helper()
	return &fakeRepoQuerier{
		repos:             repos,
		docsByRepoID:      make(map[string][]db.MCPListRepoDocumentsRow),
		privateDocsByUser: make(map[string]map[string]bool),
		savedAccess:       make(map[string]bool),
	}
}

func (f *fakeRepoQuerier) addPrivateDoc(t *testing.T, userID, repositoryID string) {
	t.Helper()
	if f.privateDocsByUser[userID] == nil {
		f.privateDocsByUser[userID] = make(map[string]bool)
	}
	f.privateDocsByUser[userID][repositoryID] = true
}

func (f *fakeRepoQuerier) MCPResolveRepoByID(_ context.Context, id string) (db.MCPResolveRepoByIDRow, error) {
	for _, r := range f.repos {
		if r.id != id {
			continue
		}
		return db.MCPResolveRepoByIDRow{
			ID:          r.id,
			Owner:       r.owner,
			Repo:        r.repo,
			Branch:      r.branch,
			Edition:     r.edition,
			SemVerLabel: pgtype.Text{String: r.semVerLabel, Valid: r.semVerLabel != ""},
			McpStatus:   r.mcpStatus,
			Category:    pgtype.Text{String: r.category, Valid: r.category != ""},
			IsPublic:    r.isPublic,
		}, nil
	}
	return db.MCPResolveRepoByIDRow{}, pgx.ErrNoRows
}

func (f *fakeRepoQuerier) MCPFindDefaultBranchRepo(_ context.Context, arg db.MCPFindDefaultBranchRepoParams) (db.MCPFindDefaultBranchRepoRow, error) {
	f.defaultBranchHits++
	if f.defaultBranchErr != nil {
		return db.MCPFindDefaultBranchRepoRow{}, f.defaultBranchErr
	}
	var matches []repoFixture
	for _, r := range f.repos {
		if strings.EqualFold(r.owner, arg.Owner) && strings.EqualFold(r.repo, arg.Repo) {
			matches = append(matches, r)
		}
	}
	if len(matches) == 0 {
		return db.MCPFindDefaultBranchRepoRow{}, pgx.ErrNoRows
	}
	sort.SliceStable(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		if (a.branch == arg.Branch) != (b.branch == arg.Branch) {
			return a.branch == arg.Branch
		}
		if (a.edition == "") != (b.edition == "") {
			return a.edition == ""
		}
		if a.isPublic != b.isPublic {
			return a.isPublic
		}
		return a.updatedAt.After(b.updatedAt)
	})
	top := matches[0]
	return db.MCPFindDefaultBranchRepoRow{
		ID:          top.id,
		Owner:       top.owner,
		Repo:        top.repo,
		Branch:      top.branch,
		Edition:     top.edition,
		SemVerLabel: pgtype.Text{String: top.semVerLabel, Valid: top.semVerLabel != ""},
		McpStatus:   top.mcpStatus,
		Category:    pgtype.Text{String: top.category, Valid: top.category != ""},
		IsPublic:    top.isPublic,
	}, nil
}

func (f *fakeRepoQuerier) MCPResolveRepoBranchEdition(_ context.Context, arg db.MCPResolveRepoBranchEditionParams) (db.MCPResolveRepoBranchEditionRow, error) {
	f.branchEditionHits++
	var matches []repoFixture
	for _, r := range f.repos {
		if strings.EqualFold(r.owner, arg.Owner) && strings.EqualFold(r.repo, arg.Repo) &&
			r.branch == arg.Branch && r.edition == arg.Edition {
			matches = append(matches, r)
		}
	}
	if len(matches) == 0 {
		return db.MCPResolveRepoBranchEditionRow{}, pgx.ErrNoRows
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].edition != matches[j].edition {
			return matches[i].edition < matches[j].edition
		}
		return matches[i].updatedAt.After(matches[j].updatedAt)
	})
	top := matches[0]
	return db.MCPResolveRepoBranchEditionRow{
		ID:          top.id,
		Owner:       top.owner,
		Repo:        top.repo,
		Branch:      top.branch,
		Edition:     top.edition,
		SemVerLabel: pgtype.Text{String: top.semVerLabel, Valid: top.semVerLabel != ""},
		McpStatus:   top.mcpStatus,
		Category:    pgtype.Text{String: top.category, Valid: top.category != ""},
		IsPublic:    top.isPublic,
	}, nil
}

func (f *fakeRepoQuerier) MCPResolveRepoEdition(_ context.Context, arg db.MCPResolveRepoEditionParams) (db.MCPResolveRepoEditionRow, error) {
	f.editionHits++
	var matches []repoFixture
	for _, r := range f.repos {
		if strings.EqualFold(r.owner, arg.Owner) && strings.EqualFold(r.repo, arg.Repo) &&
			r.edition == arg.Edition {
			matches = append(matches, r)
		}
	}
	if len(matches) == 0 {
		return db.MCPResolveRepoEditionRow{}, pgx.ErrNoRows
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].edition != matches[j].edition {
			return matches[i].edition < matches[j].edition
		}
		return matches[i].updatedAt.After(matches[j].updatedAt)
	})
	top := matches[0]
	return db.MCPResolveRepoEditionRow{
		ID:          top.id,
		Owner:       top.owner,
		Repo:        top.repo,
		Branch:      top.branch,
		Edition:     top.edition,
		SemVerLabel: pgtype.Text{String: top.semVerLabel, Valid: top.semVerLabel != ""},
		McpStatus:   top.mcpStatus,
		Category:    pgtype.Text{String: top.category, Valid: top.category != ""},
		IsPublic:    top.isPublic,
	}, nil
}

func (f *fakeRepoQuerier) MCPResolveRepoPersonal(_ context.Context, arg db.MCPResolveRepoPersonalParams) (db.MCPResolveRepoPersonalRow, error) {
	for _, r := range f.repos {
		if r.repo == arg.Repo && r.edition == arg.Edition {
			return db.MCPResolveRepoPersonalRow{
				ID:          r.id,
				Owner:       r.owner,
				Repo:        r.repo,
				Branch:      r.branch,
				Edition:     r.edition,
				SemVerLabel: pgtype.Text{String: r.semVerLabel, Valid: r.semVerLabel != ""},
				McpStatus:   r.mcpStatus,
				Category:    pgtype.Text{String: r.category, Valid: r.category != ""},
				IsPublic:    r.isPublic,
			}, nil
		}
	}
	return db.MCPResolveRepoPersonalRow{}, pgx.ErrNoRows
}

func (f *fakeRepoQuerier) MCPListRepoDocuments(_ context.Context, arg db.MCPListRepoDocumentsParams) ([]db.MCPListRepoDocumentsRow, error) {
	docs := f.docsByRepoID[arg.RepositoryId]
	if !arg.OwnerUserId.Valid || !f.privateDocsByUser[arg.OwnerUserId.String][arg.RepositoryId] {
		return docs, nil
	}
	// Mirrors the SQL visibility filter: public docs plus the caller's own private ones.
	out := make([]db.MCPListRepoDocumentsRow, 0, len(docs)+1)
	out = append(out, docs...)
	return append(out, privateDocRow(arg.OwnerUserId.String)), nil
}

func privateDocRow(userID string) db.MCPListRepoDocumentsRow {
	return db.MCPListRepoDocumentsRow{
		ID:    "doc-private-" + userID,
		Path:  "drafts/" + userID + ".md",
		Title: pgtype.Text{String: "Private Draft " + userID, Valid: true},
	}
}

func (f *fakeRepoQuerier) MCPHasSavedRepoAccess(_ context.Context, arg db.MCPHasSavedRepoAccessParams) (int32, error) {
	if f.savedAccess[arg.RepositoryId+"|"+arg.UserId] {
		return 1, nil
	}
	return 0, pgx.ErrNoRows
}

func (f *fakeRepoQuerier) MCPHasPrivateDocs(_ context.Context, arg db.MCPHasPrivateDocsParams) (int32, error) {
	f.privateDocsHits++
	if f.privateDocsErr != nil {
		return 0, f.privateDocsErr
	}
	if f.privateDocsByUser[arg.OwnerUserId.String][arg.RepositoryId] {
		return 1, nil
	}
	return 0, pgx.ErrNoRows
}

func (f *fakeRepoQuerier) MCPListActiveOutlinesByRepoIDs(_ context.Context, repositoryids []string) ([]db.MCPListActiveOutlinesByRepoIDsRow, error) {
	if len(repositoryids) == 0 || len(f.outlinesByRepo) == 0 {
		return nil, nil
	}
	allowed := make(map[string]bool, len(repositoryids))
	for _, id := range repositoryids {
		allowed[id] = true
	}
	var out []db.MCPListActiveOutlinesByRepoIDsRow
	for _, row := range f.outlinesByRepo {
		if allowed[row.RepositoryId] {
			out = append(out, row)
		}
	}
	return out, nil
}

type pgxRepoBackedFakeStore struct {
	*readFakeStore
	pgx *pgxStore
}

func (s *pgxRepoBackedFakeStore) FindDefaultBranchRepo(ctx context.Context, owner, repo, defaultBranch string) (*RepoRow, error) {
	return s.pgx.FindDefaultBranchRepo(ctx, owner, repo, defaultBranch)
}

func (s *pgxRepoBackedFakeStore) HasSavedRepoAccess(ctx context.Context, repositoryID, userID string) (bool, error) {
	return s.pgx.HasSavedRepoAccess(ctx, repositoryID, userID)
}

func (s *pgxRepoBackedFakeStore) ResolveSingleRepo(ctx context.Context, owner, repo, defaultBranch, edition, userID string) (*ResolvedRepo, error) {
	return s.pgx.ResolveSingleRepo(ctx, owner, repo, defaultBranch, edition, userID)
}

func (s *pgxRepoBackedFakeStore) HasPrivateDocs(ctx context.Context, repositoryID, userID string) (bool, error) {
	return s.pgx.HasPrivateDocs(ctx, repositoryID, userID)
}

func newPgxRepoTestStore(t *testing.T, q *fakeRepoQuerier) *pgxStore {
	t.Helper()
	// Reset the package-level resolve caches between cases to avoid cross-test singleflight/TTL pollution.
	prevResolve, prevByID := resolveCache, resolveByIDCache
	resolveCache = newTTLCache(60*time.Second, 1024)
	resolveByIDCache = newTTLCache(60*time.Second, 512)
	t.Cleanup(func() {
		resolveCache, resolveByIDCache = prevResolve, prevByID
	})
	return &pgxStore{querier: q}
}

func newPgxBackedReadServerWithServer(t *testing.T, q *fakeRepoQuerier) (*httptest.Server, *server, *pgxRepoBackedFakeStore) {
	t.Helper()
	pgStore := newPgxRepoTestStore(t, q)
	base := newReadFakeStore()
	base.tokens[sha256Hex(goodToken)] = &TokenRecord{TokenID: "tok-1", UserID: "u1"}
	wrapped := &pgxRepoBackedFakeStore{readFakeStore: base, pgx: pgStore}

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"proxied"}]}}`))
	}))
	t.Cleanup(up.Close)

	cfg := Config{
		Addr:               "127.0.0.1:0",
		UpstreamURL:        up.URL,
		InternalToken:      "test-internal-token",
		UpstreamSkipHeader: "x-mcp-quota-checked",
		ProxyTimeoutMs:     2000,
		PoolMax:            2,
	}
	srv := newServer(cfg, wrapped)
	ts := httptest.NewServer(srv.routes(http.HandlerFunc(srv.handleRoot)))
	t.Cleanup(ts.Close)
	return ts, srv, wrapped
}

func newPgxBackedReadServer(t *testing.T, q *fakeRepoQuerier) *httptest.Server {
	t.Helper()
	ts, _, _ := newPgxBackedReadServerWithServer(t, q)
	return ts
}

func TestPgxStore_ResolveSingleRepo_NonMainAndSingleEdition(t *testing.T) {
	now := time.Now().UTC()

	tests := []struct {
		name               string
		fixtures           []repoFixture
		owner              string
		repo               string
		defaultBranch      string
		edition            string
		defaultBranchErr   error
		wantID             string
		wantBranch         string
		wantEdition        string
		wantTargetLabel    string
		wantNil            bool
		wantErrSubstr      string
		wantFallbackCalled bool
	}{
		{
			name: "dev branch with empty edition resolves via edition query without fallback",
			fixtures: []repoFixture{
				{
					id: "repo-dev-default", owner: "AnomalyCo", repo: "Rune",
					branch: "dev", edition: "", mcpStatus: "ACTIVE", isPublic: true, updatedAt: now,
				},
			},
			owner:              "anomalyco",
			repo:               "rune",
			defaultBranch:      "main",
			edition:            "",
			wantID:             "repo-dev-default",
			wantBranch:         "dev",
			wantEdition:        "",
			wantTargetLabel:    "dev",
			wantFallbackCalled: false,
		},
		{
			name: "dev branch with only Free Queue edition resolves via default-branch fallback",
			fixtures: []repoFixture{
				{
					id: "repo-dev-fq", owner: "anomalyco", repo: "rune",
					branch: "dev", edition: "ed_fq_1234", mcpStatus: "ACTIVE", isPublic: true, updatedAt: now,
				},
			},
			owner:              "anomalyco",
			repo:               "rune",
			defaultBranch:      "main",
			edition:            "",
			wantID:             "repo-dev-fq",
			wantBranch:         "dev",
			wantEdition:        "ed_fq_1234",
			wantTargetLabel:    "dev",
			wantFallbackCalled: true,
		},
		{
			name: "main branch with only Free Queue edition resolves via default-branch fallback",
			fixtures: []repoFixture{
				{
					id: "repo-main-fq", owner: "acme", repo: "kit",
					branch: "main", edition: "ed_fq_1234", mcpStatus: "ACTIVE", isPublic: true, updatedAt: now,
				},
			},
			owner:              "acme",
			repo:               "kit",
			defaultBranch:      "main",
			edition:            "",
			wantID:             "repo-main-fq",
			wantBranch:         "main",
			wantEdition:        "ed_fq_1234",
			wantTargetLabel:    "main",
			wantFallbackCalled: true,
		},
		{
			name: "unknown requested edition fails closed with ErrEditionNotFound instead of falling back",
			fixtures: []repoFixture{
				{
					id: "repo-dev-fq", owner: "anomalyco", repo: "rune",
					branch: "dev", edition: "ed_fq_1234", mcpStatus: "ACTIVE", isPublic: true, updatedAt: now,
				},
			},
			owner:              "anomalyco",
			repo:               "rune",
			defaultBranch:      "main",
			edition:            "ed_nonexistent",
			wantErrSubstr:      ErrEditionNotFound.Error(),
			wantFallbackCalled: false,
		},
		{
			name: "explicit Free Queue edition on dev branch resolves directly without fallback",
			fixtures: []repoFixture{
				{
					id: "repo-dev-fq", owner: "anomalyco", repo: "rune",
					branch: "dev", edition: "ed_fq_1234", mcpStatus: "ACTIVE", isPublic: true, updatedAt: now,
				},
			},
			owner:              "anomalyco",
			repo:               "rune",
			defaultBranch:      "main",
			edition:            "ed_fq_1234",
			wantID:             "repo-dev-fq",
			wantBranch:         "dev",
			wantEdition:        "ed_fq_1234",
			wantTargetLabel:    "dev",
			wantFallbackCalled: false,
		},
		{
			name: "prefers main branch when both main and dev only have Free Queue editions",
			fixtures: []repoFixture{
				{
					id: "repo-dev-fq", owner: "anomalyco", repo: "rune",
					branch: "dev", edition: "ed_fq_dev", mcpStatus: "ACTIVE", isPublic: true, updatedAt: now.Add(time.Hour),
				},
				{
					id: "repo-main-fq", owner: "anomalyco", repo: "rune",
					branch: "main", edition: "ed_fq_main", mcpStatus: "ACTIVE", isPublic: true, updatedAt: now,
				},
			},
			owner:              "anomalyco",
			repo:               "rune",
			defaultBranch:      "main",
			edition:            "",
			wantID:             "repo-main-fq",
			wantBranch:         "main",
			wantEdition:        "ed_fq_main",
			wantTargetLabel:    "main",
			wantFallbackCalled: true,
		},
		{
			name: "personal owner skips default-branch fallback when empty edition misses",
			fixtures: []repoFixture{
				{
					id: "repo-personal-fq", owner: "personal", repo: "notes",
					branch: "dev", edition: "ed_fq_1234", mcpStatus: "ACTIVE", isPublic: false, updatedAt: now,
				},
			},
			owner:              "personal",
			repo:               "notes",
			defaultBranch:      "main",
			edition:            "",
			wantNil:            true,
			wantFallbackCalled: false,
		},
		{
			name:               "missing repository returns nil without error",
			fixtures:           nil,
			owner:              "nobody",
			repo:               "missing",
			defaultBranch:      "main",
			edition:            "",
			wantNil:            true,
			wantFallbackCalled: true,
		},
		{
			name:               "fallback database error fails closed",
			fixtures:           nil,
			owner:              "anomalyco",
			repo:               "rune",
			defaultBranch:      "main",
			edition:            "",
			defaultBranchErr:   errors.New("pg connection reset"),
			wantErrSubstr:      "pg connection reset",
			wantFallbackCalled: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fq := newFakeRepoQuerier(t, tt.fixtures...)
			fq.defaultBranchErr = tt.defaultBranchErr
			for _, f := range tt.fixtures {
				fq.docsByRepoID[f.id] = []db.MCPListRepoDocumentsRow{
					{
						ID:    "doc-" + f.id,
						Path:  "README.md",
						Title: pgtype.Text{String: "Overview", Valid: true},
					},
				}
			}

			store := newPgxRepoTestStore(t, fq)
			got, err := store.ResolveSingleRepo(context.Background(), tt.owner, tt.repo, tt.defaultBranch, tt.edition, "u1")

			if tt.wantFallbackCalled {
				assert.GreaterOrEqual(t, fq.defaultBranchHits, 1)
			} else {
				assert.Equal(t, 0, fq.defaultBranchHits)
			}

			if tt.wantErrSubstr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErrSubstr)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			if tt.wantNil {
				assert.Nil(t, got)
				return
			}

			require.NotNil(t, got)
			assert.Equal(t, tt.wantID, got.Repository.ID)
			assert.Equal(t, tt.wantBranch, got.Repository.Branch)
			assert.Equal(t, tt.wantEdition, got.Repository.Edition)
			require.NotNil(t, got.TargetVersionLabel)
			assert.Equal(t, tt.wantTargetLabel, *got.TargetVersionLabel)
			require.Len(t, got.Documents, 1)
			assert.Equal(t, "README.md", got.Documents[0].Path)
		})
	}
}

func TestCheckRepoGate_NonMainBranchAndSingleEdition(t *testing.T) {
	now := time.Now().UTC()

	tests := []struct {
		name        string
		fixtures    []repoFixture
		savedAccess map[string]bool
		owner       string
		repo        string
		userID      string
		wantBlocked bool
		wantStatus  int
		wantBranch  string
		wantEdition string
		wantMsg     string
	}{
		{
			name: "public dev-branch repo passes gate without main branch",
			fixtures: []repoFixture{
				{
					id: "repo-dev", owner: "anomalyco", repo: "rune",
					branch: "dev", edition: "", mcpStatus: "ACTIVE", isPublic: true, updatedAt: now,
				},
			},
			owner:       "anomalyco",
			repo:        "rune",
			userID:      "u1",
			wantBlocked: false,
			wantBranch:  "dev",
			wantEdition: "",
		},
		{
			name: "public dev-branch Free Queue edition repo passes gate",
			fixtures: []repoFixture{
				{
					id: "repo-dev-fq", owner: "anomalyco", repo: "rune",
					branch: "dev", edition: "ed_fq_1234", mcpStatus: "ACTIVE", isPublic: true, updatedAt: now,
				},
			},
			owner:       "anomalyco",
			repo:        "rune",
			userID:      "u1",
			wantBlocked: false,
			wantBranch:  "dev",
			wantEdition: "ed_fq_1234",
		},
		{
			name: "mixed-case DB owner and repo on dev branch match lowercased route",
			fixtures: []repoFixture{
				{
					id: "repo-mixed", owner: "AnomalyCo", repo: "Rune",
					branch: "dev", edition: "ed_fq_1234", mcpStatus: "ACTIVE", isPublic: true, updatedAt: now,
				},
			},
			owner:       "anomalyco",
			repo:        "rune",
			userID:      "u1",
			wantBlocked: false,
			wantBranch:  "dev",
			wantEdition: "ed_fq_1234",
		},
		{
			name: "private dev-branch repo denies user without saved access",
			fixtures: []repoFixture{
				{
					id: "repo-priv", owner: "anomalyco", repo: "secret-rune",
					branch: "dev", edition: "ed_fq_1234", mcpStatus: "ACTIVE", isPublic: false, updatedAt: now,
				},
			},
			owner:       "anomalyco",
			repo:        "secret-rune",
			userID:      "u1",
			wantBlocked: true,
			wantStatus:  http.StatusForbidden,
			wantMsg:     "Repository is private",
		},
		{
			name: "private dev-branch repo allows user with saved access",
			fixtures: []repoFixture{
				{
					id: "repo-priv", owner: "anomalyco", repo: "secret-rune",
					branch: "dev", edition: "ed_fq_1234", mcpStatus: "ACTIVE", isPublic: false, updatedAt: now,
				},
			},
			savedAccess: map[string]bool{"repo-priv|u1": true},
			owner:       "anomalyco",
			repo:        "secret-rune",
			userID:      "u1",
			wantBlocked: false,
			wantBranch:  "dev",
			wantEdition: "ed_fq_1234",
		},
		{
			name: "paused dev-branch repo returns 503",
			fixtures: []repoFixture{
				{
					id: "repo-paused", owner: "anomalyco", repo: "paused-rune",
					branch: "dev", edition: "ed_fq_1234", mcpStatus: "PAUSED", isPublic: true, updatedAt: now,
				},
			},
			owner:       "anomalyco",
			repo:        "paused-rune",
			userID:      "u1",
			wantBlocked: true,
			wantStatus:  http.StatusServiceUnavailable,
			wantMsg:     "currently paused",
		},
		{
			name:        "nonexistent repo returns 404",
			fixtures:    nil,
			owner:       "anomalyco",
			repo:        "missing",
			userID:      "u1",
			wantBlocked: true,
			wantStatus:  http.StatusNotFound,
			wantMsg:     "Repository not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fq := newFakeRepoQuerier(t, tt.fixtures...)
			for k, v := range tt.savedAccess {
				fq.savedAccess[k] = v
			}
			pgStore := newPgxRepoTestStore(t, fq)
			srv := newTestServerWithStore(t, pgStore)

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/mcp/"+tt.owner+"/"+tt.repo, nil)
			row, blocked := srv.checkRepoGate(rec, req, tt.owner, tt.repo, tt.userID, json.RawMessage("1"))

			assert.Equal(t, tt.wantBlocked, blocked)
			if tt.wantBlocked {
				assert.Equal(t, tt.wantStatus, rec.Code)
				assert.Contains(t, rec.Body.String(), tt.wantMsg)
				return
			}
			require.NotNil(t, row)
			assert.Equal(t, tt.wantBranch, row.Branch)
			assert.Equal(t, tt.wantEdition, row.Edition)
		})
	}
}

func TestNativeReadDispatch_NonMainAndSingleEdition(t *testing.T) {
	now := time.Now().UTC()

	tests := []struct {
		name     string
		path     string
		fixtures []repoFixture
	}{
		{
			name: "dev branch with empty edition dispatches native browse",
			path: "/api/mcp/anomalyco/rune",
			fixtures: []repoFixture{
				{
					id: "repo-dev", owner: "anomalyco", repo: "rune",
					branch: "dev", edition: "", mcpStatus: "ACTIVE", category: "CLI", isPublic: true, updatedAt: now,
				},
			},
		},
		{
			name: "dev branch with Free Queue edition dispatches native browse",
			path: "/api/mcp/anomalyco/rune",
			fixtures: []repoFixture{
				{
					id: "repo-dev-fq", owner: "anomalyco", repo: "rune",
					branch: "dev", edition: "ed_fq_1234", mcpStatus: "ACTIVE", category: "CLI", isPublic: true, updatedAt: now,
				},
			},
		},
		{
			name: "mixed-case URL path with dev branch and Free Queue edition dispatches native browse",
			path: "/api/mcp/AnomalyCo/Rune",
			fixtures: []repoFixture{
				{
					id: "repo-mixed-fq", owner: "AnomalyCo", repo: "Rune",
					branch: "dev", edition: "ed_fq_1234", mcpStatus: "ACTIVE", category: "CLI", isPublic: true, updatedAt: now,
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fq := newFakeRepoQuerier(t, tt.fixtures...)
			for _, f := range tt.fixtures {
				fq.docsByRepoID[f.id] = []db.MCPListRepoDocumentsRow{
					{
						ID:    "doc-1",
						Path:  "README.md",
						Title: pgtype.Text{String: "Rune Architecture", Valid: true},
					},
				}
			}

			ts := newPgxBackedReadServer(t, fq)
			resp, body := callRead(t, ts, tt.path, "browse", `{}`)
			defer resp.Body.Close()

			require.Equal(t, http.StatusOK, resp.StatusCode, "unexpected body: %s", body)
			text, isError := parseResultText(t, body)
			assert.False(t, isError)
			assert.Contains(t, text, "Rune Architecture")
		})
	}
}

type recordingDBTX struct {
	lastQuery string
}

type errNoRowsRow struct{}

func (errNoRowsRow) Scan(...any) error { return pgx.ErrNoRows }

func (r *recordingDBTX) Exec(_ context.Context, sql string, _ ...interface{}) (pgconn.CommandTag, error) {
	r.lastQuery = sql
	return pgconn.CommandTag{}, nil
}

func (r *recordingDBTX) Query(_ context.Context, sql string, _ ...interface{}) (pgx.Rows, error) {
	r.lastQuery = sql
	return nil, pgx.ErrNoRows
}

func (r *recordingDBTX) QueryRow(_ context.Context, sql string, _ ...interface{}) pgx.Row {
	r.lastQuery = sql
	return errNoRowsRow{}
}

func (r *recordingDBTX) SendBatch(_ context.Context, _ *pgx.Batch) pgx.BatchResults {
	return nil
}

func TestGeneratedRepoLookupSQL_NoHardcodedMain(t *testing.T) {
	tests := []struct {
		name         string
		invoke       func(q *db.Queries)
		wantContains []string
		wantAbsent   []string
	}{
		{
			name: "MCPFindDefaultBranchRepo matches case-insensitively and prioritizes branch and empty edition",
			invoke: func(q *db.Queries) {
				_, _ = q.MCPFindDefaultBranchRepo(context.Background(), db.MCPFindDefaultBranchRepoParams{
					Owner: "anomalyco", Repo: "rune", Branch: "main",
				})
			},
			wantContains: []string{
				"LOWER(owner) = LOWER($1::text)",
				"LOWER(repo) = LOWER($2::text)",
				`ORDER BY (branch = $3::text) DESC, (edition = '') DESC, "isPublic" DESC, "updatedAt" DESC`,
			},
			wantAbsent: []string{"'main'"},
		},
		{
			name: "MCPResolveRepoBranchEdition matches owner and repo case-insensitively",
			invoke: func(q *db.Queries) {
				_, _ = q.MCPResolveRepoBranchEdition(context.Background(), db.MCPResolveRepoBranchEditionParams{
					Owner: "anomalyco", Repo: "rune", Branch: "main", Edition: "",
				})
			},
			wantContains: []string{
				"LOWER(owner) = LOWER($1::text)",
				"LOWER(repo) = LOWER($2::text)",
				"AND branch = $3::text",
				"AND edition = $4::text",
			},
			wantAbsent: []string{"'main'"},
		},
		{
			name: "MCPResolveRepoEdition matches owner and repo case-insensitively",
			invoke: func(q *db.Queries) {
				_, _ = q.MCPResolveRepoEdition(context.Background(), db.MCPResolveRepoEditionParams{
					Owner: "anomalyco", Repo: "rune", Edition: "ed_fq_1234",
				})
			},
			wantContains: []string{
				"LOWER(owner) = LOWER($1::text)",
				"LOWER(repo) = LOWER($2::text)",
				"AND edition = $3::text",
			},
			wantAbsent: []string{"'main'"},
		},
		{
			name: "GetExactRepositoryForSearch removes hardcoded main and orders by edition and updatedAt",
			invoke: func(q *db.Queries) {
				_, _ = q.GetExactRepositoryForSearch(context.Background(), db.GetExactRepositoryForSearchParams{
					Lower: "anomalyco", Lower_2: "rune",
				})
			},
			wantContains: []string{
				`WHERE LOWER("owner") = LOWER($1) AND LOWER("repo") = LOWER($2) AND "isPublic" = true`,
				`ORDER BY ("edition" = '') DESC, "updatedAt" DESC`,
			},
			wantAbsent: []string{`"branch" = 'main'`},
		},
		{
			name: "GetRepoForInRepoSearch removes hardcoded main and orders by edition, visibility, and updatedAt",
			invoke: func(q *db.Queries) {
				_, _ = q.GetRepoForInRepoSearch(context.Background(), db.GetRepoForInRepoSearchParams{
					Lower: "anomalyco", Lower_2: "rune",
				})
			},
			wantContains: []string{
				`WHERE LOWER(r."owner") = LOWER($1) AND LOWER(r."repo") = LOWER($2)`,
				`ORDER BY (r."edition" = '') DESC, r."isPublic" DESC, r."updatedAt" DESC`,
			},
			wantAbsent: []string{`"branch" = 'main'`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &recordingDBTX{}
			tt.invoke(db.New(rec))
			for _, sub := range tt.wantContains {
				assert.Contains(t, rec.lastQuery, sub)
			}
			for _, bad := range tt.wantAbsent {
				assert.NotContains(t, rec.lastQuery, bad)
			}
		})
	}
}

func TestPgxStore_LoadLatestSemanticGraph(t *testing.T) {
	var _ LatestSemanticGraphLoader = (*pgxStore)(nil)

	tests := []struct {
		name  string
		store *pgxStore
		owner string
		repo  string
	}{
		{
			name:  "nil pgxStore returns nil without error",
			store: nil,
			owner: "acme",
			repo:  "app",
		},
		{
			name:  "pgxStore without pool returns nil without error",
			store: &pgxStore{},
			owner: "acme",
			repo:  "app",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var loader LatestSemanticGraphLoader = tt.store
			art, err := loader.LoadLatestSemanticGraph(context.Background(), tt.owner, tt.repo)
			require.NoError(t, err)
			assert.Nil(t, art)
		})
	}
}

func TestDispatchEditionCacheKeyAndFailClosedTypo(t *testing.T) {
	now := time.Now().UTC()
	fq := newFakeRepoQuerier(t, repoFixture{
		id: "repo-fq-only", owner: "openai", repo: "codex",
		branch: "main", edition: "ed_fq_1234", mcpStatus: "ACTIVE", category: "CLI", isPublic: true, updatedAt: now,
	})
	fq.docsByRepoID["repo-fq-only"] = []db.MCPListRepoDocumentsRow{
		{ID: "doc-1", Path: "01-sandbox.md", Title: pgtype.Text{String: "Sandbox Architecture", Valid: true}},
	}

	ts, srv, _ := newPgxBackedReadServerWithServer(t, fq)

	resp1, body1 := callRead(t, ts, "/api/mcp/openai/codex", "browse", `{}`)
	defer resp1.Body.Close()
	require.Equal(t, http.StatusOK, resp1.StatusCode)
	text1, isErr1 := parseResultText(t, body1)
	require.False(t, isErr1)
	assert.Contains(t, text1, "Sandbox Architecture")

	projEmpty, hitEmpty := srv.projectionStore.Get("openai", "codex", "")
	require.True(t, hitEmpty, "omitted edition request must warm empty-edition projection alias")
	assert.Equal(t, "ed_fq_1234", projEmpty.Edition)
	projExact, hitExact := srv.projectionStore.Get("openai", "codex", "ed_fq_1234")
	require.True(t, hitExact, "canonical ed_fq_ projection must also be cached")
	assert.Equal(t, projEmpty.RepoID, projExact.RepoID)

	prevHits := fq.branchEditionHits
	resp2, body2 := callRead(t, ts, "/api/mcp/openai/codex", "browse", `{}`)
	defer resp2.Body.Close()
	require.Equal(t, http.StatusOK, resp2.StatusCode)
	text2, isErr2 := parseResultText(t, body2)
	require.False(t, isErr2)
	assert.Contains(t, text2, "Sandbox Architecture")
	assert.Equal(t, prevHits, fq.branchEditionHits, "second request omitting ?edition= must hit ProjectionStore fast track without DB queries")

	respTypo, bodyTypo := callRead(t, ts, "/api/mcp/openai/codex?edition=typo_ed", "browse", `{}`)
	defer respTypo.Body.Close()
	assert.Equal(t, http.StatusNotFound, respTypo.StatusCode)
	errMsg, _ := parseResultText(t, bodyTypo)
	assert.Equal(t, `Edition "typo_ed" not found for openai/codex`, errMsg)
}

func TestPgxStore_ListActiveOutlinesByRepoIDs(t *testing.T) {
	fq := newFakeRepoQuerier(t)
	fq.outlinesByRepo = []db.MCPListActiveOutlinesByRepoIDsRow{
		{
			RepositoryId: "r-parts", OutlineID: "ol-1", OutlineMode: "hybrid", OutlineVersion: 2,
			ChapterID: "ch-1", PartID: pgtype.Text{String: "p-1", Valid: true}, PartTitle: pgtype.Text{String: "Part One", Valid: true}, PartOrder: pgtype.Int4{Int32: 1, Valid: true},
			ChapterTitle: "Intro", ChapterSummary: pgtype.Text{String: "Intro sum", Valid: true}, ChapterOrder: 1,
			NodeID: pgtype.Text{String: "n-1", Valid: true}, NodeTitle: pgtype.Text{String: "Intro", Valid: true}, DocPath: pgtype.Text{String: "01.md", Valid: true},
		},
		{
			RepositoryId: "r-parts", OutlineID: "ol-1", OutlineMode: "hybrid", OutlineVersion: 2,
			ChapterID: "ch-2", PartID: pgtype.Text{String: "p-1", Valid: true}, PartTitle: pgtype.Text{String: "Part One", Valid: true}, PartOrder: pgtype.Int4{Int32: 1, Valid: true},
			ChapterTitle: "Engine", ChapterSummary: pgtype.Text{String: "Engine sum", Valid: true}, ChapterOrder: 2,
			NodeID: pgtype.Text{String: "n-2a", Valid: true}, NodeTitle: pgtype.Text{String: "Loop", Valid: true}, DocPath: pgtype.Text{String: "02a.md", Valid: true},
		},
		{
			RepositoryId: "r-parts", OutlineID: "ol-1", OutlineMode: "hybrid", OutlineVersion: 2,
			ChapterID: "ch-2", PartID: pgtype.Text{String: "p-1", Valid: true}, PartTitle: pgtype.Text{String: "Part One", Valid: true}, PartOrder: pgtype.Int4{Int32: 1, Valid: true},
			ChapterTitle: "Engine", ChapterSummary: pgtype.Text{String: "Engine sum", Valid: true}, ChapterOrder: 2,
			NodeID: pgtype.Text{String: "n-2b", Valid: true}, NodeTitle: pgtype.Text{String: "Queue", Valid: true}, DocPath: pgtype.Text{String: "02b.md", Valid: true},
		},
	}

	store := newPgxRepoTestStore(t, fq)
	got, err := store.ListActiveOutlinesByRepoIDs(context.Background(), []string{"r-parts", "r-missing"})
	require.NoError(t, err)
	require.Contains(t, got, "r-parts")
	assert.NotContains(t, got, "r-missing")

	chs := extractTeachingChapters(got["r-parts"].NavTree)
	require.Len(t, chs, 2)
	assert.Equal(t, chapterLite{Title: "Intro", Summary: "Intro sum"}, chs[0])
	assert.Equal(t, chapterLite{Title: "Engine", Summary: "Engine sum"}, chs[1])
}
