package atlas

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComputeDirStructHash(t *testing.T) {
	t.Run("order-independent and deterministic", func(t *testing.T) {
		h1 := ComputeDirStructHash([]string{"src/sds.c", "src/ae.c"}, []string{"modules", "commands"})
		h2 := ComputeDirStructHash([]string{"src/ae.c", "src/sds.c"}, []string{"commands", "modules"})
		assert.NotEmpty(t, h1)
		assert.Equal(t, h1, h2)
	})

	t.Run("changes when direct file or direct child dir changes", func(t *testing.T) {
		base := ComputeDirStructHash([]string{"src/sds.c"}, []string{"modules"})
		addedFile := ComputeDirStructHash([]string{"src/sds.c", "src/dict.c"}, []string{"modules"})
		addedDir := ComputeDirStructHash([]string{"src/sds.c"}, []string{"modules", "commands"})
		assert.NotEqual(t, base, addedFile)
		assert.NotEqual(t, base, addedDir)
	})

	t.Run("fail-closed IsFresh rejects empty hash", func(t *testing.T) {
		assert.False(t, IsFresh(Node{DirStructHash: ""}, "abc"))
		assert.False(t, IsFresh(Node{DirStructHash: "abc"}, ""))
		assert.True(t, IsFresh(Node{DirStructHash: "abc"}, "abc"))
	})
}

