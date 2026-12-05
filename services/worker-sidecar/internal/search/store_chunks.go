package search

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/ogis"
)

const (
	defaultChunkSnippetRunes  = 100
	defaultGotchaSnippetRunes = 320
)

func resolveChunkSnippetLen(req SearchChunksRequest) int {
	if req.SnippetMaxLen > 0 {
		return req.SnippetMaxLen
	}
	if req.GotchasOnly {
		return defaultGotchaSnippetRunes
	}
	return defaultChunkSnippetRunes
}

func resolveSQLCandidateLimit(safeLimit int, gotchasOnly bool) int {
	if !gotchasOnly {
		return safeLimit
	}
	// Over-fetch candidates so post-SQL fence-aware filtering still meets safeLimit.
	expanded := safeLimit * 2
	if expanded < 40 {
		expanded = 40
	}
	if expanded > 100 {
		expanded = 100
	}
	return expanded
}

func appendTypeAndGotchaFilters(baseFilters []string, baseArgs []any, argIdx int, req SearchChunksRequest) ([]string, []any, int) {
	if len(req.ContentTypes) > 0 {
		types := req.ContentTypes
		if req.GotchasOnly {
			filtered := make([]string, 0, len(types))
			for _, ct := range types {
				if ct != "warning" {
					filtered = append(filtered, ct)
				}
			}
			types = filtered
		}
		if len(types) > 0 {
			baseFilters = append(baseFilters, fmt.Sprintf(`"DocumentChunk"."contentType" = ANY($%d)`, argIdx))
			baseArgs = append(baseArgs, types)
			argIdx++
		}
	}
	if req.GotchasOnly {
		baseFilters = append(baseFilters, buildGotchaSQLFilter())
	}
	return baseFilters, baseArgs, argIdx
}

func extractHitSnippet(gotchasOnly bool, content, fallbackQuery string, snippetLen int) string {
	if gotchasOnly {
		return ogis.ExtractGotchaSnippet(content, fallbackQuery, snippetLen)
	}
	return ogis.ExtractContextSnippet(content, fallbackQuery, snippetLen)
}

