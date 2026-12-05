package mdpat

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseAtxHeading_TableDriven(t *testing.T) {
	tests := []struct {
		name      string
		line      string
		wantLevel int
		wantTitle string
		wantOK    bool
	}{
		{name: "h1 with trailing hashes", line: "# Overview ###", wantLevel: 1, wantTitle: "Overview", wantOK: true},
		{name: "h3 indented with chinese title", line: "   ### 常见踩坑与反模式", wantLevel: 3, wantTitle: "常见踩坑与反模式", wantOK: true},
		{name: "empty heading rejected", line: "##   ###", wantOK: false},
		{name: "plain paragraph rejected", line: "Not a heading", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lvl, title, ok := ParseAtxHeading(tt.line)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantLevel, lvl)
			assert.Equal(t, tt.wantTitle, title)
		})
	}
}

func TestForEachNonFencedLine_TableDriven(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{
			name:  "skips backtick and tilde fences while yielding outer lines",
			input: "before\n```md\n> [!WARNING]\n```\nmiddle\n~~~\ncode\n~~~\nafter",
			want:  []string{"before", "middle", "after"},
		},
		{
			name:  "nested 4-backtick outer fence ignores inner 3-backtick closer",
			input: "````md\n```go\n> [!WARNING]\n```\n````\noutside",
			want:  []string{"outside"},
		},
		{
			name:  "single-line inline triple backticks are treated as prose",
			input: "Use ```[!WARNING]``` inline",
			want:  []string{"Use ```[!WARNING]``` inline"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			ForEachNonFencedLine(tt.input, func(line string) bool {
				got = append(got, line)
				return true
			})
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestScanAndHasGotchaSignal_TableDriven(t *testing.T) {
	tests := []struct {
		name         string
		metadata     []string
		content      string
		wantAdmon    string
		wantHeading  string
		wantSignal   bool
	}{
		{
			name:       "ignores fenced warning example and [!IMPORTANT]",
			metadata:   []string{"Markdown Guide", "Alerts"},
			content:    "> [!IMPORTANT]\n> Design note.\n\n```md\n> [!WARNING]\n> Demo inside fence.\n```",
			wantSignal: false,
		},
		{
			name:       "ignores inline backtick warning markers",
			metadata:   []string{"Syntax"},
			content:    "Wrap `[!WARNING]` or ```:::warning``` inline in docs.",
			wantSignal: false,
		},
		{
			name:       "word boundaries prevent substring false positives like rapid",
			metadata:   []string{"Rapid Prototyping"},
			content:    "Build rapidly without pitfalls? No, use plain setup.",
			wantSignal: true, // matches word "pitfalls"
		},
		{
			name:       "rapid alone stays false",
			metadata:   []string{"Rapid Start"},
			content:    "Get started rapidly with clean defaults.",
			wantSignal: false,
		},
		{
			name:        "detects non-fenced [!CAUTION] and gotcha heading",
			content:     "Intro.\n\n### Common Pitfalls ###\n\n> [!CAUTION]\n> Watch locks.",
			wantAdmon:   "[!caution]",
			wantHeading: "Common Pitfalls",
			wantSignal:  true,
		},
		{
			name:       "detects chinese caution and anti-pattern tokens",
			content:    "破坏性变更需慎用，避免反模式。",
			wantSignal: true,
		},
		{
			name:       "overly broad chinese terms like 注意力 or 状态迁移 stay false",
			metadata:   []string{"Attention Architecture", "状态迁移模型"},
			content:    "本节拆解 GPT2 注意力机制与组件状态迁移过程。",
			wantSignal: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scan := ScanGotchaSignals(tt.content)
			assert.Equal(t, tt.wantAdmon, scan.AdmonitionMarker)
			assert.Equal(t, tt.wantHeading, scan.GotchaHeading)
			assert.Equal(t, tt.wantSignal, HasGotchaSignal(tt.content, tt.metadata...))
		})
	}

	t.Run("GotchaPgRegexPattern stays aligned with Go gotcha tokens", func(t *testing.T) {
		pgCompat := strings.ReplaceAll(GotchaPgRegexPattern, `\y`, `\b`)
		re, err := regexp.Compile("(?i)" + pgCompat)
		require.NoError(t, err)
		for tok := range gotchaWordTokens {
			assert.True(t, re.MatchString(tok), "word token %q missing from GotchaPgRegexPattern", tok)
		}
		for _, tok := range gotchaCJKTokens {
			assert.True(t, re.MatchString(tok), "CJK token %q missing from GotchaPgRegexPattern", tok)
		}
		assert.True(t, re.MatchString("anti-pattern"))
		assert.True(t, re.MatchString("anti-patterns"))
	})
}
