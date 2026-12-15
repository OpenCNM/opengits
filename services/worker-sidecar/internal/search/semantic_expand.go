package search

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/opengits/worker-sidecar/internal/platform/authscope"
)

// Pluggable semantic expansion contract so external dense-vector or local concept-graph expanders
// plug into the same RRF retrieval pipeline without forking search paths.
type SemanticQueryExpander interface {
	ExpandTerms(ctx context.Context, repositoryID, query string) []string
}

// Expand query terms cross-lingually using grounded TutorialConceptNode + GlobalConcept aliases
// already stored in Postgres (zero external API keys, sub-2ms latency).
func expandQueryViaConceptAliases(ctx context.Context, pool *pgxpool.Pool, repositoryID, query string, scope authscope.AccessScope) []string {
	if pool == nil || repositoryID == "" || strings.TrimSpace(query) == "" {
		return nil
	}
	tokens := ExtractHybridTokens(query)
	if len(tokens) == 0 {
		return nil
	}
	maxToks := min(6, len(tokens))
	args := make([]any, 0, maxToks+2)
	args = append(args, repositoryID)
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
		return nil
	}

	sql := fmt.Sprintf(`
		SELECT n."conceptName", COALESCE(n."canonicalName", ''), COALESCE(g."canonicalName", ''), COALESCE(g."aliases", ARRAY[]::text[])
		FROM "TutorialConceptNode" n
		JOIN "Repository" r ON r."id" = n."repositoryId"
		LEFT JOIN "GlobalConcept" g ON g."id" = n."globalConceptId"
		WHERE n."repositoryId" = $1
		  AND %s
		  AND (%s)
		LIMIT 6`, visClause, strings.Join(conds, " OR "))

	rows, err := pool.Query(ctx, sql, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var rawTerms []string
	for rows.Next() {
		var cname, ncanon, gcanon string
		var aliases []string
		if err := rows.Scan(&cname, &ncanon, &gcanon, &aliases); err != nil {
			continue
		}
		rawTerms = append(rawTerms, cname, ncanon, gcanon)
		rawTerms = append(rawTerms, aliases...)
	}
	return collectExpandedTerms(query, rawTerms, 8)
}

func collectExpandedTerms(originalQuery string, candidates []string, maxTerms int) []string {
	if maxTerms <= 0 {
		return nil
	}
	origLower := strings.ToLower(strings.TrimSpace(originalQuery))
	seen := make(map[string]bool)
	var out []string
	for _, raw := range candidates {
		addedForCand := 0
		for _, tok := range ExtractHybridTokens(raw) {
			low := strings.ToLower(strings.TrimSpace(tok))
			if low == "" || seen[low] || !isContentSearchableToken(tok) {
				continue
			}
			// Only keep genuinely new bridge terms not already verbatim in the original query.
			if strings.Contains(origLower, low) {
				continue
			}
			seen[low] = true
			out = append(out, tok)
			addedForCand++
			if len(out) >= maxTerms {
				return out
			}
			// Cap per-candidate contribution so one long CJK title cannot crowd out paired English aliases.
			if addedForCand >= 2 {
				break
			}
		}
	}
	return out
}

// BuildExpandedTsQuery converts semantic alias terms into an OR-joined prefix tsquery.
func BuildExpandedTsQuery(terms []string) string {
	var parts []string
	seen := make(map[string]bool)
	for _, t := range terms {
		cleaned := tsQueryNonWordRe.ReplaceAllString(t, " ")
		for _, f := range strings.Fields(cleaned) {
			if !isContentSearchableToken(f) || !tsQueryWordRe.MatchString(f) || strings.Trim(f, "_") == "" {
				continue
			}
			low := strings.ToLower(f)
			if seen[low] {
				continue
			}
			seen[low] = true
			parts = append(parts, f+":*")
			if len(parts) >= 8 {
				return strings.Join(parts, " | ")
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " | ")
}

// Stage 2b: Native Postgres pg_trgm word_similarity fuzzy recall for typos, sub-identifiers, and CJK phrases.
// Fails soft if pg_trgm is unavailable in a minimal test database.
func queryPgTrgmFuzzyChunks(
	ctx context.Context,
	pool *pgxpool.Pool,
	searchFromJoin string,
	baseFilters []string,
	baseArgs []any,
	argIdx int,
	query string,
	sqlLimit int,
	gotchasOnly bool,
	seenChunkIDs map[string]bool,
	rawRows *[]rawRepoChunkRow,
) {
	clean := strings.TrimSpace(query)
	if pool == nil || len([]rune(clean)) < 3 {
		return
	}
	trgmArgs := make([]any, len(baseArgs), len(baseArgs)+2)
	copy(trgmArgs, baseArgs)
	qIdx := argIdx
	trgmArgs = append(trgmArgs, clean)
	limitIdx := argIdx + 1
	trgmArgs = append(trgmArgs, sqlLimit)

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
		       (word_similarity($%d, COALESCE("DocumentChunk"."heading", '') || ' ' || left("DocumentChunk"."content", 2400)) * 0.8)::float8 AS fts_rank
		%s
		WHERE %s
		  AND word_similarity($%d, COALESCE("DocumentChunk"."heading", '') || ' ' || left("DocumentChunk"."content", 2400)) >= 0.25
		ORDER BY fts_rank DESC, "DocumentChunk"."id" ASC
		LIMIT $%d`,
		qIdx,
		searchFromJoin,
		strings.Join(baseFilters, " AND "),
		qIdx,
		limitIdx,
	)

	rows, err := pool.Query(ctx, querySQL, trgmArgs...)
	if err != nil {
		return
	}
	appendRepoChunkRows(rows, 2, nil, gotchasOnly, seenChunkIDs, rawRows)
	rows.Close()
}
