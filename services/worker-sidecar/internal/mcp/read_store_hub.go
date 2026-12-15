package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/opengits/worker-sidecar/internal/platform/db"
)

var (
	bookshelfListCache = newTTLCache(30*time.Second, 512)
	bookshelfRepoCache = newTTLCache(45*time.Second, 512)
)

func parseHubRef(ref string) (base, edition string) {
	at := strings.LastIndex(ref, "@")
	if at > 0 && at < len(ref)-1 {
		return ref[:at], ref[at+1:]
	}
	return ref, ""
}

// bookshelfRepoKey keys a user's lookup of a shelf repository by ref and edition. The ref is either a
// repository ID or an owner/repo pair.
func bookshelfRepoKey(userID, base, edition string) string {
	return joinCacheKey("bookshelf-repo", userID, strings.ToLower(strings.TrimSpace(base)), strings.ToLower(strings.TrimSpace(edition)))
}

func (s *pgxStore) ListUserBookshelfRepos(ctx context.Context, userID string) ([]BookshelfRepoRow, error) {
	if userID == "" {
		return nil, nil
	}
	v, err := bookshelfListCache.getOrLoad(userID, func() (any, error) {
		loadCtx, cancel := detachedCacheCtx(ctx, 8*time.Second)
		defer cancel()
		rows, qerr := db.New(s.pool).MCPListUserBookshelfRepos(loadCtx, userID)
		if qerr != nil {
			return nil, qerr
		}
		out := make([]BookshelfRepoRow, 0, len(rows))
		for _, r := range rows {
			repoRow := toRepoRow(r.ID, r.Owner, r.Repo, r.Branch, r.Edition, r.SemVerLabel, r.McpStatus, r.Category, r.IsPublic, r.NavTree, r.RepoProfile, r.GitSha, r.HasUpstreamUpdate, r.UpdatedAt)
			repoRow.ReviewLlm = json.RawMessage(r.ReviewLlm)
			out = append(out, BookshelfRepoRow{
				RepoRow:     *repoRow,
				Tags:        r.Tags,
				IsVerified:  r.IsVerified,
				StarCount:   int(r.StarCount),
				BestUsedFor: r.BestUsedFor,
				UpdatedAt:   r.UpdatedAt.Time,
				LastReadAt:  r.LastReadAt.Time,
			})
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	out, _ := v.([]BookshelfRepoRow)
	return out, nil
}

func (s *pgxStore) ResolveBookshelfRepo(ctx context.Context, userID, ref, edition string) (*ResolvedRepo, error) {
	if ref == "" {
		return nil, nil
	}
	base, refEdition := parseHubRef(ref)
	effectiveEdition := edition
	if effectiveEdition == "" {
		effectiveEdition = refEdition
	}

	cacheKey := bookshelfRepoKey(userID, base, effectiveEdition)
	v, err := bookshelfRepoCache.getOrLoadWithCustomTTL(cacheKey, func() (any, time.Duration, error) {
		loadCtx, cancel := detachedCacheCtx(ctx, 8*time.Second)
		defer cancel()
		resolved, qerr := s.resolveBookshelfRepoUncached(loadCtx, userID, base, effectiveEdition)
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return (any)(nil), 10 * time.Second, nil
			}
			return nil, 0, qerr
		}
		return resolved, 45 * time.Second, nil
	})
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, pgx.ErrNoRows
	}
	return v.(*ResolvedRepo), nil
}

