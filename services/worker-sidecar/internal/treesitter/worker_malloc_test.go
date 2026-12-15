package treesitter

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tetratelabs/wazero/api"
)

const stubPtr = 4096

// stubWasmFn is a scripted api.Function: each Call pops the next scripted result and, once the
// script is exhausted, returns a non-null pointer so unscripted calls (e.g. free) stay harmless.
type stubWasmFn struct {
	script [][]uint64
}

func (s *stubWasmFn) Definition() api.FunctionDefinition { return nil }

func (s *stubWasmFn) Call(context.Context, ...uint64) ([]uint64, error) {
	if len(s.script) == 0 {
		return []uint64{stubPtr}, nil
	}
	res := s.script[0]
	s.script = s.script[1:]
	return res, nil
}

func (s *stubWasmFn) CallWithStack(ctx context.Context, stack []uint64) error {
	_, _ = s.Call(ctx)
	return nil
}

// stubMemory only implements the probes reached on the stubbed paths; readCString terminates on the
// leading NUL so parseTreeSExpHasError reports a clean parse without real linear memory.
type stubMemory struct {
	api.Memory
}

func (m *stubMemory) Write(uint32, []byte) bool { return true }

func (m *stubMemory) Read(uint32, uint32) ([]byte, bool) {
	return make([]byte, 256), true
}

func (m *stubMemory) Size() uint32 { return 1 << 20 }

// stubModule satisfies only Memory(), the single env-module probe used by the guarded malloc paths.
type stubModule struct {
	api.Module
}

func (m *stubModule) Memory() api.Memory { return &stubMemory{} }

// newStubbedWorker builds a worker around scripted stub exports so malloc call sites can be driven
// to their null-pointer branch without instantiating a WASM runtime. Languages/queries are pre-seeded
// so ensureLanguage/ensureQuery reach their malloc without loading or compiling grammars.
func newStubbedWorker(t *testing.T, mallocScript [][]uint64) *worker {
	t.Helper()
	return &worker{
		ctx:                 context.Background(),
		envMod:              &stubModule{},
		malloc:              &stubWasmFn{script: mallocScript},
		free:                &stubWasmFn{},
		parserSetLang:       &stubWasmFn{},
		parserParse:         &stubWasmFn{},
		treeRootNode:        &stubWasmFn{},
		cursorExec:          &stubWasmFn{},
		cursorNext:          &stubWasmFn{script: [][]uint64{{0}}},
		nodeString:          &stubWasmFn{},
		nodeNamedChildCount: &stubWasmFn{},
		nodeNamedChild:      &stubWasmFn{},
		nodeType:            &stubWasmFn{},
		languages:           map[string]uint64{"go": 101},
		queries:             map[string]uint64{},
	}
}

func TestWorkerMallocNullReturnsError(t *testing.T) {
	tests := []struct {
		name     string
		script   [][]uint64
		exercise func(t *testing.T, w *worker) error
	}{
		{
			name:   "ensureQuery query buffer",
			script: [][]uint64{{0}},
			exercise: func(t *testing.T, w *worker) error {
				_, err := w.ensureQuery("go", 101)
				return err
			},
		},
		{
			name:   "ensureQuery error offset scratch",
			script: [][]uint64{{stubPtr}, {0}},
			exercise: func(t *testing.T, w *worker) error {
				_, err := w.ensureQuery("go", 101)
				return err
			},
		},
		{
			name:   "debugAST source buffer",
			script: [][]uint64{{0}},
			exercise: func(t *testing.T, w *worker) error {
				_, err := w.debugAST(context.Background(), "go", []byte("package p\n"))
				return err
			},
		},
		{
			name:   "parseAndExtract source buffer",
			script: [][]uint64{{0}},
			exercise: func(t *testing.T, w *worker) error {
				_, err := w.parseAndExtract(context.Background(), "go", []byte("package p\n"))
				return err
			},
		},
		{
			name:   "parseAndExtract capture length buffer",
			script: [][]uint64{{stubPtr}, {0}},
			exercise: func(t *testing.T, w *worker) error {
				_, err := w.parseAndExtract(context.Background(), "go", []byte("package p\n"))
				return err
			},
		},
		{
			name:   "parseIntoRoot source buffer",
			script: [][]uint64{{0}},
			exercise: func(t *testing.T, w *worker) error {
				_, err := w.parseIntoRoot(context.Background(), 101, []byte("package p\n"))
				return err
			},
		},
		{
			name:   "extractSymbolOutline BFS pool",
			script: [][]uint64{{stubPtr}, {0}},
			exercise: func(t *testing.T, w *worker) error {
				_, err := w.extractSymbolOutline(context.Background(), "go", []byte("func main() {}\n"))
				return err
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newStubbedWorker(t, tc.script)
			err := tc.exercise(t, w)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "wasm malloc returned null (out of linear memory)")
		})
	}
}

// ensureQuery must reach ts_query_new when every allocation succeeds, so the earlier error paths in
// the table above are attributable to the null checks rather than to a broken happy path.
func TestStubbedEnsureQueryHappyPath(t *testing.T) {
	w := newStubbedWorker(t, nil)
	w.queryNew = &stubWasmFn{script: [][]uint64{{77}}}
	w.queryPredicates = map[uint64]map[uint16][]queryPredicate{}

	qPtr, err := w.ensureQuery("go", 101)
	require.NoError(t, err)
	assert.Equal(t, uint64(77), qPtr)
	assert.Equal(t, uint64(77), w.queries["go"])
}
