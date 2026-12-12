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