func (s *pgxStore) resolveBookshelfRepoUncached(ctx context.Context, userID, base, effectiveEdition string) (*ResolvedRepo, error) {
	parts := strings.Split(base, "/")
	ownerPart := ""
	repoPart := ""
	if len(parts) >= 2 {
		// Lowercase owner/repo to match normalized DB rows and avoid wildcard ILIKE escapes.
		ownerPart = strings.ToLower(strings.TrimSpace(parts[0]))
		repoPart = strings.ToLower(strings.TrimSpace(parts[1]))
	}

	q := db.New(s.pool)
	r, err := q.MCPLookupBookshelfRepo(ctx, db.MCPLookupBookshelfRepoParams{
		UserId:  userID,
		ID:      base,
		Owner:   ownerPart,
		Repo:    repoPart,
		Edition: effectiveEdition,
	})
	var repoRow *RepoRow
	if err == nil {
		repoRow = toRepoRow(r.ID, r.Owner, r.Repo, r.Branch, r.Edition, r.SemVerLabel, r.McpStatus, r.Category, r.IsPublic, r.NavTree, r.RepoProfile, r.GitSha, r.HasUpstreamUpdate, r.UpdatedAt)
		repoRow.ReviewLlm = json.RawMessage(r.ReviewLlm)
	} else if errors.Is(err, pgx.ErrNoRows) && ownerPart != "" && repoPart != "" {
		pub, pubErr := q.MCPLookupPublicApprovedRepo(ctx, db.MCPLookupPublicApprovedRepoParams{
			UserId:  userID,
			Owner:   ownerPart,
			Repo:    repoPart,
			Edition: effectiveEdition,
		})
		if pubErr != nil {
			return nil, pubErr
		}
		repoRow = toRepoRow(pub.ID, pub.Owner, pub.Repo, pub.Branch, pub.Edition, pub.SemVerLabel, pub.McpStatus, pub.Category, pub.IsPublic, pub.NavTree, pub.RepoProfile, pub.GitSha, pub.HasUpstreamUpdate, pub.UpdatedAt)
		repoRow.ReviewLlm = json.RawMessage(pub.ReviewLlm)
	} else {
		return nil, err
	}

	docs, err := s.listRepoDocuments(ctx, repoRow.ID, userID)
	if err != nil {
		return nil, err
	}
	targetLabel := repoRow.SemVerLabel
	if targetLabel == nil || *targetLabel == "" {
		targetLabel = &repoRow.Branch
	}
	return &ResolvedRepo{
		Repository:         *repoRow,
		Documents:          docs,
		TargetVersionLabel: targetLabel,
	}, nil
}

func (s *pgxStore) FindConceptAcrossBookshelf(ctx context.Context, userID, query string, limit int) ([]CrossRepoConceptHit, map[string]GlobalConceptMeta, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, nil, nil
	}
	if limit <= 0 {
		limit = 30
	}

	rows, err := db.New(s.pool).MCPFindConceptAcrossBookshelf(ctx, db.MCPFindConceptAcrossBookshelfParams{
		UserId: userID,
		Query:  trimmed,
		Limit:  int32(limit),
	})
	if err != nil {
		return nil, nil, err
	}

	var hits []CrossRepoConceptHit
	gcIDs := make(map[string]bool)
	for _, r := range rows {
		var gcID, headingPath, docPath *string
		if r.GlobalConceptId.Valid {
			gcID = &r.GlobalConceptId.String
		}
		if r.HeadingPath.Valid {
			headingPath = &r.HeadingPath.String
		}
		if r.DocPath.Valid {
			docPath = &r.DocPath.String
		}
		h := CrossRepoConceptHit{
			ConceptID:       r.ConceptID,
			ConceptName:     r.ConceptName,
			Category:        r.Category,
			GlobalConceptID: gcID,
			DocPath:         docPath,
			HeadingPath:     headingPath,
			RepoID:          r.RepoID,
			RepoOwner:       r.RepoOwner,
			RepoName:        r.RepoName,
		}
		if docPath != nil && headingPath != nil && *docPath != "" && *headingPath != "" {
			h.Address = buildCleanSectionAddress(*docPath, *headingPath)
		}
		if gcID != nil && *gcID != "" {
			gcIDs[*gcID] = true
		}
		hits = append(hits, h)
	}

	gcMap := make(map[string]GlobalConceptMeta)
	if len(gcIDs) > 0 {
		idList := make([]string, 0, len(gcIDs))
		for id := range gcIDs {
			idList = append(idList, id)
		}
		grows, err := db.New(s.pool).MCPGlobalConceptsByIDs(ctx, idList)
		if err == nil {
			for _, gr := range grows {
				gcMap[gr.ID] = GlobalConceptMeta{
					CanonicalName: gr.CanonicalName,
					Aliases:       gr.Aliases,
				}
			}
		}
	}
	return hits, gcMap, nil
}
