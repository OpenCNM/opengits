package pipelineb

import (
	"fmt"
	"testing"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractPromptDomainTokens_TableDriven(t *testing.T) {
	tests := []struct {
		name        string
		prompt      string
		wantContain []string
		wantExclude []string
	}{
		{
			name:        "mixed CJK and English architectural prompt without slashes",
			prompt:      "分析 codex-rs 的核心 AgentLoop 与 Turn/Item 生命周期状态机，以及 Op/Event 如何映射到 TUI 增量渲染",
			wantContain: []string{"codex-rs", "codex", "agentloop", "agent", "loop", "turn", "item", "event", "tui"},
			wantExclude: []string{"the", "and"},
		},
		{
			name:        "empty prompt returns nil",
			prompt:      "   ",
			wantContain: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractPromptDomainTokens(tt.prompt)
			if len(tt.wantContain) == 0 {
				assert.Empty(t, got)
				return
			}
			for _, w := range tt.wantContain {
				assert.Contains(t, got, w)
			}
			for _, ex := range tt.wantExclude {
				assert.NotContains(t, got, ex)
			}
		})
	}
}

func TestScoutRetrievePromptFiles_SurfacesCoreHubsWithoutSlashes(t *testing.T) {
	leaves := make([]FileMap, 0, 40)
	for i := 0; i < 15; i++ {
		leaves = append(leaves, FileMap{
			Path: fmt.Sprintf("ws-rs/tui/src/a_guard_%02d.rs", i),
			LOC:  60,
		})
	}
	leaves = append(leaves,
		FileMap{Path: "ws-rs/tui/Cargo.toml", LOC: 40, IsConfig: true},
		FileMap{Path: "ws-rs/tui/src/lib.rs", LOC: 220},
		FileMap{Path: "ws-rs/tui/src/tui.rs", LOC: 680},
		FileMap{Path: "ws-rs/tui/src/chatwidget.rs", LOC: 2800},
		FileMap{Path: "ws-rs/tui/src/stream_controller.rs", LOC: 900},
		FileMap{Path: "ws-rs/engine/Cargo.toml", LOC: 40, IsConfig: true},
		FileMap{Path: "ws-rs/engine/src/agent_loop.rs", LOC: 1800},
		FileMap{Path: "ws-rs/engine/src/turn_state.rs", LOC: 750},
		FileMap{Path: "ws-rs/engine/src/a_util.rs", LOC: 50},
		FileMap{Path: "docs/install.md", LOC: 200, IsDoc: true},
	)

	prompt := "深入分析 ws-rs 的 AgentLoop 与 Turn 状态机，以及如何驱动 TUI 的 Stream 增量渲染"
	got := ScoutRetrievePromptFiles(prompt, leaves, "", 10)
	require.NotEmpty(t, got)

	paths := make(map[string]bool, len(got))
	for _, f := range got {
		paths[f.Path] = true
	}
	assert.True(t, paths["ws-rs/tui/src/chatwidget.rs"], "matched crate hub chatwidget.rs must be retrieved")
	assert.True(t, paths["ws-rs/tui/src/stream_controller.rs"], "keyword-matched stream_controller.rs must be retrieved")
	assert.True(t, paths["ws-rs/engine/src/agent_loop.rs"], "keyword-matched agent_loop.rs must be retrieved")
	assert.False(t, paths["ws-rs/tui/src/a_guard_00.rs"], "tiny alphabetical guard leaf should not displace core hubs")
}

