package chapter

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildChapterIntentBrief_TableDriven(t *testing.T) {
	files := map[string]string{
		"codex-rs/tui/src/streaming/mod.rs": `pub(crate) struct StreamState {
    /// Keep queue order identical to arrival order so incremental rendering never reorders lines.
    queued_lines: VecDeque<QueuedLine>,
}

/// Drains at most max_lines without blocking the render frame.
pub(crate) fn drain_n(&mut self, max_lines: usize) -> Vec<Line> {
    let end = max_lines.min(self.queued_lines.len());
    self.queued_lines.drain(..end).collect()
}

#[cfg(test)]
mod tests {
    #[test]
    fn drain_n_clamps_to_available_lines() {
        let mut state = StreamState::new();
        let drained = state.drain_n(8);
        assert_eq!(drained.len(), 1);
        assert!(state.is_idle());
    }
}
`,
		"codex-rs/tui/src/streaming/README.md": `# Streaming Buffer

StreamState decouples network token production from frame-rate consumption via drain_n clamping.
`,
	}

	brief := BuildChapterIntentBrief(IntentOptions{
		ChapterFiles: []string{"codex-rs/tui/src/streaming/mod.rs"},
		FocusSymbols: []string{"StreamState", "drain_n"},
		SymbolsByFile: map[string][]cognitive.SymbolEntry{
			"codex-rs/tui/src/streaming/mod.rs": {
				{Name: "StreamState", Kind: "class", StartLine: 1, EndLine: 4},
				{Name: "drain_n", Kind: "function", StartLine: 7, EndLine: 10},
			},
		},
		RepoTreePaths: []string{
			"codex-rs/tui/src/streaming/mod.rs",
			"codex-rs/tui/src/streaming/README.md",
		},
		ReadFile: func(p string) (string, bool) {
			v, ok := files[p]
			return v, ok
		},
	})

	require.Len(t, brief.TestContracts, 1)
	assert.Equal(t, "drain_n_clamps_to_available_lines", brief.TestContracts[0].TestName)
	assert.Contains(t, brief.TestContracts[0].TargetSymbols, "drain_n")
	assert.NotEmpty(t, brief.TestContracts[0].Assertions)

	require.NotEmpty(t, brief.AuthorInvariants)
	assert.Contains(t, brief.AuthorInvariants[0].Comment, "without blocking")

	require.Len(t, brief.RepoDocAnchors, 1)
	assert.Equal(t, "codex-rs/tui/src/streaming/README.md", brief.RepoDocAnchors[0].File)

	formatted := FormatChapterIntentSection(brief)
	assert.Contains(t, formatted, "Behavioral Contracts Verified by Tests")
	assert.Contains(t, formatted, "drain_n_clamps_to_available_lines")
	assert.Contains(t, formatted, "Author-Documented Invariants")
	assert.Contains(t, formatted, "Repository Documentation Context")
}

func TestChapterIntent_UTF8RuneTruncation(t *testing.T) {
	t.Run("clampBriefText cuts CJK and emoji cleanly on rune boundaries", func(t *testing.T) {
		tests := []struct {
			name     string
			in       string
			maxChars int
			want     string
		}{
			{
				name:     "fits within rune budget even when UTF-8 bytes exceed maxChars",
				in:       strings.Repeat("字", 50),
				maxChars: 60,
				want:     strings.Repeat("字", 50),
			},
			{
				name:     "truncates multi-byte CJK string cleanly with ellipsis",
				in:       "核心调度器不变量" + strings.Repeat("测", 10),
				maxChars: 8,
				want:     "核心调度器...",
			},
			{
				name:     "truncates 4-byte emoji cleanly on rune boundary",
				in:       "🚀🔥✅测试输出文本",
				maxChars: 6,
				want:     "🚀🔥✅...",
			},
			{
				name:     "maxChars <= 3 avoids negative slice",
				in:       "你好世界",
				maxChars: 2,
				want:     "你好",
			},
			{
				name:     "zero budget returns empty",
				in:       "你好世界",
				maxChars: 0,
				want:     "",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got := clampBriefText(tt.in, tt.maxChars)
				assert.Equal(t, tt.want, got)
				assert.True(t, utf8.ValidString(got), "clampBriefText must return valid UTF-8")
			})
		}
	})

	t.Run("FormatChapterIntentSection truncates giant CJK briefs on valid UTF-8 rune boundaries", func(t *testing.T) {
		var invariants []AuthorInvariant
		for i := 0; i < 16; i++ {
			invariants = append(invariants, AuthorInvariant{
				Symbol:  fmt.Sprintf("调度核心_%d", i),
				File:    "internal/scheduler/核心引擎.go",
				Line:    i*10 + 1,
				Comment: strings.Repeat("中文状态机不变量校验🚀", 18),
			})
		}
		got := FormatChapterIntentSection(ChapterIntentBrief{AuthorInvariants: invariants})
		assert.NotEmpty(t, got)
		assert.True(t, utf8.ValidString(got), "FormatChapterIntentSection output must be valid UTF-8")
		assert.LessOrEqual(t, utf8.RuneCountInString(got), intentMaxOutputChars)
		assert.True(t, strings.HasSuffix(got, "..."))
	})
}

