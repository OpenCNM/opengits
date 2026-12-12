package transcription

import (
	"context"
	"sync"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/treesitter"
)

var (
	hydrationTsOnce   sync.Once
	hydrationTsEngine *treesitter.Engine
)

func getHydrationTsEngine() *treesitter.Engine {
	hydrationTsOnce.Do(func() {
		if eng, err := treesitter.NewEngine(context.Background()); err == nil {
			hydrationTsEngine = eng
		}
	})
	return hydrationTsEngine
}

// Builds Tree-sitter backed AST outline & fail-closed syntax validation hooks for code-slot hydration.
func buildTreeSitterHydrationHooks(ctx context.Context) (armor.ASTOutlineFunc, armor.SyntaxValidFunc) {
	eng := getHydrationTsEngine()
	if eng == nil {
		return nil, nil
	}
	outlineFn := func(lang, source string) (*armor.ASTSymbolOutline, bool) {
		canonical := treesitter.CanonicalLanguage(lang)
		if canonical == "" || treesitter.DetectLanguage("f."+canonical) == "" && canonical != "rust" && canonical != "go" && canonical != "tsx" && canonical != "typescript" && canonical != "javascript" && canonical != "python" {
			// Skip non-code languages cleanly.
			return nil, false
		}
		out, err := eng.ExtractSymbolOutline(ctx, canonical, []byte(source))
		if err != nil || out == nil {
			return nil, false
		}
		children := make([]armor.ASTOutlineNode, len(out.Children))
		for i, c := range out.Children {
			children[i] = armor.ASTOutlineNode{
				StartLine: c.StartLine,
				EndLine:   c.EndLine,
				IsComment: c.IsComment,
				IsAttr:    c.IsAttr,
				IsControl: c.IsControl,
			}
		}
		return &armor.ASTSymbolOutline{
			IsTypeContainer: out.IsTypeContainer,
			BodyStartLine:   out.BodyStartLine,
			BodyEndLine:     out.BodyEndLine,
			HasSyntaxError:  out.HasSyntaxError,
			Children:        children,
		}, true
	}

	syntaxValidFn := func(lang, source string) bool {
		canonical := treesitter.CanonicalLanguage(lang)
		if canonical == "" {
			return true
		}
		hasErr, err := eng.HasSyntaxError(ctx, canonical, []byte(source))
		if err != nil {
			// Unknown/unloaded grammar fails open to avoid rejecting valid unsupported languages.
			return true
		}
		return !hasErr
	}
	return outlineFn, syntaxValidFn
}
