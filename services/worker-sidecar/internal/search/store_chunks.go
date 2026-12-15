package search

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/ogis"
	"github.com/opengits/worker-sidecar/internal/platform/authscope"
	"github.com/opengits/worker-sidecar/internal/platform/db"
)

const (
	defaultChunkSnippetRunes  = 100
	defaultGotchaSnippetRunes = 320
)

// ScopedChunkPerRepoHitCap caps each repository's per-stage contribution to the scoped chunk
// search: one bounded page per repository keeps every member with a match visible in a merged
// result. The bound is enforced in SQL (wrapScopedStagePerRepo) because a global LIMIT lets one
// high-scoring repository consume the whole result and leave the weaker ones with nothing.
const ScopedChunkPerRepoHitCap = 8

// wrapScopedStagePerRepo fans one scoped stage SELECT (built without ORDER BY/LIMIT) out over the
// scoped repositories via LATERAL, keeping only each repository's top rows, so per-repo coverage
// survives one round trip. Outer ordering is deterministic (repo, rank, chunk id) so downstream
// dedupe/merge stays reproducible.
func wrapScopedStagePerRepo(stageSelect, innerOrder string, perRepoLimitIdx int) string {
	return fmt.Sprintf(`
		SELECT hit.*
		FROM "Repository" scope_repo
		CROSS JOIN LATERAL (
%s
			ORDER BY %s
			LIMIT $%d
		) AS hit
		WHERE scope_repo."id" = ANY($1)
		ORDER BY hit.repo_id ASC, hit.fts_rank DESC, hit.chunk_id ASC`,
		stageSelect,
		innerOrder,
		perRepoLimitIdx,
	)
}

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

func pathTopologyMultiplier(scorer *ogis.TopologicalScorer, docPath string) float64 {
	if scorer == nil {
		return 1.0
	}
	return scorer.ScorePath(docPath)
}

func rerankRepoRowsWithScorer(rows []rawRepoChunkRow, scorer *ogis.TopologicalScorer) []rawRepoChunkRow {
	if scorer != nil {
		return rerankRepoChunkRows(rows, scorer)
	}
	if len(rows) <= 1 {
		return rows
	}
	stage0 := make([]rawRepoChunkRow, 0, len(rows))
	others := make([]rawRepoChunkRow, 0, len(rows))
	for _, r := range rows {
		if r.Stage == 0 {
			stage0 = append(stage0, r)
		} else {
			others = append(others, r)
		}
	}
	if len(others) <= 1 {
		return rows
	}
	type scoredRow struct {
		row   rawRepoChunkRow
		score float64
	}
	stageRanks := make(map[int]int)
	scored := make([]scoredRow, 0, len(others))
	for _, r := range others {
		var baseSim float64
		switch {
		case r.MatchCount != nil:
			baseSim = math.Min(0.95, 0.5+float64(*r.MatchCount)*0.1)
		case r.FtsRank != nil:
			baseSim = *r.FtsRank
		default:
			baseSim = 0.5
		}
		rank := stageRanks[r.Stage]
		stageRanks[r.Stage] = rank + 1
		scored = append(scored, scoredRow{row: r, score: rrfHybridScore(baseSim, r.Stage, rank, 1.0)})
	}
	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].score > scored[j].score
	})
	out := make([]rawRepoChunkRow, 0, len(rows))
	out = append(out, stage0...)
	for _, s := range scored {
		out = append(out, s.row)
	}
	return out
}

func rerankGlobalRowsNeutral(rows []rawGlobalChunkRow) []rawGlobalChunkRow {
	if len(rows) <= 1 {
		return rows
	}
	stage0 := make([]rawGlobalChunkRow, 0, len(rows))
	others := make([]rawGlobalChunkRow, 0, len(rows))
	for _, r := range rows {
		if r.Stage == 0 {
			stage0 = append(stage0, r)
		} else {
			others = append(others, r)
		}
	}
	if len(others) <= 1 {
		return rows
	}
	type scoredRow struct {
		row   rawGlobalChunkRow
		score float64
	}
	scored := make([]scoredRow, 0, len(others))
	for _, r := range others {
		var baseSim float64
		switch {
		case r.MatchCount != nil:
			baseSim = math.Min(0.95, 0.5+float64(*r.MatchCount)*0.1)
		case r.FtsRank != nil:
			baseSim = *r.FtsRank
		default:
			baseSim = 0.4
		}
		scored = append(scored, scoredRow{row: r, score: baseSim})
	}
	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].score > scored[j].score
	})
	out := make([]rawGlobalChunkRow, 0, len(rows))
	out = append(out, stage0...)
	for _, s := range scored {
		out = append(out, s.row)
	}
	return out
}

