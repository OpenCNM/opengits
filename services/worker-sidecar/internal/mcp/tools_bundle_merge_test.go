package mcp

import (
	"fmt"
	"testing"

	"github.com/opengits/worker-sidecar/internal/search"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func bundleLocatorHit(id, repoID, owner, repo string, sim float64) LocatorHit {
	heading := "Heading " + id
	return LocatorHit{
		ID:           id,
		Path:         "docs/" + id + ".md",
		Title:        "Title " + id,
		Heading:      &heading,
		Snippet:      "snippet " + id,
		Similarity:   sim,
		RepositoryID: repoID,
		Owner:        owner,
		Repo:         repo,
	}
}

// mergeScopedBundleHits must keep the pre-fanout bundle guarantee on the single scoped round trip:
// each repository present in the raw hits contributes between 1 and search.ScopedChunkPerRepoHitCap
// candidates, ranked per repo via RRF, with a deterministic output order.
func TestMergeScopedBundleHits(t *testing.T) {
	repoMeta := map[string]BundleRepoMeta{
		"repo-a": {ID: "repo-a", Owner: "acme", Repo: "flood"},
		"repo-b": {ID: "repo-b", Owner: "acme", Repo: "mid"},
		"repo-c": {ID: "repo-c", Owner: "acme", Repo: "thin"},
	}

	tests := []struct {
		name   string
		raw    func() []LocatorHit
		assert func(t *testing.T, got []rankedHit)
	}{
		{
			name: "dominant repo capped at ScopedChunkPerRepoHitCap, weaker repos keep their hits",
			raw: func() []LocatorHit {
				var raw []LocatorHit
				for i := 0; i < 20; i++ {
					raw = append(raw, bundleLocatorHit(fmt.Sprintf("a%d", i), "repo-a", "acme", "flood", 0.90-float64(i)*0.001))
				}
				for i := 0; i < 12; i++ {
					raw = append(raw, bundleLocatorHit(fmt.Sprintf("b%d", i), "repo-b", "acme", "mid", 0.80-float64(i)*0.001))
				}
				raw = append(raw, bundleLocatorHit("c0", "repo-c", "acme", "thin", 0.99))
				return raw
			},
			assert: func(t *testing.T, got []rankedHit) {
				counts := map[string]int{}
				for _, h := range got {
					counts[h.repoID]++
				}
				require.Len(t, got, 2*search.ScopedChunkPerRepoHitCap+1)
				assert.Equal(t, search.ScopedChunkPerRepoHitCap, counts["repo-a"])
				assert.Equal(t, search.ScopedChunkPerRepoHitCap, counts["repo-b"])
				assert.Equal(t, 1, counts["repo-c"], "single-hit repo must not be starved by dominant repos")
				// The high-similarity single hit outranks the dominant repos' best rows.
				assert.Equal(t, "repo-c", got[0].repoID)
				for i := 1; i < len(got); i++ {
					assert.GreaterOrEqual(t, got[i-1].combined, got[i].combined, "output must stay sorted by combined score")
				}
			},
		},
		{
			name: "equal scores keep deterministic per-rank input order",
			raw: func() []LocatorHit {
				// Interleave repos with identical similarity: rows of the same per-repo RRF rank
				// tie on combined score and must surface in stable input order.
				return []LocatorHit{
					bundleLocatorHit("a0", "repo-a", "acme", "flood", 0.70),
					bundleLocatorHit("b0", "repo-b", "acme", "mid", 0.70),
					bundleLocatorHit("a1", "repo-a", "acme", "flood", 0.70),
					bundleLocatorHit("b1", "repo-b", "acme", "mid", 0.70),
				}
			},
			assert: func(t *testing.T, got []rankedHit) {
				ids := make([]string, 0, len(got))
				for _, h := range got {
					ids = append(ids, h.repoID+"/"+h.title)
				}
				assert.Equal(t, []string{
					"repo-a/Title a0", "repo-b/Title b0",
					"repo-a/Title a1", "repo-b/Title b1",
				}, ids)
			},
		},
		{
			name: "rows unknown to bundle meta fall back to hit owner/repo",
			raw: func() []LocatorHit {
				return []LocatorHit{bundleLocatorHit("x0", "repo-x", "other", "fallback", 0.60)}
			},
			assert: func(t *testing.T, got []rankedHit) {
				require.Len(t, got, 1)
				assert.Equal(t, "other", got[0].owner)
				assert.Equal(t, "fallback", got[0].repo)
				assert.Equal(t, "repo-x", got[0].repoID)
			},
		},
		{
			name: "empty input yields empty merge without panic",
			raw:  func() []LocatorHit { return nil },
			assert: func(t *testing.T, got []rankedHit) {
				assert.Empty(t, got)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := tt.raw()
			got := mergeScopedBundleHits(raw, repoMeta)
			tt.assert(t, got)

			if len(raw) > 0 {
				again := mergeScopedBundleHits(raw, repoMeta)
				assert.Equal(t, got, again, "merge must be deterministic for identical input")
			}
		})
	}
}
