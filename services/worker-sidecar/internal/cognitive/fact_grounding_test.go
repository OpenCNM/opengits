package cognitive

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVerifyFileGrounding_PathAnchors(t *testing.T) {
	index := GroundingIndex{
		Paths: []string{
			"src/index.ts",
			"src/utils/emitter.ts",
			"README.md",
			"test/emitter.test.ts",
		},
		SymbolsByFile: map[string][]SymbolEntry{
			"src/index.ts": {
				{Name: "mitt", Kind: "function", StartLine: 10, EndLine: 35, Exported: true},
				{Name: "Emitter", Kind: "type", StartLine: 2, EndLine: 8, Exported: true},
			},
		},
	}

	tests := []struct {
		name                 string
		claimedFiles         []string
		expectedValid        bool
		expectedGrounded     []string
		expectedHallucinated []string
		expectedWarningSub   []string
	}{
		{
			name: "exact match with anchor preserves path anchor",
			claimedFiles: []string{
				"src/index.ts#mitt",
				"README.md#Usage",
			},
			expectedValid: true,
			expectedGrounded: []string{
				"src/index.ts#mitt",
				"README.md#Usage",
			},
			expectedHallucinated: []string{},
		},
		{
			name: "suffix fuzzy alignment with anchor",
			claimedFiles: []string{
				"emitter.ts#on",
			},
			expectedValid: true,
			expectedGrounded: []string{
				"src/utils/emitter.ts#on",
			},
			expectedHallucinated: []string{},
			expectedWarningSub: []string{
				"Fuzzy-aligned 'emitter.ts#on' to grounded path 'src/utils/emitter.ts#on'",
			},
		},
		{
			name: "hallucinated file with anchor is rejected",
			claimedFiles: []string{
				"nonexistent.ts#foo",
			},
			expectedValid:        false,
			expectedGrounded:     []string{},
			expectedHallucinated: []string{"nonexistent.ts#foo"},
			expectedWarningSub: []string{
				"Hallucinated path 'nonexistent.ts#foo' rejected",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			verdict := VerifyFileGrounding(tt.claimedFiles, index)
			assert.Equal(t, tt.expectedValid, verdict.Valid)
			assert.Equal(t, tt.expectedGrounded, verdict.GroundedFiles)
			assert.Equal(t, tt.expectedHallucinated, verdict.HallucinatedFiles)
			for _, w := range tt.expectedWarningSub {
				found := false
				for _, actualW := range verdict.Warnings {
					if assert.Contains(t, actualW, w) {
						found = true
						break
					}
				}
				require.True(t, found, "warning substring not found: %s", w)
			}
		})
	}
}

func TestVerifySymbolGrounding_PathAnchors(t *testing.T) {
	index := GroundingIndex{
		Paths: []string{
			"src/index.ts",
			"README.md",
		},
		SymbolsByFile: map[string][]SymbolEntry{
			"src/index.ts": {
				{Name: "mitt", Kind: "function", StartLine: 10, EndLine: 35, Exported: true},
				{Name: "Emitter", Kind: "type", StartLine: 2, EndLine: 8, Exported: true},
			},
		},
	}

	line15 := 15
	tests := []struct {
		name                 string
		claims               []SymbolClaim
		expectedGroundedName []string
		expectedHalluName    []string
	}{
		{
			name: "symbol claim referencing file with anchor resolves correctly",
			claims: []SymbolClaim{
				{File: "src/index.ts#mitt", Symbol: "mitt", Line: &line15},
			},
			expectedGroundedName: []string{"mitt"},
			expectedHalluName:    []string{},
		},
		{
			name: "missing symbol in grounded file with anchor is hallucinated",
			claims: []SymbolClaim{
				{File: "src/index.ts#mitt", Symbol: "unknownFunc"},
			},
			expectedGroundedName: []string{},
			expectedHalluName:    []string{"unknownFunc"},
		},
		{
			name: "symbol claim referencing doc file (README.md) is grounded without AST symbol table",
			claims: []SymbolClaim{
				{File: "README.md#get_current_time", Symbol: "get_current_time"},
			},
			expectedGroundedName: []string{"get_current_time"},
			expectedHalluName:    []string{},
		},
		{
			name: "symbol claim referencing non-existent doc file is hallucinated",
			claims: []SymbolClaim{
				{File: "nonexistent.md#some_func", Symbol: "some_func"},
			},
			expectedGroundedName: []string{},
			expectedHalluName:    []string{"some_func"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			grounded, hallucinated, _ := VerifySymbolGrounding(tt.claims, index)
			groundedNames := make([]string, 0)
			for _, g := range grounded {
				groundedNames = append(groundedNames, g.Symbol)
			}
			halluNames := make([]string, 0)
			for _, h := range hallucinated {
				halluNames = append(halluNames, h.Symbol)
			}
			assert.Equal(t, tt.expectedGroundedName, groundedNames)
			assert.Equal(t, tt.expectedHalluName, halluNames)
		})
	}
}