func TestMergeSubGroups_PhysicalAnchorDedupAndAccumulation(t *testing.T) {
	t.Run("merges differently worded Chinese labels sharing physical files and upgrades on broader coverage", func(t *testing.T) {
		existing := []SubGroup{
			{
				Key:            "dict",
				Label:          "哈希表与渐进式 Rehash",
				Responsibility: "双哈希表结构与步进式 rehash 分摊扩容延迟",
				Files:          []string{"src/dict.c", "src/dict.h"},
				Confidence:     ConfidenceVerified,
				Editions:       []string{"ed_1"},
			},
		}
		// Same-width non-synthesized re-observation stays stable (no wording churn) while unioning editions idempotently.
		sameWidth := []SubGroup{
			{
				Key:            "hashtable",
				Label:          "字典换个说法",
				Responsibility: "换种说法描述相同两文件",
				Files:          []string{"src/dict.c", "src/dict.h"},
				Confidence:     ConfidenceVerified,
				Editions:       []string{"ed_1"},
			},
		}
		stable := MergeSubGroups(existing, sameWidth)
		require.Len(t, stable, 1)
		assert.Equal(t, "双哈希表结构与步进式 rehash 分摊扩容延迟", stable[0].Responsibility)
		assert.Equal(t, []string{"ed_1"}, stable[0].Editions, "same edition retry must be idempotent")

		// Strictly broader physical file set upgrades wording and accumulates distinct edition tag.
		broader := []SubGroup{
			{
				Key:            "hashtable",
				Label:          "字典与分片哈希表",
				Responsibility: "维护键空间哈希表、渐进式迁移与 kvstore 分片索引",
				Files:          []string{"src/dict.c", "src/dict.h", "src/kvstore.c"},
				Confidence:     ConfidenceVerified,
				Editions:       []string{"ed_2"},
			},
		}
		got := MergeSubGroups(stable, broader)
		require.Len(t, got, 1)
		assert.ElementsMatch(t, []string{"src/dict.c", "src/dict.h", "src/kvstore.c"}, got[0].Files)
		assert.Equal(t, "维护键空间哈希表、渐进式迁移与 kvstore 分片索引", got[0].Responsibility)
		assert.Equal(t, []string{"ed_1", "ed_2"}, got[0].Editions)
	})

	t.Run("single-pass Synthesized convergence cleans legacy L2 wording while L3 curated stays immutable", func(t *testing.T) {
		existing := []SubGroup{
			{
				Key:            "sds",
				Label:          "sds 的美学设计",
				Responsibility: "精读 sds 对比双重 malloc 的冗余写法",
				Files:          []string{"src/sds.c", "src/sds.h"},
				Confidence:     ConfidenceVerified,
				Editions:       []string{"ed_1"},
			},
			{
				Key:            "ae",
				Label:          "事件循环（人工锁）",
				Responsibility: "人工精修不可覆盖",
				Files:          []string{"src/ae.c", "src/ae.h"},
				Confidence:     ConfidenceCurated,
				Editions:       []string{"ed_1"},
			},
		}
		incoming := []SubGroup{
			{
				Key:            "sds",
				Label:          "动态字符串 (SDS)",
				Responsibility: "提供二进制安全、分级头部与预分配内存的动态字符串实现",
				Files:          []string{"src/sds.c", "src/sds.h"},
				Confidence:     ConfidenceVerified,
				Editions:       []string{"ed_2"},
				Synthesized:    true,
			},
			{
				Key:            "ae",
				Label:          "自动尝试覆盖 L3",
				Responsibility: "不应覆盖 L3",
				Files:          []string{"src/ae.c", "src/ae.h"},
				Confidence:     ConfidenceVerified,
				Editions:       []string{"ed_2"},
				Synthesized:    true,
			},
		}
		got := MergeSubGroups(existing, incoming)
		require.Len(t, got, 2)
		byKey := map[string]SubGroup{}
		for _, g := range got {
			byKey[g.Key] = g
		}
		assert.Equal(t, "动态字符串 (SDS)", byKey["sds"].Label)
		assert.Equal(t, "提供二进制安全、分级头部与预分配内存的动态字符串实现", byKey["sds"].Responsibility)
		assert.Equal(t, []string{"ed_1", "ed_2"}, byKey["sds"].Editions)
		assert.Equal(t, "人工精修不可覆盖", byKey["ae"].Responsibility, "L3 curated subgroup must remain immutable")
	})

	t.Run("ObservedFileCount deduplicates files across EntryFiles and SubGroups", func(t *testing.T) {
		n := Node{
			EntryFiles: []string{"src/sds.c", "src/server.c"},
			SubGroups: []SubGroup{
				{Key: "sds", Files: []string{"src/sds.c", "src/sds.h"}},
				{Key: "dict", Files: []string{"src/dict.c", "src/dict.h"}},
			},
		}
		assert.Equal(t, 5, n.ObservedFileCount())
	})

	t.Run("shared C companion headers never cause unrelated modules to merge and impl file anchors key", func(t *testing.T) {
		robj := []SubGroup{{
			Label:          "redisObject 多编码",
			Responsibility: "对象编码与内存管理",
			Files: []string{
				"src/bitroar.h", "src/cluster_asm.h", "src/functions.h",
				"src/object.c", "src/object.h", "src/zmalloc.c", "src/zmalloc.h", "src/zset_btree.h",
			},
			Confidence: ConfidenceVerified,
			Editions:   []string{"ed_1"},
		}}
		aof := []SubGroup{{
			Label:          "AOF 追加与 fsync",
			Responsibility: "管理命令追加缓冲与落盘策略",
			Files: []string{
				"src/aof.c", "src/bio.h", "src/cluster_asm.h",
				"src/functions.h", "src/redis-check-aof.c", "src/zset_btree.h",
			},
			Confidence:  ConfidenceVerified,
			Editions:    []string{"ed_2"},
			Synthesized: true,
		}}

		// Merge via sanitize path (empty keys) so key derivation is also exercised.
		got := MergeSubGroups(MergeSubGroups(nil, robj), aof)
		require.Len(t, got, 2, "AOF and redisObject share 0 .c impl files and must stay distinct")
		keys := []string{got[0].Key, got[1].Key}
		assert.ElementsMatch(t, []string{"object", "aof"}, keys, "subgroup key must anchor on impl file, not alphabetical companion header")
	})

	t.Run("MergeNode backfills legacy single-edition subgroup editions on cross-edition merge", func(t *testing.T) {
		existing := &Node{
			Owner: "redis", Repo: "redis", DirPath: "src",
			Confidence:     ConfidenceVerified,
			DirStructHash:  "h1",
			SourceEditions: []string{"ed_1"},
			SubGroups: []SubGroup{{
				Key: "ae", Label: "旧 ae", Responsibility: "旧描述",
				Files: []string{"src/ae.c", "src/ae.h"}, Confidence: ConfidenceVerified,
			}},
		}
		incoming := Node{
			Owner: "redis", Repo: "redis", DirPath: "src",
			Confidence:     ConfidenceVerified,
			DirStructHash:  "h1",
			SourceEditions: []string{"ed_2"},
			SubGroups: []SubGroup{{
				Key: "ae", Label: "ae 事件循环", Responsibility: "统一封装多路复用后端",
				Files: []string{"src/ae.c", "src/ae.h"}, Confidence: ConfidenceVerified,
				Editions: []string{"ed_2"}, Synthesized: true,
			}},
		}
		got := MergeNode(existing, incoming)
		require.Len(t, got.SubGroups, 1)
		assert.Equal(t, []string{"ed_1", "ed_2"}, got.SubGroups[0].Editions)
		assert.Equal(t, "统一封装多路复用后端", got.SubGroups[0].Responsibility)
	})

	t.Run("same >12 file set entering in reversed order collapses into 1 subgroup", func(t *testing.T) {
		forward := make([]string, 30)
		reversed := make([]string, 30)
		for i := 0; i < 30; i++ {
			forward[i] = fmt.Sprintf("src/mod_%02d.c", i)
			reversed[29-i] = forward[i]
		}
		g1 := []SubGroup{{Key: "core", Label: "核心模块", Responsibility: "核心实现", Files: forward, Confidence: ConfidenceVerified}}
		g2 := []SubGroup{{Key: "core_alt", Label: "核心模块复读", Responsibility: "复读描述", Files: reversed, Confidence: ConfidenceVerified}}

		got := MergeSubGroups(g1, g2)
		require.Len(t, got, 1, "full sorted set intersection must run before storage capping")
	})

	t.Run("case-distinct paths on case-sensitive filesystems stay distinct", func(t *testing.T) {
		g1 := []SubGroup{{Key: "upper", Label: "Upper", Responsibility: "Upper file", Files: []string{"src/Server.go"}, Confidence: ConfidenceVerified}}
		g2 := []SubGroup{{Key: "lower", Label: "Lower", Responsibility: "Lower file", Files: []string{"src/server.go"}, Confidence: ConfidenceVerified}}
		got := MergeSubGroups(g1, g2)
		require.Len(t, got, 2)
	})

	t.Run("accumulates disjoint subgroups across different transcription angles", func(t *testing.T) {
		ed1 := []SubGroup{
			{Key: "sds", Label: "动态字符串", Responsibility: "变长头二进制安全字符串", Files: []string{"src/sds.c", "src/sds.h"}, Confidence: ConfidenceVerified},
			{Key: "ae", Label: "事件循环", Responsibility: "单线程 I/O 多路复用分发", Files: []string{"src/ae.c", "src/ae.h"}, Confidence: ConfidenceVerified},
		}
		ed2 := []SubGroup{
			{Key: "rdb", Label: "持久化快照", Responsibility: "RDB 序列化与 AOF 追加日志", Files: []string{"src/rdb.c", "src/aof.c"}, Confidence: ConfidenceVerified},
		}
		got := MergeSubGroups(ed1, ed2)
		require.Len(t, got, 3)
	})
}

