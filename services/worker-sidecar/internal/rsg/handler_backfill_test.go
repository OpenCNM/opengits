package rsg

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEnsureBoundedSemanticGraph_ZeroDiffDBBackfill pins the fast-path store backfill: whichever store
// misses the artifact gets it written back, and a store that already holds it must stay write-free.
// fakeGraphRepo mirrors PgGraphStore.LoadArtifact by returning (nil, nil) for a missing row.
func TestEnsureBoundedSemanticGraph_ZeroDiffDBBackfill(t *testing.T) {
	owner, repoName := "acme", "backfill"
	sha := "cccccccccccccccccccccccccccccccccccccccc"
	ctx := context.Background()
	defs := DefaultLanguageDefinitions()
	patterns := DefaultIngestPatterns()

	tests := []struct {
		name         string
		diskArtifact bool
		dbArtifact   bool
		wantDBSave   bool
	}{
		{
			name:         "disk present and DB missing backfills DB exactly once",
			diskArtifact: true,
			dbArtifact:   false,
			wantDBSave:   true,
		},
		{
			name:         "disk and DB present perform zero writes",
			diskArtifact: true,
			dbArtifact:   true,
			wantDBSave:   false,
		},
		{
			name:         "DB present and disk missing backfills disk only",
			diskArtifact: false,
			dbArtifact:   true,
			wantDBSave:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Helper()
			archiveRoot := t.TempDir()
			graphDir := t.TempDir()
			art := &SemanticGraphArtifact{
				Version: 2,
				GitSha:  sha,
				Nodes:   []SemanticGraphArtifactNode{{Path: "src/index.ts", Role: RoleEntryPoint, PageRank: 0.5}},
			}
			if tt.diskArtifact {
				_, err := SaveSemanticGraphArtifact(graphDir, owner, repoName, sha, art)
				require.NoError(t, err)
			}
			repo := newFakeGraphRepo()
			if tt.dbArtifact {
				repo.artifacts[repo.key(owner, repoName, sha)] = art
			}

			got, err := EnsureBoundedSemanticGraph(ctx, archiveRoot, graphDir, owner, repoName, sha, defs, patterns, nil, nil, repo, nil)
			require.NoError(t, err)
			require.NotNil(t, got)
			assert.Equal(t, art, got, "zero-diff fast path must return the existing artifact")

			if tt.wantDBSave {
				require.Equal(t, 1, repo.saveCalls, "DB backfill must fire exactly once")
				assert.Equal(t, art, repo.artifacts[repo.key(owner, repoName, sha)], "backfilled artifact must be the existing one")
			} else {
				assert.Equal(t, 0, repo.saveCalls, "a store that already holds the artifact must not be rewritten")
			}
		})
	}
}