// trimRowsKeepingEveryRepo narrows ranked rows to limit while keeping the best hit of every
// repository: rows are admitted round by round, one per repository in rank order, and the admitted
// rows keep their rank order. Without it a strong repository fills a bounded result and the weak
// members of a bundle disappear from it.
func trimRowsKeepingEveryRepo(rows []rawGlobalChunkRow, limit int) []rawGlobalChunkRow {
	if limit >= len(rows) {
		return rows
	}
	byRepo := make(map[string][]int)
	var repos []string
	for i, r := range rows {
		if _, seen := byRepo[r.RepositoryID]; !seen {
			repos = append(repos, r.RepositoryID)
		}
		byRepo[r.RepositoryID] = append(byRepo[r.RepositoryID], i)
	}
	picked := make([]int, 0, max(limit, 0))
	for rank := 0; len(picked) < limit; rank++ {
		admitted := false
		for _, repo := range repos {
			if rank >= len(byRepo[repo]) {
				continue
			}
			picked = append(picked, byRepo[repo][rank])
			admitted = true
			if len(picked) >= limit {
				break
			}
		}
		if !admitted {
			break
		}
	}
	sort.Ints(picked)
	out := make([]rawGlobalChunkRow, len(picked))
	for i, idx := range picked {
		out[i] = rows[idx]
	}
	return out
}

func loadRepoTopologyScorer(ctx context.Context, pool *pgxpool.Pool, repoID string) (*ogis.TopologicalScorer, error) {
	if pool == nil || repoID == "" {
		return nil, nil
	}
	meta, err := db.New(pool).SearchRepoMetaForIndex(ctx, repoID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("lookup repo topology metadata: %w", err)
	}
	gitSha := ""
	if meta.GitSha.Valid {
		gitSha = meta.GitSha.String
	}
	if fn := topologyLookupFromContext(ctx); fn != nil {
		return fn(ctx, meta.Owner, meta.Repo, gitSha)
	}
	return getOrLoadSharedTopology(ctx, pool, resolveSearchGraphDir(), meta.Owner, meta.Repo, gitSha)
}

