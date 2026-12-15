package chapter

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdpat"
)

const (
	intentMaxTestContracts     = 4
	intentMaxAssertionsPerTest = 5
	intentMaxAuthorInvariant   = 6
	intentMaxRepoDocAnchors    = 2
	intentMaxCommitIntents     = 3
	intentMaxOutputChars       = 2600
)

type TestContract struct {
	TestName      string
	File          string
	StartLine     int
	EndLine       int
	TargetSymbols []string
	Assertions    []string
}

type AuthorInvariant struct {
	Symbol  string
	File    string
	Line    int
	Comment string
}

type RepoDocAnchor struct {
	File    string
	Heading string
	Excerpt string
}

type CommitIntent struct {
	File    string
	Sha     string
	Subject string
	Body    string
}

type ChapterIntentBrief struct {
	TestContracts    []TestContract
	AuthorInvariants []AuthorInvariant
	RepoDocAnchors   []RepoDocAnchor
	CommitIntents    []CommitIntent
}

type IntentOptions struct {
	ChapterFiles  []string
	FocusSymbols  []string
	SymbolsByFile map[string][]cognitive.SymbolEntry
	ReadFile      func(cleanPath string) (string, bool)
	RepoTreePaths []string
	CommitIntents []CommitIntent
}

// Mines first-hand design intent strictly from artifacts already present in the repository tarball:
// unit test behavioral contracts, author doc-comments on core symbols, and co-located repo docs.
func BuildChapterIntentBrief(opts IntentOptions) ChapterIntentBrief {
	var brief ChapterIntentBrief
	if opts.ReadFile == nil || len(opts.ChapterFiles) == 0 {
		return brief
	}

	focusSet := make(map[string]bool, len(opts.FocusSymbols))
	for _, s := range opts.FocusSymbols {
		s = strings.TrimSpace(s)
		if len(s) >= 3 {
			focusSet[s] = true
		}
	}
	if len(focusSet) == 0 {
		for _, raw := range opts.ChapterFiles {
			clean, _ := mdpat.SplitPathAnchor(raw)
			for _, sym := range opts.SymbolsByFile[clean] {
				if len(sym.Name) >= 3 {
					focusSet[sym.Name] = true
				}
			}
		}
	}

	cleanFiles := make([]string, 0, len(opts.ChapterFiles))
	chapterDirs := make(map[string]bool)
	seenFile := make(map[string]bool)
	for _, raw := range opts.ChapterFiles {
		clean, _ := mdpat.SplitPathAnchor(raw)
		if clean == "" || seenFile[clean] {
			continue
		}
		seenFile[clean] = true
		cleanFiles = append(cleanFiles, clean)
		dir := path.Dir(clean)
		if dir != "" {
			chapterDirs[dir] = true
			if dir != "." {
				if parent := path.Dir(dir); parent != "." && parent != "" {
					chapterDirs[parent] = true
				}
			}
		}
	}

	brief.AuthorInvariants = extractAuthorInvariants(cleanFiles, focusSet, opts.SymbolsByFile, opts.ReadFile)
	brief.TestContracts = extractTestContracts(cleanFiles, chapterDirs, focusSet, opts.RepoTreePaths, opts.ReadFile)
	brief.RepoDocAnchors = extractRepoDocAnchors(chapterDirs, focusSet, opts.RepoTreePaths, opts.ReadFile)
	for _, ci := range opts.CommitIntents {
		if strings.TrimSpace(ci.Subject) == "" || strings.TrimSpace(ci.Body) == "" {
			continue
		}
		brief.CommitIntents = append(brief.CommitIntents, CommitIntent{
			File:    ci.File,
			Sha:     ci.Sha,
			Subject: clampBriefText(ci.Subject, 100),
			Body:    clampBriefText(ci.Body, 220),
		})
		if len(brief.CommitIntents) >= intentMaxCommitIntents {
			break
		}
	}
	return brief
}