func TestEvaluateOutlineHubRecall_TableDriven(t *testing.T) {
	allLeaves := []FileMap{
		{Path: "ws/tui/Cargo.toml", LOC: 30, IsConfig: true},
		{Path: "ws/tui/src/a_guard.rs", LOC: 60},
		{Path: "ws/tui/src/a_dirs.rs", LOC: 70},
		{Path: "ws/tui/src/a_flags.rs", LOC: 55},
		{Path: "ws/tui/src/tui.rs", LOC: 700, Hotness: 40},
		{Path: "ws/tui/src/chatwidget.rs", LOC: 2600, Hotness: 80},
		{Path: "ws/tui/src/stream_controller.rs", LOC: 900, Hotness: 50},
		{Path: "ws/small/Cargo.toml", LOC: 20, IsConfig: true},
		{Path: "ws/small/src/one.rs", LOC: 80},
		{Path: "ws/small/src/two.rs", LOC: 90},
	}
	specs := []SubsystemSpec{
		{ID: "sub_tui", Name: "tui", Prefix: "ws/tui", FileCount: 7, EstLOC: 4415},
		{ID: "sub_small", Name: "small", Prefix: "ws/small", FileCount: 3, EstLOC: 190},
	}

	tests := []struct {
		name           string
		chapters       []cognitive.OutlineChapter
		wantNil        bool
		wantMissedSub  string
		wantRecContain string
	}{
		{
			name: "peripheral-only selection in large crate triggers hub recall feedback",
			chapters: []cognitive.OutlineChapter{
				{
					Name: "TUI 渲染",
					Files: []cognitive.ChapterFile{
						{Path: "ws/tui/src/a_guard.rs"},
						{Path: "ws/tui/src/a_dirs.rs"},
					},
				},
			},
			wantNil:        false,
			wantMissedSub:  "tui",
			wantRecContain: "ws/tui/src/chatwidget.rs",
		},
		{
			name: "covering at least one top-3 hub passes recall gate",
			chapters: []cognitive.OutlineChapter{
				{
					Name: "TUI 核心状态机",
					Files: []cognitive.ChapterFile{
						{Path: "ws/tui/src/chatwidget.rs"},
						{Path: "ws/tui/src/a_guard.rs"},
					},
				},
			},
			wantNil: true,
		},
		{
			name: "small subsystem below 5 prod files does not trigger recall gate",
			chapters: []cognitive.OutlineChapter{
				{
					Name: "小模块",
					Files: []cognitive.ChapterFile{
						{Path: "ws/small/src/one.rs"},
					},
				},
			},
			wantNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fb := EvaluateOutlineHubRecall(tt.chapters, allLeaves, specs)
			if tt.wantNil {
				assert.Nil(t, fb)
				return
			}
			require.NotNil(t, fb)
			assert.Contains(t, fb.MissedSubsystems, tt.wantMissedSub)
			assert.Contains(t, fb.Feedback, tt.wantRecContain)
		})
	}
}

func TestScoutRetrievePromptFilesForRepo_RedisFirstPartyAndShortStems(t *testing.T) {
	leaves := []FileMap{
		{Path: "src/sds.c", LOC: 1200, Hotness: 40, Exports: []string{"sdsnewlen", "sdsMakeRoomFor"}},
		{Path: "src/sds.h", LOC: 320, Hotness: 35},
		{Path: "src/dict.c", LOC: 1100, Hotness: 45, Exports: []string{"dictRehash", "dictExpand"}},
		{Path: "src/ae.c", LOC: 520, Hotness: 30, Exports: []string{"aeMain", "aeProcessEvents"}},
		{Path: "src/ae.h", LOC: 140, Hotness: 25},
		{Path: "src/ae_epoll.c", LOC: 160, Hotness: 15},
		{Path: "src/object.c", LOC: 1400, Hotness: 40, Exports: []string{"createObject", "robj"}},
		{Path: "src/object.h", LOC: 180, Hotness: 30, Exports: []string{"redisObject"}},
		{Path: "src/redis-benchmark.c", LOC: 1800, Hotness: 60},
		{Path: "deps/hiredis/hiredis.c", LOC: 1300, Hotness: 90},
		{Path: "deps/hiredis/sds.c", LOC: 1100, Hotness: 85},
	}

	prompt := "以「代码设计美学」为主线精读：重点剖析动态字符串（sds）、渐进式 Rehash 哈希表（dict）、单线程事件循环（ae）与对象编码（robj）。对比常见冗余写法 vs Redis 克制设计。"
	got := ScoutRetrievePromptFilesForRepo(prompt, leaves, "", "redis", 12)
	require.NotEmpty(t, got)

	idxOf := make(map[string]int, len(got))
	for i, f := range got {
		idxOf[f.Path] = i
	}
	assert.Contains(t, idxOf, "src/ae.c", "2-letter exact stem 'ae' must retrieve src/ae.c")
	assert.Contains(t, idxOf, "src/ae_epoll.c", "2-letter exact stem part 'ae' must retrieve src/ae_epoll.c")
	assert.Contains(t, idxOf, "src/sds.c")
	assert.Contains(t, idxOf, "src/dict.c")
	assert.Contains(t, idxOf, "src/object.c")
	if depIdx, hasDep := idxOf["deps/hiredis/sds.c"]; hasDep {
		assert.Less(t, idxOf["src/sds.c"], depIdx, "first-party src/sds.c must outrank vendored deps/hiredis/sds.c")
	}
	assert.NotContains(t, idxOf, "src/redis-benchmark.c", "repo self-name 'Redis' must not pull redis-benchmark.c")
	assert.NotContains(t, idxOf, "deps/hiredis/hiredis.c", "repo self-name 'Redis' must not pull deps/hiredis/hiredis.c")
}

