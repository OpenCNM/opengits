package transcription

import (
	"testing"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStampFenceLineAnchors_TableDriven(t *testing.T) {
	index := cognitive.GroundingIndex{
		Paths: []string{"crates/core/src/codex.rs", "crates/tui/src/chatwidget.rs"},
		SymbolsByFile: map[string][]cognitive.SymbolEntry{
			"crates/core/src/codex.rs": {
				{Name: "submission_loop", Kind: "function", StartLine: 142, EndLine: 188},
			},
		},
	}

	archiveFiles := map[string]string{
		"crates/tui/src/chatwidget.rs": "use crate::event::Event;\n\npub struct ChatWidget {\n    active_turn: Option<String>,\n}\n\nimpl ChatWidget {\n    pub fn handle_event(&mut self, ev: Event) {\n        self.active_turn = ev.turn_id();\n    }\n}\n",
	}
	readFile := func(cleanPath string) (string, bool) {
		raw, ok := archiveFiles[cleanPath]
		return raw, ok
	}

	tests := []struct {
		name              string
		input             string
		wantContains      string
		wantExactSymbol   string
		wantLineAnchored  bool
		wantPreciseAnchor bool
	}{
		{
			name:              "stamps AST line range onto path#Symbol fence and preserves symbol grounding",
			input:             "```rust // crates/core/src/codex.rs#submission_loop\npub async fn submission_loop() {}\n```",
			wantContains:      "```rust // crates/core/src/codex.rs#submission_loop (L142-L188)",
			wantExactSymbol:   "submission_loop",
			wantLineAnchored:  true,
			wantPreciseAnchor: true,
		},
		{
			name:              "stamps archive-verified line range onto bare path fence when lines match verbatim",
			input:             "```rust // crates/tui/src/chatwidget.rs\n    pub fn handle_event(&mut self, ev: Event) {\n        self.active_turn = ev.turn_id();\n    }\n```",
			wantContains:      "```rust // crates/tui/src/chatwidget.rs (L8-L9)",
			wantLineAnchored:  true,
			wantPreciseAnchor: true,
		},
		{
			name:              "leaves paraphrased bare path block unanchored (fail-closed)",
			input:             "```rust // crates/tui/src/chatwidget.rs\nfn totally_invented_helper_signature() {}\n```",
			wantContains:      "```rust // crates/tui/src/chatwidget.rs\n",
			wantLineAnchored:  false,
			wantPreciseAnchor: false,
		},
		{
			name:              "already line-anchored fence stays idempotent",
			input:             "```rust // crates/core/src/codex.rs (L10-L20)\nlet x = 1;\n```",
			wantContains:      "```rust // crates/core/src/codex.rs (L10-L20)\n",
			wantLineAnchored:  true,
			wantPreciseAnchor: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := stampFenceLineAnchors(tt.input, index, readFile)
			assert.Contains(t, out, tt.wantContains)

			blocks := armor.EnumerateFencedBlocks(out)
			require.Len(t, blocks, 1)
			assert.Equal(t, tt.wantLineAnchored, armor.HasLineRangeFenceAnchor(blocks[0].FirstLine))
			assert.Equal(t, tt.wantPreciseAnchor, armor.HasPreciseFenceAnchor(blocks[0].FirstLine))

			if tt.wantExactSymbol != "" {
				claims := extractSymbolClaims(out)
				require.Len(t, claims, 1)
				assert.Equal(t, tt.wantExactSymbol, claims[0].Symbol)
			}
		})
	}
}

