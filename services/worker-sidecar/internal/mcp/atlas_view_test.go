package mcp

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengits/worker-sidecar/internal/atlas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAtlasCache_SingleflightAndNarrowInvalidation(t *testing.T) {
	t.Run("concurrent misses coalesce to one loader call and narrow invalidation leaves other caches intact", func(t *testing.T) {
		atlasNodesCache.deleteIf(dropAll)
		bookshelfListCache.set("user-keep", "kept-shelf", time.Minute)
		defer bookshelfListCache.deleteIf(dropAll)

		key := atlasCacheKey("redis", "redis")
		var loads atomic.Int32
		gate := make(chan struct{})

		var wg sync.WaitGroup
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				val, err := atlasNodesCache.getOrLoad(key, func() (any, error) {
					loads.Add(1)
					<-gate
					return []atlas.Node{{DirPath: "src", Responsibility: "核心引擎", Confidence: atlas.ConfidenceVerified}}, nil
				})
				require.NoError(t, err)
				nodes, ok := val.([]atlas.Node)
				require.True(t, ok)
				assert.Len(t, nodes, 1)
			}()
		}

		time.Sleep(25 * time.Millisecond)
		close(gate)
		wg.Wait()
		assert.Equal(t, int32(1), loads.Load(), "singleflight must coalesce concurrent cache misses")

		// Narrow invalidation drops ONLY atlasNodesCache for redis/redis and leaves bookshelfListCache untouched.
		(&MCPServer{}).InvalidateAtlas("redis", "redis")
		_, atlasStillCached := atlasNodesCache.get(key)
		assert.False(t, atlasStillCached)
		shelfVal, shelfCached := bookshelfListCache.get("user-keep")
		assert.True(t, shelfCached, "InvalidateAtlas must NOT wipe global bookshelfListCache")
		assert.Equal(t, "kept-shelf", shelfVal)
	})

	t.Run("in-flight load started before InvalidateAtlas does not backfill stale value", func(t *testing.T) {
		atlasNodesCache.deleteIf(dropAll)
		key := atlasCacheKey("acme", "stale")
		started := make(chan struct{})
		release := make(chan struct{})

		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = atlasNodesCache.getOrLoad(key, func() (any, error) {
				close(started)
				<-release
				return []atlas.Node{{DirPath: "src", Responsibility: "stale-v1", Confidence: atlas.ConfidenceScout}}, nil
			})
		}()

		<-started
		(&MCPServer{}).InvalidateAtlas("acme", "stale")
		close(release)
		<-done

		_, cached := atlasNodesCache.get(key)
		assert.False(t, cached, "generation bump during in-flight load must prevent stale backfill")
	})
}

func TestFormatRepoAtlasSection_ConfidenceHonestyAndStaleTag(t *testing.T) {
	t.Run("L1-only nodes never claim Verified and empty hash is marked stale", func(t *testing.T) {
		out := formatRepoAtlasSection([]atlas.Node{
			{DirPath: "src", Responsibility: "核心目录", Confidence: atlas.ConfidenceScout, DirStructHash: ""},
		}, "", "sha-new")
		assert.Contains(t, out, "(Scout L1)")
		assert.NotContains(t, out, "Verified")
		assert.Contains(t, out, "[stale]")
	})

	t.Run("different commit SHA with non-empty dirStructHash stays fresh (no false stale on README commits)", func(t *testing.T) {
		out := formatRepoAtlasSection([]atlas.Node{
			{
				DirPath:        "src",
				Responsibility: "Redis 单线程核心引擎",
				Confidence:     atlas.ConfidenceVerified,
				DirStructHash:  "h_src_stable",
				VerifiedSha:    "sha_old_commit",
			},
		}, "", "sha_newer_commit")
		assert.Contains(t, out, "`src` (L2)")
		assert.NotContains(t, out, "[stale]")
	})

	t.Run("ranks higher confidence and richer subgroups ahead of alphabetical order", func(t *testing.T) {
		out := formatRepoAtlasSection([]atlas.Node{
			{DirPath: "aaa", Responsibility: "辅助工具", Confidence: atlas.ConfidenceScout, DirStructHash: "h1", VerifiedSha: "sha1"},
			{
				DirPath: "zzz", Responsibility: "核心引擎", Confidence: atlas.ConfidenceVerified,
				DirStructHash: "h2", VerifiedSha: "sha1",
				SourceEditions: []string{"ed_1", "ed_2"},
				SubGroups: []atlas.SubGroup{{
					Key: "ae", Label: "事件循环", Responsibility: "多路复用",
					Files: []string{"zzz/ae.c"}, Editions: []string{"ed_1", "ed_2"},
				}},
			},
		}, "", "sha1")
		assert.Contains(t, out, "Includes Cross-Edition Verified")
		assert.Contains(t, out, "`zzz` (L2, 2 editions)")
		assert.Contains(t, out, "Group [事件循环] [2 editions]")
		assert.Less(t, indexOf(out, "`zzz`"), indexOf(out, "`aaa`"))
	})
}

func indexOf(hay, needle string) int {
	for i := 0; i+len(needle) <= len(hay); i++ {
		if hay[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}
