package treesitter

import (
	"context"

	"github.com/opengits/worker-sidecar/internal/armor"
)

// HydrationHooks adapts this Engine into armor AST outline and fail-closed syntax
// validation callbacks shared by transcription hydration and MCP code folding.
func (e *Engine) HydrationHooks(ctx context.Context) (armor.ASTOutlineFunc, armor.SyntaxValidFunc) {
	if e == nil {
		return nil, nil
	}
	outlineFn := func(lang, source string) (*armor.ASTSymbolOutline, bool) {
		canonical := CanonicalLanguage(lang)
		if !IsSupportedLanguage(canonical) {
			return nil, false
		}
		out, err := e.ExtractSymbolOutline(ctx, canonical, []byte(source))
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
		canonical := CanonicalLanguage(lang)
		if !IsSupportedLanguage(canonical) {
			return true
		}
		hasErr, err := e.HasSyntaxError(ctx, canonical, []byte(source))
		if err != nil {
			// Unknown/unloaded grammar fails open to avoid rejecting valid unsupported languages.
			return true
		}
		return !hasErr
	}
	return outlineFn, syntaxValidFn
}
