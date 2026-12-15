package cognitive

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// memoLookupStub mimics the transcription lazy lookupFn contract: per-file memoization under its own
// mutex, counting real segment loads so the test can assert a file is loaded at most once even when
// FileSymbols and LookupFileSymbols are called concurrently for the same key. The memo is private to
// the stub because FileSymbols is read-only on SymbolsByFile by contract.
type memoLookupStub struct {
	mu    sync.Mutex
	files map[string][]SymbolEntry
	loads map[string]int
	calls map[string]int
}

func newMemoLookupStub(files map[string][]SymbolEntry) *memoLookupStub {
	return &memoLookupStub{
		files: files,
		loads: make(map[string]int),
		calls: make(map[string]int),
	}
}

func (s *memoLookupStub) LookupFileSymbols(file string) []SymbolEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[file]++
	if _, loaded := s.loads[file]; loaded {
		return s.files[file]
	}
	s.loads[file]++
	return s.files[file]
}

func (s *memoLookupStub) loadCount(file string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loads[file]
}

func (s *memoLookupStub) callCount(file string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[file]
}

func TestGroundingIndexFileSymbols(t *testing.T) {
	seededSyms := []SymbolEntry{{Name: "alpha", Kind: "function", StartLine: 1, EndLine: 5}}
	lazySyms := []SymbolEntry{{Name: "beta", Kind: "type", StartLine: 3, EndLine: 9}}

	t.Run("map hit returns seeded symbols without invoking lookup", func(t *testing.T) {
		lookup := newMemoLookupStub(map[string][]SymbolEntry{"b.go": lazySyms})
		idx := GroundingIndex{
			SymbolsByFile:     map[string][]SymbolEntry{"a.go": seededSyms},
			LookupFileSymbols: lookup.LookupFileSymbols,
		}

		got, ok := idx.FileSymbols("a.go")
		require.True(t, ok)
		assert.Equal(t, seededSyms, got)
		assert.Equal(t, 0, lookup.callCount("a.go"), "seeded file must be served from the map")
	})

	t.Run("lazy miss delegates to lookup without writing SymbolsByFile", func(t *testing.T) {
		lookup := newMemoLookupStub(map[string][]SymbolEntry{"b.go": lazySyms})
		idx := GroundingIndex{
			SymbolsByFile:     map[string][]SymbolEntry{"a.go": seededSyms},
			LookupFileSymbols: lookup.LookupFileSymbols,
		}

		got, ok := idx.FileSymbols("b.go")
		require.True(t, ok)
		assert.Equal(t, lazySyms, got)
		assert.Equal(t, 1, lookup.loadCount("b.go"))

		// FileSymbols must not mutate the shared map; the lookup provider owns caching.
		assert.Len(t, idx.SymbolsByFile, 1)

		got2, ok2 := idx.FileSymbols("b.go")
		require.True(t, ok2)
		assert.Equal(t, lazySyms, got2)
		assert.Equal(t, 1, lookup.loadCount("b.go"), "repeat call must not re-load the file")
	})

	t.Run("unknown file and nil maps report miss", func(t *testing.T) {
		lookup := newMemoLookupStub(map[string][]SymbolEntry{})
		idx := GroundingIndex{LookupFileSymbols: lookup.LookupFileSymbols}
		got, ok := idx.FileSymbols("absent.go")
		assert.False(t, ok)
		assert.Nil(t, got)

		bare := GroundingIndex{}
		gotBare, okBare := bare.FileSymbols("a.go")
		assert.False(t, okBare)
		assert.Nil(t, gotBare)
	})

	t.Run("concurrent FileSymbols and LookupFileSymbols load each file at most once", func(t *testing.T) {
		const goroutines = 16
		sharedFile := "shared.go"
		files := map[string][]SymbolEntry{sharedFile: lazySyms}
		for i := 0; i < goroutines; i++ {
			files[fmt.Sprintf("g%d.go", i)] = lazySyms
		}
		lookup := newMemoLookupStub(files)
		idx := GroundingIndex{
			SymbolsByFile:     map[string][]SymbolEntry{"seeded.go": seededSyms},
			LookupFileSymbols: lookup.LookupFileSymbols,
		}

		var wg sync.WaitGroup
		for i := 0; i < goroutines; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				got, ok := idx.FileSymbols(sharedFile)
				assert.True(t, ok)
				assert.Equal(t, lazySyms, got)

				direct := idx.LookupFileSymbols(sharedFile)
				assert.Equal(t, lazySyms, direct)

				got, ok = idx.FileSymbols(fmt.Sprintf("g%d.go", i))
				assert.True(t, ok)
				assert.Equal(t, lazySyms, got)

				seeded, ok := idx.FileSymbols("seeded.go")
				assert.True(t, ok)
				assert.Equal(t, seededSyms, seeded)
			}(i)
		}
		wg.Wait()

		assert.LessOrEqual(t, lookup.loadCount(sharedFile), 1, "shared file must be loaded at most once")
		assert.Equal(t, 0, lookup.loadCount("seeded.go"), "seeded file must never reach the lookup")
		for i := 0; i < goroutines; i++ {
			assert.LessOrEqual(t, lookup.loadCount(fmt.Sprintf("g%d.go", i)), 1)
		}
		assert.Len(t, idx.SymbolsByFile, 1, "FileSymbols must stay read-only under concurrency")
	})
}
