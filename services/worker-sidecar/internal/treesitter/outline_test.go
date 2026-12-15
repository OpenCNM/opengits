package treesitter

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractSymbolOutline_AndSyntaxGate(t *testing.T) {
	ctx := context.Background()
	engine, err := NewEngine(ctx)
	require.NoError(t, err)
	defer engine.Close()

	t.Run("rust multiline if-let and multiline for-call stay atomic AST children", func(t *testing.T) {
		src := `pub(crate) async fn run_hooks(sess: &Session) -> bool {
    if let Some(pending) = get_pending()
        && can_record_input(sess)
    {
        record_first(pending);
    }
    for item in recordable_inputs(
        sess,
        true,
    ) {
        process(item);
    }
    true
}`
		outline, err := engine.ExtractSymbolOutline(ctx, "rust", []byte(src))
		require.NoError(t, err)
		require.NotNil(t, outline)
		assert.False(t, outline.HasSyntaxError)
		assert.False(t, outline.IsTypeContainer)
		assert.Equal(t, 1, outline.BodyStartLine)
		assert.Equal(t, 14, outline.BodyEndLine)

		// Expect atomic if_expression (L2-L6), atomic for_expression (L7-L12), and tail boolean (L13).
		require.GreaterOrEqual(t, len(outline.Children), 3)
		assert.Equal(t, "if_expression", outline.Children[0].Kind)
		assert.Equal(t, 2, outline.Children[0].StartLine)
		assert.Equal(t, 6, outline.Children[0].EndLine)

		assert.Equal(t, "for_expression", outline.Children[1].Kind)
		assert.Equal(t, 7, outline.Children[1].StartLine)
		assert.Equal(t, 12, outline.Children[1].EndLine)
		assert.True(t, outline.Children[1].IsControl)

		hasErr, err := engine.HasSyntaxError(ctx, "rust", []byte(src))
		require.NoError(t, err)
		assert.False(t, hasErr)
	})

	t.Run("rust struct fields stay atomic even with multiline generic types", func(t *testing.T) {
		src := `pub(crate) struct Session {
    pub(crate) thread_id: ThreadId,
    /// Separate lock to prevent blocking.
    pub(super) persistence:
        Arc<Semaphore>,
    pub(crate) input_queue: InputQueue,
}`
		outline, err := engine.ExtractSymbolOutline(ctx, "rust", []byte(src))
		require.NoError(t, err)
		require.NotNil(t, outline)
		assert.True(t, outline.IsTypeContainer)
		assert.False(t, outline.HasSyntaxError)

		var fieldSpans [][2]int
		for _, c := range outline.Children {
			if c.Kind == "field_declaration" {
				fieldSpans = append(fieldSpans, [2]int{c.StartLine, c.EndLine})
			}
		}
		require.Len(t, fieldSpans, 3)
		assert.Equal(t, [2]int{2, 2}, fieldSpans[0])
		assert.Equal(t, [2]int{4, 5}, fieldSpans[1])
		assert.Equal(t, [2]int{6, 6}, fieldSpans[2])
	})

	t.Run("syntax gate catches severed multiline header", func(t *testing.T) {
		broken := `pub(crate) async fn run_hooks(sess: &Session) {
    if let Some(pending) = get_pending()
        && can_record_input(sess)
    // ... [L4-L6: 3 lines omitted]
}`
		hasErr, err := engine.HasSyntaxError(ctx, "rust", []byte(broken))
		require.NoError(t, err)
		assert.True(t, hasErr)
	})

	t.Run("go function without package header parses cleanly", func(t *testing.T) {
		goFn := `func Handle(ctx context.Context) error {
	for i := 0; i < 10; i++ {
		work(i)
	}
	return nil
}`
		outline, err := engine.ExtractSymbolOutline(ctx, "go", []byte(goFn))
		require.NoError(t, err)
		require.NotNil(t, outline)
		assert.False(t, outline.HasSyntaxError)
		assert.False(t, outline.IsTypeContainer)
		require.GreaterOrEqual(t, len(outline.Children), 2)
		assert.Equal(t, 2, outline.Children[0].StartLine)
		assert.Equal(t, 4, outline.Children[0].EndLine)
		assert.True(t, outline.Children[0].IsControl)
	})

	t.Run("dart class_body coalesces split signature+body and classifies doc comments and annotations", func(t *testing.T) {
		dartCls := `class TranslationsAr extends Translations {
  /// Returns current locale name.
  @override
  String get appName => 'LocalSend';
  late final TranslationsAr _root = this; // ignore: unused_field
  @override
  TranslationsAr copyWith() {
    return TranslationsAr();
  }
}`
		outline, err := engine.ExtractSymbolOutline(ctx, "dart", []byte(dartCls))
		require.NoError(t, err)
		require.NotNil(t, outline)
		assert.True(t, outline.IsTypeContainer)
		assert.False(t, outline.HasSyntaxError)

		var sawDocComment, sawAnnotation, sawAppName, sawCopyWith bool
		for _, c := range outline.Children {
			assert.NotEqual(t, "function_body", c.Kind, "split function_body must coalesce into its signature")
			if c.Kind == "documentation_comment" {
				sawDocComment = true
				assert.True(t, c.IsComment)
			}
			if c.Kind == "annotation" {
				sawAnnotation = true
				assert.True(t, c.IsAttr)
			}
			if c.StartLine == 4 && c.EndLine == 4 && !c.IsComment && !c.IsAttr {
				sawAppName = true
			}
			if c.StartLine == 7 && c.EndLine == 9 && !c.IsComment && !c.IsAttr {
				sawCopyWith = true
			}
		}
		assert.True(t, sawDocComment)
		assert.True(t, sawAnnotation)
		assert.True(t, sawAppName)
		assert.True(t, sawCopyWith)
	})
}