func TestStampFenceLineAnchors_RejectsFabricatedSymbolBody(t *testing.T) {
	index := cognitive.GroundingIndex{
		Paths: []string{"src/real.go"},
		SymbolsByFile: map[string][]cognitive.SymbolEntry{
			"src/real.go": {
				{Name: "RealSym", Kind: "function", StartLine: 3, EndLine: 5},
			},
		},
	}
	readFile := func(cleanPath string) (string, bool) {
		if cleanPath == "src/real.go" {
			return "package main\n\nfunc RealSym() int {\n    return 42\n}\n", true
		}
		return "", false
	}

	tests := []struct {
		name            string
		input           string
		wantLineStamped bool
	}{
		{
			name:            "real matching symbol body gets stamped with line range",
			input:           "```go // src/real.go#RealSym\nfunc RealSym() int {\n    return 42\n}\n```\n",
			wantLineStamped: true,
		},
		{
			name:            "fabricated body under real symbol header is NOT stamped",
			input:           "```go // src/real.go#RealSym\nfunc FakeSym() int {\n    return 9999\n}\n```\n",
			wantLineStamped: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := stampFenceLineAnchors(tt.input, index, readFile)
			blocks := armor.EnumerateFencedBlocks(out)
			require.Len(t, blocks, 1)
			assert.Equal(t, tt.wantLineStamped, armor.HasLineRangeFenceAnchor(blocks[0].FirstLine))
		})
	}
}

func TestVerifyFenceBodyMatchesArchive(t *testing.T) {
	src := "package main\n\n// RealSym computes answer.\nfunc RealSym(x int) int {\n    if x > 0 {\n        return x + 1\n    }\n    return 42\n}\n"
	srcLines := normalizeArchiveLines(src)

	tests := []struct {
		name       string
		reqStart   int
		reqEnd     int
		body       string
		wantOK     bool
		wantSubstr string
	}{
		{
			name:     "verbatim slice matches stated range",
			reqStart: 4,
			reqEnd:   9,
			body:     "func RealSym(x int) int {\n    if x > 0 {\n        return x + 1\n    }\n    return 42\n}\n",
			wantOK:   true,
		},
		{
			name:     "SliceCodeByAspect omitted lines and closing brace pass",
			reqStart: 4,
			reqEnd:   9,
			body:     "func RealSym(x int) int {\n    // ... [L5-L7: 3 lines omitted]\n    return 42\n}\n",
			wantOK:   true,
		},
		{
			name:     "contract folded signature passes",
			reqStart: 4,
			reqEnd:   9,
			body:     "func RealSym(x int) int { ... }\n",
			wantOK:   true,
		},
		{
			name:     "doc comment lookback before StartLine passes",
			reqStart: 4,
			reqEnd:   9,
			body:     "// RealSym computes answer.\nfunc RealSym(x int) int {\n    return 42\n}\n",
			wantOK:   true,
		},
		{
			name:       "fabricated function body under real symbol fails",
			reqStart:   0,
			reqEnd:     0,
			body:       "func RealSym(x int) int {\n    return completelyInventedCall()\n}\n",
			wantOK:     false,
			wantSubstr: "does not match archive source",
		},
		{
			name:       "swapped line range fails",
			reqStart:   1,
			reqEnd:     2,
			body:       "func RealSym(x int) int {\n    return 42\n}\n",
			wantOK:     false,
			wantSubstr: "does not match archive lines L1-L2",
		},
		{
			name:       "out-of-bounds L999-L1050 fails",
			reqStart:   999,
			reqEnd:     1050,
			body:       "func fake() {}\n",
			wantOK:     false,
			wantSubstr: "outside archive bounds [1, 9]",
		},
		{
			name:       "omission and closing brace only placeholder fails",
			reqStart:   0,
			reqEnd:     0,
			body:       "// ... [L5-L7: 3 lines omitted]\n}\n",
			wantOK:     false,
			wantSubstr: "no verifiable source lines",
		},
		{
			name:       "inverted line bounds fail",
			reqStart:   8,
			reqEnd:     4,
			body:       "package main\n",
			wantOK:     false,
			wantSubstr: "outside archive bounds",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ok, reason := verifyFenceBodyMatchesArchive(srcLines, tt.body, tt.reqStart, tt.reqEnd)
			assert.Equal(t, tt.wantOK, ok)
			if tt.wantSubstr != "" {
				assert.Contains(t, reason, tt.wantSubstr)
			}
		})
	}
}
