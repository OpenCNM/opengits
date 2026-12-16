package atlas

import (
	"context"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stripPrismaSchemaParam(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	q.Del("schema")
	u.RawQuery = q.Encode()
	return u.String()
}

func TestPgStore_ConcurrentMergeAndCuratePrevConfidence(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set; skipping PG concurrency test")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, stripPrismaSchemaParam(dsn))
	require.NoError(t, err)
	defer pool.Close()

	owner, repo := "__test_atlas_owner__", "__test_atlas_repo__"
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM "RepoAtlasNode" WHERE "owner" = $1 AND "repo" = $2`, owner, repo)
	})
	_, _ = pool.Exec(ctx, `DELETE FROM "RepoAtlasNode" WHERE "owner" = $1 AND "repo" = $2`, owner, repo)

	store := NewPgStore(pool)

	t.Run("concurrent MergeAndUpsertNodes unions subgroups, capabilities, and editions without lost updates", func(t *testing.T) {
		var wg sync.WaitGroup
		wg.Add(2)
		var err1, err2 error

		go func() {
			defer wg.Done()
			err1 = store.MergeAndUpsertNodes(ctx, owner, repo, []Node{{
				DirPath:        "src",
				Responsibility: "核心引擎",
				Capabilities:   []string{"sds", "ae"},
				EntryFiles:     []string{"src/sds.c"},
				SubGroups:      []SubGroup{{Key: "sds", Label: "动态字符串", Responsibility: "变长头字符串", Files: []string{"src/sds.c", "src/sds.h"}, Confidence: ConfidenceVerified}},
				DirStructHash:  "h_src",
				VerifiedSha:    "sha1",
				Confidence:     ConfidenceVerified,
				SourceEditions: []string{"ed_a"},
			}})
		}()
		go func() {
			defer wg.Done()
			err2 = store.MergeAndUpsertNodes(ctx, owner, repo, []Node{{
				DirPath:        "src",
				Capabilities:   []string{"rdb", "aof"},
				EntryFiles:     []string{"src/rdb.c"},
				SubGroups:      []SubGroup{{Key: "rdb", Label: "持久化", Responsibility: "RDB 与 AOF", Files: []string{"src/rdb.c", "src/aof.c"}, Confidence: ConfidenceVerified}},
				DirStructHash:  "h_src",
				VerifiedSha:    "sha1",
				Confidence:     ConfidenceVerified,
				SourceEditions: []string{"ed_b"},
			}})
		}()
		wg.Wait()
		require.NoError(t, err1)
		require.NoError(t, err2)

		nodes, err := store.ListNodes(ctx, owner, repo)
		require.NoError(t, err)
		require.Len(t, nodes, 1)
		assert.Len(t, nodes[0].SubGroups, 2, "both concurrent editions' subgroups must survive")
		assert.ElementsMatch(t, []string{"sds", "ae", "rdb", "aof"}, nodes[0].Capabilities)
		assert.ElementsMatch(t, []string{"ed_a", "ed_b"}, nodes[0].SourceEditions)
	})

	t.Run("CurateNode lock/unlock restores original L1 confidence instead of elevating to L2", func(t *testing.T) {
		err := store.MergeAndUpsertNodes(ctx, owner, repo, []Node{{
			DirPath:        "modules",
			Responsibility: "扩展模块",
			DirStructHash:  "h_mod",
			Confidence:     ConfidenceScout,
		}})
		require.NoError(t, err)

		nodes, err := store.ListNodes(ctx, owner, repo)
		require.NoError(t, err)
		var modID string
		for _, n := range nodes {
			if n.DirPath == "modules" {
				modID = n.ID
			}
		}
		require.NotEmpty(t, modID)

		lockTrue := true
		locked, err := store.CurateNode(ctx, CuratePatch{ID: modID, LockCurated: &lockTrue})
		require.NoError(t, err)
		assert.Equal(t, ConfidenceCurated, locked.Confidence)
		assert.Equal(t, ConfidenceScout, locked.PrevConfidence)

		lockFalse := false
		unlocked, err := store.CurateNode(ctx, CuratePatch{ID: modID, LockCurated: &lockFalse})
		require.NoError(t, err)
		assert.Equal(t, ConfidenceScout, unlocked.Confidence, "unlocking an L1 node must restore L1, never fabricate L2")

		blank := "   "
		_, err = store.CurateNode(ctx, CuratePatch{ID: modID, Responsibility: &blank, LockCurated: &lockTrue})
		assert.ErrorIs(t, err, ErrInvalidCurateInput, "blank responsibility must be rejected")
	})

	t.Run("CurateNode lock/unlock on L0 node restores exact L0 confidence", func(t *testing.T) {
		err := store.MergeAndUpsertNodes(ctx, owner, repo, []Node{{
			DirPath:        "utils",
			Responsibility: "静态摘要",
			DirStructHash:  "h_utils",
			Confidence:     ConfidenceStatic,
		}})
		require.NoError(t, err)

		nodes, err := store.ListNodes(ctx, owner, repo)
		require.NoError(t, err)
		var utilsID string
		for _, n := range nodes {
			if n.DirPath == "utils" {
				utilsID = n.ID
			}
		}
		require.NotEmpty(t, utilsID)

		lockTrue, lockFalse := true, false
		locked, err := store.CurateNode(ctx, CuratePatch{ID: utilsID, LockCurated: &lockTrue})
		require.NoError(t, err)
		assert.Equal(t, ConfidenceCurated, locked.Confidence)
		assert.Equal(t, ConfidenceStatic, locked.PrevConfidence)

		unlocked, err := store.CurateNode(ctx, CuratePatch{ID: utilsID, LockCurated: &lockFalse})
		require.NoError(t, err)
		assert.Equal(t, ConfidenceStatic, unlocked.Confidence)
	})
}
