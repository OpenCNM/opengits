package pipelineb

import (
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

const (
	scoutMaxTokens       = 24
	scoutDefaultLimit    = 32
	scoutPerDirHubCap    = 4
	scoutMaxPerSubsystem = 10
)

var scoutStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true,
	"into": true, "that": true, "this": true, "have": true, "will": true,
	"your": true, "their": true, "about": true, "what": true, "when": true,
	"where": true, "which": true, "while": true, "how": true, "why": true,
	"all": true, "any": true, "not": true, "but": true, "are": true,
	"was": true, "were": true, "been": true, "being": true, "can": true,
	"could": true, "should": true, "would": true, "may": true, "might": true,
	"src": true, "lib": true, "pkg": true, "code": true, "file": true,
	"files": true, "repo": true, "docs": true, "doc": true, "test": true,
	"tests": true, "readme": true, "json": true, "yaml": true, "toml": true,
	"http": true, "https": true, "main": true, "core": true,
}

// Deterministically extracts ASCII domain/package/symbol tokens from mixed-language custom prompts without regex.
func ExtractPromptDomainTokens(prompt string) []string {
	if strings.TrimSpace(prompt) == "" {
		return nil
	}
	var rawTokens []string
	seen := make(map[string]bool)
	addTok := func(tok string) {
		tok = strings.ToLower(strings.Trim(tok, "-_./"))
		if len(tok) < 3 || scoutStopWords[tok] || seen[tok] {
			return
		}
		if isAllDigits(tok) {
			return
		}
		seen[tok] = true
		rawTokens = append(rawTokens, tok)
	}

	var cur []rune
	flush := func() {
		if len(cur) == 0 {
			return
		}
		word := string(cur)
		cur = cur[:0]
		addTok(word)
		// Split CamelCase and hyphen/underscore compounds so "AgentLoop" or "codex-rs" yields both full and sub-tokens.
		for _, sub := range splitIdentifierParts(word) {
			addTok(sub)
		}
	}

	for _, r := range prompt {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()

	if len(rawTokens) > scoutMaxTokens {
		rawTokens = rawTokens[:scoutMaxTokens]
	}
	return rawTokens
}

func splitIdentifierParts(word string) []string {
	var parts []string
	runes := []rune(word)
	start := 0
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '-' || r == '_' {
			if i > start {
				parts = append(parts, string(runes[start:i]))
			}
			start = i + 1
			continue
		}
		if i > start && unicode.IsUpper(r) && unicode.IsLower(runes[i-1]) {
			parts = append(parts, string(runes[start:i]))
			start = i
		}
	}
	if start < len(runes) {
		parts = append(parts, string(runes[start:]))
	}
	return parts
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Deterministically retrieves high-centrality, prompt-relevant production files from the full repo tree.
// Surfaces both direct filename/symbol hits and architectural hubs inside prompt-matched workspace packages.
func ScoutRetrievePromptFiles(prompt string, leaves []FileMap, scopePrefix string, limit int) []FileMap {
	tokens := ExtractPromptDomainTokens(prompt)
	if len(tokens) == 0 || len(leaves) == 0 {
		return nil
	}
	if limit <= 0 {
		limit = scoutDefaultLimit
	}
	scope := strings.Trim(filepath.ToSlash(scopePrefix), "/ ")

	tokenSet := make(map[string]bool, len(tokens))
	for _, t := range tokens {
		tokenSet[t] = true
	}

	type scoredLeaf struct {
		file       FileMap
		matchScore int
		hubScore   int
		bucket     string
	}

	var matched []scoredLeaf
	dirHubCandidates := make(map[string][]FileMap)
	matchedPkgDirs := make(map[string]int)

	for _, f := range leaves {
		if f.IsTest || f.IsConfig || f.IsDoc {
			continue
		}
		clean := strings.TrimPrefix(filepath.ToSlash(f.Path), "/")
		if scope != "" && !strings.HasPrefix(clean+"/", scope+"/") {
			continue
		}
		if isGeneratedLikeFilename(strings.ToLower(path.Base(clean))) {
			continue
		}

		segs := strings.Split(strings.ToLower(clean), "/")
		baseStem := fileStemLower(clean)
		stemParts := make(map[string]bool)
		stemParts[baseStem] = true
		for _, sp := range splitIdentifierParts(baseStem) {
			stemParts[strings.ToLower(sp)] = true
		}

		// Score directory segment matches (package/crate names like codex-rs, tui, protocol, agent).
		segScore := 0
		matchedSegTokens := make(map[string]bool)
		pkgKey := spreadBucketKey(clean, scope)
		for i := 0; i < len(segs)-1; i++ {
			seg := segs[i]
			if tokenSet[seg] && !matchedSegTokens[seg] {
				matchedSegTokens[seg] = true
				segScore += 35
				continue
			}
			for _, part := range splitIdentifierParts(seg) {
				lp := strings.ToLower(part)
				if len(lp) >= 3 && tokenSet[lp] && !matchedSegTokens[lp] {
					matchedSegTokens[lp] = true
					segScore += 24
				}
			}
		}
		if segScore > 0 {
			dirHubCandidates[pkgKey] = append(dirHubCandidates[pkgKey], f)
			if segScore > matchedPkgDirs[pkgKey] {
				matchedPkgDirs[pkgKey] = segScore
			}
		}

		// Score basename / filename stem matches (e.g. stream_controller.rs matching "stream").
		fileScore := 0
		matchedFileTokens := make(map[string]bool)
		for tok := range tokenSet {
			if matchedFileTokens[tok] {
				continue
			}
			if stemParts[tok] {
				matchedFileTokens[tok] = true
				fileScore += 50
			} else if len(tok) >= 4 && strings.Contains(baseStem, tok) {
				matchedFileTokens[tok] = true
				fileScore += 30
			}
		}

		// Score extracted AST symbol matches.
		symScore := 0
		if syms := effectiveSymbols(f); len(syms) > 0 {
			matchedSymTokens := make(map[string]bool)
			for _, sym := range syms {
				ls := strings.ToLower(sym)
				for tok := range tokenSet {
					if matchedSymTokens[tok] {
						continue
					}
					if ls == tok || (len(tok) >= 4 && strings.Contains(ls, tok)) {
						matchedSymTokens[tok] = true
						symScore += 35
					}
				}
			}
		}

		totalMatch := segScore + fileScore + symScore
		if totalMatch == 0 {
			continue
		}
		// Skip tiny directory-only leaves in Phase 2 since Phase 1 already reserves top hubs for every matched package.
		if fileScore == 0 && symScore == 0 && f.LOC < 120 && f.Hotness == 0 && !isEntrypointPath(clean) && !isPackageEponymousFile(clean) {
			continue
		}

		hub := filePhysicalHubScore(f)
		matched = append(matched, scoredLeaf{
			file:       f,
			matchScore: totalMatch,
			hubScore:   hub,
			bucket:     pkgKey,
		})
	}

	// Ensure top architectural hubs of prompt-matched packages (e.g. codex.rs, chatwidget.rs, app.rs) are surfaced
	// even if their filename does not repeat every domain keyword from the prompt.
	seen := make(map[string]bool, limit*2)
	out := make([]FileMap, 0, limit)
	bucketCount := make(map[string]int)

	addOut := func(f FileMap, bucket string) bool {
		if seen[f.Path] || len(out) >= limit || bucketCount[bucket] >= scoutMaxPerSubsystem {
			return false
		}
		seen[f.Path] = true
		bucketCount[bucket]++
		out = append(out, f)
		return true
	}

	// Phase 1: reserve top physical hubs per prompt-matched package (sorted by package match relevance + LOC).
	if len(matchedPkgDirs) > 0 {
		type pkgRank struct {
			key      string
			score    int
			totalLOC int
		}
		pkgs := make([]pkgRank, 0, len(matchedPkgDirs))
		for k, sc := range matchedPkgDirs {
			loc := 0
			for _, f := range dirHubCandidates[k] {
				loc += f.LOC
			}
			pkgs = append(pkgs, pkgRank{key: k, score: sc, totalLOC: loc})
		}
		sort.Slice(pkgs, func(i, j int) bool {
			if pkgs[i].score != pkgs[j].score {
				return pkgs[i].score > pkgs[j].score
			}
			if pkgs[i].totalLOC != pkgs[j].totalLOC {
				return pkgs[i].totalLOC > pkgs[j].totalLOC
			}
			return pkgs[i].key < pkgs[j].key
		})
		hubBudget := min(limit/2, len(pkgs)*scoutPerDirHubCap)
		for _, p := range pkgs {
			if len(out) >= hubBudget {
				break
			}
			cands := append([]FileMap(nil), dirHubCandidates[p.key]...)
			sort.Slice(cands, func(i, j int) bool {
				hi, hj := filePhysicalHubScore(cands[i]), filePhysicalHubScore(cands[j])
				if hi != hj {
					return hi > hj
				}
				return cands[i].Path < cands[j].Path
			})
			added := 0
			for _, c := range cands {
				if added >= scoutPerDirHubCap || len(out) >= hubBudget {
					break
				}
				if addOut(c, p.key) {
					added++
				}
			}
		}
	}

	// Phase 2: fill remaining slots with highest lexical+symbol+hub scored files across matched buckets.
	sort.Slice(matched, func(i, j int) bool {
		si := matched[i].matchScore*2 + matched[i].hubScore
		sj := matched[j].matchScore*2 + matched[j].hubScore
		if si != sj {
			return si > sj
		}
		if matched[i].file.LOC != matched[j].file.LOC {
			return matched[i].file.LOC > matched[j].file.LOC
		}
		return matched[i].file.Path < matched[j].file.Path
	})
	for _, m := range matched {
		if len(out) >= limit {
			break
		}
		addOut(m.file, m.bucket)
	}
	return out
}

func filePhysicalHubScore(f FileMap) int {
	score := substantiveLOCBonus(f.LOC)
	if isPackageEponymousFile(f.Path) {
		score += 55
	}
	if isEntrypointPath(f.Path) || isExplicitEntryPointLocal(f.Path) {
		score += 35
	} else if isPublicFacadeEntry(f.Path) {
		score += 25
	}
	hot := f.Hotness
	if hot > 100 {
		hot = 100
	}
	score += hot
	score += min(effectiveSymbolCount(f), 10) * 6
	return score
}
