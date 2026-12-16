package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/atlas"
	"github.com/opengits/worker-sidecar/internal/platform/db"
	"github.com/opengits/worker-sidecar/internal/rsg"
)

// ErrEditionNotFound indicates an explicitly requested edition does not exist for a repository.
var ErrEditionNotFound = errors.New("requested edition not found")

var atlasNodesCache = newTTLCache(60*time.Second, 512)

func atlasCacheKey(owner, repo string) string {
	o, r := atlas.NormalizeOwnerRepo(owner, repo)
	if o == "" || r == "" {
		return ""
	}
	return joinCacheKey("atlas", o, r)
}

func (s *pgxStore) ListRepoAtlasNodes(ctx context.Context, owner, repo string) ([]atlas.Node, error) {
	o, r := atlas.NormalizeOwnerRepo(owner, repo)
	if o == "" || r == "" {
		return nil, nil
	}
	key := atlasCacheKey(o, r)
	val, err := atlasNodesCache.getOrLoad(key, func() (any, error) {
		loadCtx, cancel := detachedCacheCtx(ctx, 5*time.Second)
		defer cancel()
		rows, qErr := s.repoQueries().ListRepoAtlasNodes(loadCtx, db.ListRepoAtlasNodesParams{
			Owner: o,
			Repo:  r,
		})
		if qErr != nil {
			return nil, qErr
		}
		return atlas.NodesFromDBRows(rows), nil
	})
	if err != nil {
		return nil, err
	}
	nodes, _ := val.([]atlas.Node)
	return nodes, nil
}

func toRepoRow(id, owner, repo, branch, edition string, semVerLabel pgtype.Text, mcpStatus string, category pgtype.Text, isPublic bool, navTree, repoProfile []byte, gitSha pgtype.Text, hasUpstreamUpdate bool, updatedAt pgtype.Timestamp) *RepoRow {
	var sv *string
	if semVerLabel.Valid {
		sv = &semVerLabel.String
	}
	cat := ""
	if category.Valid {
		cat = category.String
	}
	sha := ""
	if gitSha.Valid {
		sha = gitSha.String
	}
	var updated time.Time
	if updatedAt.Valid {
		updated = updatedAt.Time
	}
	return &RepoRow{
		ID:                id,
		Owner:             owner,
		Repo:              repo,
		Branch:            branch,
		Edition:           edition,
		GitSha:            sha,
		HasUpstreamUpdate: hasUpstreamUpdate,
		UpdatedAt:         updated,
		SemVerLabel:       sv,
		McpStatus:         mcpStatus,
		Category:          cat,
		IsPublic:          isPublic,
		NavTree:           json.RawMessage(navTree),
		RepoProfile:       json.RawMessage(repoProfile),
	}
}

func trimSpace(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t' || s[0] == '\n' || s[0] == '\r') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t' || s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}

func (s *pgxStore) repoQueries() db.Querier {
	if s.querier != nil {
		return s.querier
	}
	return db.New(s.pool)
}