func TestRetrieveByStructuredIntent_AndTopicCoverageGate(t *testing.T) {
	leaves := []FileMap{
		{Path: "src/sds.c", LOC: 1200, Hotness: 40, Exports: []string{"sdsnewlen"}},
		{Path: "src/sds.h", LOC: 320, Hotness: 35},
		{Path: "src/dict.c", LOC: 1100, Hotness: 45, Exports: []string{"dictRehash"}},
		{Path: "src/ae.c", LOC: 520, Hotness: 30, Exports: []string{"aeMain", "aeProcessEvents"}},
		{Path: "src/ae.h", LOC: 140, Hotness: 25},
		{Path: "src/ae_epoll.c", LOC: 160, Hotness: 15},
		{Path: "src/object.c", LOC: 1400, Hotness: 40, Exports: []string{"createObject"}},
		{Path: "src/object.h", LOC: 180, Hotness: 30, Exports: []string{"redisObject"}},
		{Path: "src/redis-cli.c", LOC: 4000, Hotness: 80},
		{Path: "deps/hiredis/sds.c", LOC: 1100, Hotness: 95},
		{Path: "deps/hiredis/hiredis.c", LOC: 1300, Hotness: 95},
	}
	samplerRes := &OutlineSamplerResult{
		IncludeTopics: []SamplerTopicQuery{
			{Topic: "动态字符串 sds", FileHints: []string{"sds.c", "sds.h"}, SymbolHints: []string{"sdsnewlen"}},
			{Topic: "渐进式 Rehash dict", FileHints: []string{"dict.c", "dict.h"}, SymbolHints: []string{"dictRehash"}},
			{Topic: "单线程事件循环 ae", FileHints: []string{"ae.c", "ae.h", "ae_epoll.c"}, SymbolHints: []string{"aeMain"}},
			{Topic: "对象编码 robj", FileHints: []string{"object.c", "object.h"}, SymbolHints: []string{"redisObject"}},
		},
		ExcludeHints: []string{"cli", "benchmark", "deps"},
	}

	files, topics := RetrieveByStructuredIntent(samplerRes, leaves, "", 24)
	require.Len(t, topics, 4)
	require.NotEmpty(t, files)

	for _, f := range files {
		assert.NotEqual(t, "src/redis-cli.c", f.Path, "excluded CLI file must be filtered")
		assert.NotEqual(t, "deps/hiredis/sds.c", f.Path, "excluded vendored deps must be filtered")
		assert.NotEqual(t, "deps/hiredis/hiredis.c", f.Path)
	}
	assert.Equal(t, "src/sds.c", topics[0].Files[0])
	assert.Equal(t, "src/dict.c", topics[1].Files[0])
	assert.Equal(t, "src/ae.c", topics[2].Files[0])
	assert.Contains(t, topics[3].Files, "src/object.c")
	assert.Contains(t, topics[3].Files, "src/object.h")

	root := BuildRepoTree(leaves, "redis")
	planMissingAE := []PlanChapter{
		{Name: "Ch1 sds", Summary: "sds", FocusFiles: []string{"src/sds.c", "src/sds.h"}},
		{Name: "Ch2 dict", Summary: "dict", FocusFiles: []string{"src/dict.c"}},
		{Name: "Ch3 robj", Summary: "robj", FocusFiles: []string{"src/object.c", "src/object.h"}},
		{Name: "Ch4 hiredis", Summary: "hiredis", FocusFiles: []string{"deps/hiredis/hiredis.c"}},
	}
	missing := findUncoveredIntentTopics(planMissingAE, root, topics)
	require.Len(t, missing, 1)
	assert.Equal(t, "单线程事件循环 ae", missing[0].Topic)
	assert.Contains(t, missing[0].Files, "src/ae.c")

	fb := planFeedbackTextWithTopics(planMissingAE, root, true, topics)
	assert.Contains(t, fb, "单线程事件循环 ae")
	assert.Contains(t, fb, "src/ae.c")

	planComplete := append(planMissingAE[:3], PlanChapter{Name: "Ch4 ae", Summary: "ae", FocusFiles: []string{"src/ae.c", "src/ae.h"}})
	assert.Empty(t, findUncoveredIntentTopics(planComplete, root, topics))
}

