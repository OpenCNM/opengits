package search

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBuildScopedSearchSQLHelpers(t *testing.T) {
	joinSQL := buildSearchFromJoin()
	assert.Contains(t, joinSQL, `"DocumentChunk"."documentId" = "Document"."id"`)
	assert.Contains(t, joinSQL, `"DocumentChunk"."contentId" IS NOT NULL AND "DocumentChunk"."contentId" = "Document"."contentId"`)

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
