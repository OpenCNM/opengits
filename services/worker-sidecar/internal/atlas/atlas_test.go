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
	t.Run("merges differently worded Chinese labels sharing physical files", func(t *testing.T) {
		existing := []SubGroup{
			{
				Key:            "dict",
				Label:          "哈希表与渐进式 Rehash",
				Responsibility: "双哈希表结构与步进式 rehash 分摊扩容延迟",
				Files:          []string{"src/dict.c", "src/dict.h"},
				Confidence:     ConfidenceVerified,
			},
		}
		incoming := []SubGroup{
			{
				Key:            "hashtable",
				Label:          "字典与双表扩容机制",
				Responsibility: "维护键空间哈希表、渐进式迁移与 kvstore 分片索引",
				Files:          []string{"src/dict.c", "src/dict.h", "src/kvstore.c"},
				Confidence:     ConfidenceVerified,
			},
		}
		got := MergeSubGroups(existing, incoming)
		require.Len(t, got, 1)
		assert.ElementsMatch(t, []string{"src/dict.c", "src/dict.h", "src/kvstore.c"}, got[0].Files)
		// Same confidence keeps existing stable description instead of heuristics by length.
		assert.Equal(t, "双哈希表结构与步进式 rehash 分摊扩容延迟", got[0].Responsibility)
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
