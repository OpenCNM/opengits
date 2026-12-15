package chapter

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/cluster"
	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdpat"
)

func ParseModuleSnapshots(raw any) []cluster.ModuleSnapshot {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []cluster.ModuleSnapshot:
		return v
	case []*cluster.ModuleSnapshot:
		res := make([]cluster.ModuleSnapshot, len(v))
		for i, item := range v {
			if item != nil {
				res[i] = *item
			}
		}
		return res
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		var list []cluster.ModuleSnapshot
		if err := json.Unmarshal(b, &list); err != nil {
			return nil
		}
		return list
	}
}

var (
	chapterDigitsRe = regexp.MustCompile(`\d+`)
	chapterMdxExtRe = mdpat.MdExtRe
)

func ResolveModuleSnapshotFromProfile(repoProfile map[string]any, docPath, docTitle string) *cluster.ModuleSnapshot {
	if repoProfile == nil {
		return nil
	}
	clustersRaw, ok := repoProfile["codeClusters"]
	if !ok || clustersRaw == nil {
		return nil
	}
	return ResolveModuleSnapshotFromList(ParseModuleSnapshots(clustersRaw), docPath, docTitle)
}

func ResolveModuleSnapshotFromList(list []cluster.ModuleSnapshot, docPath, docTitle string) *cluster.ModuleSnapshot {
	if len(list) == 0 {
		return nil
	}

	lastSegment := filepath.Base(docPath)
	if docPath == "" {
		lastSegment = ""
	}

	numMatch := chapterDigitsRe.FindString(lastSegment)
	if numMatch != "" {
		if order, err := strconv.Atoi(numMatch); err == nil && order > 0 {
			for _, c := range list {
				if c.ChapterNo == order {
					res := c
					return &res
				}
			}
			for _, c := range list {
				if c.TeachingOrder == order {
					res := c
					return &res
				}
			}
		}
	}

	rawSlug := chapterMdxExtRe.ReplaceAllString(lastSegment, "")
	cleanDocSlug := mdpat.SlugifyUnderscore(rawSlug)
	// Pure punctuation titles fall back to id_<hash> so empty slugs never match via Contains("", "").
	for _, c := range list {
		if strings.TrimSpace(c.Title) == "" {
			continue
		}
		if cleanDocSlug != "" {
			cleanTitle := mdpat.SlugifyUnderscore(c.Title)
			if cleanTitle != "" && (strings.Contains(cleanDocSlug, cleanTitle) || strings.Contains(cleanTitle, cleanDocSlug)) {
				res := c
				return &res
			}
		}
		if docTitle != "" {
			docTitleLower := strings.ToLower(docTitle)
			cTitleLower := strings.ToLower(c.Title)
			if strings.Contains(docTitleLower, cTitleLower) || strings.Contains(cTitleLower, docTitleLower) {
				res := c
				return &res
			}
		}
	}

	return nil
}

const maxArchiveFileReadBytes = 2 * 1024 * 1024

func ReadLocalArchiveFile(archiveRoot, owner, repo, shaOrBranch, p string) string {
	if archiveRoot == "" || owner == "" || repo == "" || shaOrBranch == "" || p == "" {
		return ""
	}
	base := filepath.Join(archiveRoot, owner, repo, shaOrBranch)
	full := filepath.Join(base, filepath.FromSlash(p))
	rel, err := filepath.Rel(base, full)
	if err != nil || strings.HasPrefix(rel, "..") {
		return ""
	}
	if b, err := os.ReadFile(full); err == nil {
		return string(b)
	}
	compactPath := archive.ResolveCompactArchivePath(archiveRoot, owner, repo, shaOrBranch)
	if cst, cerr := os.Stat(compactPath); cerr == nil && !cst.IsDir() {
		if content, rerr := archive.ReadSingleFileFromCompactArchive(compactPath, p, 0, 0, maxArchiveFileReadBytes); rerr == nil {
			return content
		}
	}
	return ""
}

