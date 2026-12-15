package treesitter

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/tetratelabs/wazero"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
)

const (
	defaultMinPoolSize = 2
	defaultMaxPoolSize = 8
)

var (
	sharedCompileCacheOnce sync.Once
	sharedCompileCache     wazero.CompilationCache

	patchedCoreOnce sync.Once
	patchedCoreWasm []byte
	patchedCoreErr  error
)

// Process-wide CompilationCache avoids duplicating compiled WASM machine code
// across isolated worker pools (e.g., batch transcription vs. online MCP).
func processCompilationCache() wazero.CompilationCache {
	sharedCompileCacheOnce.Do(func() {
		sharedCompileCache = wazero.NewCompilationCache()
	})
	return sharedCompileCache
}

func loadPatchedCoreWasm() ([]byte, error) {
	patchedCoreOnce.Do(func() {
		rawCore, err := loadCoreWasm()
		if err != nil {
			patchedCoreErr = fmt.Errorf("failed to load core wasm: %w", err)
			return
		}
		patchedCoreWasm, err = PatchTsCore(rawCore)
		if err != nil {
			patchedCoreErr = fmt.Errorf("failed to patch core wasm: %w", err)
			return
		}
	})
	return patchedCoreWasm, patchedCoreErr
}

func defaultPoolSize() int {

	if v := os.Getenv("WORKER_TS_POOL_SIZE"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			if n > defaultMaxPoolSize*8 {
				n = defaultMaxPoolSize * 8
			}
			return n
		}
	}
	procs := runtime.GOMAXPROCS(0)
	if procs < defaultMinPoolSize {
		return defaultMinPoolSize
	}
	if procs > defaultMaxPoolSize {
		return defaultMaxPoolSize
	}
	return procs
}

type Engine struct {
	ctx        context.Context
	cancel     context.CancelFunc
	mu         sync.Mutex
	pool       chan *worker
	maxWorkers int
	created    int
	closed     bool
	coreWasm   []byte

	// Share CompilationCache across workers so retired instances re-instantiate without recompiling WASM.
	compileCache wazero.CompilationCache
	retireCount  atomic.Int64
}

func NewEngine(ctx context.Context) (*Engine, error) {
	return NewEngineWithPoolSize(ctx, defaultPoolSize())
}

func NewEngineWithPoolSize(ctx context.Context, maxWorkers int) (*Engine, error) {
	if maxWorkers < 1 {
		maxWorkers = 1
	}

	patchedCore, err := loadPatchedCoreWasm()
	if err != nil {
		return nil, err
	}

	engineCtx, cancel := context.WithCancel(ctx)

	compileCache := processCompilationCache()

	initialWorker, err := newWorker(engineCtx, patchedCore, compileCache)
	if err != nil {
		cancel()
		return nil, err
	}

	pool := make(chan *worker, maxWorkers)
	pool <- initialWorker

	return &Engine{
		ctx:          engineCtx,
		cancel:       cancel,
		pool:         pool,
		maxWorkers:   maxWorkers,
		created:      1,
		coreWasm:     patchedCore,
		compileCache: compileCache,
	}, nil
}

func (e *Engine) PoolCapacity() int {
	return e.maxWorkers
}

func (e *Engine) ActiveWorkers() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.created
}

func (e *Engine) acquireWorker(ctx context.Context) (*worker, error) {
	for {
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return nil, errors.New("treesitter engine is closed")
		}
		e.mu.Unlock()

		select {
		case w, ok := <-e.pool:
			if !ok || w == nil {
				return nil, errors.New("treesitter engine is closed")
			}
			return w, nil
		default:
		}

		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return nil, errors.New("treesitter engine is closed")
		}
		if e.created < e.maxWorkers {
			e.created++
			e.mu.Unlock()

			w, err := newWorker(e.ctx, e.coreWasm, e.compileCache)
			if err != nil {
				e.mu.Lock()
				e.created--
				e.mu.Unlock()
				return nil, err
			}
			return w, nil
		}
		e.mu.Unlock()

		select {
		case w, ok := <-e.pool:
			if !ok || w == nil {
				return nil, errors.New("treesitter engine is closed")
			}
			return w, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-e.ctx.Done():
			return nil, errors.New("treesitter engine is closed")
		}
	}
}

func (e *Engine) releaseWorker(w *worker) {
	if w == nil {
		return
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		_ = w.close()
		return
	}
	needRetire := w.shouldRetire()
	if !needRetire {
		// Return worker under mu atomically with closed check to prevent send-on-closed-channel panic.
		select {
		case e.pool <- w:
			e.mu.Unlock()
			return
		default:
			e.created--
			e.mu.Unlock()
			_ = w.close()
			return
		}
	}
	e.mu.Unlock()

	// Retire and recreate outside e.mu so concurrent acquire/release callers never stall on WASM teardown/init.
	e.retireCount.Add(1)
	_ = w.close()
	newW, err := newWorker(e.ctx, e.coreWasm, e.compileCache)

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		if newW != nil {
			_ = newW.close()
		}
		return
	}
	if err != nil {
		e.created--
		e.mu.Unlock()
		return
	}
	select {
	case e.pool <- newW:
		e.mu.Unlock()
	default:
		e.created--
		e.mu.Unlock()
		_ = newW.close()
	}
}

func (e *Engine) ParseAndExtract(ctx context.Context, lang string, source []byte) (*ExtractionResult, error) {
	w, err := e.acquireWorker(ctx)
	if err != nil {
		return nil, err
	}
	defer e.releaseWorker(w)

	return w.parseAndExtract(ctx, lang, source)
}

func (e *Engine) DebugAST(lang string, source []byte) (string, error) {
	w, err := e.acquireWorker(e.ctx)
	if err != nil {
		return "", err
	}
	defer e.releaseWorker(w)

	return w.debugAST(e.ctx, lang, source)
}

func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	e.cancel()
	close(e.pool)
	e.mu.Unlock()

	var firstErr error
	for w := range e.pool {
		if err := w.close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
