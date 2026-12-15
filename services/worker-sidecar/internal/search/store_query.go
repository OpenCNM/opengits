package search

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/platform/authscope"
)

// Lock query config to 'simple' because DocumentChunk.searchVector uses to_tsvector('simple') and stemming causes silent misses.
func GetFtsLanguageConfig(locale string) string {
	_ = locale
	return "simple"
}

func getFtsLanguageConfig(locale string) string {
	return GetFtsLanguageConfig(locale)
}

var (
	tsQueryNonWordRe = regexp.MustCompile(`[^\w` + mdpat.CJKScriptClass + `\s]`)
	tsQueryWordRe    = regexp.MustCompile(`[\w` + mdpat.CJKScriptClass + `]`)
	tsQueryTokenRe   = regexp.MustCompile(`[\w.-]+|[` + mdpat.CJKScriptClass + `]+`)
)

func BuildTsQuery(query string) string {
	if strings.TrimSpace(query) == "" {
		return ""
	}
	cleaned := tsQueryNonWordRe.ReplaceAllString(query, " ")
	fields := strings.Fields(cleaned)
	var terms []string
	for _, f := range fields {
		if len(f) >= 1 && tsQueryWordRe.MatchString(f) && strings.Trim(f, "_") != "" {
			terms = append(terms, f+":*")
		}
	}
	if len(terms) == 0 {
		return ""
	}
	return strings.Join(terms, " & ")
}

func buildTsQuery(query string) string {
	return BuildTsQuery(query)
}

func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r)
}

func hasCJKRune(s string) bool {
	for _, r := range s {
		if isCJKRune(r) {
			return true
		}
	}
	return false
}

// Split camelCase/snake_case identifiers and extract CJK bigrams so natural-language Chinese
// and compound code symbols (e.g. handle_task_abort, TurnAbortReason) both recall reliably.
func ExtractHybridTokens(query string) []string {
	if strings.TrimSpace(query) == "" {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(tok string) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return
		}
		key := strings.ToLower(tok)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, tok)
	}

	rawTokens := tsQueryTokenRe.FindAllString(query, -1)
	for _, raw := range rawTokens {
		runes := []rune(raw)
		if len(runes) < 2 {
			continue
		}
		if hasCJKRune(raw) {
			if len(runes) <= 4 {
				add(raw)
			}
			// Sliding 2-char CJK bigrams turn unsegmented sentences into searchable sub-terms;
			// preserve head+tail coverage so the final predicate/noun is never dropped.
			const maxGrams = 12
			grams := 0
			for i := 0; i+1 < len(runes) && grams < maxGrams; i++ {
				if isCJKRune(runes[i]) && isCJKRune(runes[i+1]) {
					add(string(runes[i : i+2]))
					grams++
				}
			}
			if len(runes) >= 2 && isCJKRune(runes[len(runes)-2]) && isCJKRune(runes[len(runes)-1]) {
				add(string(runes[len(runes)-2:]))
			}
			continue
		}

		// Preserve original identifier token, then split snake_case / camelCase parts.
		add(raw)
		var cur []rune
		flush := func() {
			if len(cur) >= 2 {
				add(string(cur))
			}
			cur = cur[:0]
		}
		for i, r := range runes {
			isAlphaNum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
			if !isAlphaNum {
				flush()
				continue
			}
			if r >= 'A' && r <= 'Z' && len(cur) > 0 {
				prev := runes[i-1]
				prevLower := prev >= 'a' && prev <= 'z'
				nextLower := i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
				if prevLower || nextLower {
					flush()
				}
			}
			cur = append(cur, r)
		}
		flush()
	}

	if len(out) > 16 {
		out = out[:16]
	}
	return out
}

