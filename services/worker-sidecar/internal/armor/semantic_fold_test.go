package armor

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSliceCodeSemanticProjection_TableDriven(t *testing.T) {
	t.Run("giant rust function folds long signature and projects deep control-flow spine", func(t *testing.T) {
		var lines []string
		lines = append(lines, "async fn run_ratatui_app(")
		for i := 1; i <= 20; i++ {
			lines = append(lines, fmt.Sprintf("    param_%02d: String,", i))
		}
		lines = append(lines, ") -> Result<AppExitInfo> {")
		// 30 lines of early defensive preamble
		for i := 1; i <= 25; i++ {
			lines = append(lines, fmt.Sprintf("    let setup_%02d = load_setting(%d);", i, i))
		}
		lines = append(lines,
			"    if !check_ready() {",
			"        return Err(not_ready());",
			"    }",
			"    loop {",
			"        let ev = rx_event.recv().await;",
			"        dispatch_frame(&mut tui, ev);",
			"        if ev.is_exit() {",
			"            break;",
			"        }",
			"    }",
			"    Ok(AppExitInfo::normal())",
			"}",
		)
		src := strings.Join(lines, "\n")

		proj := SliceCodeSemanticProjection(
			src,
			"run_ratatui_app",
			"rust",
			AspectCore,
			1220,
			1220+len(lines)-1,
			30,
			map[string]bool{"dispatch_frame": true, "rx_event": true},
		)

		assert.Contains(t, proj, "signature lines omitted")
		assert.Contains(t, proj, "loop {")
		assert.Contains(t, proj, "dispatch_frame(&mut tui, ev);")
		assert.Contains(t, proj, "lines omitted")
		assert.True(t, strings.HasSuffix(proj, "}"))
		assert.LessOrEqual(t, len(strings.Split(proj, "\n")), 34)
	})

	t.Run("large struct retains focus-referenced and documented fields while folding unrelated ones", func(t *testing.T) {
		var lines []string
		lines = append(lines, "pub(crate) struct Session {")
		lines = append(lines, "    pub(crate) thread_id: ThreadId,")
		for i := 1; i <= 35; i++ {
			lines = append(lines, fmt.Sprintf("    pub(super) auxiliary_field_%02d: Option<String>,", i))
		}
		lines = append(lines,
			"    /// Keep this separate from state so storage I/O never blocks runtime state access.",
			"    pub(super) thread_settings_persistence: Arc<Semaphore>,",
			"    pub(crate) input_queue: InputQueue,",
			"    pub(crate) active_turn: Mutex<Option<ActiveTurn>>,",
			"}",
		)
		src := strings.Join(lines, "\n")

		proj := SliceCodeSemanticProjection(
			src,
			"Session",
			"rust",
			AspectCore,
			77,
			77+len(lines)-1,
			20,
			map[string]bool{"InputQueue": true, "ActiveTurn": true, "thread_settings_persistence": true},
		)

		assert.Contains(t, proj, "pub(crate) thread_id: ThreadId,")
		assert.Contains(t, proj, "Keep this separate from state")
		assert.Contains(t, proj, "thread_settings_persistence: Arc<Semaphore>,")
		assert.Contains(t, proj, "input_queue: InputQueue,")
		assert.Contains(t, proj, "active_turn: Mutex<Option<ActiveTurn>>,")
		assert.Contains(t, proj, "other fields omitted")
		assert.True(t, strings.HasSuffix(proj, "}"))
	})

	t.Run("deduplicates identical hydrated code slots within the same chapter", func(t *testing.T) {
		mdx := strings.Join([]string{
			"## Part 1",
			"```rust // [File 1#run_turn:core]",
			"<!-- CODE_SLOT -->",
			"```",
			"## Part 2",
			"```rust // [File 1#run_turn:core]",
			"<!-- CODE_SLOT -->",
			"```",
		}, "\n")
		files := []ArmorFileRef{{Path: "core/src/turn.rs"}}
		resolver := func(_ int, _ string, _ string, _, _ int) (string, int, int, bool) {
			return "pub fn run_turn() {\n    execute();\n}", 228, 230, true
		}

		out := HydrateCodeSlotsAndSnapWithOptions(mdx, files, resolver, HydrateOptions{
			FocusSymbols:     map[string]bool{"execute": true},
			DeduplicateSpans: true,
		})

		require.Equal(t, 1, strings.Count(out, "pub fn run_turn()"))
		assert.Contains(t, out, "## Part 2")
	})
}

