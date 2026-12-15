package search

import (
	"context"
	"fmt"
	"testing"

	"github.com/opengits/worker-sidecar/internal/platform/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSearchScopedChunks_PerRepoHitCap verifies the scoped SQL grants every repository its own
// LATERAL budget: a repo flooding the scope with matches keeps at most ScopedChunkPerRepoHitCap
// rows per stage while every weaker repo with a match still contributes, in one round trip.
func TestSearchScopedChunks_PerRepoHitCap(t *testing.T) {
	pool := pgtest.Pool(t)
	store := NewPgxStore(pool)
	ctx := context.Background()

	repos := []struct {
		id, owner, repo string
		chunkCount      int
	}{
		{id: "repo-cap-flood", owner: "cap", repo: "flood", chunkCount: 30},
		{id: "repo-cap-mid", owner: "cap", repo: "mid", chunkCount: 2},
		{id: "repo-cap-thin", owner: "cap", repo: "thin", chunkCount: 1},
	}
	for _, r := range repos {
		_, err := pool.Exec(ctx, `
			INSERT INTO "Repository" (id, owner, repo, branch, edition, "isPublic", "createdAt", "updatedAt")
			VALUES ($1, $2, $3, 'main', '', true, now(), now())
			ON CONFLICT (id) DO NOTHING`, r.id, r.owner, r.repo)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `
			INSERT INTO "Document" (id, "repositoryId", path, content, status, "createdAt", "updatedAt")
			VALUES ($1, $2, 'gateway.md', 'zuul gateway docs', 'PROCESSED', now(), now())
			ON CONFLICT (id) DO NOTHING`, "doc-"+r.id, r.id)
		require.NoError(t, err)
		for i := 0; i < r.chunkCount; i++ {
			_, err := pool.Exec(ctx, `
				INSERT INTO "DocumentChunk" (id, "documentId", heading, content, "contentType", "order")
				VALUES ($1, $2, $3, 'zuul route filter explains retry budget', 'prose', $4)
				ON CONFLICT (id) DO NOTHING`,
				fmt.Sprintf("chunk-%s-%02d", r.id, i), "doc-"+r.id,
				fmt.Sprintf("Zuul gateway section %02d", i), i)
			require.NoError(t, err)
		}
	}

	repoIDs := make([]string, len(repos))
	for i, r := range repos {
		repoIDs[i] = r.id
	}
	req := SearchChunksRequest{
		RepositoryIDs: repoIDs,
		Query:         "zuul",
		RawQuery:      "zuul",
		// A bundle asks for cap-per-repo slots, and the flood repository must not be able to take
		// that whole budget on its own.
		Limit:          len(repoIDs) * ScopedChunkPerRepoHitCap,
		IncludeContent: false,
	}
	hits, err := store.SearchScopedChunks(ctx, req)
	require.NoError(t, err)
	require.NotEmpty(t, hits)

	perRepo := make(map[string]int)
	for _, h := range hits {
		perRepo[h.RepositoryID]++
	}
	for _, r := range repos {
		assert.GreaterOrEqual(t, perRepo[r.id], 1, "repo %s must keep at least one hit", r.id)
		assert.LessOrEqual(t, perRepo[r.id], r.chunkCount, "repo %s cannot contribute more rows than it owns", r.id)
	}
	assert.Equal(t, ScopedChunkPerRepoHitCap, perRepo["repo-cap-flood"], "flood repo must be capped per stage budget")

	// Deterministic single round trip: identical request yields identical order.
	hitsAgain, err := store.SearchScopedChunks(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, hits, hitsAgain)
}
