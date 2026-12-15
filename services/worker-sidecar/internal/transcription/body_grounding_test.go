package transcription

import (
	"fmt"
	"testing"

	"github.com/opengits/worker-sidecar/internal/chapter"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPromoteTitleFocusSymbols(t *testing.T) {
	syms := make([]cognitive.SymbolEntry, 0, 16)
	for i := 0; i < 15; i++ {
		syms = append(syms, cognitive.SymbolEntry{
			Name:      fmt.Sprintf("helperFunc%02d", i),
			Kind:      "function",
			StartLine: i*10 + 1,
			EndLine:   i*10 + 8,
		})
	}
	syms = append(syms, cognitive.SymbolEntry{
		Name:      "NewRaft",
		Kind:      "function",
		StartLine: 200,
		EndLine:   260,
	})

	symbolsByFile := map[string][]cognitive.SymbolEntry{"api.go": syms}
	ranks := map[string]chapter.FileRank{
		"api.go": {Symbols: append([]cognitive.SymbolEntry(nil), syms...)},
	}
	focus := map[string]bool{"Observer": true}

	promoteTitleFocusSymbols("第 8 章：生命周期装配与观察者广播：NewRaft 与 Observer", []string{"api.go"}, symbolsByFile, ranks, focus)

	assert.True(t, focus["NewRaft"], "title-named AST symbol must enter focusSymbols")
	assert.False(t, focus["helperFunc00"], "unrelated symbols must not enter focusSymbols")
	require.NotEmpty(t, ranks["api.go"].Symbols)
	assert.Equal(t, "NewRaft", ranks["api.go"].Symbols[0].Name, "title-named symbol must float to front of slot ranking")
}