func TestIsDocFile(t *testing.T) {
	assert.True(t, IsDocFile("README.md"))
	assert.True(t, IsDocFile("README"))
	assert.True(t, IsDocFile("docs/guide.markdown"))
	assert.True(t, IsDocFile("notes.txt"))
	assert.True(t, IsDocFile("docs/spec.rst"))
	assert.True(t, IsDocFile("doc.adoc"))
	assert.True(t, IsDocFile("paper.tex"))
	assert.True(t, IsDocFile("CHAPTER.mdx"))

	assert.False(t, IsDocFile("src/main.ts"))
	assert.False(t, IsDocFile("app.py"))
	assert.False(t, IsDocFile("main.go"))
	assert.False(t, IsDocFile("Cargo.toml"))
	assert.False(t, IsDocFile(""))
}

func TestExtractClaimedPathsFromMdx_FilterResidualHandles(t *testing.T) {
	mdx := `# Title
<!-- path: src/core/engine.ts -->
<!-- path: [1#create_tasks_prompt:core] -->

` + "```python // [1#create_tasks_prompt:core]" + `
pass
` + "```" + `

` + "```ts // [File 2#InitScheduler]" + `
pass
` + "```" + `

` + "```tsx // app/[id]/page.tsx" + `
export default function Page() {}
` + "```" + `

` + "```go // src/server.go#Start" + `
func Start() {}
` + "```" + `
`
	paths := ExtractClaimedPathsFromMdx(mdx)
	assert.Contains(t, paths, "src/core/engine.ts")
	assert.Contains(t, paths, "app/[id]/page.tsx")
	assert.Contains(t, paths, "src/server.go#Start")
	assert.NotContains(t, paths, "[1#create_tasks_prompt:core]")
	assert.NotContains(t, paths, "[File 2#InitScheduler]")
}

func linePtr(v int) *int {
	return &v
}

func TestVerifySymbolGrounding_LineBoundsAndDisambiguation(t *testing.T) {
	index := GroundingIndex{
		Paths: []string{
			"src/index.ts",
			"src/a/handler.ts",
			"src/b/handler.ts",
			"README.md",
		},
		SymbolsByFile: map[string][]SymbolEntry{
			"src/index.ts": {
				{Name: "mitt", Kind: "function", StartLine: 10, EndLine: 35, Exported: true},
				{Name: "init", Kind: "function", StartLine: 5, EndLine: 10},
				{Name: "init", Kind: "function", StartLine: 50, EndLine: 70},
			},
			"src/a/handler.ts": {
				{Name: "Other", Kind: "function", StartLine: 1, EndLine: 8},
			},
			"src/b/handler.ts": {
				{Name: "Run", Kind: "function", StartLine: 10, EndLine: 25},
			},
		},
		FileContents: map[string]string{
			"README.md": "line1\nline2\nline3\nline4\nline5\n",
		},
	}

	tests := []struct {
		name             string
		claims           []SymbolClaim
		wantAlignedFiles []string
		wantHallucinated int
	}{
		{
			name:             "exact AST start and end lines pass",
			claims:           []SymbolClaim{{File: "src/index.ts", Symbol: "mitt", Line: linePtr(10), EndLine: linePtr(35)}},
			wantAlignedFiles: []string{"src/index.ts"},
		},
		{
			name:             "sub-range inside AST symbol passes",
			claims:           []SymbolClaim{{File: "src/index.ts", Symbol: "mitt", Line: linePtr(12), EndLine: linePtr(30)}},
			wantAlignedFiles: []string{"src/index.ts"},
		},
		{
			name:             "end line past AST symbol rejected",
			claims:           []SymbolClaim{{File: "src/index.ts", Symbol: "mitt", Line: linePtr(12), EndLine: linePtr(99)}},
			wantHallucinated: 1,
		},
		{
			name:             "zero start line rejected",
			claims:           []SymbolClaim{{File: "src/index.ts", Symbol: "mitt", Line: linePtr(0), EndLine: linePtr(12)}},
			wantHallucinated: 1,
		},
		{
			name:             "inverted line range rejected",
			claims:           []SymbolClaim{{File: "src/index.ts", Symbol: "mitt", Line: linePtr(30), EndLine: linePtr(20)}},
			wantHallucinated: 1,
		},
		{
			name:             "duplicate symbol picks matching range entry",
			claims:           []SymbolClaim{{File: "src/index.ts", Symbol: "init", Line: linePtr(55), EndLine: linePtr(65)}},
			wantAlignedFiles: []string{"src/index.ts"},
		},
		{
			name:             "duplicate symbol fails when outside every entry",
			claims:           []SymbolClaim{{File: "src/index.ts", Symbol: "init", Line: linePtr(80), EndLine: linePtr(90)}},
			wantHallucinated: 1,
		},
		{
			name:             "doc file line bounds within file length pass",
			claims:           []SymbolClaim{{File: "README.md", Line: linePtr(2), EndLine: linePtr(5)}},
			wantAlignedFiles: []string{"README.md"},
		},
		{
			name:             "doc file line bounds exceeding file length rejected",
			claims:           []SymbolClaim{{File: "README.md", Line: linePtr(4), EndLine: linePtr(12)}},
			wantHallucinated: 1,
		},
		{
			name:             "ambiguous suffix resolves to file declaring symbol within bounds",
			claims:           []SymbolClaim{{File: "handler.ts", Symbol: "Run", Line: linePtr(12), EndLine: linePtr(18)}},
			wantAlignedFiles: []string{"src/b/handler.ts"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			aligned, hallucinated, _ := VerifySymbolGrounding(tt.claims, index)
			require.Len(t, hallucinated, tt.wantHallucinated)
			require.Len(t, aligned, len(tt.wantAlignedFiles))
			for i, wantFile := range tt.wantAlignedFiles {
				assert.Equal(t, wantFile, aligned[i].ResolvedFile)
			}
			if len(aligned) > 0 && len(tt.claims) > 0 && tt.claims[0].EndLine != nil {
				require.NotNil(t, aligned[0].EndLine)
				assert.Equal(t, *tt.claims[0].EndLine, *aligned[0].EndLine)
			}
		})
	}
}