func TestTypesAndFileDocRetrieval(t *testing.T) {
	t.Run("Types and FileDoc match robj alias without filename mention and stay O(1) bounded on large tree", func(t *testing.T) {
		leaves := []FileMap{
			{Path: "src/object.c", LOC: 1200, Types: []string{"robj", "redisObject"}, FileDoc: "Redis Object implementation.", Hotness: 40},
			{Path: "src/server.h", LOC: 2500, Types: []string{"redisObject", "redisServer"}, FileDoc: "Core server state and object definitions.", Hotness: 95},
			{Path: "src/kvstore.c", LOC: 900, Types: []string{"kvstore"}, FileDoc: "Sharded dictionary store.", Hotness: 30},
		}
		for i := 0; i < 3000; i++ {
			leaves = append(leaves, FileMap{
				Path: fmt.Sprintf("packages/pkg%02d/mod_%04d.c", i%30, i),
				LOC:  100,
			})
		}
		samplerRes := &OutlineSamplerResult{
			IncludeTopics: []SamplerTopicQuery{
				{Topic: "对象编码 robj", SymbolHints: []string{"robj", "redisObject"}},
			},
		}
		files, topics := RetrieveByStructuredIntent(samplerRes, leaves, "", 20)
		require.Len(t, topics, 1)
		assert.LessOrEqual(t, len(files), 20, "retrieval must stay strictly O(1) bounded on giant repos")
		assert.Contains(t, topics[0].Files, "src/object.c")
		assert.Contains(t, topics[0].Files, "src/server.h")

		// Verify TreeMapCache v5 round-trips FileDoc and Types cleanly.
		root := BuildRepoTree(leaves[:3], "redis")
		cache := NewTreeMapCache("sha-v4-test", &RepoMap{RepoName: "redis", Tree: root, Files: leaves[:3]}, TreeMapSourceArchive)
		dir := t.TempDir()
		_, err := SaveTreeMap(dir, "redis", "redis", "sha-v4-test", cache)
		require.NoError(t, err)
		loaded, err := LoadTreeMap(dir, "redis", "redis", "sha-v4-test")
		require.NoError(t, err)
		require.Equal(t, TreeMapCacheVersion, loaded.Version)
		rebuilt := loaded.ToRepoMap("redis")
		require.NotNil(t, rebuilt)
		var objFile *FileMap
		for i := range rebuilt.Files {
			if rebuilt.Files[i].Path == "src/object.c" {
				objFile = &rebuilt.Files[i]
				break
			}
		}
		require.NotNil(t, objFile)
		assert.Equal(t, "Redis Object implementation.", objFile.FileDoc)
		assert.Contains(t, objFile.Types, "robj")
	})
}