func extractAuthorInvariants(
	cleanFiles []string,
	focusSet map[string]bool,
	symbolsByFile map[string][]cognitive.SymbolEntry,
	readFile func(string) (string, bool),
) []AuthorInvariant {
	type cand struct {
		inv   AuthorInvariant
		score int
	}
	var cands []cand
	seen := make(map[string]bool)

	for _, f := range cleanFiles {
		raw, ok := readFile(f)
		if !ok || raw == "" {
			continue
		}
		lines := strings.Split(raw, "\n")

		// 1. Doc comments directly above core symbols in the file (or Python docstrings immediately inside def/class).
		for _, sym := range symbolsByFile[f] {
			if sym.StartLine < 1 || sym.StartLine > len(lines) {
				continue
			}
			doc := ""
			if sym.StartLine > 1 {
				doc = collectPrecedingDocComment(lines, sym.StartLine-1)
			}
			if len(doc) < 35 && strings.HasSuffix(strings.ToLower(f), ".py") {
				if pyDoc := collectPythonDocstring(lines, sym.StartLine-1, sym.EndLine); len(pyDoc) > len(doc) {
					doc = pyDoc
				}
			}
			if len(doc) < 35 {
				continue
			}
			sc := len(doc) / 20
			if focusSet[sym.Name] {
				sc += 12
			}
			if hasInvariantLanguage(doc) {
				sc += 10
			}
			key := f + "#" + sym.Name
			if seen[key] {
				continue
			}
			seen[key] = true
			cands = append(cands, cand{
				inv: AuthorInvariant{
					Symbol:  sym.Name,
					File:    f,
					Line:    sym.StartLine,
					Comment: clampBriefText(doc, 220),
				},
				score: sc,
			})
		}

		// 2. Field/member invariant doc comments inside focus types AND inline NOTE/WARNING/HACK caveats inside focus functions.
		for _, sym := range symbolsByFile[f] {
			if !focusSet[sym.Name] || sym.StartLine <= 0 || sym.EndLine <= sym.StartLine {
				continue
			}
			k := strings.ToLower(sym.Kind)
			isTypeKind := k == "type" || k == "class" || k == "struct" || k == "enum" || k == "interface"
			isFuncKind := k == "function" || k == "method" || k == "func"
			if !isTypeKind && !isFuncKind {
				continue
			}
			end := sym.EndLine
			if end > len(lines) {
				end = len(lines)
			}
			for i := sym.StartLine; i < end; i++ {
				t := strings.TrimSpace(lines[i])
				if !strings.HasPrefix(t, "///") && !strings.HasPrefix(t, "/*") && !strings.HasPrefix(t, "//") && !strings.HasPrefix(t, "#") {
					continue
				}
				doc := collectDocRunForward(lines, i, end)
				if len(doc) < 40 {
					continue
				}
				isCaveat := hasAuthorCaveatMarker(doc)
				if isFuncKind && !isCaveat {
					continue
				}
				if isTypeKind && !isCaveat && !hasInvariantLanguage(doc) {
					continue
				}
				key := fmt.Sprintf("%s:%d", f, i+1)
				if seen[key] {
					continue
				}
				seen[key] = true
				score := 16
				if isCaveat {
					score = 19
				}
				cands = append(cands, cand{
					inv: AuthorInvariant{
						Symbol:  sym.Name,
						File:    f,
						Line:    i + 1,
						Comment: clampBriefText(doc, 220),
					},
					score: score,
				})
				// Skip past this comment block.
				for i+1 < end {
					nt := strings.TrimSpace(lines[i+1])
					if strings.HasPrefix(nt, "///") || strings.HasPrefix(nt, "//") || strings.HasPrefix(nt, "*") || strings.HasPrefix(nt, "#") {
						i++
					} else {
						break
					}
				}
			}
		}
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		if cands[i].inv.File != cands[j].inv.File {
			return cands[i].inv.File < cands[j].inv.File
		}
		return cands[i].inv.Line < cands[j].inv.Line
	})

	out := make([]AuthorInvariant, 0, min(len(cands), intentMaxAuthorInvariant))
	for _, c := range cands {
		out = append(out, c.inv)
		if len(out) >= intentMaxAuthorInvariant {
			break
		}
	}
	return out
}

