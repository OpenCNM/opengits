package cognitive

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/mdpat"
)

// Break ties deterministically: longest shared directory prefix, shallowest path, then lexicographic.
func PickDeterministicCandidate(candidates []string, currentFilePath string) string {
	if len(candidates) == 0 {
		return ""
	}
	if len(candidates) == 1 {
		return candidates[0]
	}

	normCurrent := strings.ReplaceAll(currentFilePath, "\\", "/")
	currentSegments := strings.Split(normCurrent, "/")

	score := func(candidate string) int {
		normCandidate := strings.ReplaceAll(candidate, "\\", "/")
		segments := strings.Split(normCandidate, "/")
		shared := 0
		for shared < len(segments)-1 && shared < len(currentSegments)-1 && segments[shared] == currentSegments[shared] {
			shared++
		}
		return (100-shared)*10000 + len(segments)
	}

	sorted := make([]string, len(candidates))
	copy(sorted, candidates)

	sort.Slice(sorted, func(i, j int) bool {
		scoreDelta := score(sorted[i]) - score(sorted[j])
		if scoreDelta != 0 {
			return scoreDelta < 0
		}
		return sorted[i] < sorted[j]
	})

	return sorted[0]
}

func VerifyFileGrounding(claimedFiles []string, index GroundingIndex) GroundingVerdict {
	groundedFiles := make([]string, 0)
	hallucinatedFiles := make([]string, 0)
	warnings := make([]string, 0)

	pathSet := make(map[string]bool, len(index.Paths))
	for _, p := range index.Paths {
		pathSet[p] = true
	}

	for _, file := range claimedFiles {
		if file == "" {
			continue
		}
		cleanPath := strings.Trim(strings.ReplaceAll(file, "\\", "/"), "/")
		basePath, anchor := mdpat.SplitPathAnchor(cleanPath)
		if basePath == "" {
			continue
		}

		if pathSet[cleanPath] {
			groundedFiles = append(groundedFiles, cleanPath)
			continue
		}
		if anchor != "" && pathSet[basePath] {
			groundedFiles = append(groundedFiles, cleanPath)
			continue
		}

		suffix := "/" + basePath
		var candidates []string
		for _, p := range index.Paths {
			if strings.HasSuffix(p, suffix) {
				candidates = append(candidates, p)
			}
		}

		if len(candidates) == 1 {
			resolved := candidates[0]
			if anchor != "" {
				resolved = mdpat.JoinPathAnchor(resolved, anchor)
			}
			groundedFiles = append(groundedFiles, resolved)
			warnings = append(warnings, fmt.Sprintf("Fuzzy-aligned '%s' to grounded path '%s'.", cleanPath, resolved))
			continue
		}

		if len(candidates) > 1 {
			resolvedBase := PickDeterministicCandidate(candidates, basePath)
			if resolvedBase != "" {
				resolved := resolvedBase
				if anchor != "" {
					resolved = mdpat.JoinPathAnchor(resolved, anchor)
				}
				groundedFiles = append(groundedFiles, resolved)
				warnings = append(warnings, fmt.Sprintf("Ambiguous '%s' deterministically aligned to '%s'.", cleanPath, resolved))
				continue
			}
		}

		hallucinatedFiles = append(hallucinatedFiles, cleanPath)
		warnings = append(warnings, fmt.Sprintf("Hallucinated path '%s' rejected: not present in repository graph.", cleanPath))
	}

	adjusted := make([]string, len(groundedFiles))
	copy(adjusted, groundedFiles)

	return GroundingVerdict{
		Valid:               len(hallucinatedFiles) == 0,
		GroundedFiles:       groundedFiles,
		HallucinatedFiles:   hallucinatedFiles,
		AdjustedSourceFiles: adjusted,
		Warnings:            warnings,
	}
}

var docFileExtensions = map[string]bool{
	".md":       true,
	".mdx":      true,
	".markdown": true,
	".txt":      true,
	".rst":      true,
	".adoc":     true,
	".tex":      true,
}

func IsDocFile(filePath string) bool {
	if filePath == "" {
		return false
	}
	base := filePath
	if lastSlash := strings.LastIndexAny(filePath, "/\\"); lastSlash >= 0 {
		base = filePath[lastSlash+1:]
	}
	lower := strings.ToLower(base)
	if lower == "readme" || strings.HasPrefix(lower, "readme.") {
		return true
	}
	lastDot := strings.LastIndex(base, ".")
	if lastDot < 0 {
		return false
	}
	return docFileExtensions[strings.ToLower(base[lastDot:])]
}