func (s *PgxStore) SearchRepositoryChunks(ctx context.Context, req SearchChunksRequest) ([]SearchChunkHit, error) {
	if s.pool == nil {
		return nil, fmt.Errorf("pgx pool is nil")
	}
	if req.RepositoryID == "" || (strings.TrimSpace(req.Query) == "" && strings.TrimSpace(req.RawQuery) == "") {
		return []SearchChunkHit{}, nil
	}

	fallbackQuery := strings.TrimSpace(req.RawQuery)
	if fallbackQuery == "" {
		fallbackQuery = strings.TrimSpace(req.Query)
	}
	searchQuery := strings.TrimSpace(req.Query)
	if searchQuery == "" {
		searchQuery = fallbackQuery
	}

	safeLimit := req.Limit
	if safeLimit <= 0 {
		safeLimit = 30
	} else if safeLimit > 100 {
		safeLimit = 100
	}
	sqlLimit := resolveSQLCandidateLimit(safeLimit, req.GotchasOnly)
	snippetLen := resolveChunkSnippetLen(req)

	ftsLanguage := getFtsLanguageConfig(req.Locale)
	tsQueryStr := buildTsQuery(searchQuery)

	baseArgs := []any{req.RepositoryID}
	baseFilters := []string{
		`"Document"."repositoryId" = $1`,
		`"Document"."status" = 'PROCESSED'`,
	}
	argIdx := 2

	if req.UserID != nil && *req.UserID != "" {
		baseFilters = append(baseFilters, fmt.Sprintf(`("Document"."ownerUserId" IS NULL OR "Document"."ownerUserId" = $%d)`, argIdx))
		baseArgs = append(baseArgs, *req.UserID)
		argIdx++
	} else {
		baseFilters = append(baseFilters, `"Document"."ownerUserId" IS NULL`, `"Repository"."isPublic" = true`)
	}

	searchFromJoin := buildSearchFromJoin()
	baseFilters, baseArgs, argIdx = appendTypeAndGotchaFilters(baseFilters, baseArgs, argIdx, req)

	if req.Version != "" {

		exactIdx := argIdx
		baseArgs = append(baseArgs, req.Version)
		argIdx++
		prefixIdx := argIdx
		baseArgs = append(baseArgs, req.Version+"%")
		argIdx++
		baseFilters = append(baseFilters, BuildVersionFilterPredicate(exactIdx, prefixIdx))
	}

	var rawRows []rawRepoChunkRow
	seenChunkIDs := make(map[string]bool)

	cleanQuery := strings.TrimSpace(searchQuery)
	if cleanQuery != "" {
		stage0Limit := sqlLimit
		if stage0Limit > 5 && !req.GotchasOnly {
			stage0Limit = 5
		}
		stage0Args := make([]any, len(baseArgs), len(baseArgs)+3)
		copy(stage0Args, baseArgs)

		conceptIdx := argIdx
		stage0Args = append(stage0Args, cleanQuery)

		slugIdx := argIdx + 1
		slug := mdpat.Slugify(cleanQuery)
		if slug == "" {
			slug = strings.ToLower(cleanQuery)
		}
		stage0Args = append(stage0Args, slug)

		limitIdx := argIdx + 2
		stage0Args = append(stage0Args, stage0Limit)

		querySQL := buildStage0ConceptSQL(searchFromJoin, baseFilters, conceptIdx, slugIdx, limitIdx)

		rows, err := s.pool.Query(ctx, querySQL, stage0Args...)
		if err == nil {
			v := 1.0
			appendRepoChunkRows(rows, 0, &v, req.GotchasOnly, seenChunkIDs, &rawRows)
			rows.Close()
		}
	}

	if tsQueryStr != "" {
		ftsArgs := make([]any, len(baseArgs), len(baseArgs)+2)
		copy(ftsArgs, baseArgs)

		tsIdx := argIdx
		ftsArgs = append(ftsArgs, tsQueryStr)

		limitIdx := argIdx + 1
		ftsArgs = append(ftsArgs, sqlLimit)

		querySQL := fmt.Sprintf(`
			SELECT "DocumentChunk"."id" AS chunk_id,
			       "Document"."id" AS doc_id,
			       "DocumentChunk"."heading",
			       "DocumentChunk"."headingPath",
			       "DocumentChunk"."content",
			       "Document"."title",
			       "Document"."path",
			       COALESCE("Repository"."edition", '') AS repo_edition,
			       COALESCE("Repository"."repoProfile"::text, '{}') AS repo_profile,
			       ts_rank("DocumentChunk"."searchVector", to_tsquery('%s'::regconfig, $%d))::float8 AS fts_rank
			%s
			WHERE %s
			  AND "DocumentChunk"."searchVector" @@ to_tsquery('%s'::regconfig, $%d)
			ORDER BY fts_rank DESC, "DocumentChunk"."id" ASC
			LIMIT $%d`,
			ftsLanguage, tsIdx,
			searchFromJoin,
			strings.Join(baseFilters, " AND "),
			ftsLanguage, tsIdx,
			limitIdx,
		)

		rows, err := s.pool.Query(ctx, querySQL, ftsArgs...)
		if err == nil {
			appendRepoChunkRows(rows, 1, nil, req.GotchasOnly, seenChunkIDs, &rawRows)
			rows.Close()
		}
	}

	if len(rawRows) == 0 {
		subArgs := make([]any, len(baseArgs), len(baseArgs)+2)
		copy(subArgs, baseArgs)

		likeIdx := argIdx
		subArgs = append(subArgs, "%"+fallbackQuery+"%")

		limitIdx := argIdx + 1
		subArgs = append(subArgs, sqlLimit)

		contentCond := ""
		if len([]rune(fallbackQuery)) >= 3 {
			contentCond = fmt.Sprintf(`OR (length("DocumentChunk"."content") < 5000 AND "DocumentChunk"."content" ILIKE $%d)`, likeIdx)
		}

		querySQL := fmt.Sprintf(`
			SELECT "DocumentChunk"."id" AS chunk_id,
			       "Document"."id" AS doc_id,
			       "DocumentChunk"."heading",
			       "DocumentChunk"."headingPath",
			       "DocumentChunk"."content",
			       "Document"."title",
			       "Document"."path",
			       COALESCE("Repository"."edition", '') AS repo_edition,
			       COALESCE("Repository"."repoProfile"::text, '{}') AS repo_profile,
			       0.5::float8 AS fts_rank
			%s
			WHERE %s
			  AND (
			    ("DocumentChunk"."heading" ILIKE $%d)
			    OR ("Document"."title" ILIKE $%d)
			    OR ("Document"."path" ILIKE $%d)
			    %s
			  )
			ORDER BY "DocumentChunk"."id" ASC
			LIMIT $%d`,
			searchFromJoin,
			strings.Join(baseFilters, " AND "),
			likeIdx, likeIdx, likeIdx,
			contentCond,
			limitIdx,
		)

		rows, err := s.pool.Query(ctx, querySQL, subArgs...)
		if err == nil {
			v := 0.5
			appendRepoChunkRows(rows, 2, &v, req.GotchasOnly, seenChunkIDs, &rawRows)
			rows.Close()
		}
	}

	if len(rawRows) == 0 {
		tokens := extractSearchTokens(fallbackQuery)
		if len(tokens) > 1 {
			tokArgs := make([]any, len(baseArgs))
			copy(tokArgs, baseArgs)

			var tokConds []string
			currIdx := argIdx
			for _, tok := range tokens {
				tokArgs = append(tokArgs, "%"+tok+"%")

				contentCond := ""
				if len([]rune(tok)) >= 3 {
					contentCond = fmt.Sprintf(`OR (length("DocumentChunk"."content") < 5000 AND "DocumentChunk"."content" ILIKE $%d)`, currIdx)
				}

				tokConds = append(tokConds, fmt.Sprintf(
					`("DocumentChunk"."heading" ILIKE $%d OR "Document"."title" ILIKE $%d %s)`,
					currIdx, currIdx, contentCond,
				))
				currIdx++
			}

			limitIdx := currIdx
			tokArgs = append(tokArgs, sqlLimit)

			querySQL := fmt.Sprintf(`
				SELECT "DocumentChunk"."id" AS chunk_id,
				       "Document"."id" AS doc_id,
				       "DocumentChunk"."heading",
				       "DocumentChunk"."headingPath",
				       "DocumentChunk"."content",
				       "Document"."title",
				       "Document"."path",
				       COALESCE("Repository"."edition", '') AS repo_edition,
				       COALESCE("Repository"."repoProfile"::text, '{}') AS repo_profile,
				       0.3::float8 AS fts_rank
				%s
				WHERE %s
				  AND (%s)
				ORDER BY "DocumentChunk"."id" ASC
				LIMIT $%d`,
				searchFromJoin,
				strings.Join(baseFilters, " AND "),
				strings.Join(tokConds, " OR "),
				limitIdx,
			)

			rows, err := s.pool.Query(ctx, querySQL, tokArgs...)
			if err == nil {
				appendMultiTokenRows(rows, tokens, req.GotchasOnly, seenChunkIDs, &rawRows)
				rows.Close()
			}
		}
	}

	rawRows = rerankRepoChunkRows(rawRows, ogis.DefaultTopologicalScorer)
	hits := make([]SearchChunkHit, 0, min(safeLimit, len(rawRows)))
	// Memoize derived edition label by raw repoProfile bytes because all rows in a repo share one profile.
	editionLabelCache := make(map[string]string)
	cumulativeTokens := 0
	for _, r := range rawRows {
		if len(hits) >= safeLimit {
			break
		}
		textLen := len([]rune(r.Content))
		estTokens := int(math.Ceil(float64(textLen) * 0.25))
		if req.TokenBudget > 0 && cumulativeTokens+estTokens > req.TokenBudget && len(hits) > 0 {
			break
		}
		cumulativeTokens += estTokens

		rawTitle := ""
		if r.Title != nil {
			rawTitle = *r.Title
		}
		title := ogis.ResolveDocTitle(rawTitle, r.Path, r.Content)
		snippet := extractHitSnippet(req.GotchasOnly, r.Content, fallbackQuery, snippetLen)

		var sim float64
		switch {
		case r.Stage == 0:
			sim = 1.0
		case r.MatchCount != nil:
			sim = math.Min(0.95, 0.5+float64(*r.MatchCount)*0.1)
		case r.FtsRank != nil:
			sim = *r.FtsRank
		default:
			sim = 0.5
		}
		if r.Stage != 0 {
			mult := ogis.DefaultTopologicalScorer.ScorePath(r.Path)
			sim = math.Min(0.95, math.Max(0.1, sim*mult))
		}
		if sim < 0.1 {
			sim = 0.1
		} else if sim > 1.0 {
			sim = 1.0
		}

		var editionLabel *string
		if r.RepoEdition != "" {
			lbl, cached := editionLabelCache[string(r.RepoProfile)]
			if !cached {
				lbl = deriveEditionLabel(r.RepoProfile)
				editionLabelCache[string(r.RepoProfile)] = lbl
			}
			editionLabel = &lbl
		}

		hit := SearchChunkHit{
			ChunkID:      r.ChunkID,
			DocID:        r.DocID,
			Title:        title,
			Path:         r.Path,
			Heading:      r.Heading,
			HeadingPath:  r.HeadingPath,
			Snippet:      snippet,
			Similarity:   sim,
			EditionLabel: editionLabel,
			MatchCount:   r.MatchCount,
			FtsRank:      r.FtsRank,
		}

		if req.IncludeContent {
			hit.Content = r.Content
		}

		hits = append(hits, hit)
	}

	return hits, nil
}