// BuildRelaxedTsQuery builds an OR-joined prefix tsquery over identifier-split terms as a
// recall supplement when strict AND tsquery returns too few hits.
func BuildRelaxedTsQuery(query string) string {
	tokens := ExtractHybridTokens(query)
	var terms []string
	seen := make(map[string]bool)
	for _, tok := range tokens {
		cleaned := tsQueryNonWordRe.ReplaceAllString(tok, " ")
		for _, f := range strings.Fields(cleaned) {
			if len([]rune(f)) < 2 || !tsQueryWordRe.MatchString(f) || strings.Trim(f, "_") == "" {
				continue
			}
			low := strings.ToLower(f)
			if seen[low] {
				continue
			}
			seen[low] = true
			terms = append(terms, f+":*")
		}
	}
	if len(terms) < 2 {
		return ""
	}
	if len(terms) > 10 {
		terms = terms[:10]
	}
	return strings.Join(terms, " | ")
}

func isContentSearchableToken(tok string) bool {
	n := len([]rune(tok))
	if n >= 3 {
		return true
	}
	// 2-rune CJK words (e.g. "会话", "中止", "鉴权") carry full-word semantic entropy.
	return n >= 2 && hasCJKRune(tok)
}

func ExtractSearchTokens(q string) []string {
	all := tsQueryTokenRe.FindAllString(q, -1)
	var out []string
	for _, t := range all {
		if len([]rune(t)) >= 2 {
			out = append(out, t)
		}
	}
	return out
}

func extractSearchTokens(q string) []string {
	return ExtractSearchTokens(q)
}

const baseEditionLabel = "标准教程"

var transcriptionPresetNames = map[string]string{
	"standard":   "教学解读",
	"deep":       "深度剖析",
	"cheatsheet": "速查手册",
	"faithful":   "忠实原文",
	"analogy":    "类比桥接",
}

func deriveEditionLabel(rawProfile []byte) string {
	if len(rawProfile) == 0 {
		return baseEditionLabel
	}
	var profile map[string]any
	if err := json.Unmarshal(rawProfile, &profile); err != nil || profile == nil {
		return baseEditionLabel
	}
	if label, ok := profile["editionLabel"].(string); ok && strings.TrimSpace(label) != "" {
		trimmed := strings.TrimSpace(label)
		if trimmed != "标准教程" && trimmed != "默认" && trimmed != "教学解读版" && trimmed != "教学解读" && !strings.HasPrefix(trimmed, "讲法 ") {
			return trimmed
		}
	}
	if model, ok := profile["transcriptionModel"].(string); ok && strings.TrimSpace(model) != "" {
		return strings.TrimSpace(model)
	}
	if model, ok := profile["model"].(string); ok && strings.TrimSpace(model) != "" {
		return strings.TrimSpace(model)
	}
	var presetID string
	if ep, ok := profile["editionPreset"].(string); ok && strings.TrimSpace(ep) != "" {
		presetID = strings.TrimSpace(ep)
	} else if tp, ok := profile["transcriptionPreset"].(string); ok && strings.TrimSpace(tp) != "" {
		presetID = strings.TrimSpace(tp)
	}
	if presetID != "" {
		name, exists := transcriptionPresetNames[presetID]
		if !exists {
			presetID = "standard"
			name = transcriptionPresetNames["standard"]
		}
		if presetID != "standard" {
			return name + "版"
		}
	}
	return baseEditionLabel
}

// Require exact or v%-prefixed version match and allow unversioned dual-NULL rows; substring matching false-hits e.g. v5 on v15.
func BuildVersionFilterPredicate(exactIdx, prefixIdx int) string {
	return fmt.Sprintf(
		`("DocumentChunk"."semVerLabel" = $%d OR "Repository"."semVerLabel" = $%d OR "Repository"."branch" = $%d OR "DocumentChunk"."semVerLabel" ILIKE $%d OR "Repository"."semVerLabel" ILIKE $%d OR "Repository"."branch" ILIKE $%d OR ("DocumentChunk"."semVerLabel" IS NULL AND "Repository"."semVerLabel" IS NULL AND "Repository"."id" = $1))`,
		exactIdx, exactIdx, exactIdx, prefixIdx, prefixIdx, prefixIdx,
	)
}