func archiveFileLineCount(index GroundingIndex, physicalFile string) (int, bool) {
	if physicalFile == "" {
		return 0, false
	}
	var raw string
	if index.FileContents != nil {
		raw = index.FileContents[physicalFile]
	}
	if raw == "" && index.ReadFile != nil {
		if r, ok := index.ReadFile(physicalFile); ok {
			raw = r
		}
	}
	if strings.TrimSpace(raw) == "" {
		return 0, false
	}
	trimmed := strings.TrimRight(strings.ReplaceAll(raw, "\r\n", "\n"), "\r\n")
	if trimmed == "" {
		return 0, false
	}
	return len(strings.Split(trimmed, "\n")), true
}

func symbolBoundsMatch(entry SymbolEntry, line, endLine *int) bool {
	if line == nil && endLine == nil {
		return true
	}
	if line == nil || *line < 1 {
		return false
	}
	if endLine != nil && *endLine < *line {
		return false
	}
	if entry.StartLine < 1 || entry.EndLine < entry.StartLine {
		return false
	}
	if *line < entry.StartLine || *line > entry.EndLine {
		return false
	}
	if endLine != nil && (*endLine < entry.StartLine || *endLine > entry.EndLine) {
		return false
	}
	return true
}

func resolveCandidateFilesForClaim(claimedFile string, index GroundingIndex, pathSet map[string]bool) []string {
	cleanPath := strings.Trim(strings.ReplaceAll(claimedFile, "\\", "/"), "/")
	basePath, _ := mdpat.SplitPathAnchor(cleanPath)
	if basePath == "" {
		return nil
	}
	if pathSet[basePath] {
		return []string{basePath}
	}
	suffix := "/" + basePath
	var candidates []string
	for _, p := range index.Paths {
		if strings.HasSuffix(p, suffix) {
			candidates = append(candidates, p)
		}
	}
	if len(candidates) <= 1 {
		return candidates
	}
	// Order candidates deterministically matching VerifyFileGrounding's tie-breaker.
	first := PickDeterministicCandidate(candidates, basePath)
	ordered := make([]string, 0, len(candidates))
	if first != "" {
		ordered = append(ordered, first)
	}
	for _, c := range candidates {
		if c != first {
			ordered = append(ordered, c)
		}
	}
	return ordered
}