func TestSemanticFold_PreservesErrorAndInvariantGuards(t *testing.T) {
	buildFunc := func(t *testing.T, header, guard, bodyTail string, preambleCount int) (string, int) {
		t.Helper()
		lines := []string{header, guard}
		for i := 1; i <= preambleCount; i++ {
			lines = append(lines, fmt.Sprintf("    setupStep%02d();", i))
		}
		lines = append(lines, bodyTail, "}")
		return strings.Join(lines, "\n"), len(lines)
	}

	tests := []struct {
		name         string
		lang         string
		symName      string
		header       string
		guard        string
		bodyTail     string
		preambleRows int
		maxLines     int
		focus        map[string]bool
		wantContain  []string
	}{
		{
			name:    "Rust early Err guard preserved alongside deep loop",
			lang:    "rust",
			symName: "dispatch_turn",
			header:  "pub fn dispatch_turn(state: &State, req: Request) -> Result<Response> {",
			guard: strings.Join([]string{
				"    if !state.is_initialized() {",
				"        return Err(TurnError::NotInitialized);",
				"    }",
			}, "\n"),
			bodyTail: strings.Join([]string{
				"    loop {",
				"        let ev = next_event();",
				"        apply_transition(ev);",
				"        if ev.done() {",
				"            break;",
				"        }",
				"    }",
				"    Ok(Response::ok())",
			}, "\n"),
			preambleRows: 25,
			maxLines:     26,
			focus:        map[string]bool{"apply_transition": true},
			wantContain:  []string{"return Err(TurnError::NotInitialized);", "apply_transition(ev);", "lines omitted"},
		},
		{
			name:    "Go early nil-err guard preserved alongside deep for loop",
			lang:    "go",
			symName: "ExecuteJob",
			header:  "func ExecuteJob(ctx context.Context, job *Job) (*Result, error) {",
			guard: strings.Join([]string{
				"    if job == nil || job.ID == \"\" {",
				"        return nil, errInvalidJob",
				"    }",
			}, "\n"),
			bodyTail: strings.Join([]string{
				"    for _, step := range job.Steps {",
				"        runStep(ctx, step)",
				"    }",
				"    return &Result{}, nil",
			}, "\n"),
			preambleRows: 25,
			maxLines:     26,
			focus:        map[string]bool{"runStep": true},
			wantContain:  []string{"return nil, errInvalidJob", "runStep(ctx, step)"},
		},
		{
			name:    "TypeScript throw and return false guards preserved",
			lang:    "typescript",
			symName: "verifySession",
			header:  "export function verifySession(token: string, strict: boolean): boolean {",
			guard: strings.Join([]string{
				"    if (!token) {",
				"        throw new Error('missing token');",
				"    }",
				"    if (strict && isExpired(token)) {",
				"        return false;",
				"    }",
			}, "\n"),
			bodyTail: strings.Join([]string{
				"    for (const claim of parseClaims(token)) {",
				"        validateClaim(claim);",
				"    }",
				"    return true;",
			}, "\n"),
			preambleRows: 24,
			maxLines:     28,
			focus:        map[string]bool{"validateClaim": true},
			wantContain:  []string{"throw new Error('missing token');", "return false;", "validateClaim(claim);"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src, totalLines := buildFunc(t, tt.header, tt.guard, tt.bodyTail, tt.preambleRows)
			proj := SliceCodeSemanticProjection(
				src,
				tt.symName,
				tt.lang,
				AspectCore,
				1,
				totalLines,
				tt.maxLines,
				tt.focus,
			)
			for _, want := range tt.wantContain {
				assert.Contains(t, proj, want)
			}
		})
	}
}

func TestBlocksFromASTOutline_DisjointLinePartitionInvariant(t *testing.T) {
	lines := []string{
		"class TranslationsAr extends Translations {",
		"  /// Doc comment",
		"  @override",
		"  final Meta meta;",
		"  late final TranslationsAr _root = this; // ignore: unused_field",
		"  @override",
		"  String get appName => 'LocalSend';",
		"  @override",
		"  late final Section general = Section._(_root);",
		"}",
	}
	outline := &ASTSymbolOutline{
		IsTypeContainer: true,
		BodyStartLine:   1,
		BodyEndLine:     len(lines),
		Children: []ASTOutlineNode{
			{StartLine: 2, EndLine: 2, IsComment: true},
			{StartLine: 3, EndLine: 3, IsAttr: true},
			{StartLine: 4, EndLine: 4},
			{StartLine: 5, EndLine: 5},
			{StartLine: 5, EndLine: 5, IsComment: true}, // trailing inline comment on same line
			{StartLine: 6, EndLine: 6, IsAttr: true},
			{StartLine: 7, EndLine: 7},
			{StartLine: 7, EndLine: 7}, // overlapping sibling AST node on same line
			{StartLine: 8, EndLine: 8, IsAttr: true},
			{StartLine: 9, EndLine: 9},
		},
	}

	blocks, headerEnd, closeIdx, ok := blocksFromASTOutline(lines, outline)
	require.True(t, ok)
	assert.Equal(t, 0, headerEnd)
	assert.Equal(t, len(lines)-1, closeIdx)
	require.Len(t, blocks, 4)

	for i := 1; i < len(blocks); i++ {
		assert.Greater(t, blocks[i].startIdx, blocks[i-1].endIdx, "blocks %d and %d overlap", i-1, i)
	}
	assert.Equal(t, 1, blocks[0].startIdx)
	assert.Equal(t, 3, blocks[0].endIdx)
	assert.Equal(t, 4, blocks[1].startIdx)
	assert.Equal(t, 4, blocks[1].endIdx)
	assert.Equal(t, 5, blocks[2].startIdx)
	assert.Equal(t, 6, blocks[2].endIdx)
	assert.Equal(t, 7, blocks[3].startIdx)
	assert.Equal(t, 8, blocks[3].endIdx)
}