func (s *PgxStore) SearchGlobalChunks(ctx context.Context, req SearchChunksRequest) ([]SearchChunkHit, error) {
	if s.pool == nil {
		return nil, fmt.Errorf("pgx pool is nil")
	}
	query := strings.TrimSpace(req.Query)
	if query == "" {
		query = strings.TrimSpace(req.RawQuery)
	}
	if query == "" {
		return []SearchChunkHit{}, nil
	}

	safeLimit := req.Limit
	if safeLimit <= 0 {
		safeLimit = 15
	} else if safeLimit > 60 {
		safeLimit = 60
	}
	sqlLimit := resolveSQLCandidateLimit(safeLimit, req.GotchasOnly)
	snippetLen := resolveChunkSnippetLen(req)

	ftsLanguage := getFtsLanguageConfig(req.Locale)
	tsQueryStr := buildTsQuery(query)

	var baseArgs []any
	baseFilters := []string{
		`"Document"."status" = 'PROCESSED'`,
		`"Repository"."isPublic" = true`,
	}
	argIdx := 1

	if req.UserID != nil && *req.UserID != "" {
		baseFilters = append(baseFilters, fmt.Sprintf(`("Document"."ownerUserId" IS NULL OR "Document"."ownerUserId" = $%d)`, argIdx))
		baseArgs = append(baseArgs, *req.UserID)
		argIdx++
	} else {
		baseFilters = append(baseFilters, `"Document"."ownerUserId" IS NULL`)
	}

	searchFromJoin := buildSearchFromJoin()
	baseFilters, baseArgs, argIdx = appendTypeAndGotchaFilters(baseFilters, baseArgs, argIdx, req)

	var rawRows []rawGlobalChunkRow
	seenChunkIDs := make(map[string]bool)

	cleanQuery := strings.TrimSpace(query)
	if cleanQuery != "" {
		stage0Limit := sqlLimit
		if stage0Limit > 5 && !req.GotchasOnly {
			stage0Limit = 5
		}
		stage0Args := make([]any, len(baseArgs), len(baseArgs)+3)
		copy(stage0Args, baseArgs)

		conceptIdx := argIdx
		stage0Args = append(stage0Args, cleanQuery)

		slugIdx := argIdx + 1
		slug := mdpat.Slugify(cleanQuery)
		if slug == "" {
			slug = strings.ToLower(cleanQuery)
		}
		stage0Args = append(stage0Args, slug)

		limitIdx := argIdx + 2
		stage0Args = append(stage0Args, stage0Limit)

		querySQL := buildGlobalStage0ConceptSQL(searchFromJoin, baseFilters, conceptIdx, slugIdx, limitIdx)

		rows, err := s.pool.Query(ctx, querySQL, stage0Args...)
		if err == nil {
			v := 1.0
			appendGlobalChunkRows(rows, 0, &v, req.GotchasOnly, seenChunkIDs, &rawRows)
			rows.Close()
		}
	}

	if tsQueryStr != "" {
		ftsArgs := make([]any, len(baseArgs), len(baseArgs)+2)
		copy(ftsArgs, baseArgs)

		tsIdx := argIdx
		ftsArgs = append(ftsArgs, tsQueryStr)

		limitIdx := argIdx + 1
		ftsArgs = append(ftsArgs, sqlLimit)

		querySQL := fmt.Sprintf(`
			SELECT "DocumentChunk"."id" AS chunk_id,
			       "Document"."id" AS doc_id,
			       "DocumentChunk"."heading",
			       "DocumentChunk"."headingPath",
			       "DocumentChunk"."content",
			       "Document"."title",
			       "Document"."path",
			       "Repository"."owner" AS repo_owner,
			       "Repository"."repo" AS repo_name,
			       COALESCE("Repository"."edition", '') AS repo_edition,
			       COALESCE("Repository"."repoProfile"::text, '{}') AS repo_profile,
			       ts_rank("DocumentChunk"."searchVector", to_tsquery('%s'::regconfig, $%d))::float8 AS fts_rank
			%s
			WHERE %s
			  AND "DocumentChunk"."searchVector" @@ to_tsquery('%s'::regconfig, $%d)
			ORDER BY fts_rank DESC, "DocumentChunk"."id" ASC
			LIMIT $%d`,
			ftsLanguage, tsIdx,
			searchFromJoin,
			strings.Join(baseFilters, " AND "),
			ftsLanguage, tsIdx,
			limitIdx,
		)

		rows, err := s.pool.Query(ctx, querySQL, ftsArgs...)
		if err == nil {
			appendGlobalChunkRows(rows, 1, nil, req.GotchasOnly, seenChunkIDs, &rawRows)
			rows.Close()
		}
	}

	if len(rawRows) == 0 {
		subArgs := make([]any, len(baseArgs), len(baseArgs)+2)
		copy(subArgs, baseArgs)

		likeIdx := argIdx
		subArgs = append(subArgs, "%"+query+"%")

		limitIdx := argIdx + 1
		subArgs = append(subArgs, sqlLimit)

		contentCond := ""
		if len([]rune(query)) >= 3 {
			contentCond = fmt.Sprintf(`OR (length("DocumentChunk"."content") < 5000 AND "DocumentChunk"."content" ILIKE $%d)`, likeIdx)
		}

		querySQL := fmt.Sprintf(`
			SELECT "DocumentChunk"."id" AS chunk_id,
			       "Document"."id" AS doc_id,
			       "DocumentChunk"."heading",
			       "DocumentChunk"."headingPath",
			       "DocumentChunk"."content",
			       "Document"."title",
			       "Document"."path",
			       "Repository"."owner" AS repo_owner,
			       "Repository"."repo" AS repo_name,
			       COALESCE("Repository"."edition", '') AS repo_edition,
			       COALESCE("Repository"."repoProfile"::text, '{}') AS repo_profile,
			       0.4::float8 AS fts_rank
			%s
			WHERE %s
			  AND (
			    ("DocumentChunk"."heading" ILIKE $%d)
			    OR ("Document"."title" ILIKE $%d)
			    OR ("Document"."path" ILIKE $%d)
			    %s
			  )
			ORDER BY "DocumentChunk"."id" ASC
			LIMIT $%d`,
			searchFromJoin,
			strings.Join(baseFilters, " AND "),
			likeIdx, likeIdx, likeIdx,
			contentCond,
			limitIdx,
		)

		rows, err := s.pool.Query(ctx, querySQL, subArgs...)
		if err == nil {
			v := 0.4
			appendGlobalChunkRows(rows, 2, &v, req.GotchasOnly, seenChunkIDs, &rawRows)
			rows.Close()
		}
	}

	return buildGlobalSearchChunkHits(rawRows, query, req, safeLimit, snippetLen), nil
}

