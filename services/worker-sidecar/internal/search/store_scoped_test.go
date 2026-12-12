package search

import (
	"testing"

	"github.com/opengits/worker-sidecar/internal/platform/authscope"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildScopedSearchSQLHelpers(t *testing.T) {
	joinSQL := buildSearchFromJoin()
	assert.Contains(t, joinSQL, `("Document"."contentId" IS NOT NULL AND "DocumentChunk"."contentId" = "Document"."contentId")`)
	assert.Contains(t, joinSQL, `OR ("Document"."contentId" IS NULL AND "DocumentChunk"."documentId" = "Document"."id")`)

	stage0SQL := buildScopedStage0ConceptSQL(joinSQL, []string{`"Document"."repositoryId" = ANY($1)`}, 3, 4, 5)
	assert.Contains(t, stage0SQL, `"Document"."repositoryId" AS repo_id`)
	assert.Contains(t, stage0SQL, `"Repository"."owner" AS repo_owner`)
	assert.Contains(t, stage0SQL, `"Repository"."repo" AS repo_name`)
	assert.Contains(t, stage0SQL, `TutorialConceptNode`)
	assert.Contains(t, stage0SQL, `"TutorialConceptNode"."documentId" = "Document"."id"`)

	assert.NotEqual(t,
		scopedHitDedupeKey("repo-a", "doc-a", "chunk-shared"),
		scopedHitDedupeKey("repo-b", "doc-b", "chunk-shared"),
		"scoped deduplication must retain shared CAS chunks across distinct repositories",
	)
}

func TestSearchScopedCJKAndHybridTokens_TableDriven(t *testing.T) {
	tests := []struct {
		name               string
		query              string
		wantSearchable     bool
		wantRelaxedContain []string
	}{
		{
			name:               "2-char CJK query auth is content-searchable",
			query:              "鉴权",
			wantSearchable:     true,
			wantRelaxedContain: nil,
		},
		{
			name:               "2-char CJK query cache and session are content-searchable",
			query:              "缓存",
			wantSearchable:     true,
			wantRelaxedContain: nil,
		},
		{
			name:               "camelCase identifier builds relaxed OR split terms",
			query:              "verifySessionToken",
			wantSearchable:     true,
			wantRelaxedContain: []string{"verify:*", "Session:*", "Token:*"},
		},
		{
			name:               "snake_case identifier builds relaxed OR split terms",
			query:              "mcp_token_quota",
			wantSearchable:     true,
			wantRelaxedContain: []string{"mcp:*", "token:*", "quota:*"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantSearchable, isContentSearchableToken(tt.query))
			relaxed := BuildRelaxedTsQuery(tt.query)
			for _, sub := range tt.wantRelaxedContain {
				assert.Contains(t, relaxed, sub)
			}
			hybrid := ExtractHybridTokens(tt.query)
			assert.NotEmpty(t, hybrid)
		})
	}
}

func TestSearchAccessScopePredicates(t *testing.T) {
	viewer := "viewer-123"
	tests := []struct {
		name         string
		scope        authscope.AccessScope
		wantFilters  []string
		wantArgs     []any
		wantArgDelta int
	}{
		{
			name:         "anonymous scope enforces public repo and shared docs only",
			scope:        authscope.AccessScope{},
			wantFilters:  []string{`"Document"."ownerUserId" IS NULL`, `"Repository"."isPublic" = true`},
			wantArgs:     nil,
			wantArgDelta: 0,
		},
		{
			name:  "authenticated scope enforces public OR SavedRepo plus ownerUserId",
			scope: authscope.FromPtr(&viewer),
			wantFilters: []string{
				`("Document"."ownerUserId" IS NULL OR "Document"."ownerUserId" = $2)`,
				`("Repository"."isPublic" = true OR EXISTS (SELECT 1 FROM "SavedRepo" sr WHERE sr."repositoryId" = "Repository"."id" AND sr."userId" = $2))`,
			},
			wantArgs:     []any{"viewer-123"},
			wantArgDelta: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filters, args, nextIdx := appendAccessScopeFilters(nil, nil, 2, tt.scope)
			assert.Equal(t, tt.wantFilters, filters)
			assert.Equal(t, tt.wantArgs, args)
			assert.Equal(t, 2+tt.wantArgDelta, nextIdx)

			conceptSQL, conceptArgs := buildConceptSearchSQL("repo-1", tt.scope, []string{"auth"})
			assert.Contains(t, conceptSQL, `JOIN "Repository" r ON r."id" = c."repositoryId"`)
			if tt.scope.ViewerID() == "" {
				assert.Contains(t, conceptSQL, `r."isPublic" = true`)
				require.Len(t, conceptArgs, 2)
			} else {
				assert.Contains(t, conceptSQL, `EXISTS (SELECT 1 FROM "SavedRepo" sr WHERE sr."repositoryId" = r."id" AND sr."userId" = $2)`)
				require.Len(t, conceptArgs, 3)
				assert.Equal(t, "viewer-123", conceptArgs[1])
			}
		})
	}
}