func TestTokenSymbolScore(t *testing.T) {
	tests := []struct {
		name   string
		tok    string
		types  []string
		syms   []string
		doc    string
		wantSC int
	}{
		{
			name: "exact type declaration", tok: "cluster", types: []string{"redisServer", "Cluster"}, wantSC: exactTypeMatchScore,
		},
		{
			name: "exact exported symbol", tok: "clusterinit", syms: []string{"clusterInit", "clusterFree"}, wantSC: exactSymbolMatchScore,
		},
		{
			name: "an exact symbol outranks a type whose name contains the token",
			tok:  "cluster", types: []string{"clusterHelper"}, syms: []string{"cluster"}, wantSC: exactSymbolMatchScore,
		},
		{
			name: "type name containing the token", tok: "cluster", types: []string{"clusterHelper"}, wantSC: typeSubstringScore,
		},
		{
			name: "symbol name containing the token", tok: "cluster", syms: []string{"clusterStart"}, wantSC: symbolSubstringScore,
		},
		{
			name: "file doc containing the token", tok: "cluster", doc: "Cluster-aware request routing.", wantSC: fileDocSubstringScore,
		},
		{
			name: "short token without an exact declaration", tok: "ae", types: []string{"aeEventLoop"}, syms: []string{"aeMain"}, doc: "event loop", wantSC: 0,
		},
		{
			name: "no evidence", tok: "cluster", types: []string{"dict"}, syms: []string{"dictAdd"}, doc: "dictionary", wantSC: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tokenSymbolScore(tt.tok, tt.types, tt.syms, tt.doc)
			assert.Equal(t, tt.wantSC, got)
		})
	}
}

