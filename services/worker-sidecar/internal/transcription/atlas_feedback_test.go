package transcription

import (
	"testing"

	"github.com/opengits/worker-sidecar/internal/atlas"
	"github.com/opengits/worker-sidecar/internal/cluster"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildAtlasNodesFromEdition(t *testing.T) {
	t.Run("uses ModuleSnapshot.Summary directly, avoids templates on flat src, cleans Arabic and Chinese chapter titles", func(t *testing.T) {
		docs := []BookAuditDoc{
			{
				Path:    "chapters/02.mdx",
				Title:   "第 2 章：少即是多：sds 的分级头部与零浪费字符串",
				Content: "## `sds` 分级头部结构\n\n开篇铺垫文案不应覆盖 ModuleSnapshot.Summary。",
			},
			{
				Path:    "chapters/03.mdx",
				Title:   "第三章：慢工出细活：dict 渐进式 Rehash 的分摊智慧",
				Content: "## `dictRehash` 步进迁移\n\n更多正文段落。",
			},
			{
				Path:    "chapters/04.mdx",
				Title:   "第 4 章：向量集合模块 HNSW 检索架构",
				Content: "## `hnsw` 图索引\n\n正文段落。",
			},
		}
		snaps := map[string]*cluster.ModuleSnapshot{
			"chapters/02.mdx": {
				Title:   docs[0].Title,
				Summary: "动态字符串 sds 的分级头布局与二进制安全实现",
				Files:   []string{"src/sds.c", "src/sds.h", "src/sds_test.c"},
			},
			"chapters/03.mdx": {
				Title:   docs[1].Title,
				Summary: "双哈希表结构与 rehashidx 游标的渐进式迁移机制",
				Files:   []string{"src/dict.c", "src/dict.h", "src/kvstore.c"},
			},
			"chapters/04.mdx": {
				Title:   docs[2].Title,
				Summary: "基于 HNSW 图索引与量化的向量集合扩展模块",
				Files:   []string{"modules/vector-sets/vset.c", "modules/vector-sets/hnsw.c"},
			},
		}
		dirHashes := map[string]string{
			"src":                 "hash_src_v1",
			"modules/vector-sets": "hash_vset_v1",
		}

		nodes := BuildAtlasNodesFromEdition("Redis", "Redis", "3265c9f5", "ed_1d058268", docs, snaps, dirHashes, nil)
		require.Len(t, nodes, 2)

		byPath := map[string]atlas.Node{}
		for _, n := range nodes {
			byPath[n.DirPath] = n
		}

		srcNode := byPath["src"]
		assert.Equal(t, "redis", srcNode.Owner)
		assert.Equal(t, "redis", srcNode.Repo)
		assert.Equal(t, atlas.ConfidenceVerified, srcNode.Confidence)
		assert.Empty(t, srcNode.Responsibility, "flat multi-chapter src/ must NOT fabricate a template sentence")
		assert.NotContains(t, srcNode.EntryFiles, "src/sds_test.c", "test files must be excluded")
		assert.Contains(t, srcNode.Capabilities, "dictRehash")
		assert.NotContains(t, srcNode.Capabilities, "kvstore", "raw filename stems must not pollute capabilities")
		require.Len(t, srcNode.SubGroups, 2)

		labels := []string{srcNode.SubGroups[0].Label, srcNode.SubGroups[1].Label}
		assert.ElementsMatch(t, []string{
			"sds 的分级头部与零浪费字符串",
			"dict 渐进式 Rehash 的分摊智慧",
		}, labels, "both Arabic and Chinese chapter prefixes must be stripped")

		vsetNode := byPath["modules/vector-sets"]
		assert.Equal(t, atlas.ConfidenceVerified, vsetNode.Confidence)
		assert.Equal(t, "基于 HNSW 图索引与量化的向量集合扩展模块", vsetNode.Responsibility)
		assert.Equal(t, "hash_vset_v1", vsetNode.DirStructHash)
		assert.Equal(t, []string{"ed_1d058268"}, vsetNode.SourceEditions)
	})

	t.Run("prefers objective book_final_audit atlasInsights and AST-resolved fence symbols over fallback snapshot wording", func(t *testing.T) {
		docs := []BookAuditDoc{
			{
				Path:  "chapters/02.mdx",
				Title: "第 2 章：少即是多：sds 的美学",
				Content: "## 结构\n\n```c // src/sds.c#sdsnewlen\nsds sdsnewlen(const void *init, size_t initlen) { return NULL; }\n```\n",
			},
			{
				Path:    "chapters/03.mdx",
				Title:   "第 3 章：渐进式 Rehash 哲学",
				Content: "```c // src/dict.c#dictRehash\nint dictRehash(dict *d, int n) { return 0; }\n```\n",
			},
		}
		snaps := map[string]*cluster.ModuleSnapshot{
			"chapters/02.mdx": {Summary: "精读 sds 对比冗余写法的教学腔", Files: []string{"src/sds.c", "src/sds.h"}},
			"chapters/03.mdx": {Summary: "剖析 dict 双表迁移哲学", Files: []string{"src/dict.c", "src/dict.h"}},
		}
		insights := map[string]atlasChapterInsight{
			"chapters/02.mdx": {
				ChapterPath:    "chapters/02.mdx",
				Label:          "动态字符串 (SDS)",
				Responsibility: "提供二进制安全、分级头部与预分配内存的动态字符串实现",
			},
		}
		nodes := BuildAtlasNodesFromEdition("redis", "redis", "sha2", "ed_2", docs, snaps, map[string]string{"src": "h_src"}, insights)
		require.Len(t, nodes, 1)
		src := nodes[0]
		assert.Contains(t, src.Capabilities, "sdsnewlen", "AST-resolved fence anchor symbol must enter capabilities")
		assert.Contains(t, src.Capabilities, "dictRehash")

		byKey := map[string]atlas.SubGroup{}
		for _, sg := range src.SubGroups {
			byKey[sg.Key] = sg
		}
		assert.Equal(t, "动态字符串 (SDS)", byKey["sds"].Label)
		assert.Equal(t, "提供二进制安全、分级头部与预分配内存的动态字符串实现", byKey["sds"].Responsibility)
		assert.True(t, byKey["sds"].Synthesized)
		assert.Equal(t, []string{"ed_2"}, byKey["sds"].Editions)
		// Chapters without an insight cleanly fall back to ModuleSnapshot.Summary.
		assert.Equal(t, "剖析 dict 双表迁移哲学", byKey["dict"].Responsibility)
		assert.False(t, byKey["dict"].Synthesized)
		assert.Equal(t, []string{"ed_2"}, byKey["dict"].Editions)
	})

	t.Run("skips web-docs pseudo repositories", func(t *testing.T) {
		nodes := BuildAtlasNodesFromEdition(
			"web-docs", "nextjs", "sha1", "ed1",
			[]BookAuditDoc{{Path: "01.mdx", Title: "Intro", Content: "Body"}},
			map[string]*cluster.ModuleSnapshot{"01.mdx": {Summary: "S", Files: []string{"docs/a.md"}}},
			nil,
			nil,
		)
		assert.Empty(t, nodes)
	})
}