func buildGlobalSearchChunkHits(rawRows []rawGlobalChunkRow, query string, req SearchChunksRequest, safeLimit, snippetLen int) []SearchChunkHit {
	rawRows = rerankGlobalChunkRows(rawRows, ogis.DefaultTopologicalScorer)
	hits := make([]SearchChunkHit, 0, min(safeLimit, len(rawRows)))

	editionLabelCache := make(map[string]string)
	cumulativeTokens := 0
	for _, r := range rawRows {
		if len(hits) >= safeLimit {
			break
		}
		textLen := len([]rune(r.Content))
		estTokens := int(math.Ceil(float64(textLen) * 0.25))
		if req.TokenBudget > 0 && cumulativeTokens+estTokens > req.TokenBudget && len(hits) > 0 {
			break
		}
		cumulativeTokens += estTokens

		rawTitle := ""
		if r.Title != nil {
			rawTitle = *r.Title
		}
		title := ogis.ResolveDocTitle(rawTitle, r.Path, r.Content)
		snippet := extractHitSnippet(req.GotchasOnly, r.Content, query, snippetLen)
		sim := 0.4
		switch {
		case r.Stage == 0:
			sim = 1.0
		case r.MatchCount != nil:
			sim = math.Min(0.95, 0.5+float64(*r.MatchCount)*0.1)
		case r.FtsRank != nil:
			sim = *r.FtsRank
		}
		if r.Stage != 0 {
			mult := ogis.DefaultTopologicalScorer.ScorePath(r.Path)
			sim = math.Min(0.95, math.Max(0.1, sim*mult))
		}
		if sim < 0.1 {
			sim = 0.1
		} else if sim > 1.0 {
			sim = 1.0
		}

		var editionLabel *string
		if r.RepoEdition != "" {
			lbl, cached := editionLabelCache[string(r.RepoProfile)]
			if !cached {
				lbl = deriveEditionLabel(r.RepoProfile)
				editionLabelCache[string(r.RepoProfile)] = lbl
			}
			editionLabel = &lbl
		}

		hit := SearchChunkHit{
			ChunkID:      r.ChunkID,
			DocID:        r.DocID,
			Title:        title,
			Path:         r.Path,
			Heading:      r.Heading,
			HeadingPath:  r.HeadingPath,
			Snippet:      snippet,
			Similarity:   sim,
			RepositoryID: r.RepositoryID,
			Owner:        r.RepoOwner,
			Repo:         r.RepoName,
			EditionLabel: editionLabel,
			MatchCount:   r.MatchCount,
			FtsRank:      r.FtsRank,
		}

		if req.IncludeContent {
			hit.Content = r.Content
		}

		hits = append(hits, hit)
	}
	return hits
}