// Keeps head-aligned snippet offsets so [File N#Lx-Ly] line numbers match physical file lines.
func PackModuleFilesFromArchive(archiveRoot, owner, repo, sha string, files []string) []armor.ArmorAllocatedSnippet {
	if len(files) == 0 {
		return nil
	}

	var compactMap map[string]string
	if archiveRoot != "" && owner != "" && repo != "" && sha != "" {
		base := filepath.Join(archiveRoot, owner, repo, sha)
		if st, err := os.Stat(base); err != nil || !st.IsDir() {
			compactPath := archive.ResolveCompactArchivePath(archiveRoot, owner, repo, sha)
			if cst, cerr := os.Stat(compactPath); cerr == nil && !cst.IsDir() {
				var cleanPaths []string
				seen := make(map[string]bool, len(files))
				for _, p := range files {
					cleanPath, _ := mdpat.SplitPathAnchor(p)
					if cleanPath == "" || strings.Contains(cleanPath, "\x00") || strings.Contains(cleanPath, "..") {
						continue
					}
					norm := strings.Trim(filepath.ToSlash(filepath.Clean("/"+strings.ReplaceAll(cleanPath, "\\", "/"))), "/")
					if norm != "" && norm != "." && !seen[norm] {
						seen[norm] = true
						cleanPaths = append(cleanPaths, norm)
					}
				}
				if len(cleanPaths) > 0 {
					if extracted, rerr := archive.ReadFilesFromCompactArchive(compactPath, cleanPaths, maxArchiveFileReadBytes); rerr == nil {
						compactMap = extracted
					}
				}
			}
		}
	}

	var rawFiles []armor.ArmorSourceFile
	for _, p := range files {
		cleanPath, anchor := mdpat.SplitPathAnchor(p)
		if cleanPath == "" {
			continue
		}
		var raw string
		if compactMap != nil {
			norm := strings.Trim(filepath.ToSlash(filepath.Clean("/"+strings.ReplaceAll(cleanPath, "\\", "/"))), "/")
			raw = compactMap[norm]
		} else {
			raw = ReadLocalArchiveFile(archiveRoot, owner, repo, sha, cleanPath)
		}
		if raw == "" {
			continue
		}
		totalLines := strings.Count(raw, "\n") + 1
		resolvedPath := p
		if anchor != "" {
			resolvedPath = mdpat.JoinPathAnchor(cleanPath, anchor)
		}
		rawFiles = append(rawFiles, armor.ArmorSourceFile{
			Path:       resolvedPath,
			TotalLines: totalLines,
			RawContent: raw,
		})
	}
	if len(rawFiles) == 0 {
		return nil
	}
	return armor.AllocateBalancedSourceSnippets(rawFiles, chapterSourceBudgetChars)
}

// Keeps only the first AST declaration per symbol name because [File N#name] resolves to the first match.
func anchorSymbolEntries(entries []cognitive.SymbolEntry, limit int) []cognitive.SymbolEntry {
	if len(entries) == 0 || limit <= 0 {
		return nil
	}
	syms := make([]cognitive.SymbolEntry, 0, min(len(entries), limit))
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if entry.Name == "" || entry.StartLine <= 0 || entry.EndLine < entry.StartLine || seen[entry.Name] {
			continue
		}
		seen[entry.Name] = true
		syms = append(syms, entry)
		if len(syms) >= limit {
			break
		}
	}
	return syms
}

func BuildFilesSummary(snippets []armor.ArmorAllocatedSnippet, opts EvidenceOptions) string {
	if len(snippets) == 0 {
		return ""
	}
	var parts []string
	for idx, f := range snippets {
		cleanPath, anchor := mdpat.SplitPathAnchor(f.Path)
		header := fmt.Sprintf("[File %d] %s (%d lines)", idx+1, cleanPath, f.TotalLines)
		if anchor != "" {
			header = fmt.Sprintf("[File %d] %s (focus: %s, %d lines)", idx+1, cleanPath, anchor, f.TotalLines)
		}
		ev := buildFileEvidence(idx+1, f, cleanPath, anchor, opts)
		hint := formatSlotAnchorsHint(idx+1, cleanPath, ev.visibleSymbols, opts)
		parts = append(parts, fmt.Sprintf("%s%s\n%s", header, hint, ev.body))
	}
	return strings.Join(parts, "\n\n")
}

