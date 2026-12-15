package transcription

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/chapter"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/rsg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Real-codebase corpus invariant gate: exercises the exact BuildSlotMenu -> HydrateCodeSlotsAndSnapWithOptions
// -> Tree-sitter AST outline & fail-closed syntax gate pipeline against real complex Rust/Go/TS code so
// structural folding regressions fail fast in `go test` instead of after a live transcription.
func TestSemanticProjection_RealCorpusInvariants(t *testing.T) {
	ctx := context.Background()
	eng := getHydrationTsEngine()
	require.NotNil(t, eng, "Tree-sitter WASM engine must initialize for corpus verification")

	langDefs := rsg.DefaultLanguageDefinitions()
	langDefs.SetTsEngine(eng)
	astOutlineFn, syntaxValidFn := buildTreeSitterHydrationHooks(ctx)
	require.NotNil(t, astOutlineFn)
	require.NotNil(t, syntaxValidFn)

	t.Run("rust complex struct via AspectContract folds fields, multiline if-let/for stay syntax-valid, and cfg(test) never enters slotMenu", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("pub(crate) struct Session {\n")
		sb.WriteString("    pub(crate) thread_id: ThreadId,\n")
		for i := 1; i <= 42; i++ {
			fmt.Fprintf(&sb, "    pub(super) auxiliary_field_%02d: Option<String>,\n", i)
		}
		sb.WriteString("    /// Keep this separate from state so storage I/O never blocks runtime state access.\n")
		sb.WriteString("    pub(super) thread_settings_persistence:\n        Arc<Semaphore>,\n")
		sb.WriteString("    pub(crate) input_queue: InputQueue,\n")
		sb.WriteString("    pub(crate) active_turn: Mutex<Option<ActiveTurn>>,\n")
		sb.WriteString("}\n\n")

		sb.WriteString("pub(crate) async fn run_hooks_and_record_input_entries(\n")
		sb.WriteString("    sess: &Arc<Session>,\n")
		sb.WriteString("    turn_context: &Arc<TurnContext>,\n")
		sb.WriteString(") -> CodexResult<bool> {\n")
		for i := 1; i <= 16; i++ {
			fmt.Fprintf(&sb, "    let prep_%02d = prepare_step(%d);\n", i, i)
		}
		sb.WriteString("    if let Some(pending) = turn_context.extension_data.get::<PendingToolContext>()\n")
		sb.WriteString("        && can_record_input(sess)\n")
		sb.WriteString("    {\n")
		sb.WriteString("        record_delivered_additional_context(sess, pending).await;\n")
		sb.WriteString("    }\n")
		for i := 1; i <= 14; i++ {
			fmt.Fprintf(&sb, "    let mid_%02d = mid_step(%d);\n", i, i)
		}
		sb.WriteString("    for input_item in recordable_inputs(\n")
		sb.WriteString("        sess,\n")
		sb.WriteString("        turn_context,\n")
		sb.WriteString("        true,\n")
		sb.WriteString("    ) {\n")
		sb.WriteString("        let outcome = inspect_pending_input(sess, &input_item).await;\n")
		sb.WriteString("        if outcome.should_stop {\n")
		sb.WriteString("            sess.reject_realtime_handoff(input_item.id).await;\n")
		sb.WriteString("        }\n")
		sb.WriteString("    }\n")
		sb.WriteString("    Ok(true)\n")
		sb.WriteString("}\n\n")
		sb.WriteString("#[cfg(test)]\nmod tests {\n    #[test]\n    fn drain_n_clamps_to_available_lines() {\n        assert_eq!(1, 1);\n    }\n}\n")

		rustSrc := sb.String()
		ext := langDefs.ExtractFileAst(rustSrc, "core/src/session/turn.rs")
		require.NotNil(t, ext)

		// Invariant 4: inline #[cfg(test)] / #[test] excluded from production Symbols & SlotMenu.
		var cogSyms []cognitive.SymbolEntry
		for _, s := range ext.Symbols {
			assert.NotEqual(t, "drain_n_clamps_to_available_lines", s.Name)
			cogSyms = append(cogSyms, cognitive.SymbolEntry{
				Name:      s.Name,
				Kind:      s.Kind,
				StartLine: s.StartLine,
				EndLine:   s.EndLine,
			})
		}
		require.NotEmpty(t, ext.TestSymbols, "inline Rust test must be preserved separately in TestSymbols")

		snippets := []armor.ArmorAllocatedSnippet{{Path: "core/src/session/turn.rs", Snippet: rustSrc}}
		menu := chapter.BuildSlotMenu(snippets, chapter.EvidenceOptions{
			SymbolsByFile: map[string][]cognitive.SymbolEntry{"core/src/session/turn.rs": cogSyms},
		})
		require.GreaterOrEqual(t, len(menu), 2)

		// Build MDX slots directly from BuildSlotMenu (preserving exact AspectContract for struct & AspectCore for fn!).
		var mdxParts []string
		for _, item := range menu {
			assert.NotEqual(t, "drain_n_clamps_to_available_lines", item.Anchor)
			mdxParts = append(mdxParts, fmt.Sprintf("```rust // [File %d#%s:%s]\n<!-- CODE_SLOT -->\n```", item.FileIndex, item.Anchor, item.Aspect))
		}
		lines := strings.Split(rustSrc, "\n")
		symMap := make(map[string]cognitive.SymbolEntry, len(cogSyms))
		for _, s := range cogSyms {
			symMap[s.Name] = s
		}
		resolver := func(_ int, _ string, symbol string, _, _ int) (string, int, int, bool) {
			s, ok := symMap[symbol]
			if !ok {
				return "", 0, 0, false
			}
			return strings.Join(lines[s.StartLine-1:s.EndLine], "\n"), s.StartLine, s.EndLine, true
		}

		focus := map[string]bool{
			"InputQueue":                  true,
			"ActiveTurn":                  true,
			"thread_settings_persistence": true,
			"can_record_input":            true,
			"inspect_pending_input":       true,
		}
		hydrated := armor.HydrateCodeSlotsAndSnapWithOptions(
			strings.Join(mdxParts, "\n\n"),
			[]armor.ArmorFileRef{{Path: "core/src/session/turn.rs"}},
			resolver,
			armor.HydrateOptions{
				FocusSymbols:     focus,
				DeduplicateSpans: true,
				ASTOutline:       astOutlineFn,
				SyntaxValid:      syntaxValidFn,
			},
		)

		blocks := armor.EnumerateFencedBlocks(hydrated)
		require.Len(t, blocks, 2)

		// Invariant 1 & 2: Oversized struct emitted via BuildSlotMenu (:contract) is folded AND syntax-valid.
		structBody := strings.TrimSpace(stripFenceFromBlock(blocks[0]))
		assert.Contains(t, structBody, "other fields omitted", "oversized struct must fold unrelated fields even under :contract")
		assert.Contains(t, structBody, "thread_settings_persistence:")
		assert.Contains(t, structBody, "input_queue: InputQueue,")
		assert.True(t, syntaxValidFn("rust", structBody), "folded struct must parse with 0 Tree-sitter errors:\n%s", structBody)

		// Invariant 1 & 3: Complex multiline if-let && and multiline for-call stay intact & syntax-valid.
		fnBody := strings.TrimSpace(stripFenceFromBlock(blocks[1]))
		assert.Contains(t, fnBody, "can_record_input(sess)")
		assert.Contains(t, fnBody, "inspect_pending_input(sess, &input_item).await;")
		assert.True(t, syntaxValidFn("rust", fnBody), "folded Rust function must parse with 0 Tree-sitter errors:\n%s", fnBody)
	})

	t.Run("real production Go and TypeScript files hydrate with zero Tree-sitter syntax errors", func(t *testing.T) {
		corpusFiles := []struct {
			relPath string
			lang    string
			focus   map[string]bool
		}{
			{
				relPath: "body_code_chapter.go",
				lang:    "go",
				focus:   map[string]bool{"BuildExecutionSpine": true, "runGroundingGate": true, "Execute": true},
			},
			{
				relPath: filepath.Join("..", "..", "..", "..", "apps", "client", "src", "components", "mdx", "SandboxPre.tsx"),
				lang:    "tsx",
				focus:   map[string]bool{"openDrawer": true, "handleOpenSourceDrawer": true, "renderCodeBody": true},
			},
		}

		for _, cf := range corpusFiles {
			rawBytes, err := os.ReadFile(cf.relPath)
			require.NoError(t, err, "corpus file must exist: %s", cf.relPath)
			src := string(rawBytes)
			ext := langDefs.ExtractFileAst(src, cf.relPath)
			require.NotNil(t, ext)
			lines := strings.Split(src, "\n")

			checkedOversized := 0
			for _, sym := range ext.Symbols {
				if sym.StartLine <= 0 || sym.EndLine <= sym.StartLine || sym.EndLine > len(lines) {
					continue
				}
				span := sym.EndLine - sym.StartLine + 1
				if span <= 45 {
					continue
				}
				symSrc := strings.Join(lines[sym.StartLine-1:sym.EndLine], "\n")
				proj := armor.SliceCodeSemanticProjectionWithAST(
					symSrc, sym.Name, cf.lang, armor.AspectCore,
					sym.StartLine, sym.EndLine, 40, cf.focus,
					astOutlineFn, syntaxValidFn,
				)
				assert.True(t, syntaxValidFn(cf.lang, proj),
					"projected %s#%s (L%d-L%d) must have 0 Tree-sitter syntax errors:\n%s",
					cf.relPath, sym.Name, sym.StartLine, sym.EndLine, proj)
				checkedOversized++
				if checkedOversized >= 6 {
					break
				}
			}
			assert.Greater(t, checkedOversized, 0, "expected at least one >45-line symbol in %s", cf.relPath)
		}
	})
}