func VerifySymbolGrounding(claims []SymbolClaim, index GroundingIndex) ([]AlignedSymbol, []SymbolClaim, []string) {
	groundedSymbols := make([]AlignedSymbol, 0)
	hallucinatedSymbols := make([]SymbolClaim, 0)
	warnings := make([]string, 0)

	pathSet := make(map[string]bool, len(index.Paths))
	for _, p := range index.Paths {
		pathSet[p] = true
	}

	uniqueFiles := make([]string, 0)
	seenFile := make(map[string]bool)
	for _, c := range claims {
		if c.File != "" && !seenFile[c.File] {
			seenFile[c.File] = true
			uniqueFiles = append(uniqueFiles, c.File)
		}
	}

	resolvedByClaimed := make(map[string]string, len(uniqueFiles))
	candidatesByClaimed := make(map[string][]string, len(uniqueFiles))
	// Resolve all unique claimed files in a single VerifyFileGrounding pass instead of rebuilding pathSet per file.
	if len(uniqueFiles) > 0 {
		v := VerifyFileGrounding(uniqueFiles, index)
		groundedSet := make(map[string]bool, len(v.GroundedFiles))
		for _, gf := range v.GroundedFiles {
			groundedSet[gf] = true
		}
		for _, f := range uniqueFiles {
			cands := resolveCandidateFilesForClaim(f, index, pathSet)
			if len(cands) > 0 {
				resolvedByClaimed[f] = cands[0]
				candidatesByClaimed[f] = cands
			} else if groundedSet[f] {
				resolvedByClaimed[f] = f
				candidatesByClaimed[f] = []string{f}
			}
		}
	}

	for _, claim := range claims {
		if claim.File == "" {
			hallucinatedSymbols = append(hallucinatedSymbols, claim)
			warnings = append(warnings, fmt.Sprintf("Symbol claim '%s' rejected: empty file reference.", claim.Symbol))
			continue
		}

		resolvedFile, isGrounded := resolvedByClaimed[claim.File]
		if !isGrounded {
			hallucinatedSymbols = append(hallucinatedSymbols, claim)
			warnings = append(warnings, fmt.Sprintf("Symbol claim '%s' rejected: file '%s' is not grounded.", claim.Symbol, claim.File))
			continue
		}

		physicalFile, anchor := mdpat.SplitPathAnchor(resolvedFile)
		// When an ambiguous basename matches multiple repo files, prefer a candidate that actually declares the symbol.
		if cands := candidatesByClaimed[claim.File]; len(cands) > 1 && (index.SymbolsByFile != nil || index.LookupFileSymbols != nil) {
			bestCand := ""
			foundBounded := false
			for _, cand := range cands {
				if IsDocFile(cand) {
					continue
				}
				candSyms, _ := index.FileSymbols(cand)
				for _, sym := range candSyms {
					if sym.Name == claim.Symbol {
						if symbolBoundsMatch(sym, claim.Line, claim.EndLine) {
							bestCand = cand
							foundBounded = true
							break
						}
						if bestCand == "" {
							bestCand = cand
						}
					}
				}
				if foundBounded || (bestCand == cand && claim.Line == nil && claim.EndLine == nil) {
					break
				}
			}
			if bestCand != "" && bestCand != physicalFile {
				physicalFile = bestCand
				if anchor != "" {
					resolvedFile = mdpat.JoinPathAnchor(bestCand, anchor)
				} else {
					resolvedFile = bestCand
				}
			}
		}

		// Doc files lack Tree-sitter AST symbol tables yet contain valid code examples; still validate explicit line bounds.
		if IsDocFile(physicalFile) {
			if claim.Line != nil || claim.EndLine != nil {
				if (claim.Line != nil && *claim.Line < 1) || (claim.EndLine != nil && *claim.EndLine < 1) ||
					(claim.Line != nil && claim.EndLine != nil && *claim.EndLine < *claim.Line) ||
					(claim.Line == nil && claim.EndLine != nil) {
					hallucinatedSymbols = append(hallucinatedSymbols, claim)
					warnings = append(warnings, fmt.Sprintf("Invalid line bounds for '%s' in '%s'.", claim.Symbol, resolvedFile))
					continue
				}
				if maxLines, hasLines := archiveFileLineCount(index, physicalFile); hasLines {
					if *claim.Line > maxLines || (claim.EndLine != nil && *claim.EndLine > maxLines) {
						hallucinatedSymbols = append(hallucinatedSymbols, claim)
						warnings = append(warnings, fmt.Sprintf("Line bounds for '%s' exceed file length %d in '%s'.", claim.Symbol, maxLines, resolvedFile))
						continue
					}
				}
			}
			groundedSymbols = append(groundedSymbols, AlignedSymbol{
				File:         claim.File,
				Symbol:       claim.Symbol,
				Line:         claim.Line,
				EndLine:      claim.EndLine,
				ResolvedFile: resolvedFile,
			})
			continue
		}

		symbols, hasSymbolTable := index.FileSymbols(physicalFile)
		if !hasSymbolTable {
			hallucinatedSymbols = append(hallucinatedSymbols, claim)
			warnings = append(warnings, fmt.Sprintf("Symbol claim '%s' rejected: file '%s' is not grounded.", claim.Symbol, claim.File))
			continue
		}

		var firstMatch *SymbolEntry
		var boundedMatch *SymbolEntry
		for i := range symbols {
			if symbols[i].Name != claim.Symbol {
				continue
			}
			if firstMatch == nil {
				firstMatch = &symbols[i]
			}
			if symbolBoundsMatch(symbols[i], claim.Line, claim.EndLine) {
				boundedMatch = &symbols[i]
				break
			}
		}

		if firstMatch == nil {
			hallucinatedSymbols = append(hallucinatedSymbols, claim)
			warnings = append(warnings, fmt.Sprintf("Symbol '%s' is not declared in grounded file '%s'.", claim.Symbol, resolvedFile))
			continue
		}

		if boundedMatch == nil {
			hallucinatedSymbols = append(hallucinatedSymbols, claim)
			switch {
			case claim.Line != nil && claim.EndLine != nil && *claim.EndLine < *claim.Line:
				warnings = append(warnings, fmt.Sprintf("Line range [%d, %d] for '%s' is inverted outside its declaration range [%d, %d] in '%s'.", *claim.Line, *claim.EndLine, claim.Symbol, firstMatch.StartLine, firstMatch.EndLine, resolvedFile))
			case claim.Line != nil && (*claim.Line < 1 || *claim.Line < firstMatch.StartLine || *claim.Line > firstMatch.EndLine):
				warnings = append(warnings, fmt.Sprintf("Line %d for '%s' falls outside its declaration range [%d, %d] in '%s'.", *claim.Line, claim.Symbol, firstMatch.StartLine, firstMatch.EndLine, resolvedFile))
			case claim.EndLine != nil && (*claim.EndLine < 1 || *claim.EndLine < firstMatch.StartLine || *claim.EndLine > firstMatch.EndLine):
				warnings = append(warnings, fmt.Sprintf("Line %d for '%s' falls outside its declaration range [%d, %d] in '%s'.", *claim.EndLine, claim.Symbol, firstMatch.StartLine, firstMatch.EndLine, resolvedFile))
			default:
				warnings = append(warnings, fmt.Sprintf("Line range for '%s' falls outside its declaration range [%d, %d] in '%s'.", claim.Symbol, firstMatch.StartLine, firstMatch.EndLine, resolvedFile))
			}
			continue
		}

		groundedSymbols = append(groundedSymbols, AlignedSymbol{
			File:         claim.File,
			Symbol:       claim.Symbol,
			Line:         claim.Line,
			EndLine:      claim.EndLine,
			ResolvedFile: resolvedFile,
		})
	}

	return groundedSymbols, hallucinatedSymbols, warnings
}