func TestExtractAssertionLines_GoStdlibAndRetention(t *testing.T) {
	t.Run("extractAssertionLines mines Go stdlib and multi-framework assertions without early drop", func(t *testing.T) {
		tests := []struct {
			name string
			body []string
			want []string
		}{
			{
				name: "Go stdlib t.Error, t.Errorf, t.Fatal, t.Fatalf",
				body: []string{
					`got, err := ParseConfig(raw)`,
					`if err != nil {`,
					`    t.Fatalf("ParseConfig unexpected error: %v", err)`,
					`}`,
					`if got == nil { t.Fatal("config must not be nil") }`,
					`if got.Mode != "strict" {`,
					`    t.Errorf("got mode %q, want strict", got.Mode)`,
					`}`,
					`t.Error("fallback error contract")`,
				},
				want: []string{
					`t.Fatalf("ParseConfig unexpected error: %v", err)`,
					`if got == nil { t.Fatal("config must not be nil") }`,
					`t.Errorf("got mode %q, want strict", got.Mode)`,
					`t.Error("fallback error contract")`,
				},
			},
			{
				name: "retains core Go assertions after require setup checks",
				body: []string{
					`res, err := RunPipeline(ctx, input)`,
					`require.NoError(t, err)`,
					`require.NotNil(t, res)`,
					`assert.Equal(t, "PROCESSED", res.Status)`,
					`if res.Count != 3 {`,
					`    t.Errorf("got count %d, want 3", res.Count)`,
					`}`,
				},
				want: []string{
					`require.NoError(t, err)`,
					`require.NotNil(t, res)`,
					`assert.Equal(t, "PROCESSED", res.Status)`,
					`t.Errorf("got count %d, want 3", res.Count)`,
				},
			},
			{
				name: "ignores commented-out assertions and non-testing Error methods",
				body: []string{
					`// t.Fatal("commented out")`,
					`msg := result.Error()`,
					`await expect(runTask()).rejects.toThrow("failed")`,
				},
				want: []string{
					`await expect(runTask()).rejects.toThrow("failed")`,
				},
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got := extractAssertionLines(tt.body)
				assert.Equal(t, tt.want, got)
			})
		}
	})

	t.Run("BuildChapterIntentBrief extracts Go table-driven test contracts past 80 lines", func(t *testing.T) {
		var testLines []string
		testLines = append(testLines,
			"package engine",
			"",
			`import "testing"`,
			"",
			"func TestValidateTokenBudget(t *testing.T) {",
			"    cases := []struct { name string; budget int; wantErr bool }{",
		)
		for i := 0; i < 85; i++ {
			testLines = append(testLines, fmt.Sprintf(`        {name: "case_%02d", budget: %d, wantErr: false},`, i, i+1))
		}
		testLines = append(testLines,
			"    }",
			"    for _, tc := range cases {",
			"        t.Run(tc.name, func(t *testing.T) {",
			"            err := ValidateTokenBudget(tc.budget)",
			"            if (err != nil) != tc.wantErr {",
			`                t.Fatalf("ValidateTokenBudget(%d) err = %v", tc.budget, err)`,
			"            }",
			"        })",
			"    }",
			"}",
		)

		files := map[string]string{
			"internal/engine/budget.go":      "package engine\n\nfunc ValidateTokenBudget(budget int) error { return nil }\n",
			"internal/engine/budget_test.go": strings.Join(testLines, "\n"),
		}
		brief := BuildChapterIntentBrief(IntentOptions{
			ChapterFiles: []string{"internal/engine/budget.go"},
			FocusSymbols: []string{"ValidateTokenBudget"},
			RepoTreePaths: []string{
				"internal/engine/budget.go",
				"internal/engine/budget_test.go",
			},
			ReadFile: func(p string) (string, bool) {
				v, ok := files[p]
				return v, ok
			},
		})
		require.Len(t, brief.TestContracts, 1)
		assert.Equal(t, "TestValidateTokenBudget", brief.TestContracts[0].TestName)
		assert.Contains(t, brief.TestContracts[0].TargetSymbols, "ValidateTokenBudget")
		require.NotEmpty(t, brief.TestContracts[0].Assertions)
		assert.Contains(t, brief.TestContracts[0].Assertions[0], "t.Fatalf")
	})

	t.Run("root-level Go package mines sibling tests, Go field invariants, and skips unrelated subdirs", func(t *testing.T) {
		files := map[string]string{
			"raft.go": strings.Join([]string{
				"package raft",
				"",
				"type Raft struct {",
				"    // Must never acquire commitLock while holding stateLock to prevent deadlock.",
				"    commitLock int",
				"}",
				"",
				"func (r *Raft) appendEntries() error { return nil }",
			}, "\n"),
			"raft_test.go": strings.Join([]string{
				"package raft",
				"",
				"func TestAppendEntries(t *testing.T) {",
				"    r := &Raft{}",
				"    err := r.appendEntries()",
				"    require.NoError(t, err)",
				"}",
			}, "\n"),
			"subpkg/other_test.go": strings.Join([]string{
				"package subpkg",
				"",
				"func TestUnrelated(t *testing.T) {",
				"    _ = appendEntries()",
				"    require.True(t, true)",
				"}",
			}, "\n"),
		}
		brief := BuildChapterIntentBrief(IntentOptions{
			ChapterFiles: []string{"raft.go"},
			FocusSymbols: []string{"Raft", "appendEntries"},
			SymbolsByFile: map[string][]cognitive.SymbolEntry{
				"raft.go": {
					{Name: "Raft", Kind: "type", StartLine: 3, EndLine: 6},
					{Name: "appendEntries", Kind: "function", StartLine: 8, EndLine: 8},
				},
			},
			RepoTreePaths: []string{"raft.go", "raft_test.go", "subpkg/other_test.go"},
			ReadFile: func(p string) (string, bool) {
				v, ok := files[p]
				return v, ok
			},
		})
		require.Len(t, brief.TestContracts, 1)
		assert.Equal(t, "raft_test.go", brief.TestContracts[0].File)
		assert.Equal(t, "TestAppendEntries", brief.TestContracts[0].TestName)
		require.NotEmpty(t, brief.AuthorInvariants)
		assert.Contains(t, brief.AuthorInvariants[0].Comment, "prevent deadlock")
	})

	t.Run("Python docstrings are extracted as author invariants", func(t *testing.T) {
		files := map[string]string{
			"graph/state.py": strings.Join([]string{
				"class StateGraph:",
				`    """Must freeze all channels before compile to guarantee deterministic replay."""`,
				"    def compile(self):",
				"        return self",
			}, "\n"),
		}
		brief := BuildChapterIntentBrief(IntentOptions{
			ChapterFiles: []string{"graph/state.py"},
			FocusSymbols: []string{"StateGraph"},
			SymbolsByFile: map[string][]cognitive.SymbolEntry{
				"graph/state.py": {
					{Name: "StateGraph", Kind: "class", StartLine: 1, EndLine: 4},
				},
			},
			RepoTreePaths: []string{"graph/state.py"},
			ReadFile: func(p string) (string, bool) {
				v, ok := files[p]
				return v, ok
			},
		})
		require.Len(t, brief.AuthorInvariants, 1)
		assert.Equal(t, "StateGraph", brief.AuthorInvariants[0].Symbol)
		assert.Contains(t, brief.AuthorInvariants[0].Comment, "deterministic replay")
	})

	t.Run("Present-state C block NOTE caveats inside focus functions are extracted as author invariants", func(t *testing.T) {
		files := map[string]string{
			"src/sds.c": strings.Join([]string{
				"sds sdsMakeRoomFor(sds s, size_t addlen) {",
				"    /* Note that returning a new pointer forces callers to reassign s = sdscat(s, ...)",
				"     * which trades caller ergonomics for zero extra pointer indirection. */",
				"    return s;",
				"}",
			}, "\n"),
		}
		brief := BuildChapterIntentBrief(IntentOptions{
			ChapterFiles: []string{"src/sds.c"},
			FocusSymbols: []string{"sdsMakeRoomFor"},
			SymbolsByFile: map[string][]cognitive.SymbolEntry{
				"src/sds.c": {
					{Name: "sdsMakeRoomFor", Kind: "function", StartLine: 1, EndLine: 5},
				},
			},
			RepoTreePaths: []string{"src/sds.c"},
			ReadFile: func(p string) (string, bool) {
				v, ok := files[p]
				return v, ok
			},
		})
		require.Len(t, brief.AuthorInvariants, 1)
		assert.Equal(t, "sdsMakeRoomFor", brief.AuthorInvariants[0].Symbol)
		assert.Contains(t, brief.AuthorInvariants[0].Comment, "zero extra pointer indirection")
	})
}
