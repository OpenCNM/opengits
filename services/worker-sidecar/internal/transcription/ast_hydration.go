package transcription

import (
	"context"
	"sync"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/treesitter"
)

var (
	hydrationTsMu     sync.Mutex
	hydrationTsEngine *treesitter.Engine
)

// SetTsEngine injects the daemon-shared Tree-sitter pool so hydration avoids spawning a duplicate pool.
func SetTsEngine(eng *treesitter.Engine) {
	hydrationTsMu.Lock()
	hydrationTsEngine = eng
	hydrationTsMu.Unlock()
}

func getHydrationTsEngine() *treesitter.Engine {
	hydrationTsMu.Lock()
	defer hydrationTsMu.Unlock()
	if hydrationTsEngine == nil {
		if eng, err := treesitter.NewEngine(context.Background()); err == nil {
			hydrationTsEngine = eng
		}
	}
	return hydrationTsEngine
}

func buildTreeSitterHydrationHooks(ctx context.Context) (armor.ASTOutlineFunc, armor.SyntaxValidFunc) {
	return getHydrationTsEngine().HydrationHooks(ctx)
}
