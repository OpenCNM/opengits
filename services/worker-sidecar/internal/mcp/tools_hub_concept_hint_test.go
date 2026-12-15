package mcp

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// perRepoConceptStore overrides the concept lookups of readFakeStore with per-repository answers so
// hint enrichment can be asserted repo by repo without a database.
type perRepoConceptStore struct {
	*readFakeStore
	matchingRepos map[string]bool
}

func (f *perRepoConceptStore) MatchConceptAll(_ context.Context, repositoryID string, _ []string) (*ConceptRichNode, error) {
	if !f.matchingRepos[repositoryID] {
		return nil, nil
	}
	return &ConceptRichNode{ID: "node-" + repositoryID, ConceptName: "Concurrency " + repositoryID, Category: "workflow"}, nil
}

func (f *perRepoConceptStore) CanonicalMemberIDs(_ context.Context, _, nodeID string) ([]string, error) {
	return []string{nodeID}, nil
}

func (f *perRepoConceptStore) ConceptDependencyEdges(_ context.Context, repositoryID string, _ []string) ([]EdgeRef, error) {
	if !f.matchingRepos[repositoryID] {
		return nil, nil
	}
	return []EdgeRef{{SourceID: "src-" + repositoryID, TargetID: "node-" + repositoryID, Type: "prerequisite"}}, nil
}

func (f *perRepoConceptStore) NodesByIDs(_ context.Context, repositoryID string, ids []string) ([]ConceptNodeLite, error) {
	out := make([]ConceptNodeLite, 0, len(ids))
	for _, id := range ids {
		out = append(out, ConceptNodeLite{ID: id, ConceptName: "Prereq " + repositoryID, Category: "principle"})
	}
	return out, nil
}

func hubHintHit(repoNum int, sim float64) FanoutLocatorHit {
	repoID := fmt.Sprintf("repo-%d", repoNum)
	return FanoutLocatorHit{
		LocatorHit:   LocatorHit{Path: "docs/a.md", Similarity: sim, RepositoryID: repoID, Owner: "own", Repo: repoID},
		RepositoryID: repoID,
		Owner:        "own",
		Repo:         repoID,
	}
}

// enrichHubConceptHints must enrich EVERY distinct hit repository (no top-2 truncation), bounded
// only by hubFanoutConcurrency, and keep hint output in hit-rank order.
func TestEnrichHubConceptHints(t *testing.T) {
	hits := []FanoutLocatorHit{
		hubHintHit(5, 0.92),
		hubHintHit(4, 0.88),
		hubHintHit(3, 0.75),
		hubHintHit(2, 0.60),
		hubHintHit(1, 0.42),
	}

	tests := []struct {
		name             string
		hits             []FanoutLocatorHit
		matchingRepos    []string
		wantHintConcepts []string
	}{
		{
			name:             "all 5 distinct hit repos are enriched in hit rank order",
			hits:             hits,
			matchingRepos:    []string{"repo-1", "repo-2", "repo-3", "repo-4", "repo-5"},
			wantHintConcepts: []string{"repo-5", "repo-4", "repo-3", "repo-2", "repo-1"},
		},
		{
			name:             "repos without concept match contribute no hint and keep hit order",
			hits:             hits,
			matchingRepos:    []string{"repo-2", "repo-4"},
			wantHintConcepts: []string{"repo-4", "repo-2"},
		},
		{
			name:             "duplicate hits of one repo enrich exactly once",
			hits:             []FanoutLocatorHit{hubHintHit(1, 0.9), hubHintHit(1, 0.8), hubHintHit(2, 0.7)},
			matchingRepos:    []string{"repo-1", "repo-2"},
			wantHintConcepts: []string{"repo-1", "repo-2"},
		},
		{
			name:             "no matching repo yields no hints",
			hits:             hits,
			matchingRepos:    nil,
			wantHintConcepts: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matching := make(map[string]bool, len(tt.matchingRepos))
			for _, id := range tt.matchingRepos {
				matching[id] = true
			}
			svc := &readService{store: &perRepoConceptStore{readFakeStore: newReadFakeStore(), matchingRepos: matching}}

			hints := svc.enrichHubConceptHints(context.Background(), tt.hits, "concurrency")
			require.Len(t, hints, len(tt.wantHintConcepts))
			for i, repoID := range tt.wantHintConcepts {
				assert.Contains(t, hints[i], "Concurrency "+repoID, "hint %d must belong to %s (hit-rank order)", i, repoID)
				assert.Contains(t, hints[i], "Prereq "+repoID)
				assert.Contains(t, hints[i], "[Source: own/"+repoID+"]")
			}
		})
	}
}