func TestMergeNode_ConfidenceLadderCuratedPreservationAndClamping(t *testing.T) {
	t.Run("drifted L2 plus L1 with new hash converges hash without downgrading L2 text", func(t *testing.T) {
		existing := &Node{
			Owner: "redis", Repo: "redis", DirPath: "src",
			Responsibility: "已实读验证的核心职责",
			Confidence:     ConfidenceVerified,
			DirStructHash:  "h1",
			VerifiedSha:    "sha_l2",
		}
		incoming := Node{
			Owner: "redis", Repo: "redis", DirPath: "src",
			Responsibility: "粗略勘探摘要",
			Confidence:     ConfidenceScout,
			DirStructHash:  "h2",
			VerifiedSha:    "sha_l1_newer",
		}
		got := MergeNode(existing, incoming)
		assert.Equal(t, ConfidenceVerified, got.Confidence)
		assert.Equal(t, "已实读验证的核心职责", got.Responsibility)
		assert.Equal(t, "h2", got.DirStructHash)
		assert.True(t, IsFresh(got, "h2"), "hash must converge in one step")
		assert.Equal(t, "sha_l2", got.VerifiedSha, "lower confidence must not overwrite VerifiedSha")
	})

	t.Run("L3_CURATED oversized content is never truncated by automated merge", func(t *testing.T) {
		longCurated := strings.Repeat("人工精修职责", 25) // 150 runes > 120 automated cap
		manyCaps := make([]string, 15)
		manyFiles := make([]string, 14)
		for i := range manyCaps {
			manyCaps[i] = fmt.Sprintf("cap_%02d", i)
		}
		for i := range manyFiles {
			manyFiles[i] = fmt.Sprintf("src/f_%02d.c", i)
		}
		existing := &Node{
			Owner: "redis", Repo: "redis", DirPath: "src",
			Responsibility: longCurated,
			Capabilities:   manyCaps,
			EntryFiles:     manyFiles,
			Confidence:     ConfidenceCurated,
			DirStructHash:  "h1",
		}
		incoming := Node{
			Owner: "redis", Repo: "redis", DirPath: "src",
			Responsibility: "自动生成不应覆盖",
			Confidence:     ConfidenceVerified,
			DirStructHash:  "h2",
		}
		got := MergeNode(existing, incoming)
		assert.Equal(t, ConfidenceCurated, got.Confidence)
		assert.Equal(t, longCurated, got.Responsibility)
		assert.Len(t, got.Capabilities, 15)
		assert.Len(t, got.EntryFiles, 14)
		assert.Equal(t, "h2", got.DirStructHash)
	})

	t.Run("ClampAutomatedNodes caps both node and subgroup confidence at L2", func(t *testing.T) {
		clamped := ClampAutomatedNodes([]Node{{
			Owner: "o", Repo: "r", DirPath: "src",
			Confidence: ConfidenceCurated,
			SubGroups: []SubGroup{{
				Key: "g1", Label: "L", Files: []string{"src/a.go"}, Confidence: ConfidenceCurated,
			}},
		}})
		require.Len(t, clamped, 1)
		assert.Equal(t, ConfidenceVerified, clamped[0].Confidence)
		assert.Equal(t, ConfidenceVerified, clamped[0].SubGroups[0].Confidence)
	})
}