var ambiguousAlignPattern = regexp.MustCompile(`Ambiguous '(.+?)' deterministically aligned to '(.+?)'\.`)

func extractAmbiguities(warnings []string) []AmbiguousAlignment {
	alignments := make([]AmbiguousAlignment, 0)
	for _, w := range warnings {
		m := ambiguousAlignPattern.FindStringSubmatch(w)
		if len(m) == 3 {
			alignments = append(alignments, AmbiguousAlignment{
				Claimed:    m[1],
				ResolvedTo: m[2],
			})
		}
	}
	return alignments
}

func VerifyFactGrounding(claimedFiles []string, symbolClaims []SymbolClaim, index GroundingIndex) GroundingReport {
	fileVerdict := VerifyFileGrounding(claimedFiles, index)
	groundedSymbols, hallucinatedSymbols, symbolWarnings := VerifySymbolGrounding(symbolClaims, index)

	allWarnings := make([]string, 0, len(fileVerdict.Warnings)+len(symbolWarnings))
	allWarnings = append(allWarnings, fileVerdict.Warnings...)
	allWarnings = append(allWarnings, symbolWarnings...)

	return GroundingReport{
		GroundingVerdict: GroundingVerdict{
			Valid:               fileVerdict.Valid,
			GroundedFiles:       fileVerdict.GroundedFiles,
			HallucinatedFiles:   fileVerdict.HallucinatedFiles,
			AdjustedSourceFiles: fileVerdict.AdjustedSourceFiles,
			Warnings:            allWarnings,
		},
		AmbiguousAlignments: extractAmbiguities(fileVerdict.Warnings),
		GroundedSymbols:     groundedSymbols,
		HallucinatedSymbols: hallucinatedSymbols,
	}
}

var (
	mdxPathMarkerPattern      = regexp.MustCompile(`<!--\s*path:\s*([^>]+?)\s*-->`)
	mdxFenceHeaderPathPattern = regexp.MustCompile("(?m)^```[a-zA-Z0-9]*[ \t]*(?://|#|--)[ \t]*(\\S+)")
	residualHandlePattern     = regexp.MustCompile(`^(?i)\[?(?:File[ \t]+)?\d+(?:#|:|\]|$)`)
)