func buildGotchaSQLFilter() string {
	return fmt.Sprintf(`(
  "DocumentChunk"."contentType" = 'warning'
  OR "DocumentChunk"."content" ILIKE '%%[!WARNING]%%'
  OR "DocumentChunk"."content" ILIKE '%%[!CAUTION]%%'
  OR "DocumentChunk"."content" ILIKE '%%:::warning%%'
  OR "DocumentChunk"."content" ~* '(?:^|\n)[ \t]{0,3}#{1,6}[ \t]+[^\n]*%s'
  OR COALESCE("DocumentChunk"."heading", '') ~* '%s'
  OR COALESCE("DocumentChunk"."headingPath", '') ~* '%s'
  OR "Document"."path" ~* '%s'
  OR COALESCE("Document"."title", '') ~* '%s'
)`, mdpat.GotchaPgRegexPattern, mdpat.GotchaPgRegexPattern, mdpat.GotchaPgRegexPattern, mdpat.GotchaPgRegexPattern, mdpat.GotchaPgRegexPattern)
}

func buildSearchFromJoin() string {
	return `
FROM "DocumentChunk"
JOIN "Document" ON (
  ("Document"."contentId" IS NOT NULL AND "DocumentChunk"."contentId" = "Document"."contentId")
  OR ("Document"."contentId" IS NULL AND "DocumentChunk"."documentId" = "Document"."id")
)
JOIN "Repository" ON "Document"."repositoryId" = "Repository"."id"`
}

func buildStage0ConceptBody(extraCols, searchFromJoin string, baseFilters []string, conceptIdx, slugIdx int) string {
	return fmt.Sprintf(`
			SELECT "DocumentChunk"."id" AS chunk_id,
			       "Document"."id" AS doc_id,
			       "DocumentChunk"."heading",
			       "DocumentChunk"."headingPath",
			       "DocumentChunk"."content",
			       "Document"."title",
			       "Document"."path",
			       %sCOALESCE("Repository"."edition", '') AS repo_edition,
			       jsonb_build_object('editionLabel', "Repository"."repoProfile"->>'editionLabel', 'transcriptionModel', "Repository"."repoProfile"->>'transcriptionModel', 'model', "Repository"."repoProfile"->>'model', 'editionPreset', "Repository"."repoProfile"->>'editionPreset', 'transcriptionPreset', "Repository"."repoProfile"->>'transcriptionPreset')::text AS repo_profile,
			       1.0::float8 AS fts_rank
			%s
			JOIN "TutorialConceptNode" ON "TutorialConceptNode"."repositoryId" = "Repository"."id"
			  AND (
			    "TutorialConceptNode"."chunkId" = "DocumentChunk"."id"
			    OR (
			      "TutorialConceptNode"."documentId" = "Document"."id"
			      AND COALESCE("TutorialConceptNode"."headingPath", '') <> ''
			      AND (
			        "DocumentChunk"."headingPath" = "TutorialConceptNode"."headingPath"
			        OR "DocumentChunk"."heading" = "TutorialConceptNode"."headingPath"
			      )
			    )
			  )
			WHERE %s
			  AND ("TutorialConceptNode"."conceptName" ILIKE $%d OR "TutorialConceptNode"."slug" = $%d)`,
		extraCols,
		searchFromJoin,
		strings.Join(baseFilters, " AND "),
		conceptIdx,
		slugIdx,
	)
}

func buildStage0ConceptQuery(extraCols, searchFromJoin string, baseFilters []string, conceptIdx, slugIdx, limitIdx int) string {
	return fmt.Sprintf(`%s
			ORDER BY "DocumentChunk"."id" ASC
			LIMIT $%d`,
		buildStage0ConceptBody(extraCols, searchFromJoin, baseFilters, conceptIdx, slugIdx),
		limitIdx,
	)
}