func slotAnchorsHint(fileIndex int, cleanPath string, opts EvidenceOptions) string {
	return formatSlotAnchorsHint(fileIndex, cleanPath, anchorSymbolsFor(cleanPath, opts), opts)
}

func formatSlotAnchorsHint(fileIndex int, cleanPath string, symbols []cognitive.SymbolEntry, opts EvidenceOptions) string {
	if len(symbols) == 0 {
		return ""
	}
	tags := make([]string, 0, len(symbols))
	for _, s := range symbols {
		tags = append(tags, fmt.Sprintf("[File %d#%s]", fileIndex, s.Name))
	}
	label := "Valid slot anchors — cite only the ones you teach"
	if opts.Ranks != nil && opts.Ranks[cleanPath].HasSignal {
		label = "Valid slot anchors, most central first — cite only the ones you teach"
	}
	return fmt.Sprintf("\n(%s: %s)", label, strings.Join(tags, ", "))
}

const (
	minEvidenceSliceLines    = 6
	evidenceOmitReserve      = 96
	astOutlineMaxItems       = 16
	astOutlineMaxSigRunes    = 100
	astFallbackMinBudgetChar = 450
)

type fileEvidenceResult struct {
	body           string
	visibleSymbols []cognitive.SymbolEntry
}

func fileEvidence(fileIndex int, f armor.ArmorAllocatedSnippet, cleanPath string, opts EvidenceOptions) string {
	return buildFileEvidence(fileIndex, f, cleanPath, "", opts).body
}