func collectPrecedingDocComment(lines []string, symLineIdx int) string {
	var collected []string
	for i := symLineIdx - 1; i >= 0 && i >= symLineIdx-12; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			if len(collected) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(t, "#[") || strings.HasPrefix(t, "@") {
			continue
		}
		if strings.HasPrefix(t, "///") {
			collected = append(collected, strings.TrimSpace(strings.TrimPrefix(t, "///")))
			continue
		}
		if strings.HasPrefix(t, "//") {
			collected = append(collected, strings.TrimSpace(strings.TrimPrefix(t, "//")))
			continue
		}
		if strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "#!") && !strings.HasPrefix(t, "#[") {
			collected = append(collected, strings.TrimSpace(strings.TrimPrefix(t, "#")))
			continue
		}
		if strings.HasPrefix(t, "*") || strings.HasPrefix(t, "/**") || strings.HasSuffix(t, "*/") {
			cleaned := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(t, "/**"), "*"), "*/"))
			if cleaned != "" {
				collected = append(collected, cleaned)
			}
			continue
		}
		break
	}
	for l, r := 0, len(collected)-1; l < r; l, r = l+1, r-1 {
		collected[l], collected[r] = collected[r], collected[l]
	}
	return strings.TrimSpace(strings.Join(collected, " "))
}