func (s *PgxStore) SearchScopedChunks(ctx context.Context, req SearchChunksRequest) ([]SearchChunkHit, error) {
	if s.pool == nil {
		return nil, fmt.Errorf("pgx pool is nil")
	}
	if len(req.RepositoryIDs) == 0 {
		return []SearchChunkHit{}, nil
	}
	fallbackQuery := strings.TrimSpace(req.RawQuery)
	if fallbackQuery == "" {
		fallbackQuery = strings.TrimSpace(req.Query)
	}
	searchQuery := strings.TrimSpace(req.Query)
	if searchQuery == "" {
		searchQuery = fallbackQuery
	}
	if searchQuery == "" {
		return []SearchChunkHit{}, nil
	}

	safeLimit := req.Limit
	if safeLimit <= 0 {
		safeLimit = 30
	} else if safeLimit > 100 {
		safeLimit = 100
	}
	sqlLimit := resolveSQLCandidateLimit(safeLimit, req.GotchasOnly)
	snippetLen := resolveChunkSnippetLen(req)

	ftsLanguage := getFtsLanguageConfig(req.Locale)
	tsQueryStr := buildTsQuery(searchQuery)

	baseArgs := []any{req.RepositoryIDs}
	baseFilters := []string{
		`"Document"."repositoryId" = ANY($1)`,
		`"Document"."status" = 'PROCESSED'`,
	}
	argIdx := 2

	if req.UserID != nil && *req.UserID != "" {
		baseFilters = append(baseFilters, fmt.Sprintf(`("Document"."ownerUserId" IS NULL OR "Document"."ownerUserId" = $%d)`, argIdx))
		baseArgs = append(baseArgs, *req.UserID)
		argIdx++
	} else {
		baseFilters = append(baseFilters, `"Document"."ownerUserId" IS NULL`, `"Repository"."isPublic" = true`)
	}

	searchFromJoin := buildSearchFromJoin()
	baseFilters, baseArgs, argIdx = appendTypeAndGotchaFilters(baseFilters, baseArgs, argIdx, req)

	var rawRows []rawGlobalChunkRow
	seenScopedKeys := make(map[string]bool)

	if searchQuery != "" {
		stage0Limit := min(sqlLimit, 10)
		stage0Args := make([]any, len(baseArgs), len(baseArgs)+3)
		copy(stage0Args, baseArgs)

		conceptIdx := argIdx
		stage0Args = append(stage0Args, searchQuery)

		slugIdx := argIdx + 1
		slug := mdpat.Slugify(searchQuery)
		if slug == "" {
			slug = strings.ToLower(searchQuery)
		}
		stage0Args = append(stage0Args, slug)

		limitIdx := argIdx + 2
		stage0Args = append(stage0Args, stage0Limit)

		querySQL := buildScopedStage0ConceptSQL(searchFromJoin, baseFilters, conceptIdx, slugIdx, limitIdx)
		rows, err := s.pool.Query(ctx, querySQL, stage0Args...)
		if err == nil {
			v := 1.0
			appendScopedChunkRows(rows, 0, &v, req.GotchasOnly, seenScopedKeys, &rawRows)
			rows.Close()
		}
	}

	if tsQueryStr != "" {
		ftsArgs := make([]any, len(baseArgs), len(baseArgs)+2)
		copy(ftsArgs, baseArgs)

		tsIdx := argIdx
		ftsArgs = append(ftsArgs, tsQueryStr)

		limitIdx := argIdx + 1
		ftsArgs = append(ftsArgs, sqlLimit)

		querySQL := fmt.Sprintf(`
			SELECT "DocumentChunk"."id" AS chunk_id,
			       "Document"."id" AS doc_id,
			       "DocumentChunk"."heading",
			       "DocumentChunk"."headingPath",
			       "DocumentChunk"."content",
			       "Document"."title",
			       "Document"."path",
			       "Document"."repositoryId" AS repo_id,
			       "Repository"."owner" AS repo_owner,
			       "Repository"."repo" AS repo_name,
			       COALESCE("Repository"."edition", '') AS repo_edition,
			       COALESCE("Repository"."repoProfile"::text, '{}') AS repo_profile,
			       ts_rank("DocumentChunk"."searchVector", to_tsquery('%s'::regconfig, $%d))::float8 AS fts_rank
			%s
			WHERE %s
			  AND "DocumentChunk"."searchVector" @@ to_tsquery('%s'::regconfig, $%d)
			ORDER BY fts_rank DESC, "DocumentChunk"."id" ASC
			LIMIT $%d`,
			ftsLanguage, tsIdx,
			searchFromJoin,
			strings.Join(baseFilters, " AND "),
			ftsLanguage, tsIdx,
			limitIdx,
		)

		rows, err := s.pool.Query(ctx, querySQL, ftsArgs...)
		if err == nil {
			appendScopedChunkRows(rows, 1, nil, req.GotchasOnly, seenScopedKeys, &rawRows)
			rows.Close()
		}
	}

	if len(rawRows) == 0 {
		subArgs := make([]any, len(baseArgs), len(baseArgs)+2)
		copy(subArgs, baseArgs)

		likeIdx := argIdx
		subArgs = append(subArgs, "%"+fallbackQuery+"%")

		limitIdx := argIdx + 1
		subArgs = append(subArgs, sqlLimit)

		contentCond := ""
		if len([]rune(fallbackQuery)) >= 3 {
			contentCond = fmt.Sprintf(`OR (length("DocumentChunk"."content") < 5000 AND "DocumentChunk"."content" ILIKE $%d)`, likeIdx)
		}

		querySQL := fmt.Sprintf(`
			SELECT "DocumentChunk"."id" AS chunk_id,
			       "Document"."id" AS doc_id,
			       "DocumentChunk"."heading",
			       "DocumentChunk"."headingPath",
			       "DocumentChunk"."content",
			       "Document"."title",
			       "Document"."path",
			       "Document"."repositoryId" AS repo_id,
			       "Repository"."owner" AS repo_owner,
			       "Repository"."repo" AS repo_name,
			       COALESCE("Repository"."edition", '') AS repo_edition,
			       COALESCE("Repository"."repoProfile"::text, '{}') AS repo_profile,
			       0.5::float8 AS fts_rank
			%s
			WHERE %s
			  AND (
			    ("DocumentChunk"."heading" ILIKE $%d)
			    OR ("Document"."title" ILIKE $%d)
			    OR ("Document"."path" ILIKE $%d)
			    %s
			  )
			ORDER BY "DocumentChunk"."id" ASC
			LIMIT $%d`,
			searchFromJoin,
			strings.Join(baseFilters, " AND "),
			likeIdx, likeIdx, likeIdx,
			contentCond,
			limitIdx,
		)

		rows, err := s.pool.Query(ctx, querySQL, subArgs...)
		if err == nil {
			v := 0.5
			appendScopedChunkRows(rows, 2, &v, req.GotchasOnly, seenScopedKeys, &rawRows)
			rows.Close()
		}
	}

	if len(rawRows) == 0 {
		tokens := extractSearchTokens(fallbackQuery)
		if len(tokens) > 1 {
			tokArgs := make([]any, len(baseArgs))
			copy(tokArgs, baseArgs)

			var tokConds []string
			currIdx := argIdx
			for _, tok := range tokens {
				tokArgs = append(tokArgs, "%"+tok+"%")

				contentCond := ""
				if len([]rune(tok)) >= 3 {
					contentCond = fmt.Sprintf(`OR (length("DocumentChunk"."content") < 5000 AND "DocumentChunk"."content" ILIKE $%d)`, currIdx)
				}

				tokConds = append(tokConds, fmt.Sprintf(
					`("DocumentChunk"."heading" ILIKE $%d OR "Document"."title" ILIKE $%d %s)`,
					currIdx, currIdx, contentCond,
				))
				currIdx++
			}

			limitIdx := currIdx
			tokArgs = append(tokArgs, sqlLimit)

			querySQL := fmt.Sprintf(`
				SELECT "DocumentChunk"."id" AS chunk_id,
				       "Document"."id" AS doc_id,
				       "DocumentChunk"."heading",
				       "DocumentChunk"."headingPath",
				       "DocumentChunk"."content",
				       "Document"."title",
				       "Document"."path",
				       "Document"."repositoryId" AS repo_id,
				       "Repository"."owner" AS repo_owner,
				       "Repository"."repo" AS repo_name,
				       COALESCE("Repository"."edition", '') AS repo_edition,
				       COALESCE("Repository"."repoProfile"::text, '{}') AS repo_profile,
				       0.3::float8 AS fts_rank
				%s
				WHERE %s
				  AND (%s)
				ORDER BY "DocumentChunk"."id" ASC
				LIMIT $%d`,
				searchFromJoin,
				strings.Join(baseFilters, " AND "),
				strings.Join(tokConds, " OR "),
				limitIdx,
			)

			rows, err := s.pool.Query(ctx, querySQL, tokArgs...)
			if err == nil {
				appendScopedMultiTokenRows(rows, tokens, req.GotchasOnly, seenScopedKeys, &rawRows)
				rows.Close()
			}
		}
	}

	return buildGlobalSearchChunkHits(rawRows, fallbackQuery, req, safeLimit, snippetLen), nil
}