func runRepoFTSStage(
	ctx context.Context,
	pool *pgxpool.Pool,
	ftsLanguage, searchFromJoin string,
	baseFilters []string,
	baseArgs []any,
	argIdx int,
	tsQuery string,
	weight float64,
	sqlLimit, stage int,
	gotchasOnly bool,
	seenChunkIDs map[string]bool,
	rawRows *[]rawRepoChunkRow,
) error {
	args := make([]any, len(baseArgs), len(baseArgs)+2)
	copy(args, baseArgs)
	tsIdx := argIdx
	args = append(args, tsQuery)
	limitIdx := argIdx + 1
	args = append(args, sqlLimit)

	rankExpr := fmt.Sprintf(`ts_rank("DocumentChunk"."searchVector", to_tsquery('%s'::regconfig, $%d))::float8`, ftsLanguage, tsIdx)
	if weight != 1.0 {
		rankExpr = fmt.Sprintf(`(ts_rank("DocumentChunk"."searchVector", to_tsquery('%s'::regconfig, $%d)) * %g)::float8`, ftsLanguage, tsIdx, weight)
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
		       jsonb_build_object('editionLabel', "Repository"."repoProfile"->>'editionLabel', 'transcriptionModel', "Repository"."repoProfile"->>'transcriptionModel', 'model', "Repository"."repoProfile"->>'model', 'editionPreset', "Repository"."repoProfile"->>'editionPreset', 'transcriptionPreset', "Repository"."repoProfile"->>'transcriptionPreset')::text AS repo_profile,
		       %s AS fts_rank
		%s
		WHERE %s
		  AND "DocumentChunk"."searchVector" @@ to_tsquery('%s'::regconfig, $%d)
		ORDER BY fts_rank DESC, "DocumentChunk"."id" ASC
		LIMIT $%d`,
		rankExpr,
		searchFromJoin,
		strings.Join(baseFilters, " AND "),
		ftsLanguage, tsIdx,
		limitIdx,
	)

	rows, err := pool.Query(ctx, querySQL, args...)
	if err != nil {
		return err
	}
	appendRepoChunkRows(rows, stage, nil, gotchasOnly, seenChunkIDs, rawRows)
	rowsErr := rows.Err()
	rows.Close()
	return rowsErr
}

func buildScopedFTSStageSQL(ftsLanguage, searchFromJoin string, baseFilters []string, tsIdx int, weight float64, limitIdx int) string {
	rankExpr := fmt.Sprintf(`ts_rank("DocumentChunk"."searchVector", to_tsquery('%s'::regconfig, $%d))::float8`, ftsLanguage, tsIdx)
	if weight != 1.0 {
		rankExpr = fmt.Sprintf(`(ts_rank("DocumentChunk"."searchVector", to_tsquery('%s'::regconfig, $%d)) * %g)::float8`, ftsLanguage, tsIdx, weight)
	}
	return wrapScopedStagePerRepo(fmt.Sprintf(`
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
		       jsonb_build_object('editionLabel', "Repository"."repoProfile"->>'editionLabel', 'transcriptionModel', "Repository"."repoProfile"->>'transcriptionModel', 'model', "Repository"."repoProfile"->>'model', 'editionPreset', "Repository"."repoProfile"->>'editionPreset', 'transcriptionPreset', "Repository"."repoProfile"->>'transcriptionPreset')::text AS repo_profile,
		       %s AS fts_rank
		%s
		WHERE %s
		  AND "DocumentChunk"."searchVector" @@ to_tsquery('%s'::regconfig, $%d)`,
		rankExpr,
		searchFromJoin,
		strings.Join(baseFilters, " AND "),
		ftsLanguage, tsIdx,
	), `fts_rank DESC, "DocumentChunk"."id" ASC`, limitIdx)
}

func runScopedFTSStage(
	ctx context.Context,
	pool *pgxpool.Pool,
	ftsLanguage, searchFromJoin string,
	baseFilters []string,
	baseArgs []any,
	argIdx int,
	tsQuery string,
	weight float64,
	stage int,
	gotchasOnly bool,
	seenScopedKeys map[string]bool,
	rawRows *[]rawGlobalChunkRow,
) error {
	args := make([]any, len(baseArgs), len(baseArgs)+2)
	copy(args, baseArgs)
	tsIdx := argIdx
	args = append(args, tsQuery)
	limitIdx := argIdx + 1
	args = append(args, ScopedChunkPerRepoHitCap)

	querySQL := buildScopedFTSStageSQL(ftsLanguage, searchFromJoin, baseFilters, tsIdx, weight, limitIdx)

	rows, err := pool.Query(ctx, querySQL, args...)
	if err != nil {
		return err
	}
	appendScopedChunkRows(rows, stage, nil, gotchasOnly, seenScopedKeys, rawRows)
	rowsErr := rows.Err()
	rows.Close()
	return rowsErr
}

func expandScopedQueryViaConceptAliases(ctx context.Context, pool *pgxpool.Pool, repoIDs []string, query string, scope authscope.AccessScope) ([]string, error) {
	if pool == nil || len(repoIDs) == 0 || strings.TrimSpace(query) == "" {
		return nil, nil
	}
	tokens := ExtractHybridTokens(query)
	if len(tokens) == 0 {
		return nil, nil
	}
	maxToks := min(6, len(tokens))
	args := make([]any, 0, maxToks+2)
	args = append(args, repoIDs)
	visClause := `r."isPublic" = true`
	if viewerID := scope.ViewerID(); viewerID != "" {
		args = append(args, viewerID)
		visClause = fmt.Sprintf(`(r."isPublic" = true OR EXISTS (SELECT 1 FROM "SavedRepo" sr WHERE sr."repositoryId" = r."id" AND sr."userId" = $%d))`, len(args))
	}

	var conds []string
	for i := 0; i < maxToks; i++ {
		tok := tokens[i]
		if !isContentSearchableToken(tok) {
			continue
		}
		args = append(args, "%"+tok+"%")
		idx := len(args)
		conds = append(conds, fmt.Sprintf(
			`(n."conceptName" ILIKE $%d OR COALESCE(n."canonicalName", '') ILIKE $%d OR COALESCE(n."summary", '') ILIKE $%d OR COALESCE(g."canonicalName", '') ILIKE $%d OR array_to_string(COALESCE(g."aliases", ARRAY[]::text[]), ' ') ILIKE $%d)`,
			idx, idx, idx, idx, idx,
		))
	}
	if len(conds) == 0 {
		return nil, nil
	}

	sqlStr := fmt.Sprintf(`
		SELECT n."conceptName", COALESCE(n."canonicalName", ''), COALESCE(g."canonicalName", ''), COALESCE(g."aliases", ARRAY[]::text[])
		FROM "TutorialConceptNode" n
		JOIN "Repository" r ON r."id" = n."repositoryId"
		LEFT JOIN "GlobalConcept" g ON g."id" = n."globalConceptId"
		WHERE n."repositoryId" = ANY($1::text[])
		  AND %s
		  AND (%s)
		LIMIT 8`, visClause, strings.Join(conds, " OR "))

	rows, err := pool.Query(ctx, sqlStr, args...)
	if err != nil {
		return nil, err
	}

	var rawTerms []string
	for rows.Next() {
		var cname, ncanon, gcanon string
		var aliases []string
		if err := rows.Scan(&cname, &ncanon, &gcanon, &aliases); err != nil {
			rows.Close()
			return nil, err
		}
		rawTerms = append(rawTerms, cname, ncanon, gcanon)
		rawTerms = append(rawTerms, aliases...)
	}
	rowsErr := rows.Err()
	rows.Close()
	if rowsErr != nil {
		return nil, rowsErr
	}
	return collectExpandedTerms(query, rawTerms, 8), nil
}

func isUndefinedFunctionErr(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42883"
}

func buildScopedTrgmStageSQL(searchFromJoin string, baseFilters []string, qIdx, limitIdx int) string {
	return wrapScopedStagePerRepo(fmt.Sprintf(`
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
		       jsonb_build_object('editionLabel', "Repository"."repoProfile"->>'editionLabel', 'transcriptionModel', "Repository"."repoProfile"->>'transcriptionModel', 'model', "Repository"."repoProfile"->>'model', 'editionPreset', "Repository"."repoProfile"->>'editionPreset', 'transcriptionPreset', "Repository"."repoProfile"->>'transcriptionPreset')::text AS repo_profile,
		       (word_similarity($%d, COALESCE("DocumentChunk"."heading", '') || ' ' || left("DocumentChunk"."content", 2400)) * 0.8)::float8 AS fts_rank
		%s
		WHERE %s
		  AND word_similarity($%d, COALESCE("DocumentChunk"."heading", '') || ' ' || left("DocumentChunk"."content", 2400)) >= 0.25`,
		qIdx,
		searchFromJoin,
		strings.Join(baseFilters, " AND "),
		qIdx,
	), `fts_rank DESC, "DocumentChunk"."id" ASC`, limitIdx)
}

func queryScopedPgTrgmFuzzyChunks(
	ctx context.Context,
	pool *pgxpool.Pool,
	searchFromJoin string,
	baseFilters []string,
	baseArgs []any,
	argIdx int,
	query string,
	gotchasOnly bool,
	seenScopedKeys map[string]bool,
	rawRows *[]rawGlobalChunkRow,
) error {
	clean := strings.TrimSpace(query)
	if pool == nil || !isContentSearchableToken(clean) {
		return nil
	}
	trgmArgs := make([]any, len(baseArgs), len(baseArgs)+2)
	copy(trgmArgs, baseArgs)
	qIdx := argIdx
	trgmArgs = append(trgmArgs, clean)
	limitIdx := argIdx + 1
	trgmArgs = append(trgmArgs, ScopedChunkPerRepoHitCap)

	querySQL := buildScopedTrgmStageSQL(searchFromJoin, baseFilters, qIdx, limitIdx)

	rows, err := pool.Query(ctx, querySQL, trgmArgs...)
	if err != nil {
		if isUndefinedFunctionErr(err) {
			return nil
		}
		return err
	}
	appendScopedChunkRows(rows, 2, nil, gotchasOnly, seenScopedKeys, rawRows)
	rowsErr := rows.Err()
	rows.Close()
	return rowsErr
}

func (s *PgxStore) SearchRepositoryChunks(ctx context.Context, req SearchChunksRequest) ([]SearchChunkHit, error) {
	if s.pool == nil {
		return nil, fmt.Errorf("pgx pool is nil")
	}
	if req.RepositoryID == "" || (!req.GotchasOnly && strings.TrimSpace(req.Query) == "" && strings.TrimSpace(req.RawQuery) == "") {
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

	scope := req.EffectiveScope()
	baseFilters, baseArgs, argIdx = appendAccessScopeFilters(baseFilters, baseArgs, argIdx, scope)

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
	if cleanQuery == "" && req.GotchasOnly {
		gotchaArgs := make([]any, len(baseArgs), len(baseArgs)+1)
		copy(gotchaArgs, baseArgs)
		gotchaArgs = append(gotchaArgs, sqlLimit)
		querySQL := fmt.Sprintf(`
			SELECT "DocumentChunk"."id" AS chunk_id,
			       "Document"."id" AS doc_id,
			       "DocumentChunk"."heading",
			       "DocumentChunk"."headingPath",
			       "DocumentChunk"."content",
			       "Document"."title",
			       "Document"."path",
			       COALESCE("Repository"."edition", '') AS repo_edition,
			       jsonb_build_object('editionLabel', "Repository"."repoProfile"->>'editionLabel', 'transcriptionModel', "Repository"."repoProfile"->>'transcriptionModel', 'model', "Repository"."repoProfile"->>'model', 'editionPreset', "Repository"."repoProfile"->>'editionPreset', 'transcriptionPreset', "Repository"."repoProfile"->>'transcriptionPreset')::text AS repo_profile,
			       0.85::float8 AS fts_rank
			%s
			WHERE %s
			ORDER BY "Document"."path" ASC, "DocumentChunk"."order" ASC NULLS LAST, "DocumentChunk"."id" ASC
			LIMIT $%d`,
			searchFromJoin,
			strings.Join(baseFilters, " AND "),
			argIdx,
		)
		rows, err := s.pool.Query(ctx, querySQL, gotchaArgs...)
		if err != nil {
			return nil, fmt.Errorf("search repository structural gotchas: %w", err)
		}
		v := 0.85
		appendRepoChunkRows(rows, 1, &v, true, seenChunkIDs, &rawRows)
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			return nil, fmt.Errorf("search repository structural gotchas rows: %w", rowsErr)
		}
	}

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
		if err != nil {
			return nil, fmt.Errorf("search repository stage 0: %w", err)
		}
		v := 1.0
		appendRepoChunkRows(rows, 0, &v, req.GotchasOnly, seenChunkIDs, &rawRows)
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			return nil, fmt.Errorf("search repository stage 0 rows: %w", rowsErr)
		}
	}

	if tsQueryStr != "" {
		if err := runRepoFTSStage(ctx, s.pool, ftsLanguage, searchFromJoin, baseFilters, baseArgs, argIdx, tsQueryStr, 1.0, sqlLimit, 1, req.GotchasOnly, seenChunkIDs, &rawRows); err != nil {
			return nil, fmt.Errorf("search repository stage 1: %w", err)
		}
	}

	// Stage 1b: Relaxed OR FTS over identifier-split terms when strict AND FTS returns sparse hits.
	if cleanQuery != "" && len(rawRows) < 5 {
		if relaxedTs := BuildRelaxedTsQuery(searchQuery); relaxedTs != "" && relaxedTs != tsQueryStr {
			if err := runRepoFTSStage(ctx, s.pool, ftsLanguage, searchFromJoin, baseFilters, baseArgs, argIdx, relaxedTs, 0.85, sqlLimit, 2, req.GotchasOnly, seenChunkIDs, &rawRows); err != nil {
				return nil, fmt.Errorf("search repository stage 1b: %w", err)
			}
		}
	}

	// Stage 2a: Cross-lingual semantic expansion via grounded TutorialConceptNode + GlobalConcept aliases.
	if cleanQuery != "" && len(rawRows) < 4 {
		if expandedTerms := expandQueryViaConceptAliases(ctx, s.pool, req.RepositoryID, searchQuery, scope); len(expandedTerms) > 0 {
			if expTs := BuildExpandedTsQuery(expandedTerms); expTs != "" {
				if err := runRepoFTSStage(ctx, s.pool, ftsLanguage, searchFromJoin, baseFilters, baseArgs, argIdx, expTs, 0.78, sqlLimit, 2, req.GotchasOnly, seenChunkIDs, &rawRows); err != nil {
					return nil, fmt.Errorf("search repository stage 2a: %w", err)
				}
			}
		}
	}

	// Stage 2b: Postgres pg_trgm fuzzy word_similarity recall for typos and compound code terms.
	if cleanQuery != "" && len(rawRows) < 4 {
		queryPgTrgmFuzzyChunks(ctx, s.pool, searchFromJoin, baseFilters, baseArgs, argIdx, fallbackQuery, sqlLimit, req.GotchasOnly, seenChunkIDs, &rawRows)
	}

	if cleanQuery != "" && len(rawRows) == 0 {
		subArgs := make([]any, len(baseArgs), len(baseArgs)+2)
		copy(subArgs, baseArgs)

		likeIdx := argIdx
		subArgs = append(subArgs, "%"+fallbackQuery+"%")

		limitIdx := argIdx + 1
		subArgs = append(subArgs, sqlLimit)

		contentCond := ""
		if isContentSearchableToken(fallbackQuery) {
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
			       jsonb_build_object('editionLabel', "Repository"."repoProfile"->>'editionLabel', 'transcriptionModel', "Repository"."repoProfile"->>'transcriptionModel', 'model', "Repository"."repoProfile"->>'model', 'editionPreset', "Repository"."repoProfile"->>'editionPreset', 'transcriptionPreset', "Repository"."repoProfile"->>'transcriptionPreset')::text AS repo_profile,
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
		if err != nil {
			return nil, fmt.Errorf("search repository substring: %w", err)
		}
		v := 0.5
		appendRepoChunkRows(rows, 2, &v, req.GotchasOnly, seenChunkIDs, &rawRows)
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			return nil, fmt.Errorf("search repository substring rows: %w", rowsErr)
		}
	}

	if cleanQuery != "" && len(rawRows) < 3 {
		tokens := ExtractHybridTokens(fallbackQuery)
		if len(tokens) > 0 {
			tokArgs := make([]any, len(baseArgs))
			copy(tokArgs, baseArgs)

			var tokConds []string
			currIdx := argIdx
			for _, tok := range tokens {
				tokArgs = append(tokArgs, "%"+tok+"%")

				contentCond := ""
				if isContentSearchableToken(tok) {
					contentCond = fmt.Sprintf(`OR (length("DocumentChunk"."content") < 8000 AND "DocumentChunk"."content" ILIKE $%d)`, currIdx)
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
				       jsonb_build_object('editionLabel', "Repository"."repoProfile"->>'editionLabel', 'transcriptionModel', "Repository"."repoProfile"->>'transcriptionModel', 'model', "Repository"."repoProfile"->>'model', 'editionPreset', "Repository"."repoProfile"->>'editionPreset', 'transcriptionPreset', "Repository"."repoProfile"->>'transcriptionPreset')::text AS repo_profile,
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
			if err != nil {
				return nil, fmt.Errorf("search repository multi-token: %w", err)
			}
			appendMultiTokenRows(rows, tokens, req.GotchasOnly, seenChunkIDs, &rawRows)
			rowsErr := rows.Err()
			rows.Close()
			if rowsErr != nil {
				return nil, fmt.Errorf("search repository multi-token rows: %w", rowsErr)
			}
		}
	}

	if len(rawRows) == 0 {
		return []SearchChunkHit{}, nil
	}

	scorer, err := loadRepoTopologyScorer(ctx, s.pool, req.RepositoryID)
	if err != nil {
		return nil, err
	}
	rawRows = rerankRepoRowsWithScorer(rawRows, scorer)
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
			mult := pathTopologyMultiplier(scorer, r.Path)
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

	scope := req.EffectiveScope()
	if viewerID := scope.ViewerID(); viewerID != "" {
		baseFilters = append(baseFilters, fmt.Sprintf(`("Document"."ownerUserId" IS NULL OR "Document"."ownerUserId" = $%d)`, argIdx))
		baseArgs = append(baseArgs, viewerID)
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
		if err != nil {
			return nil, fmt.Errorf("search global stage 0: %w", err)
		}
		v := 1.0
		appendGlobalChunkRows(rows, 0, &v, req.GotchasOnly, seenChunkIDs, &rawRows)
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			return nil, fmt.Errorf("search global stage 0 rows: %w", rowsErr)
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
			       jsonb_build_object('editionLabel', "Repository"."repoProfile"->>'editionLabel', 'transcriptionModel', "Repository"."repoProfile"->>'transcriptionModel', 'model', "Repository"."repoProfile"->>'model', 'editionPreset', "Repository"."repoProfile"->>'editionPreset', 'transcriptionPreset', "Repository"."repoProfile"->>'transcriptionPreset')::text AS repo_profile,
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
		if err != nil {
			return nil, fmt.Errorf("search global stage 1: %w", err)
		}
		appendGlobalChunkRows(rows, 1, nil, req.GotchasOnly, seenChunkIDs, &rawRows)
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			return nil, fmt.Errorf("search global stage 1 rows: %w", rowsErr)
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
		if isContentSearchableToken(query) {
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
			       jsonb_build_object('editionLabel', "Repository"."repoProfile"->>'editionLabel', 'transcriptionModel', "Repository"."repoProfile"->>'transcriptionModel', 'model', "Repository"."repoProfile"->>'model', 'editionPreset', "Repository"."repoProfile"->>'editionPreset', 'transcriptionPreset', "Repository"."repoProfile"->>'transcriptionPreset')::text AS repo_profile,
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
		if err != nil {
			return nil, fmt.Errorf("search global substring: %w", err)
		}
		v := 0.4
		appendGlobalChunkRows(rows, 2, &v, req.GotchasOnly, seenChunkIDs, &rawRows)
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			return nil, fmt.Errorf("search global substring rows: %w", rowsErr)
		}
	}

	return buildGlobalSearchChunkHits(rawRows, query, req, safeLimit, snippetLen), nil
}

func buildGlobalSearchChunkHits(rawRows []rawGlobalChunkRow, query string, req SearchChunksRequest, safeLimit, snippetLen int) []SearchChunkHit {
	rawRows = rerankGlobalRowsNeutral(rawRows)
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
			mult := pathTopologyMultiplier(nil, r.Path)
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
	snippetLen := resolveChunkSnippetLen(req)

	ftsLanguage := getFtsLanguageConfig(req.Locale)
	tsQueryStr := buildTsQuery(searchQuery)

	baseArgs := []any{req.RepositoryIDs}
	baseFilters := []string{
		`"Document"."repositoryId" = ANY($1)`,
		`"Document"."status" = 'PROCESSED'`,
	}
	argIdx := 2

	scopedScope := req.EffectiveScope()
	baseFilters, baseArgs, argIdx = appendAccessScopeFilters(baseFilters, baseArgs, argIdx, scopedScope)

	searchFromJoin := buildSearchFromJoin()
	baseFilters, baseArgs, argIdx = appendTypeAndGotchaFilters(baseFilters, baseArgs, argIdx, req)
	// Every scoped stage below runs inside a per-repository LATERAL (wrapScopedStagePerRepo);
	// correlate rows to the driving scope_repo so its per-repo LIMIT is meaningful.
	baseFilters = append(baseFilters, `"Document"."repositoryId" = scope_repo."id"`)

	var rawRows []rawGlobalChunkRow
	seenScopedKeys := make(map[string]bool)

	if searchQuery != "" {
		stage0Limit := ScopedChunkPerRepoHitCap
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
		if err != nil {
			return nil, fmt.Errorf("search scoped stage 0: %w", err)
		}
		v := 1.0
		appendScopedChunkRows(rows, 0, &v, req.GotchasOnly, seenScopedKeys, &rawRows)
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			return nil, fmt.Errorf("search scoped stage 0 rows: %w", rowsErr)
		}
	}

	if tsQueryStr != "" {
		if err := runScopedFTSStage(ctx, s.pool, ftsLanguage, searchFromJoin, baseFilters, baseArgs, argIdx, tsQueryStr, 1.0, 1, req.GotchasOnly, seenScopedKeys, &rawRows); err != nil {
			return nil, fmt.Errorf("search scoped stage 1: %w", err)
		}
	}

	// Stage 1b: Relaxed OR FTS over camelCase/snake_case/CJK bigram splits when strict AND FTS is sparse.
	if len(rawRows) < 5 {
		if relaxedTs := BuildRelaxedTsQuery(searchQuery); relaxedTs != "" && relaxedTs != tsQueryStr {
			if err := runScopedFTSStage(ctx, s.pool, ftsLanguage, searchFromJoin, baseFilters, baseArgs, argIdx, relaxedTs, 0.85, 2, req.GotchasOnly, seenScopedKeys, &rawRows); err != nil {
				return nil, fmt.Errorf("search scoped stage 1b: %w", err)
			}
		}
	}

	// Stage 2a: Scoped cross-lingual semantic expansion via TutorialConceptNode + GlobalConcept aliases.
	if len(rawRows) < 4 {
		expandedTerms, err := expandScopedQueryViaConceptAliases(ctx, s.pool, req.RepositoryIDs, searchQuery, scopedScope)
		if err != nil {
			return nil, fmt.Errorf("search scoped alias expansion: %w", err)
		}
		if len(expandedTerms) > 0 {
			if expTs := BuildExpandedTsQuery(expandedTerms); expTs != "" {
				if err := runScopedFTSStage(ctx, s.pool, ftsLanguage, searchFromJoin, baseFilters, baseArgs, argIdx, expTs, 0.78, 2, req.GotchasOnly, seenScopedKeys, &rawRows); err != nil {
					return nil, fmt.Errorf("search scoped stage 2a: %w", err)
				}
			}
		}
	}

	// Stage 2b: Postgres pg_trgm fuzzy word_similarity recall across scoped repositories.
	if len(rawRows) < 4 {
		if err := queryScopedPgTrgmFuzzyChunks(ctx, s.pool, searchFromJoin, baseFilters, baseArgs, argIdx, fallbackQuery, req.GotchasOnly, seenScopedKeys, &rawRows); err != nil {
			return nil, fmt.Errorf("search scoped stage 2b: %w", err)
		}
	}

	if len(rawRows) == 0 {
		subArgs := make([]any, len(baseArgs), len(baseArgs)+2)
		copy(subArgs, baseArgs)

		likeIdx := argIdx
		subArgs = append(subArgs, "%"+fallbackQuery+"%")

		limitIdx := argIdx + 1
		subArgs = append(subArgs, ScopedChunkPerRepoHitCap)

		contentCond := ""
		if isContentSearchableToken(fallbackQuery) {
			contentCond = fmt.Sprintf(`OR (length("DocumentChunk"."content") < 5000 AND "DocumentChunk"."content" ILIKE $%d)`, likeIdx)
		}

		querySQL := wrapScopedStagePerRepo(fmt.Sprintf(`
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
			       jsonb_build_object('editionLabel', "Repository"."repoProfile"->>'editionLabel', 'transcriptionModel', "Repository"."repoProfile"->>'transcriptionModel', 'model', "Repository"."repoProfile"->>'model', 'editionPreset', "Repository"."repoProfile"->>'editionPreset', 'transcriptionPreset', "Repository"."repoProfile"->>'transcriptionPreset')::text AS repo_profile,
			       0.5::float8 AS fts_rank
			%s
			WHERE %s
			  AND (
			    ("DocumentChunk"."heading" ILIKE $%d)
			    OR ("Document"."title" ILIKE $%d)
			    OR ("Document"."path" ILIKE $%d)
			    %s
			  )`,
			searchFromJoin,
			strings.Join(baseFilters, " AND "),
			likeIdx, likeIdx, likeIdx,
			contentCond,
		), `"DocumentChunk"."id" ASC`, limitIdx)

		rows, err := s.pool.Query(ctx, querySQL, subArgs...)
		if err != nil {
			return nil, fmt.Errorf("search scoped substring: %w", err)
		}
		v := 0.5
		appendScopedChunkRows(rows, 2, &v, req.GotchasOnly, seenScopedKeys, &rawRows)
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			return nil, fmt.Errorf("search scoped substring rows: %w", rowsErr)
		}
	}

	if len(rawRows) < 3 {
		tokens := ExtractHybridTokens(fallbackQuery)
		if len(tokens) > 0 {
			tokArgs := make([]any, len(baseArgs))
			copy(tokArgs, baseArgs)

			var tokConds []string
			currIdx := argIdx
			for _, tok := range tokens {
				tokArgs = append(tokArgs, "%"+tok+"%")

				contentCond := ""
				if isContentSearchableToken(tok) {
					contentCond = fmt.Sprintf(`OR (length("DocumentChunk"."content") < 5000 AND "DocumentChunk"."content" ILIKE $%d)`, currIdx)
				}

				tokConds = append(tokConds, fmt.Sprintf(
					`("DocumentChunk"."heading" ILIKE $%d OR "Document"."title" ILIKE $%d %s)`,
					currIdx, currIdx, contentCond,
				))
				currIdx++
			}

			limitIdx := currIdx
			tokArgs = append(tokArgs, ScopedChunkPerRepoHitCap)

			querySQL := wrapScopedStagePerRepo(fmt.Sprintf(`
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
				       jsonb_build_object('editionLabel', "Repository"."repoProfile"->>'editionLabel', 'transcriptionModel', "Repository"."repoProfile"->>'transcriptionModel', 'model', "Repository"."repoProfile"->>'model', 'editionPreset', "Repository"."repoProfile"->>'editionPreset', 'transcriptionPreset', "Repository"."repoProfile"->>'transcriptionPreset')::text AS repo_profile,
				       0.3::float8 AS fts_rank
				%s
				WHERE %s
				  AND (%s)`,
				searchFromJoin,
				strings.Join(baseFilters, " AND "),
				strings.Join(tokConds, " OR "),
			), `"DocumentChunk"."id" ASC`, limitIdx)

			rows, err := s.pool.Query(ctx, querySQL, tokArgs...)
			if err != nil {
				return nil, fmt.Errorf("search scoped multi-token: %w", err)
			}
			appendScopedMultiTokenRows(rows, tokens, req.GotchasOnly, seenScopedKeys, &rawRows)
			rowsErr := rows.Err()
			rows.Close()
			if rowsErr != nil {
				return nil, fmt.Errorf("search scoped multi-token rows: %w", rowsErr)
			}
		}
	}

	ranked := trimRowsKeepingEveryRepo(rerankGlobalRowsNeutral(rawRows), safeLimit)
	return buildGlobalSearchChunkHits(ranked, fallbackQuery, req, len(ranked), snippetLen), nil
}