func collectDocRunForward(lines []string, startIdx, limit int) string {
	var parts []string
	inBlock := false
	for i := startIdx; i < limit && i < startIdx+8; i++ {
		t := strings.TrimSpace(lines[i])
		if inBlock {
			endIdx := strings.Index(t, "*/")
			chunk := t
			if endIdx >= 0 {
				chunk = t[:endIdx]
			}
			cleaned := strings.TrimSpace(strings.TrimPrefix(chunk, "*"))
			if cleaned != "" {
				parts = append(parts, cleaned)
			}
			if endIdx >= 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(t, "///") {
			parts = append(parts, strings.TrimSpace(strings.TrimPrefix(t, "///")))
		} else if strings.HasPrefix(t, "//") {
			parts = append(parts, strings.TrimSpace(strings.TrimPrefix(t, "//")))
		} else if strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "#!") && !strings.HasPrefix(t, "#[") {
			parts = append(parts, strings.TrimSpace(strings.TrimPrefix(t, "#")))
		} else if strings.HasPrefix(t, "/*") {
			body := strings.TrimPrefix(strings.TrimPrefix(t, "/**"), "/*")
			endIdx := strings.Index(body, "*/")
			if endIdx >= 0 {
				cleaned := strings.TrimSpace(strings.TrimPrefix(body[:endIdx], "*"))
				if cleaned != "" {
					parts = append(parts, cleaned)
				}
				break
			}
			inBlock = true
			cleaned := strings.TrimSpace(strings.TrimPrefix(body, "*"))
			if cleaned != "" {
				parts = append(parts, cleaned)
			}
		} else if strings.HasPrefix(t, "*") {
			cleaned := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(t, "*"), "*/"))
			if cleaned != "" {
				parts = append(parts, cleaned)
			}
		} else {
			break
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func collectPythonDocstring(lines []string, symLineIdx, endLine int) string {
	limit := min(len(lines), symLineIdx+16)
	if endLine > 0 && endLine < limit {
		limit = endLine
	}
	// Find the colon closing the def/class signature, then inspect the first non-empty body line.
	bodyStart := -1
	for i := symLineIdx; i < limit; i++ {
		if strings.HasSuffix(strings.TrimSpace(lines[i]), ":") {
			bodyStart = i + 1
			break
		}
	}
	if bodyStart < 0 || bodyStart >= limit {
		return ""
	}
	for bodyStart < limit && strings.TrimSpace(lines[bodyStart]) == "" {
		bodyStart++
	}
	if bodyStart >= limit {
		return ""
	}
	first := strings.TrimSpace(lines[bodyStart])
	var quote string
	switch {
	case strings.HasPrefix(first, `"""`):
		quote = `"""`
	case strings.HasPrefix(first, `'''`):
		quote = `'''`
	default:
		return ""
	}
	rest := strings.TrimPrefix(first, quote)
	if idx := strings.Index(rest, quote); idx >= 0 {
		return strings.TrimSpace(rest[:idx])
	}
	var parts []string
	if t := strings.TrimSpace(rest); t != "" {
		parts = append(parts, t)
	}
	for i := bodyStart + 1; i < limit; i++ {
		t := strings.TrimSpace(lines[i])
		if idx := strings.Index(t, quote); idx >= 0 {
			if before := strings.TrimSpace(t[:idx]); before != "" {
				parts = append(parts, before)
			}
			break
		}
		if t != "" {
			parts = append(parts, t)
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func hasAuthorCaveatMarker(doc string) bool {
	lower := strings.ToLower(doc)
	for _, marker := range []string{
		"note:", "note that", "warning:", "caution:", "hack:", "xxx:", "fixme:",
		"important:", "safety:", "caveat:", "trade-off", "tradeoff",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func hasInvariantLanguage(doc string) bool {
	lower := strings.ToLower(doc)
	for _, signal := range []string{
		"invariant", "never ", "must ", "serializ", "deadlock", "lock", "without blocking",
		"before ", "after ", "separate from", "order", "cancel", "interrupt", "drain",
		"clamp", "guarantee", "ensure", "prevent", "race", "atomic", "idempotent", "why",
	} {
		if strings.Contains(lower, signal) {
			return true
		}
	}
	return false
}

func extractTestContracts(
	cleanFiles []string,
	chapterDirs map[string]bool,
	focusSet map[string]bool,
	repoTreePaths []string,
	readFile func(string) (string, bool),
) []TestContract {
	if len(focusSet) == 0 {
		return nil
	}

	// Candidate files: inline tests inside chapter files + sibling test files in the same package/dir.
	testCandidates := make([]string, 0, len(cleanFiles)+8)
	seenCand := make(map[string]bool)
	for _, f := range cleanFiles {
		seenCand[f] = true
		testCandidates = append(testCandidates, f)
	}
	for _, p := range repoTreePaths {
		if seenCand[p] || cognitive.IsGeneratedCodeArtifact(p) || !isTestFilePath(p) {
			continue
		}
		dir := path.Dir(p)
		parent := path.Dir(dir)
		// Avoid letting root-level "." pull in tests from unrelated nested sub-packages.
		matchedDir := chapterDirs[dir] || (parent != "." && chapterDirs[parent])
		if matchedDir {
			seenCand[p] = true
			testCandidates = append(testCandidates, p)
			if len(testCandidates) >= len(cleanFiles)+12 {
				break
			}
		}
	}

	type scoredContract struct {
		contract TestContract
		score    int
	}
	var found []scoredContract
	seenName := make(map[string]bool)

	for _, f := range testCandidates {
		raw, ok := readFile(f)
		if !ok || raw == "" {
			continue
		}
		lines := strings.Split(raw, "\n")
		isDedicatedTest := isTestFilePath(f)
		spans := scanTestFunctionSpans(lines, f, isDedicatedTest)
		for _, sp := range spans {
			if seenName[f+"#"+sp.name] {
				continue
			}
			body := lines[sp.startIdx : sp.endIdx+1]
			matchedSyms := matchFocusInLines(body, focusSet)
			if len(matchedSyms) == 0 {
				continue
			}
			assertions := extractAssertionLines(body)
			if len(assertions) == 0 {
				continue
			}
			seenName[f+"#"+sp.name] = true
			found = append(found, scoredContract{
				contract: TestContract{
					TestName:      sp.name,
					File:          f,
					StartLine:     sp.startIdx + 1,
					EndLine:       sp.endIdx + 1,
					TargetSymbols: matchedSyms,
					Assertions:    assertions,
				},
				score: len(matchedSyms)*10 + len(assertions)*3,
			})
		}
	}

	sort.SliceStable(found, func(i, j int) bool {
		if found[i].score != found[j].score {
			return found[i].score > found[j].score
		}
		if found[i].contract.File != found[j].contract.File {
			return found[i].contract.File < found[j].contract.File
		}
		return found[i].contract.StartLine < found[j].contract.StartLine
	})

	out := make([]TestContract, 0, min(len(found), intentMaxTestContracts))
	for _, f := range found {
		out = append(out, f.contract)
		if len(out) >= intentMaxTestContracts {
			break
		}
	}
	return out
}

type testFnSpan struct {
	name     string
	startIdx int
	endIdx   int
}

func isTestFilePath(p string) bool {
	base := strings.ToLower(path.Base(p))
	lower := strings.ToLower(p)
	return strings.HasSuffix(base, "_test.go") ||
		strings.Contains(base, ".test.") ||
		strings.Contains(base, ".spec.") ||
		strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py") ||
		strings.HasSuffix(base, "_test.py") ||
		strings.HasSuffix(base, "_test.rs") ||
		strings.Contains(lower, "/tests/")
}

func scanTestFunctionSpans(lines []string, filePath string, isDedicatedTest bool) []testFnSpan {
	ext := strings.ToLower(path.Ext(filePath))
	var spans []testFnSpan

	switch ext {
	case ".rs":
		inCfgTest := isDedicatedTest
		for i := 0; i < len(lines); i++ {
			t := strings.TrimSpace(lines[i])
			if strings.Contains(t, "cfg(test)") {
				inCfgTest = true
				continue
			}
			isTestAttr := strings.HasPrefix(t, "#[") && (strings.Contains(t, "test]") || strings.Contains(t, "::test") || strings.Contains(t, "rstest"))
			if isTestAttr || (inCfgTest && (strings.HasPrefix(t, "fn test_") || strings.HasPrefix(t, "async fn test_"))) {
				fnIdx := i
				if isTestAttr {
					for fnIdx+1 < len(lines) && fnIdx-i < 6 {
						fnIdx++
						ft := strings.TrimSpace(lines[fnIdx])
						if strings.Contains(ft, "fn ") {
							break
						}
					}
				}
				name := parseFnNameAfterKeyword(lines[fnIdx], "fn ")
				if name == "" {
					continue
				}
				endIdx := scanBraceBlockEnd(lines, fnIdx, 60)
				spans = append(spans, testFnSpan{name: name, startIdx: fnIdx, endIdx: endIdx})
				i = endIdx
			}
		}
	case ".go":
		if !isDedicatedTest {
			return nil
		}
		for i := 0; i < len(lines); i++ {
			t := strings.TrimSpace(lines[i])
			if strings.HasPrefix(t, "func Test") {
				name := parseFnNameAfterKeyword(t, "func ")
				if name == "" {
					continue
				}
				endIdx := scanBraceBlockEnd(lines, i, 200)
				spans = append(spans, testFnSpan{name: name, startIdx: i, endIdx: endIdx})
				i = endIdx
			}
		}
	case ".ts", ".tsx", ".js", ".jsx":
		if !isDedicatedTest {
			return nil
		}
		for i := 0; i < len(lines); i++ {
			t := strings.TrimSpace(lines[i])
			if strings.HasPrefix(t, "it(") || strings.HasPrefix(t, "test(") {
				name := extractFirstQuotedString(t)
				if name == "" {
					continue
				}
				endIdx := scanBraceBlockEnd(lines, i, 60)
				spans = append(spans, testFnSpan{name: name, startIdx: i, endIdx: endIdx})
				i = endIdx
			}
		}
	case ".py":
		if !isDedicatedTest {
			return nil
		}
		for i := 0; i < len(lines); i++ {
			t := strings.TrimSpace(lines[i])
			if strings.HasPrefix(t, "def test_") || strings.HasPrefix(t, "async def test_") {
				name := parseFnNameAfterKeyword(t, "def ")
				if name == "" {
					continue
				}
				baseInd := len(lines[i]) - len(strings.TrimLeft(lines[i], " "))
				endIdx := i
				for j := i + 1; j < len(lines) && j-i < 60; j++ {
					jt := strings.TrimSpace(lines[j])
					if jt == "" {
						continue
					}
					if len(lines[j])-len(strings.TrimLeft(lines[j], " ")) <= baseInd {
						break
					}
					endIdx = j
				}
				spans = append(spans, testFnSpan{name: name, startIdx: i, endIdx: endIdx})
				i = endIdx
			}
		}
	}
	return spans
}

func parseFnNameAfterKeyword(line, kw string) string {
	idx := strings.Index(line, kw)
	if idx < 0 {
		return ""
	}
	rest := strings.TrimSpace(line[idx+len(kw):])
	end := 0
	for end < len(rest) {
		c := rest[end]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			end++
		} else {
			break
		}
	}
	return rest[:end]
}

func extractFirstQuotedString(line string) string {
	for _, q := range []byte{'\'', '"', '`'} {
		i := strings.IndexByte(line, q)
		if i < 0 {
			continue
		}
		j := strings.IndexByte(line[i+1:], q)
		if j > 0 {
			return line[i+1 : i+1+j]
		}
	}
	return ""
}

func scanBraceBlockEnd(lines []string, startIdx, maxSpan int) int {
	depth := 0
	seenOpen := false
	limit := min(len(lines)-1, startIdx+maxSpan)
	for i := startIdx; i <= limit; i++ {
		for _, ch := range lines[i] {
			if ch == '{' {
				depth++
				seenOpen = true
			} else if ch == '}' {
				depth--
			}
		}
		if seenOpen && depth <= 0 {
			return i
		}
	}
	return limit
}

func matchFocusInLines(body []string, focusSet map[string]bool) []string {
	seen := make(map[string]bool)
	for _, l := range body {
		for _, tok := range extractIdentWords(l) {
			if focusSet[tok] {
				seen[tok] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func extractIdentWords(line string) []string {
	var out []string
	start := -1
	for i := 0; i < len(line); i++ {
		c := line[i]
		isIdent := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
		if isIdent {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			if i-start >= 3 {
				out = append(out, line[start:i])
			}
			start = -1
		}
	}
	if start >= 0 && len(line)-start >= 3 {
		out = append(out, line[start:])
	}
	return out
}

func hasAssertionToken(lower, token string) bool {
	offset := 0
	for {
		idx := strings.Index(lower[offset:], token)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		if pos == 0 {
			return true
		}
		prev := lower[pos-1]
		isIdent := (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9') || prev == '_' || prev == '.'
		if !isIdent {
			return true
		}
		offset = pos + len(token)
	}
}

func isAssertionLine(trimmed string) bool {
	if trimmed == "" ||
		strings.HasPrefix(trimmed, "//") ||
		strings.HasPrefix(trimmed, "#") ||
		strings.HasPrefix(trimmed, "/*") ||
		strings.HasPrefix(trimmed, "*") {
		return false
	}
	lower := strings.ToLower(trimmed)
	return strings.HasPrefix(lower, "assert") ||
		hasAssertionToken(lower, "t.error(") ||
		hasAssertionToken(lower, "t.errorf(") ||
		hasAssertionToken(lower, "t.fatal(") ||
		hasAssertionToken(lower, "t.fatalf(") ||
		hasAssertionToken(lower, "expect(") ||
		hasAssertionToken(lower, "require.") ||
		hasAssertionToken(lower, "assert.") ||
		strings.Contains(lower, "assert_eq!(") ||
		strings.Contains(lower, "assert_ne!(") ||
		strings.Contains(lower, "pytest.raises(")
}

func extractAssertionLines(body []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, l := range body {
		t := strings.TrimSpace(l)
		if !isAssertionLine(t) {
			continue
		}
		clamped := clampBriefText(t, 120)
		if seen[clamped] {
			continue
		}
		seen[clamped] = true
		out = append(out, clamped)
		if len(out) >= intentMaxAssertionsPerTest {
			break
		}
	}
	return out
}

func extractRepoDocAnchors(
	chapterDirs map[string]bool,
	focusSet map[string]bool,
	repoTreePaths []string,
	readFile func(string) (string, bool),
) []RepoDocAnchor {
	if len(repoTreePaths) == 0 || len(focusSet) == 0 {
		return nil
	}
	type docCand struct {
		anchor RepoDocAnchor
		score  int
	}
	var cands []docCand

	// Prioritize chapter-local readmes and root architecture docs, capping reads so huge docs/ trees
	// do not trigger hundreds of archive reads per chapter.
	const maxRepoDocCandidates = 24
	var localDocs, otherDocs []string
	for _, p := range repoTreePaths {
		lower := strings.ToLower(p)
		if !strings.HasSuffix(lower, ".md") && !strings.HasSuffix(lower, ".mdx") {
			continue
		}
		dir := path.Dir(p)
		if chapterDirs[dir] || lower == "readme.md" || lower == "architecture.md" {
			localDocs = append(localDocs, p)
		} else if strings.HasPrefix(lower, "docs/") {
			otherDocs = append(otherDocs, p)
		}
	}
	candidatePaths := make([]string, 0, min(maxRepoDocCandidates, len(localDocs)+len(otherDocs)))
	candidatePaths = append(candidatePaths, localDocs...)
	if len(candidatePaths) < maxRepoDocCandidates {
		rem := maxRepoDocCandidates - len(candidatePaths)
		if len(otherDocs) > rem {
			otherDocs = otherDocs[:rem]
		}
		candidatePaths = append(candidatePaths, otherDocs...)
	} else if len(candidatePaths) > maxRepoDocCandidates {
		candidatePaths = candidatePaths[:maxRepoDocCandidates]
	}

	for _, p := range candidatePaths {
		dir := path.Dir(p)
		raw, ok := readFile(p)
		if !ok || len(raw) < 40 {
			continue
		}
		heading, excerpt, hits := findBestDocParagraph(raw, focusSet)
		if hits == 0 || excerpt == "" {
			continue
		}
		sc := hits * 10
		if chapterDirs[dir] {
			sc += 8
		}
		cands = append(cands, docCand{
			anchor: RepoDocAnchor{
				File:    p,
				Heading: heading,
				Excerpt: clampBriefText(excerpt, 260),
			},
			score: sc,
		})
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].anchor.File < cands[j].anchor.File
	})

	out := make([]RepoDocAnchor, 0, min(len(cands), intentMaxRepoDocAnchors))
	for _, c := range cands {
		out = append(out, c.anchor)
		if len(out) >= intentMaxRepoDocAnchors {
			break
		}
	}
	return out
}

func findBestDocParagraph(raw string, focusSet map[string]bool) (string, string, int) {
	lines := strings.Split(raw, "\n")
	curHeading := ""
	var paraLines []string
	bestHeading, bestPara := "", ""
	bestHits := 0
	inFence := false

	flush := func() {
		if len(paraLines) == 0 {
			return
		}
		text := strings.TrimSpace(strings.Join(paraLines, " "))
		paraLines = nil
		if len(text) < 40 {
			return
		}
		hits := len(matchFocusInLines([]string{text}, focusSet))
		if hits > bestHits {
			bestHits = hits
			bestHeading = curHeading
			bestPara = text
		}
	}

	for _, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			inFence = !inFence
			flush()
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(t, "#") {
			flush()
			curHeading = strings.TrimSpace(strings.TrimLeft(t, "#"))
			continue
		}
		if t == "" {
			flush()
			continue
		}
		paraLines = append(paraLines, t)
	}
	flush()
	return bestHeading, bestPara, bestHits
}

func clampBriefText(s string, maxChars int) string {
	s = strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if maxChars <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxChars {
		return s
	}
	if maxChars <= 3 {
		return mdpat.TruncateRunes(s, maxChars, "")
	}
	return strings.TrimSpace(mdpat.TruncateRunes(s, maxChars-3, "")) + "..."
}

func FormatChapterIntentSection(brief ChapterIntentBrief) string {
	if len(brief.TestContracts) == 0 && len(brief.AuthorInvariants) == 0 && len(brief.RepoDocAnchors) == 0 && len(brief.CommitIntents) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("### First-Hand Design Intent & Invariants (Tests, Author Comments, Repo Docs)\n")
	sb.WriteString("Use these verified contracts and author-written invariants to explain WHY the implementation is structured this way and what breaks without it (do NOT paste test functions as production code slots):\n")

	if len(brief.TestContracts) > 0 {
		sb.WriteString("- Behavioral Contracts Verified by Tests:\n")
		for _, tc := range brief.TestContracts {
			fmt.Fprintf(&sb, "  - `%s` (`%s` L%d-L%d) guards `%s`: `%s`\n",
				tc.TestName, tc.File, tc.StartLine, tc.EndLine,
				strings.Join(tc.TargetSymbols, "`, `"),
				strings.Join(tc.Assertions, "; "),
			)
		}
	}

	if len(brief.AuthorInvariants) > 0 {
		sb.WriteString("- Author-Documented Invariants:\n")
		for _, inv := range brief.AuthorInvariants {
			fmt.Fprintf(&sb, "  - `%s` (`%s:L%d`): %s\n", inv.Symbol, inv.File, inv.Line, inv.Comment)
		}
	}

	if len(brief.RepoDocAnchors) > 0 {
		sb.WriteString("- Repository Documentation Context:\n")
		for _, doc := range brief.RepoDocAnchors {
			loc := doc.File
			if doc.Heading != "" {
				loc += " § " + doc.Heading
			}
			fmt.Fprintf(&sb, "  - `%s`: %s\n", loc, doc.Excerpt)
		}
	}

	if len(brief.CommitIntents) > 0 {
		sb.WriteString("- Historical Design & Incident Rationale (Git History — weave naturally into WHY explanations where relevant; NEVER list commits as a standalone changelog section):\n")
		for _, ci := range brief.CommitIntents {
			shaTag := ""
			if ci.Sha != "" {
				shaTag = " @" + ci.Sha
			}
			fmt.Fprintf(&sb, "  - `%s`%s — %s: %s\n", ci.File, shaTag, ci.Subject, ci.Body)
		}
	}

	out := strings.TrimSpace(sb.String())
	if utf8.RuneCountInString(out) > intentMaxOutputChars {
		out = strings.TrimSpace(mdpat.TruncateRunes(out, intentMaxOutputChars-3, "")) + "..."
	}
	return out
}