func fenceOpeningLang(firstLine string) string {
	t := strings.TrimSpace(firstLine)
	n := 0
	for n < len(t) && (t[n] == '`' || t[n] == '~') {
		n++
	}
	rest := t[n:]
	end := 0
	for end < len(rest) && rest[end] != ' ' && rest[end] != '\t' && rest[end] != '/' && rest[end] != '#' && rest[end] != '-' && rest[end] != '[' {
		end++
	}
	return strings.TrimSpace(rest[:end])
}

func ExtractClaimedPathsFromMdx(mdxContent string) []string {
	if mdxContent == "" {
		return make([]string, 0)
	}

	claims := make([]string, 0)
	seen := make(map[string]bool)
	addClaim := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" && !residualHandlePattern.MatchString(p) && !seen[p] {
			seen[p] = true
			claims = append(claims, p)
		}
	}

	markerMatches := mdxPathMarkerPattern.FindAllStringSubmatch(mdxContent, -1)
	for _, m := range markerMatches {
		if len(m) > 1 {
			addClaim(m[1])
		}
	}

	for _, reg := range armor.SplitFencedRegions(mdxContent) {
		if !reg.IsFence || reg.Text == "" {
			continue
		}
		firstLine := reg.Text
		if nl := strings.IndexByte(reg.Text, '\n'); nl >= 0 {
			firstLine = reg.Text[:nl]
		}
		if hdr, ok := armor.ParseResolvedFenceHeader(firstLine); ok {
			p := hdr.Path
			if hdr.Symbol != "" {
				p = mdpat.JoinPathAnchor(hdr.Path, hdr.Symbol)
			}
			addClaim(p)
			continue
		}
		fenceMatch := mdxFenceHeaderPathPattern.FindStringSubmatch(firstLine)
		if len(fenceMatch) > 1 {
			p := strings.TrimSpace(fenceMatch[1])
			lang := fenceOpeningLang(firstLine)
			if armor.IsDiagramFenceLang(lang) {
				continue
			}
			base, _ := mdpat.SplitPathAnchor(p)
			if strings.Contains(base, "/") || mdpat.ExtTailRe.MatchString(base) {
				addClaim(p)
			}
		}
	}

	for _, cite := range armor.ExtractProseCodeCitations(mdxContent) {
		if cite.File == "" {
			continue
		}
		if cite.Symbol != "" {
			addClaim(mdpat.JoinPathAnchor(cite.File, cite.Symbol))
		} else {
			addClaim(cite.File)
		}
	}

	return claims
}

func FormatGroundingFeedback(report GroundingReport) *string {
	if report.Valid && len(report.HallucinatedSymbols) == 0 && len(report.UnverifiedSnippets) == 0 {
		return nil
	}

	lines := []string{
		"### FACT-GROUNDING VIOLATIONS (your previous draft referenced repository facts that do not exist)",
		"Rewrite using ONLY the grounded references listed below.",
	}
	for _, hallucinated := range report.HallucinatedFiles {
		lines = append(lines, fmt.Sprintf("- REJECTED file path: '%s' does not exist in the repository.", hallucinated))
	}
	for _, hallucinated := range report.HallucinatedSymbols {
		switch {
		case hallucinated.Line != nil && hallucinated.EndLine != nil:
			lines = append(lines, fmt.Sprintf("- REJECTED symbol line range: '%s' (L%d-L%d) is invalid or outside its AST declaration in '%s'.", hallucinated.Symbol, *hallucinated.Line, *hallucinated.EndLine, hallucinated.File))
		case hallucinated.Line != nil:
			lines = append(lines, fmt.Sprintf("- REJECTED symbol line: '%s' (L%d) is invalid or outside its AST declaration in '%s'.", hallucinated.Symbol, *hallucinated.Line, hallucinated.File))
		default:
			lines = append(lines, fmt.Sprintf("- REJECTED symbol: '%s' is not declared in '%s'.", hallucinated.Symbol, hallucinated.File))
		}
	}
	for _, snippet := range report.UnverifiedSnippets {
		lines = append(lines, fmt.Sprintf("- REJECTED code reference/block in '%s': %s", snippet.File, snippet.Reason))
	}
	if len(report.AdjustedSourceFiles) > 0 {
		lines = append(lines, fmt.Sprintf("- Grounded file paths you may reference: %s", strings.Join(report.AdjustedSourceFiles, ", ")))
	}

	out := strings.Join(lines, "\n")
	return &out
}