func TestScoreFileAgainstTopicQuery_ExactDeclarationNotMaskedByEarlierSubstring(t *testing.T) {
	tq := SamplerTopicQuery{Topic: "cluster", SymbolHints: []string{"cluster"}}
	tests := []struct {
		name     string
		file     FileMap
		wantMore FileMap
	}{
		{
			name:     "exact type after substring type outranks substring-only type",
			file:     FileMap{Path: "src/exact_type.c", Types: []string{"clusterHelper", "cluster"}},
			wantMore: FileMap{Path: "src/sub_type.c", Types: []string{"clusterHelper"}},
		},
		{
			name:     "exact symbol outranks earlier substring type on the same file",
			file:     FileMap{Path: "src/exact_sym.c", Types: []string{"clusterHelper"}, Exports: []string{"cluster"}},
			wantMore: FileMap{Path: "src/sub_type.c", Types: []string{"clusterHelper"}},
		},
		{
			name:     "exact symbol after substring symbol outranks substring-only symbol",
			file:     FileMap{Path: "src/exact_sym2.c", Exports: []string{"clusterStart", "cluster"}},
			wantMore: FileMap{Path: "src/sub_sym.c", Exports: []string{"clusterStart"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hi, _, _ := scoreFileAgainstTopicQuery(tt.file, tq)
			lo, _, _ := scoreFileAgainstTopicQuery(tt.wantMore, tq)
			assert.Greater(t, hi, lo)
		})
	}
}

// A file that declares exactly the requested symbol must outrank one whose type merely contains the name.
func TestScoutRetrievePromptFilesForRepo_ExactDeclarationOutranksContainingName(t *testing.T) {
	leaves := []FileMap{
		{Path: "src/misc.c", LOC: 1000, Types: []string{"clusterHelper"}},
		{Path: "src/nodes.c", LOC: 1000, Exports: []string{"cluster"}},
		{Path: "src/both.c", LOC: 1000, Types: []string{"clusterHelper"}, Exports: []string{"cluster"}},
	}

	got := ScoutRetrievePromptFilesForRepo("cluster", leaves, "", "demo", 10)

	paths := make([]string, 0, len(got))
	for _, f := range got {
		paths = append(paths, f.Path)
	}
	assert.Equal(t, []string{"src/both.c", "src/nodes.c", "src/misc.c"}, paths)
}

func TestAttachCompanions_ThematicConjugatePairingAndInboundExclusion(t *testing.T) {
	files := []FileMap{
		{Path: "src/sds.c", LOC: 1200, Imports: []string{`"sds.h"`, `"zmalloc.h"`}, Hotness: 90},
		{Path: "src/sds.h", LOC: 280, Types: []string{"sds", "sdshdr8"}, Hotness: 95},
		{Path: "src/ae.c", LOC: 600, Imports: []string{`"ae.h"`, `"ae_epoll.c"`}, Hotness: 85},
		{Path: "src/ae.h", LOC: 140, Types: []string{"aeEventLoop"}, Hotness: 80},
		{Path: "src/ae_epoll.c", LOC: 150, Hotness: 30},
		{Path: "src/redis-cli.c", LOC: 4500, Imports: []string{`"sds.h"`}, Hotness: 70},
		{Path: "src/cluster.c", LOC: 5000, Imports: []string{`"server.h"`}, Hotness: 70},
		{Path: "src/server.h", LOC: 3000, Hotness: 100},
		{Path: "deps/hiredis/adapters/ae.h", LOC: 180, Hotness: 40},
		{Path: "deps/hiredis/async.c", LOC: 900, Hotness: 60},
	}
	m := &RepoMap{
		RepoName:     "redis",
		Files:        files,
		ExcludeHints: []string{"cli", "cluster", "deps"},
		CallEdges: []ASTCallEdge{
			// Inbound callers that MUST NOT pollute thematic chapters:
			{Caller: "src/redis-cli.c", Callee: "src/sds.c", Symbol: "sdsnew"},
			{Caller: "src/cluster.c", Callee: "src/server.h", Symbol: "server"},
			{Caller: "deps/hiredis/async.c", Callee: "src/ae.c", Symbol: "aeCreateFileEvent"},
		},
	}
	root := BuildRepoTree(files, "redis")
	subsystems := []SubsystemSpec{{Name: "src", Prefix: "src"}}
	chapters := []cognitive.OutlineChapter{
		{Name: "Ch1 sds", Files: []cognitive.ChapterFile{{Path: "src/sds.c"}}},
		{Name: "Ch2 ae", Files: []cognitive.ChapterFile{{Path: "src/ae.c"}}},
		{Name: "Ch3 server", Files: []cognitive.ChapterFile{{Path: "src/server.h"}}},
	}

	AttachSubtreeCompanionsWithMap(chapters, root, m, subsystems, true)

	assert.Contains(t, chapters[0].Files[0].CompanionFiles, "src/sds.h", "sds.c must conjugate-pair src/sds.h")
	assert.NotContains(t, chapters[0].Files[0].CompanionFiles, "src/redis-cli.c", "inbound CLI caller must not pollute sds chapter")

	assert.Contains(t, chapters[1].Files[0].CompanionFiles, "src/ae.h", "ae.c must conjugate-pair src/ae.h")
	assert.Contains(t, chapters[1].Files[0].CompanionFiles, "src/ae_epoll.c", "ae.c #include ae_epoll.c must attach outbound impl")
	assert.NotContains(t, chapters[1].Files[0].CompanionFiles, "deps/hiredis/adapters/ae.h")
	assert.NotContains(t, chapters[1].Files[0].CompanionFiles, "deps/hiredis/async.c")

	assert.NotContains(t, chapters[2].Files[0].CompanionFiles, "src/cluster.c", "excluded inbound cluster.c must not pollute server.h")
}

func TestVendoredShadowSuppressionAndSystemHeaderIsolation(t *testing.T) {
	t.Run("RetrieveByStructuredIntent drops unrequested deps/hiredis shadow files once first-party src matches", func(t *testing.T) {
		leaves := []FileMap{
			{Path: "src/sds.c", LOC: 1300, Hotness: 90, Exports: []string{"sdsnewlen"}},
			{Path: "src/sds.h", LOC: 300, Hotness: 95, Types: []string{"sds", "sdshdr8"}},
			{Path: "src/ae.c", LOC: 650, Hotness: 85, Exports: []string{"aeMain"}},
			{Path: "src/ae.h", LOC: 150, Hotness: 80, Types: []string{"aeEventLoop"}},
			{Path: "deps/hiredis/sds.c", LOC: 1100, Hotness: 95},
			{Path: "deps/hiredis/sds.h", LOC: 260, Hotness: 95},
			{Path: "deps/hiredis/adapters/ae.h", LOC: 180, Hotness: 40},
		}
		// Even WITHOUT ExcludeHints mentioning "deps", unrequested vendored shadows must not pad topicFiles.
		samplerRes := &OutlineSamplerResult{
			IncludeTopics: []SamplerTopicQuery{
				{Topic: "动态字符串 sds", FileHints: []string{"sds.c", "sds.h"}},
				{Topic: "单线程事件循环 ae", FileHints: []string{"ae.c", "ae.h"}},
			},
		}
		files, topics := RetrieveByStructuredIntent(samplerRes, leaves, "", 24)
		require.Len(t, topics, 2)
		for _, f := range files {
			assert.False(t, isVendoredPath(f.Path), "unrequested vendored shadow %s must be dropped when first-party matched", f.Path)
		}
		assert.Equal(t, []string{"src/sds.c", "src/sds.h"}, topics[0].Files)
		assert.Equal(t, []string{"src/ae.c", "src/ae.h"}, topics[1].Files)

		// When the user explicitly requests hiredis, vendored files remain allowed.
		explicitRes := &OutlineSamplerResult{
			IncludeTopics: []SamplerTopicQuery{
				{Topic: "hiredis 适配器", FileHints: []string{"deps/hiredis/adapters/ae.h"}},
			},
		}
		expFiles, expTopics := RetrieveByStructuredIntent(explicitRes, leaves, "", 24)
		require.Len(t, expTopics, 1)
		require.NotEmpty(t, expFiles)
		assert.Contains(t, expTopics[0].Files, "deps/hiredis/adapters/ae.h")
	})

	t.Run("system assert.h never matches deps/jemalloc shim and ae_epoll.c outranks generic config.h", func(t *testing.T) {
		files := []FileMap{
			{Path: "deps/hiredis/sds.c", LOC: 1100, Imports: []string{"assert.h", "sds.h"}, Hotness: 60},
			{Path: "deps/hiredis/sds.h", LOC: 260, Hotness: 60},
			{Path: "deps/jemalloc/include/jemalloc/internal/assert.h", LOC: 200, Hotness: 10},
			{Path: "src/ae.c", LOC: 650, Imports: []string{`"ae.h"`, `"config.h"`, `"zmalloc.h"`, `"ae_epoll.c"`, `"ae_kqueue.c"`, `"ae_evport.c"`}, Hotness: 85},
			{Path: "src/ae.h", LOC: 150, Hotness: 80},
			{Path: "src/config.h", LOC: 400, Hotness: 99},
			{Path: "src/zmalloc.h", LOC: 350, Hotness: 99},
			{Path: "src/ae_epoll.c", LOC: 140, Hotness: 20},
			{Path: "src/ae_kqueue.c", LOC: 150, Hotness: 20},
			{Path: "src/ae_evport.c", LOC: 160, Hotness: 20},
		}
		m := &RepoMap{RepoName: "redis", Files: files}
		root := BuildRepoTree(files, "redis")
		subsystems := []SubsystemSpec{
			{Name: "src", Prefix: "src"},
			{Name: "deps", Prefix: "deps"},
		}
		chapters := []cognitive.OutlineChapter{
			{Name: "Ch1 hiredis", Files: []cognitive.ChapterFile{{Path: "deps/hiredis/sds.c"}}},
			{Name: "Ch2 ae", Files: []cognitive.ChapterFile{{Path: "src/ae.c"}}},
		}
		AttachSubtreeCompanionsWithMap(chapters, root, m, subsystems, true)

		assert.Contains(t, chapters[0].Files[0].CompanionFiles, "deps/hiredis/sds.h")
		assert.NotContains(t, chapters[0].Files[0].CompanionFiles, "deps/jemalloc/include/jemalloc/internal/assert.h",
			"bare system header assert.h must never cross-attach an unrelated vendored jemalloc shim")

		aeComps := chapters[1].Files[0].CompanionFiles
		assert.Contains(t, aeComps, "src/ae.h")
		assert.Contains(t, aeComps, "src/ae_epoll.c", "same-dir stem-prefix backend ae_epoll.c must outrank generic config.h/zmalloc.h")
		assert.Contains(t, aeComps, "src/ae_kqueue.c")
		assert.Contains(t, aeComps, "src/ae_evport.c")
	})
}