func buildFileEvidence(fileIndex int, f armor.ArmorAllocatedSnippet, cleanPath, focusAnchor string, opts EvidenceOptions) fileEvidenceResult {
	anchors := anchorSymbolsFor(cleanPath, opts)
	legacy := "```\n" + f.Snippet + "\n```"
	if opts.ReadFile == nil {
		return fileEvidenceResult{
			body:           legacy,
			visibleSymbols: visibleSymbolsInSnippet(anchors, f.Snippet, f.TotalLines),
		}
	}
	raw, ok := opts.ReadFile(cleanPath)
	if !ok || len(raw) <= len(f.Snippet) {
		totalLines := f.TotalLines
		if ok {
			rawLines := strings.Count(raw, "\n") + 1
			if rawLines > totalLines {
				totalLines = rawLines
			}
		}
		return fileEvidenceResult{
			body:           legacy,
			visibleSymbols: visibleSymbolsInSnippet(anchors, f.Snippet, totalLines),
		}
	}

	hasSignal := opts.Ranks != nil && opts.Ranks[cleanPath].HasSignal
	candidates := candidateEvidenceSymbols(cleanPath, focusAnchor, hasSignal, opts)
	if len(candidates) == 0 {
		return fileEvidenceResult{
			body:           legacy,
			visibleSymbols: visibleSymbolsInSnippet(anchors, f.Snippet, f.TotalLines),
		}
	}

	lang := armor.DetectSourceLanguage(cleanPath)
	lines := strings.Split(raw, "\n")
	budget := len(f.Snippet)
	if !hasSignal && budget < astFallbackMinBudgetChar {
		return fileEvidenceResult{
			body:           legacy,
			visibleSymbols: visibleSymbolsInSnippet(anchors, f.Snippet, f.TotalLines),
		}
	}

	headCap := min(evidenceHeadWindowChars, max(budget/2, 400))
	if !hasSignal {
		headCap = min(1200, max(budget/4, 280))
	}
	if headCap > budget {
		headCap = budget
	}
	head := headWindow(raw, headCap)
	headEndLine := countLinesInWindow(head)

	var outline string
	remaining := budget - len(head)
	headHeaderOverhead := len("File head (imports and module setup):\n```") + len(lang) + len("\n\n```\n\n")
	if !hasSignal {
		outline = buildAstSymbolOutline(candidates, lines, min(900, max(budget/5, 240)))
		remaining = budget - len(head) - headHeaderOverhead - len(outline)
		if outline != "" && remaining < evidenceBlockOverhead+80 {
			outline = ""
			remaining = budget - len(head) - headHeaderOverhead
		}
	}

	var blocks strings.Builder
	used := 0
	emitted := make([]cognitive.SymbolEntry, 0, len(candidates))
	for _, s := range candidates {
		if s.StartLine < 1 || s.EndLine < s.StartLine || s.EndLine > len(lines) {
			continue
		}
		if !hasSignal && s.StartLine <= headEndLine {
			continue
		}
		if nestedInAny(emitted, s) {
			continue
		}
		symLines := lines[s.StartLine-1 : s.EndLine]
		rawSym := strings.Join(symLines, "\n")
		aspect := armor.AspectAuto
		if isGiantContainerSymbol(s) {
			aspect = armor.AspectContract
		}
		body := armor.SliceCodeByAspect(rawSym, s.Name, lang, aspect, s.StartLine, s.EndLine, evidenceMaxLinesPerSymbol)
		cost := len(body) + evidenceBlockOverhead
		if used > 0 {
			if used+cost > remaining {
				break
			}
		} else if cost > remaining {
			shrunkBody, shrunkAspect, shrunkOk := shrinkFirstEvidenceBlock(symLines, rawSym, s, lang, aspect, remaining)
			if !shrunkOk {
				continue
			}
			body = shrunkBody
			aspect = shrunkAspect
			cost = len(body) + evidenceBlockOverhead
		}
		fmt.Fprintf(&blocks, "Evidence %d — [File %d#%s] (L%d-L%d)\n```%s\n%s\n```\n\n",
			len(emitted)+1, fileIndex, s.Name, s.StartLine, s.EndLine, lang, body)
		used += cost
		covered := s
		covered.EndLine = coveredSymbolEndLine(s, symLines, body, aspect)
		emitted = append(emitted, covered)
	}
	if len(emitted) == 0 {
		if !hasSignal && outline != "" {
			visInHead := filterVisibleAnchorSymbols(anchors, headEndLine, nil)
			if len(visInHead) > 0 {
				if leftover := budget - len(head) - headHeaderOverhead - len(outline); leftover > 0 {
					head = headWindow(raw, len(head)+leftover)
				}
				body := fmt.Sprintf("File head (imports and module setup):\n```%s\n%s\n```\n\n%s",
					lang, head, outline)
				return fileEvidenceResult{
					body:           body,
					visibleSymbols: filterVisibleAnchorSymbols(anchors, countLinesInWindow(head), nil),
				}
			}
		}
		return fileEvidenceResult{
			body:           legacy,
			visibleSymbols: visibleSymbolsInSnippet(anchors, f.Snippet, f.TotalLines),
		}
	}

	leftover := budget - len(head) - used
	if !hasSignal {
		leftover = budget - len(head) - headHeaderOverhead - len(outline) - used
	}
	if leftover > 0 {
		head = headWindow(raw, len(head)+leftover)
	}

	var out strings.Builder
	fmt.Fprintf(&out, "File head (imports and module setup):\n```%s\n%s\n```\n\n", lang, head)
	if outline != "" {
		out.WriteString(outline)
		out.WriteString("\n\n")
	}
	out.WriteString(strings.TrimRight(blocks.String(), "\n"))

	return fileEvidenceResult{
		body:           out.String(),
		visibleSymbols: filterVisibleAnchorSymbols(anchors, countLinesInWindow(head), emitted),
	}
}