func (s *pgxStore) FindDefaultBranchRepo(ctx context.Context, owner, repo, defaultBranch string) (*RepoRow, error) {
	r, err := s.repoQueries().MCPFindDefaultBranchRepo(ctx, db.MCPFindDefaultBranchRepoParams{
		Owner:  owner,
		Repo:   repo,
		Branch: defaultBranch,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return toRepoRow(r.ID, r.Owner, r.Repo, r.Branch, r.Edition, r.SemVerLabel, r.McpStatus, r.Category, r.IsPublic, r.NavTree, r.RepoProfile, r.GitSha, r.HasUpstreamUpdate, r.UpdatedAt), nil
}

func (s *pgxStore) HasSavedRepoAccess(ctx context.Context, repositoryID, userID string) (bool, error) {
	one, err := s.repoQueries().MCPHasSavedRepoAccess(ctx, db.MCPHasSavedRepoAccessParams{
		RepositoryId: repositoryID,
		UserId:       userID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return one == 1, err
}

// Shared single-repo & by-ID caches; public repos without user-owned private docs share one
// cross-user cache entry so multi-user traffic does not multiply PG queries or heap usage.
var (
	resolveCache     = newTTLCache(60*time.Second, 1024)
	resolveByIDCache = newTTLCache(60*time.Second, 512)
)

func (s *pgxStore) ResolveRepoByID(ctx context.Context, repositoryID, userID string) (*ResolvedRepo, error) {
	id := trimSpace(repositoryID)
	if id == "" {
		return nil, nil
	}
	userKey := ""
	if userID != "" {
		hasPrivate, err := s.HasPrivateDocs(ctx, id, userID)
		// An indeterminate answer fails closed onto the caller's own entry, which never serves anyone else.
		if err != nil || hasPrivate {
			userKey = userID
		}
	}
	cacheKey := joinCacheKey("repo-by-id", id, userKey)
	v, err := resolveByIDCache.getOrLoadWithCustomTTL(cacheKey, func() (any, time.Duration, error) {
		loadCtx, cancel := detachedCacheCtx(ctx, 8*time.Second)
		defer cancel()
		r, qerr := s.repoQueries().MCPResolveRepoByID(loadCtx, id)
		if errors.Is(qerr, pgx.ErrNoRows) {
			return (any)(nil), 10 * time.Second, nil
		}
		if qerr != nil {
			return nil, 0, qerr
		}
		row := toRepoRow(r.ID, r.Owner, r.Repo, r.Branch, r.Edition, r.SemVerLabel, r.McpStatus, r.Category, r.IsPublic, r.NavTree, r.RepoProfile, r.GitSha, r.HasUpstreamUpdate, r.UpdatedAt)
		docs, derr := s.listRepoDocuments(loadCtx, row.ID, userKey)
		if derr != nil {
			return nil, 0, derr
		}
		targetLabel := row.SemVerLabel
		if targetLabel == nil || *targetLabel == "" {
			targetLabel = &row.Branch
		}
		return &ResolvedRepo{Repository: *row, Documents: docs, TargetVersionLabel: targetLabel}, 60 * time.Second, nil
	})
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, nil
	}
	return v.(*ResolvedRepo), nil
}

func (s *pgxStore) ResolveSingleRepo(ctx context.Context, owner, repo, defaultBranch, edition, userID string) (*ResolvedRepo, error) {
	wantedEdition := trimSpace(edition)
	ownerLow := strings.ToLower(owner)
	repoLow := strings.ToLower(repo)
	isPersonal := ownerLow == "personal" || ownerLow == "default"
	sharedKey := joinCacheKey("repo", ownerLow, repoLow, defaultBranch, wantedEdition)

	// Fast path: reuse cross-user public cache when the caller is known to have no private doc overrides.
	if !isPersonal {
		if v, ok := resolveCache.get(sharedKey); ok {
			if v == nil {
				return nil, nil
			}
			res := v.(*ResolvedRepo)
			if res.Repository.IsPublic && s.mayReuseShared(ctx, res.Repository.ID, userID) {
				return res, nil
			}
		}
	}

	cacheKey := sharedKey
	if isPersonal || userID != "" {
		cacheKey = joinCacheKey("repo", ownerLow, repoLow, defaultBranch, wantedEdition, userID)
	}
	v, err := resolveCache.getOrLoadWithCustomTTL(cacheKey, func() (any, time.Duration, error) {
		loadCtx, cancel := detachedCacheCtx(ctx, 8*time.Second)
		defer cancel()
		resolved, qerr := s.resolveSingleRepoUncached(loadCtx, owner, repo, defaultBranch, wantedEdition, userID)
		if qerr != nil {
			return nil, 0, qerr
		}
		if resolved == nil {
			if !isPersonal {
				resolveCache.set(sharedKey, (any)(nil), 10*time.Second)
			}
			return (any)(nil), 10 * time.Second, nil // Negative-cache misses for 10s to absorb repo-enumeration scans.
		}
		// Only a public repo loaded for a caller who owns no private docs is shareable: such an entry holds
		// public documents only. An anonymous load is shareable by construction.
		if !isPersonal && resolved.Repository.IsPublic && s.mayReuseShared(loadCtx, resolved.Repository.ID, userID) {
			resolveCache.set(sharedKey, resolved, 60*time.Second)
		}
		return resolved, 60 * time.Second, nil
	})
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, nil
	}
	return v.(*ResolvedRepo), nil
}

// mayReuseShared reports whether the caller may be served the cross-user entry of a public repository:
// an anonymous caller always may; a signed-in caller only when a successful lookup shows they own no
// private documents in it. A failed lookup fails closed onto the per-user path.
func (s *pgxStore) mayReuseShared(ctx context.Context, repositoryID, userID string) bool {
	if userID == "" {
		return true
	}
	hasPrivate, err := s.HasPrivateDocs(ctx, repositoryID, userID)
	return err == nil && !hasPrivate
}

func (s *pgxStore) resolveSingleRepoUncached(ctx context.Context, owner, repo, defaultBranch, edition, userID string) (*ResolvedRepo, error) {

	ownerT, repoT := strings.ToLower(trimSpace(owner)), strings.ToLower(trimSpace(repo))
	wantedEdition := trimSpace(edition)

	var row *RepoRow
	var err error
	q := s.repoQueries()
	switch {
	case ownerT == "personal" || ownerT == "default":
		r, qerr := q.MCPResolveRepoPersonal(ctx, db.MCPResolveRepoPersonalParams{
			Repo:    repoT,
			Edition: wantedEdition,
		})
		if qerr == nil {
			row = toRepoRow(r.ID, r.Owner, r.Repo, r.Branch, r.Edition, r.SemVerLabel, r.McpStatus, r.Category, r.IsPublic, r.NavTree, r.RepoProfile, r.GitSha, r.HasUpstreamUpdate, r.UpdatedAt)
		} else if !errors.Is(qerr, pgx.ErrNoRows) {
			err = qerr
		}
	default:
		r, qerr := q.MCPResolveRepoBranchEdition(ctx, db.MCPResolveRepoBranchEditionParams{
			Owner:   ownerT,
			Repo:    repoT,
			Branch:  defaultBranch,
			Edition: wantedEdition,
		})
		if qerr == nil {
			row = toRepoRow(r.ID, r.Owner, r.Repo, r.Branch, r.Edition, r.SemVerLabel, r.McpStatus, r.Category, r.IsPublic, r.NavTree, r.RepoProfile, r.GitSha, r.HasUpstreamUpdate, r.UpdatedAt)
		} else if errors.Is(qerr, pgx.ErrNoRows) {
			r2, qerr2 := q.MCPResolveRepoEdition(ctx, db.MCPResolveRepoEditionParams{
				Owner:   ownerT,
				Repo:    repoT,
				Edition: wantedEdition,
			})
			if qerr2 == nil {
				row = toRepoRow(r2.ID, r2.Owner, r2.Repo, r2.Branch, r2.Edition, r2.SemVerLabel, r2.McpStatus, r2.Category, r2.IsPublic, r2.NavTree, r2.RepoProfile, r2.GitSha, r2.HasUpstreamUpdate, r2.UpdatedAt)
			} else if !errors.Is(qerr2, pgx.ErrNoRows) {
				err = qerr2
			}
		} else {
			err = qerr
		}
	}
	if err != nil {
		return nil, err
	}
	// Fail closed when an explicit edition is requested so typos never silently serve another edition.
	if row == nil && wantedEdition != "" {
		return nil, fmt.Errorf("%w: %q for %s/%s", ErrEditionNotFound, wantedEdition, ownerT, repoT)
	}
	if row == nil && ownerT != "personal" && ownerT != "default" {
		// Fall back to the canonical repository row so single-edition repos (e.g. ed_fq_* on non-main branches) resolve when no edition is specified.
		row, err = s.FindDefaultBranchRepo(ctx, ownerT, repoT, defaultBranch)
		if err != nil {
			return nil, err
		}
	}
	if row == nil {
		return nil, nil
	}

	docs, err := s.listRepoDocuments(ctx, row.ID, userID)
	if err != nil {
		return nil, err
	}

	targetLabel := row.SemVerLabel
	if targetLabel == nil || *targetLabel == "" {
		targetLabel = &row.Branch
	}
	return &ResolvedRepo{Repository: *row, Documents: docs, TargetVersionLabel: targetLabel}, nil
}

func (s *pgxStore) listRepoDocuments(ctx context.Context, repositoryID, userID string) ([]DocMeta, error) {
	rows, err := s.repoQueries().MCPListRepoDocuments(ctx, db.MCPListRepoDocumentsParams{
		RepositoryId: repositoryID,
		OwnerUserId:  pgtype.Text{String: userID, Valid: userID != ""},
	})
	if err != nil {
		return nil, err
	}
	docs := make([]DocMeta, 0, len(rows))
	for _, r := range rows {
		title := ""
		if r.Title.Valid {
			title = r.Title.String
		}
		var summary *string
		if r.Summary.Valid {
			summary = &r.Summary.String
		}
		docs = append(docs, DocMeta{
			ID:      r.ID,
			Path:    r.Path,
			Title:   title,
			Summary: summary,
		})
	}
	return docs, nil
}

func (s *pgxStore) FindDocContent(ctx context.Context, repositoryID, docID, userID string) (*string, error) {
	row, err := db.New(s.pool).MCPFindDocContent(ctx, db.MCPFindDocContentParams{
		ID:           docID,
		RepositoryId: repositoryID,
		OwnerUserId:  pgtype.Text{String: userID, Valid: userID != ""},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	if row.LayeredContent.Valid && row.LayeredContent.String != "" {
		return &row.LayeredContent.String, nil
	}
	if row.LegacyContent.Valid {
		return &row.LegacyContent.String, nil
	}
	return nil, nil
}

func (s *pgxStore) FindBundleDoc(ctx context.Context, repositoryID, path string) (string, string, string, bool, error) {
	row, err := db.New(s.pool).MCPFindBundleDoc(ctx, db.MCPFindBundleDocParams{
		RepositoryId: repositoryID,
		Lower:        path,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", false, nil
	}
	if err != nil {
		return "", "", "", false, err
	}
	actualTitle := ""
	if row.Title.Valid {
		actualTitle = row.Title.String
	}
	actualPath := path
	if row.Path != "" {
		actualPath = row.Path
	}
	actualContent := ""
	if row.LayeredContent.Valid && row.LayeredContent.String != "" {
		actualContent = row.LayeredContent.String
	} else if row.LegacyContent.Valid {
		actualContent = row.LegacyContent.String
	}
	if actualContent == "" {
		return actualTitle, actualPath, "", false, nil
	}
	return actualTitle, actualPath, actualContent, true, nil
}

func (s *pgxStore) ListChunksByDoc(ctx context.Context, docID string) ([]Chunk, error) {
	rows, err := db.New(s.pool).MCPListChunksByDoc(ctx, pgtype.Text{String: docID, Valid: docID != ""})
	if err != nil {
		return nil, err
	}
	chunks := make([]Chunk, 0, len(rows))
	for _, r := range rows {
		var h, hp, sv *string
		if r.Heading.Valid {
			h = &r.Heading.String
		}
		if r.HeadingPath.Valid {
			hp = &r.HeadingPath.String
		}
		if r.SemVerLabel.Valid {
			sv = &r.SemVerLabel.String
		}
		chunks = append(chunks, Chunk{
			Heading:     h,
			HeadingPath: hp,
			Content:     r.Content,
			SemVerLabel: sv,
		})
	}
	return chunks, nil
}

func (s *pgxStore) ListChunkHeadings(ctx context.Context, docID string, take int) ([]ChunkHeading, error) {
	rows, err := db.New(s.pool).MCPListChunkHeadings(ctx, db.MCPListChunkHeadingsParams{
		DocumentId: pgtype.Text{String: docID, Valid: docID != ""},
		Limit:      int32(take),
	})
	if err != nil {
		return nil, err
	}
	out := make([]ChunkHeading, 0, len(rows))
	for _, r := range rows {
		var h, hp *string
		if r.Heading.Valid {
			h = &r.Heading.String
		}
		if r.HeadingPath.Valid {
			hp = &r.HeadingPath.String
		}
		ct := r.ContentType
		out = append(out, ChunkHeading{
			Heading:     h,
			HeadingPath: hp,
			ContentType: &ct,
		})
	}
	return out, nil
}

func (s *pgxStore) GetRepoGitSha(ctx context.Context, repositoryID string) (owner, repo, sha string, ok bool) {
	row, err := db.New(s.pool).MCPGetRepoGitSha(ctx, repositoryID)
	if err != nil || !row.GitSha.Valid || row.GitSha.String == "" {
		return "", "", "", false
	}
	return row.Owner, row.Repo, row.GitSha.String, true
}

var _ LatestSemanticGraphLoader = (*pgxStore)(nil)

func (s *pgxStore) LoadSemanticGraph(ctx context.Context, owner, repo, sha string) (*rsg.SemanticGraphArtifact, error) {
	if s == nil || s.pool == nil {
		return nil, nil
	}
	return rsg.NewPgGraphStore(s.pool).LoadArtifact(ctx, owner, repo, sha)
}

func (s *pgxStore) LoadLatestSemanticGraph(ctx context.Context, owner, repo string) (*rsg.SemanticGraphArtifact, error) {
	if s == nil || s.pool == nil {
		return nil, nil
	}
	return rsg.NewPgGraphStore(s.pool).LoadLatestArtifact(ctx, owner, repo)
}

func (s *pgxStore) HasPrivateDocs(ctx context.Context, repositoryID, userID string) (bool, error) {
	if userID == "" || repositoryID == "" {
		return false, nil
	}
	one, err := s.repoQueries().MCPHasPrivateDocs(ctx, db.MCPHasPrivateDocsParams{
		RepositoryId: repositoryID,
		OwnerUserId:  pgtype.Text{String: userID, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return one == 1, nil
}

type outlineProjectedNode struct {
	Type     string                 `json:"type"`
	Kind     string                 `json:"kind,omitempty"`
	Title    string                 `json:"title"`
	Summary  string                 `json:"summary,omitempty"`
	Path     string                 `json:"path,omitempty"`
	Children []outlineProjectedNode `json:"children,omitempty"`
}

// ListActiveOutlinesByRepoIDs batch-projects active TutorialOutline parts/chapters into NavTree JSON
// so Hub overviews, manifests, and resource listings avoid N+1 queries and stale NULL Repository.navTree.
func (s *pgxStore) ListActiveOutlinesByRepoIDs(ctx context.Context, repositoryIDs []string) (map[string]*ActiveOutlineInfo, error) {
	if len(repositoryIDs) == 0 || s == nil || (s.pool == nil && s.querier == nil) {
		return nil, nil
	}
	rows, err := s.repoQueries().MCPListActiveOutlinesByRepoIDs(ctx, repositoryIDs)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}

	type chapterAccum struct {
		id        string
		partID    string
		partTitle string
		partOrder int
		title     string
		summary   string
		order     int
		firstPath string
		children  []outlineProjectedNode
		seenNodes map[string]bool
	}
	type repoAccum struct {
		outlineID  string
		mode       string
		version    int
		chapters   []*chapterAccum
		chapterMap map[string]*chapterAccum
	}

	repoOrder := make([]string, 0, len(repositoryIDs))
	byRepo := make(map[string]*repoAccum, len(repositoryIDs))

	for _, r := range rows {
		acc, ok := byRepo[r.RepositoryId]
		if !ok {
			acc = &repoAccum{
				outlineID:  r.OutlineID,
				mode:       r.OutlineMode,
				version:    int(r.OutlineVersion),
				chapterMap: make(map[string]*chapterAccum),
			}
			byRepo[r.RepositoryId] = acc
			repoOrder = append(repoOrder, r.RepositoryId)
		}

		ch, chOK := acc.chapterMap[r.ChapterID]
		if !chOK {
			ch = &chapterAccum{
				id:        r.ChapterID,
				partID:    r.PartID.String,
				partTitle: r.PartTitle.String,
				partOrder: int(r.PartOrder.Int32),
				title:     strings.TrimSpace(r.ChapterTitle),
				summary:   strings.TrimSpace(r.ChapterSummary.String),
				order:     int(r.ChapterOrder),
				seenNodes: make(map[string]bool),
			}
			acc.chapterMap[r.ChapterID] = ch
			acc.chapters = append(acc.chapters, ch)
		}

		if r.NodeID.Valid && r.NodeID.String != "" && !ch.seenNodes[r.NodeID.String] {
			ch.seenNodes[r.NodeID.String] = true
			docPath := strings.TrimSpace(r.DocPath.String)
			if ch.firstPath == "" && docPath != "" {
				ch.firstPath = docPath
			}
			nodeTitle := strings.TrimSpace(r.NodeTitle.String)
			if nodeTitle != "" || docPath != "" {
				if nodeTitle == "" {
					nodeTitle = docPath
				}
				ch.children = append(ch.children, outlineProjectedNode{
					Type:  "file",
					Title: nodeTitle,
					Path:  docPath,
				})
			}
		}
	}

	out := make(map[string]*ActiveOutlineInfo, len(byRepo))
	for _, repoID := range repoOrder {
		acc := byRepo[repoID]
		type partGroup struct {
			id            string
			title         string
			order         int
			firstSubOrder int
			chapters      []outlineProjectedNode
		}
		type rootItem struct {
			order    int
			subOrder int
			title    string
			node     outlineProjectedNode
		}

		partOrder := make([]string, 0)
		parts := make(map[string]*partGroup)
		var rootItems []rootItem

		for _, ch := range acc.chapters {
			if ch.title == "" {
				continue
			}
			chNode := outlineProjectedNode{
				Type:    "file",
				Kind:    "chapter",
				Title:   ch.title,
				Summary: ch.summary,
				Path:    ch.firstPath,
			}
			if len(ch.children) > 1 {
				chNode.Type = "directory"
				chNode.Path = ""
				chNode.Children = ch.children
			}

			if ch.partID != "" && ch.partTitle != "" {
				pg, exists := parts[ch.partID]
				if !exists {
					pg = &partGroup{
						id:            ch.partID,
						title:         ch.partTitle,
						order:         ch.partOrder,
						firstSubOrder: ch.order,
					}
					parts[ch.partID] = pg
					partOrder = append(partOrder, ch.partID)
				}
				pg.chapters = append(pg.chapters, chNode)
				continue
			}

			rootItems = append(rootItems, rootItem{
				order:    ch.order,
				subOrder: ch.order,
				title:    ch.title,
				node:     chNode,
			})
		}

		for _, pid := range partOrder {
			pg := parts[pid]
			if len(pg.chapters) == 0 {
				continue
			}
			order := pg.order
			if order == 0 {
				order = pg.firstSubOrder
			}
			rootItems = append(rootItems, rootItem{
				order:    order,
				subOrder: pg.firstSubOrder,
				title:    pg.title,
				node: outlineProjectedNode{
					Type:     "directory",
					Kind:     "part",
					Title:    pg.title,
					Children: pg.chapters,
				},
			})
		}

		sort.SliceStable(rootItems, func(i, j int) bool {
			if rootItems[i].order != rootItems[j].order {
				return rootItems[i].order < rootItems[j].order
			}
			if rootItems[i].subOrder != rootItems[j].subOrder {
				return rootItems[i].subOrder < rootItems[j].subOrder
			}
			return rootItems[i].title < rootItems[j].title
		})

		nodes := make([]outlineProjectedNode, 0, len(rootItems))
		for _, item := range rootItems {
			nodes = append(nodes, item.node)
		}
		if len(nodes) == 0 {
			continue
		}
		navJSON, marshalErr := json.Marshal(nodes)
		if marshalErr != nil {
			continue
		}
		out[repoID] = &ActiveOutlineInfo{
			OutlineID: acc.outlineID,
			Mode:      acc.mode,
			Version:   acc.version,
			NavTree:   navJSON,
		}
	}

	return out, nil
}
