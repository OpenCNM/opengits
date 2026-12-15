package treesitter

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSharedCompilationCacheAcrossIsolatedPools(t *testing.T) {
	ctx := context.Background()
	batchPool, err := NewEngineWithPoolSize(ctx, 2)
	require.NoError(t, err)
	defer batchPool.Close()

	mcpPool, err := NewEngineWithPoolSize(ctx, 1)
	require.NoError(t, err)

	assert.Same(t, batchPool.compileCache, mcpPool.compileCache, "isolated pools must share one process-wide WASM CompilationCache")
	assert.NotEqual(t, batchPool.pool, mcpPool.pool, "isolated pools must own separate worker channels")

	// Closing one isolated pool must not disrupt another pool sharing the same CompilationCache.
	require.NoError(t, mcpPool.Close())

	res, err := batchPool.ParseAndExtract(ctx, "go", []byte("package p\nfunc KeepAlive() int { return 1 }\n"))
	require.NoError(t, err)
	require.NotEmpty(t, res.Symbols)
}

func TestWorkerNotRetiredPrematurelyAtInitialMemoryFloor(t *testing.T) {
	ctx := context.Background()
	eng, err := NewEngineWithPoolSize(ctx, 1)
	require.NoError(t, err)
	defer eng.Close()

	src := []byte("package p\nfunc Add(a, b int) int { return a + b }\n")
	for i := 0; i < 20; i++ {
		res, perr := eng.ParseAndExtract(ctx, "go", src)
		require.NoError(t, perr)
		require.Len(t, res.Symbols, 1)
	}
	assert.Equal(t, int64(0), eng.retireCount.Load(), "worker must reuse warm runtime instead of retiring on every parse")
}

func TestHydrationHooks(t *testing.T) {
	ctx := context.Background()

	var nilEng *Engine
	nilOutline, nilSyntax := nilEng.HydrationHooks(ctx)
	assert.Nil(t, nilOutline)
	assert.Nil(t, nilSyntax)

	eng, err := NewEngineWithPoolSize(ctx, 1)
	require.NoError(t, err)
	defer eng.Close()

	outlineFn, syntaxValidFn := eng.HydrationHooks(ctx)
	require.NotNil(t, outlineFn)
	require.NotNil(t, syntaxValidFn)

	cases := []struct {
		name            string
		lang            string
		source          string
		wantOutlineOK   bool
		wantSyntaxValid bool
	}{
		{
			name:            "unsupported markdown short-circuits cleanly",
			lang:            "markdown",
			source:          "# Heading\n\nSome text",
			wantOutlineOK:   false,
			wantSyntaxValid: true,
		},
		{
			name:            "unsupported plaintext short-circuits cleanly",
			lang:            "text",
			source:          "not code {{{",
			wantOutlineOK:   false,
			wantSyntaxValid: true,
		},
		{
			name:            "valid go function produces outline and passes syntax",
			lang:            "go",
			source:          "func Add(a, b int) int {\n\tif a < 0 {\n\t\treturn b\n\t}\n\treturn a + b\n}\n",
			wantOutlineOK:   true,
			wantSyntaxValid: true,
		},
		{
			name:            "broken go syntax fails closed",
			lang:            "go",
			source:          "func Broken(a int {\n\treturn a\n",
			wantOutlineOK:   true,
			wantSyntaxValid: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, ok := outlineFn(tc.lang, tc.source)
			assert.Equal(t, tc.wantOutlineOK, ok)
			if tc.wantOutlineOK {
				assert.NotNil(t, out)
			}
			assert.Equal(t, tc.wantSyntaxValid, syntaxValidFn(tc.lang, tc.source))
		})
	}
}