func buildStage0ConceptSQL(searchFromJoin string, baseFilters []string, conceptIdx, slugIdx, limitIdx int) string {
	return buildStage0ConceptQuery("", searchFromJoin, baseFilters, conceptIdx, slugIdx, limitIdx)
}

func buildGlobalStage0ConceptSQL(searchFromJoin string, baseFilters []string, conceptIdx, slugIdx, limitIdx int) string {
	return buildStage0ConceptQuery(
		`"Repository"."owner" AS repo_owner, "Repository"."repo" AS repo_name, `,
		searchFromJoin, baseFilters, conceptIdx, slugIdx, limitIdx,
	)
}

func buildScopedStage0ConceptSQL(searchFromJoin string, baseFilters []string, conceptIdx, slugIdx, limitIdx int) string {
	return wrapScopedStagePerRepo(
		buildStage0ConceptBody(
			`"Document"."repositoryId" AS repo_id, "Repository"."owner" AS repo_owner, "Repository"."repo" AS repo_name, `,
			searchFromJoin, baseFilters, conceptIdx, slugIdx,
		),
		`"DocumentChunk"."id" ASC`,
		limitIdx,
	)
}

func appendAccessScopeFilters(filters []string, args []any, argIdx int, scope authscope.AccessScope) ([]string, []any, int) {
	viewerID := scope.ViewerID()
	if viewerID != "" {
		idx := argIdx
		filters = append(filters,
			fmt.Sprintf(`("Document"."ownerUserId" IS NULL OR "Document"."ownerUserId" = $%d)`, idx),
			fmt.Sprintf(`("Repository"."isPublic" = true OR EXISTS (SELECT 1 FROM "SavedRepo" sr WHERE sr."repositoryId" = "Repository"."id" AND sr."userId" = $%d))`, idx),
		)
		args = append(args, viewerID)
		argIdx++
		return filters, args, argIdx
	}
	filters = append(filters, `"Document"."ownerUserId" IS NULL`, `"Repository"."isPublic" = true`)
	return filters, args, argIdx
}

func buildConceptSearchSQL(repoID string, scope authscope.AccessScope, terms []string) (string, []any) {
	args := []any{repoID}
	userPred := `d."ownerUserId" IS NULL`
	repoPred := `r."isPublic" = true`
	if viewerID := scope.ViewerID(); viewerID != "" {
		args = append(args, viewerID)
		idx := len(args)
		userPred = fmt.Sprintf(`(d."ownerUserId" IS NULL OR d."ownerUserId" = $%d)`, idx)
		repoPred = fmt.Sprintf(`(r."isPublic" = true OR EXISTS (SELECT 1 FROM "SavedRepo" sr WHERE sr."repositoryId" = r."id" AND sr."userId" = $%d))`, idx)
	}

	var orClauses []string
	for _, term := range terms {
		trimmed := strings.TrimSpace(term)
		if trimmed == "" {
			continue
		}
		pattern := "%" + trimmed + "%"
		args = append(args, pattern)
		idx := len(args)
		orClauses = append(orClauses, fmt.Sprintf(`(c."conceptName" ILIKE $%d OR c."canonicalName" ILIKE $%d OR c."summary" ILIKE $%d)`, idx, idx, idx))
	}

	orSQL := "true"
	if len(orClauses) > 0 {
		orSQL = "(" + strings.Join(orClauses, " OR ") + ")"
	}

	sql := fmt.Sprintf(`
		SELECT c."id", c."conceptName", c."category", c."summary", c."principlesText", c."headingPath", d."path", d."title"
		FROM "TutorialConceptNode" c
		JOIN "Document" d ON d."id" = c."documentId"
		JOIN "Repository" r ON r."id" = c."repositoryId"
		WHERE c."repositoryId" = $1
		  AND d."status" = 'PROCESSED'
		  AND %s
		  AND %s
		  AND %s
		LIMIT 5`, userPred, repoPred, orSQL)

	return sql, args
}