func candidateEvidenceSymbols(cleanPath, focusAnchor string, hasSignal bool, opts EvidenceOptions) []cognitive.SymbolEntry {
	if hasSignal {
		return opts.Ranks[cleanPath].Symbols
	}
	var base []cognitive.SymbolEntry
	if opts.Ranks != nil && len(opts.Ranks[cleanPath].Symbols) > 0 {
		base = append(base, opts.Ranks[cleanPath].Symbols...)
	} else {
		base = append(base, opts.SymbolsByFile[cleanPath]...)
	}
	if len(base) == 0 {
		return nil
	}
	// Deduplicate by symbol name (first valid declaration) to align with [File N#name] resolution.
	deduped := anchorSymbolEntries(base, len(base))
	if len(deduped) == 0 {
		return nil
	}
	sort.SliceStable(deduped, func(i, j int) bool {
		a, b := deduped[i], deduped[j]
		if focusAnchor != "" {
			af := strings.EqualFold(a.Name, focusAnchor)
			bf := strings.EqualFold(b.Name, focusAnchor)
			if af != bf {
				return af
			}
		}
		if a.Golden != b.Golden {
			return a.Golden
		}
		if a.Importers != b.Importers {
			return a.Importers > b.Importers
		}
		if a.Exported != b.Exported {
			return a.Exported
		}
		return false
	})
	return deduped
}

func buildAstSymbolOutline(symbols []cognitive.SymbolEntry, lines []string, maxChars int) string {
	if len(symbols) == 0 || maxChars < 96 {
		return ""
	}
	var b strings.Builder
	b.WriteString("AST symbol outline (no call edges; declarations):")
	written := 0
	var topLevel []cognitive.SymbolEntry
	for _, s := range symbols {
		if s.StartLine < 1 || s.EndLine < s.StartLine || s.EndLine > len(lines) {
			continue
		}
		if nestedInAny(topLevel, s) {
			continue
		}
		topLevel = append(topLevel, s)
		sig := strings.TrimSpace(lines[s.StartLine-1])
		if runes := []rune(sig); len(runes) > astOutlineMaxSigRunes {
			sig = string(runes[:astOutlineMaxSigRunes]) + "..."
		}
		entry := fmt.Sprintf("\n- %s (%s, L%d-L%d): %s", s.Name, s.Kind, s.StartLine, s.EndLine, sig)
		if b.Len()+len(entry) > maxChars {
			break
		}
		b.WriteString(entry)
		written++
		if written >= astOutlineMaxItems {
			break
		}
	}
	if written == 0 {
		return ""
	}
	return b.String()
}

