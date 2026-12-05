package search

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/opengits/worker-sidecar/internal/mdpat"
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
  "DocumentChunk"."documentId" = "Document"."id"
  OR ("DocumentChunk"."contentId" IS NOT NULL AND "DocumentChunk"."contentId" = "Document"."contentId")
)
JOIN "Repository" ON "Document"."repositoryId" = "Repository"."id"`
}

func buildStage0ConceptQuery(extraCols, searchFromJoin string, baseFilters []string, conceptIdx, slugIdx, limitIdx int) string {
	return fmt.Sprintf(`
			SELECT "DocumentChunk"."id" AS chunk_id,
			       "Document"."id" AS doc_id,
			       "DocumentChunk"."heading",
			       "DocumentChunk"."headingPath",
			       "DocumentChunk"."content",
			       "Document"."title",
			       "Document"."path",
			       %sCOALESCE("Repository"."edition", '') AS repo_edition,
			       COALESCE("Repository"."repoProfile"::text, '{}') AS repo_profile,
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
			  AND ("TutorialConceptNode"."conceptName" ILIKE $%d OR "TutorialConceptNode"."slug" = $%d)
			ORDER BY "DocumentChunk"."id" ASC
			LIMIT $%d`,
		extraCols,
		searchFromJoin,
		strings.Join(baseFilters, " AND "),
		conceptIdx,
		slugIdx,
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
	return buildStage0ConceptQuery(
		`"Document"."repositoryId" AS repo_id, "Repository"."owner" AS repo_owner, "Repository"."repo" AS repo_name, `,
		searchFromJoin, baseFilters, conceptIdx, slugIdx, limitIdx,
	)
}

func buildConceptSearchSQL(repoID string, userID *string, terms []string) (string, []any) {
	args := []any{repoID}
	userPred := `d."ownerUserId" IS NULL`
	if userID != nil && strings.TrimSpace(*userID) != "" {
		args = append(args, strings.TrimSpace(*userID))
		userPred = fmt.Sprintf(`(d."ownerUserId" IS NULL OR d."ownerUserId" = $%d)`, len(args))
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
		WHERE c."repositoryId" = $1
		  AND d."status" = 'PROCESSED'
		  AND %s
		  AND %s
		LIMIT 5`, userPred, orSQL)

	return sql, args
}