func TestExtractClaimedPathsFromMdx_CitationsAndFilters(t *testing.T) {
	tests := []struct {
		name           string
		mdx            string
		wantContains   []string
		wantNotContain []string
	}{
		{
			name: "extracts resolved fences prose links backticks and CodeAnchor",
			mdx: "" +
				"See [engine](code:src/core/engine.ts:L1-L10) and [Start](#code:src/server.go#Start).\n" +
				"Inline `handler.ts#Run` and `src/util.go (L10-L20)` plus `<CodeAnchor file=\"ignored.ts\" />`.\n" +
				"<!-- <CodeAnchor file=\"commented.ts\" /> -->\n" +
				"<CodeAnchor file=\"src/a.ts\" lines=\"1-5\" />\n" +
				"<CodeAnchor path=\"src/b.ts\" symbol=\"Init\" />\n" +
				"<CodeAnchor href=\"code:src/c.ts:L10-L20\" />\n" +
				"\n```go // src/server.go#Start (L1-L8)\nfunc Start() {}\n```\n" +
				"\n```mermaid // fake.mmd\ngraph TD\n  A --> B\n```\n" +
				"\n```go // Step 1: initialize state\nconst x = 1\n```\n" +
				"\nRefs like `owner/repo#123` and `v1.0#section` stay ignored.\n",
			wantContains: []string{
				"src/core/engine.ts",
				"src/server.go#Start",
				"handler.ts#Run",
				"src/util.go",
				"src/a.ts",
				"src/b.ts#Init",
				"src/c.ts",
			},
			wantNotContain: []string{
				"ignored.ts",
				"commented.ts",
				"fake.mmd",
				"Step 1: initialize state",
				"owner/repo#123",
				"v1.0#section",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractClaimedPathsFromMdx(tt.mdx)
			for _, w := range tt.wantContains {
				assert.Contains(t, got, w)
			}
			for _, f := range tt.wantNotContain {
				assert.NotContains(t, got, f)
			}
		})
	}
}

func TestFormatGroundingFeedback_LineBoundsAndUnverifiedSnippets(t *testing.T) {
	report := GroundingReport{
		HallucinatedSymbols: []SymbolClaim{
			{File: "src/index.ts", Symbol: "mitt", Line: linePtr(12), EndLine: linePtr(99)},
		},
		UnverifiedSnippets: []SnippetGroundingError{
			{File: "src/index.ts", Reason: "line range (L999-L1050) outside archive bounds [1, 40]", Line: linePtr(999), EndLine: linePtr(1050)},
		},
	}

	fb := FormatGroundingFeedback(report)
	require.NotNil(t, fb)
	assert.Contains(t, *fb, "'mitt' (L12-L99)")
	assert.Contains(t, *fb, "in 'src/index.ts'")
	assert.Contains(t, *fb, "line range (L999-L1050) outside archive bounds [1, 40]")
}