func countLinesInWindow(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

func visibleSymbolsInSnippet(anchors []cognitive.SymbolEntry, snippet string, totalLines int) []cognitive.SymbolEntry {
	if len(anchors) == 0 || snippet == "" {
		return nil
	}
	snipLines := strings.Split(snippet, "\n")
	visLines := len(snipLines)
	isFull := totalLines > 0 && visLines >= totalLines
	lastLine := snipLines[visLines-1]
	hasTrailingNewline := strings.HasSuffix(snippet, "\n")

	out := make([]cognitive.SymbolEntry, 0, len(anchors))
	for _, s := range anchors {
		if s.StartLine < 1 || s.EndLine < s.StartLine {
			continue
		}
		if isFull {
			if s.StartLine <= totalLines {
				out = append(out, s)
			}
			continue
		}
		if s.StartLine < visLines || (s.StartLine == visLines && (hasTrailingNewline || strings.Contains(lastLine, s.Name))) {
			out = append(out, s)
		}
	}
	return out
}

func filterVisibleAnchorSymbols(anchors []cognitive.SymbolEntry, headEndLine int, emitted []cognitive.SymbolEntry) []cognitive.SymbolEntry {
	if len(anchors) == 0 {
		return nil
	}
	out := make([]cognitive.SymbolEntry, 0, len(anchors))
	for _, s := range anchors {
		if s.StartLine < 1 || s.EndLine < s.StartLine {
			continue
		}
		if s.StartLine <= headEndLine {
			out = append(out, s)
			continue
		}
		visible := false
		for _, cov := range emitted {
			if (s.Name == cov.Name && s.StartLine == cov.StartLine) ||
				(s.StartLine >= cov.StartLine && s.EndLine <= cov.EndLine) {
				visible = true
				break
			}
		}
		if visible {
			out = append(out, s)
		}
	}
	return out
}

func isGiantContainerSymbol(s cognitive.SymbolEntry) bool {
	return (s.Kind == "type" || s.Kind == "class") && (s.EndLine-s.StartLine+1) > evidenceMaxLinesPerSymbol
}

func shrinkFirstEvidenceBlock(symLines []string, rawSym string, s cognitive.SymbolEntry, lang string, aspect armor.CodeAspect, remaining int) (string, armor.CodeAspect, bool) {
	availBody := remaining - evidenceBlockOverhead
	if availBody <= 0 {
		return "", aspect, false
	}
	if aspect != armor.AspectContract {
		fitLines := fitEvidenceLineLimit(symLines, availBody-evidenceOmitReserve)
		if fitLines >= minEvidenceSliceLines {
			lineCap := min(fitLines+2, evidenceMaxLinesPerSymbol)
			if lineCap >= len(symLines) {
				lineCap = len(symLines) - 1
			}
			if lineCap >= minEvidenceSliceLines {
				shrunk := armor.SliceCodeByAspect(rawSym, s.Name, lang, aspect, s.StartLine, s.EndLine, lineCap)
				if len(shrunk)+evidenceBlockOverhead <= remaining {
					return shrunk, aspect, true
				}
			}
		}
	}
	contract := armor.SliceCodeByAspect(rawSym, s.Name, lang, armor.AspectContract, s.StartLine, s.EndLine, evidenceMaxLinesPerSymbol)
	if len(contract)+evidenceBlockOverhead <= remaining {
		return contract, armor.AspectContract, true
	}
	return "", aspect, false
}

func fitEvidenceLineLimit(symLines []string, maxChars int) int {
	if maxChars <= 0 {
		return 0
	}
	total := 0
	count := 0
	for i, line := range symLines {
		add := len(line)
		if i > 0 {
			add++
		}
		if total+add > maxChars {
			break
		}
		total += add
		count++
	}
	return count
}

func coveredSymbolEndLine(s cognitive.SymbolEntry, rawLines []string, body string, aspect armor.CodeAspect) int {
	bodyLines := strings.Split(body, "\n")
	if aspect == armor.AspectContract {
		n := len(bodyLines)
		if n > 0 && strings.TrimSpace(bodyLines[n-1]) == "// ... [contract truncated]" {
			n--
		}
		if n < 1 {
			n = 1
		}
		end := s.StartLine + n - 1
		if end > s.EndLine {
			return s.EndLine
		}
		return end
	}
	matched := 0
	for matched < len(bodyLines) && matched < len(rawLines) {
		if strings.TrimRight(bodyLines[matched], "\r") != strings.TrimRight(rawLines[matched], "\r") {
			break
		}
		matched++
	}
	if matched <= 0 {
		return s.StartLine
	}
	end := s.StartLine + matched - 1
	if end > s.EndLine {
		return s.EndLine
	}
	return end
}

func headWindow(raw string, n int) string {
	if n <= 0 || len(raw) == 0 {
		return ""
	}
	if n >= len(raw) {
		return strings.TrimRight(raw, "\n")
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(raw[cut]) {
		cut--
	}
	if cut <= 0 {
		return ""
	}
	if raw[cut-1] != '\n' {
		if i := strings.LastIndexByte(raw[:cut], '\n'); i > 0 {
			cut = i
		}
	}
	return strings.TrimRight(raw[:cut], "\n")
}

func nestedInAny(outer []cognitive.SymbolEntry, s cognitive.SymbolEntry) bool {
	for _, p := range outer {
		if s.StartLine >= p.StartLine && s.EndLine <= p.EndLine {
			return true
		}
	}
	return false
}
