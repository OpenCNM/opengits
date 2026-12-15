package pipelineb

import (
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/opengits/worker-sidecar/internal/cognitive"
)

const (
	scoutMaxTokens       = 24
	scoutDefaultLimit    = 32
	scoutPerDirHubCap    = 4
	scoutMaxPerSubsystem = 10
	scoutTopicFileCap    = 6
)

// ResolvedIntentTopic maps a user-requested thematic topic to verified physical repo files.
type ResolvedIntentTopic struct {
	Topic string   `json:"topic"`
	Files []string `json:"files"`
}

var scoutShortStopWords = map[string]bool{
	"am": true, "an": true, "as": true, "at": true, "be": true,
	"by": true, "do": true, "if": true, "in": true, "is": true,
	"it": true, "me": true, "my": true, "no": true, "of": true,
	"on": true, "or": true, "so": true, "to": true, "up": true,
	"us": true, "vs": true, "we": true,
}

var vendoredDirSegments = map[string]bool{
	"deps": true, "vendor": true, "third_party": true, "thirdparty": true,
	"external": true, "submodules": true, "node_modules": true,
}

func isVendoredPath(rel string) bool {
	return cognitive.IsVendoredPath(rel)
}

func pathExplicitlyMatchesToken(rel string, tokenSet map[string]bool) bool {
	segs := strings.Split(strings.ToLower(strings.TrimPrefix(filepath.ToSlash(rel), "/")), "/")
	for i := 0; i < len(segs)-1; i++ {
		if !vendoredDirSegments[segs[i]] {
			continue
		}
		if tokenSet[segs[i]] {
			return true
		}
		if i+1 < len(segs)-1 && tokenSet[segs[i+1]] {
			return true
		}
	}
	return false
}

// ExtractShortPromptDomainTokens extracts 2-letter ASCII domain identifiers (e.g. "ae", "io", "kv", "gc")
// that are matched strictly by exact filename stem or directory segment rather than substring.
func ExtractShortPromptDomainTokens(prompt string) []string {
	if strings.TrimSpace(prompt) == "" {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	var cur []rune
	flush := func() {
		if len(cur) == 0 {
			return
		}
		word := strings.ToLower(strings.Trim(string(cur), "-_./"))
		cur = cur[:0]
		if len(word) != 2 || scoutShortStopWords[word] || seen[word] || isAllDigits(word) {
			return
		}
		// Require at least one ASCII letter so pure numeric/punctuation pairs are skipped.
		if !((word[0] >= 'a' && word[0] <= 'z') || (word[1] >= 'a' && word[1] <= 'z')) {
			return
		}
		seen[word] = true
		out = append(out, word)
	}
	for _, r := range prompt {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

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
	return ScoutRetrievePromptFilesForRepo(prompt, leaves, scopePrefix, "", limit)
}

// ScoutRetrievePromptFilesForRepo extends ScoutRetrievePromptFiles with repo self-name deduplication,
// 2-letter exact domain stem matching (e.g. "ae" -> src/ae.c), and first-party priority over vendored deps.
func ScoutRetrievePromptFilesForRepo(prompt string, leaves []FileMap, scopePrefix, repoName string, limit int) []FileMap {
	tokens := ExtractPromptDomainTokens(prompt)
	shortTokens := ExtractShortPromptDomainTokens(prompt)
	if (len(tokens) == 0 && len(shortTokens) == 0) || len(leaves) == 0 {
		return nil
	}
	if limit <= 0 {
		limit = scoutDefaultLimit
	}
	scope := strings.Trim(filepath.ToSlash(scopePrefix), "/ ")
	repoSelf := strings.ToLower(strings.TrimSpace(repoName))

	tokenSet := make(map[string]bool, len(tokens))
	for _, t := range tokens {
		// Mentioning the repository's own name (e.g. "Redis") must not pull unrelated files like redis-cli/hiredis.
		if repoSelf != "" && t == repoSelf {
			continue
		}
		tokenSet[t] = true
	}
	shortSet := make(map[string]bool, len(shortTokens))
	for _, st := range shortTokens {
		if repoSelf != "" && st == repoSelf {
			continue
		}
		shortSet[st] = true
	}
	if len(tokenSet) == 0 && len(shortSet) == 0 {
		return nil
	}

	type scoredLeaf struct {
		file       FileMap
		matchScore int
		hubScore   int
		vendored   bool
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
			if (tokenSet[seg] || shortSet[seg]) && !matchedSegTokens[seg] {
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

		// Score basename / filename stem matches (e.g. stream_controller.rs matching "stream", ae.c/ae_epoll.c matching "ae").
		fileScore := 0
		matchedFileTokens := make(map[string]bool)
		for tok := range tokenSet {
			if matchedFileTokens[tok] {
				continue
			}
			if stemParts[tok] {
				matchedFileTokens[tok] = true
				fileScore += 50
			} else if len(tok) >= minSubstringTokenLen && strings.Contains(baseStem, tok) {
				matchedFileTokens[tok] = true
				fileScore += 30
			}
		}
		for st := range shortSet {
			if matchedFileTokens[st] {
				continue
			}
			if baseStem == st || stemParts[st] {
				matchedFileTokens[st] = true
				fileScore += 55
			}
		}

		// Score extracted AST symbol, type declaration, and leading file-doc matches. A token scores once, by its
		// strongest evidence: an exact declaration outranks a name that merely contains the token, so a type whose name
		// happens to contain the token never masks a file that declares exactly that symbol.
		symScore := 0
		syms := effectiveSymbols(f)
		for tok := range tokenSet {
			symScore += tokenSymbolScore(tok, f.Types, syms, f.FileDoc)
		}
		for st := range shortSet {
			switch {
			case declaresExactly(f.Types, st):
				symScore += exactTypeMatchScore
			case declaresExactly(syms, st):
				symScore += exactSymbolMatchScore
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

		vendored := isVendoredPath(clean) && !pathExplicitlyMatchesToken(clean, tokenSet)
		hub := filePhysicalHubScore(f)
		matched = append(matched, scoredLeaf{
			file:       f,
			matchScore: totalMatch,
			hubScore:   hub,
			vendored:   vendored,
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

	// Phase 2: when first-party files match, drop unrequested vendored shadow copies (e.g. deps/hiredis/sds.c)
	// instead of using them to pad remaining retrieval slots.
	hasFirstPartyMatch := false
	for _, m := range matched {
		if !m.vendored {
			hasFirstPartyMatch = true
			break
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].vendored != matched[j].vendored {
			return !matched[i].vendored
		}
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
		if hasFirstPartyMatch && m.vendored {
			continue
		}
		if len(out) >= limit {
			break
		}
		addOut(m.file, m.bucket)
	}
	return out
}

// Symbol evidence weights. A token's strongest evidence decides its score, and an exact declaration always outranks
// a name that merely contains the token.
const (
	exactTypeMatchScore   = 55
	exactSymbolMatchScore = 50
	typeSubstringScore    = 40
	symbolSubstringScore  = 35
	fileDocSubstringScore = 25
	minSubstringTokenLen  = 4
)

type symbolEvidenceWeights struct {
	exactType     int
	exactSymbol   int
	typeSubstring int
	symbolSubstr  int
	fileDocSubstr int
}

var (
	scoutSymbolWeights = symbolEvidenceWeights{
		exactType:     exactTypeMatchScore,
		exactSymbol:   exactSymbolMatchScore,
		typeSubstring: typeSubstringScore,
		symbolSubstr:  symbolSubstringScore,
		fileDocSubstr: fileDocSubstringScore,
	}
	topicSymbolWeights = symbolEvidenceWeights{
		exactType:     95,
		exactSymbol:   80,
		typeSubstring: 55,
		symbolSubstr:  40,
		fileDocSubstr: 25,
	}
)

func declaresExactly(names []string, lowerToken string) bool {
	for _, name := range names {
		if strings.EqualFold(name, lowerToken) {
			return true
		}
	}
	return false
}

// containsFold reports whether s contains lowerToken case-insensitively without heap allocation for ASCII tokens.
func containsFold(s, lowerToken string) bool {
	n := len(lowerToken)
	if n == 0 {
		return true
	}
	if len(s) < n {
		return false
	}
	for i := 0; i < n; i++ {
		if lowerToken[i] >= 0x80 {
			return strings.Contains(strings.ToLower(s), lowerToken)
		}
	}
	limit := len(s) - n
	for i := 0; i <= limit; i++ {
		matched := true
		for j := 0; j < n; j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != lowerToken[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func namesContaining(names []string, lowerToken string) bool {
	for _, name := range names {
		if containsFold(name, lowerToken) {
			return true
		}
	}
	return false
}

// tokenSymbolScore returns the strongest evidence that a file relates to token, or 0 when there is none; substring
// evidence is only trusted for tokens long enough not to be a common identifier fragment.
func tokenSymbolScore(tok string, types, symbols []string, doc string) int {
	return tokenSymbolScoreWithWeights(tok, types, symbols, doc, scoutSymbolWeights)
}

func tokenSymbolScoreWithWeights(lowerTok string, types, symbols []string, doc string, w symbolEvidenceWeights) int {
	switch {
	case declaresExactly(types, lowerTok):
		return w.exactType
	case declaresExactly(symbols, lowerTok):
		return w.exactSymbol
	case len(lowerTok) < minSubstringTokenLen:
		return 0
	case namesContaining(types, lowerTok):
		return w.typeSubstring
	case namesContaining(symbols, lowerTok):
		return w.symbolSubstr
	case doc != "" && containsFold(doc, lowerTok):
		return w.fileDocSubstr
	}
	return 0
}

func matchesExcludeHint(rel string, excludeHints []string) bool {
	if len(excludeHints) == 0 {
		return false
	}
	clean := strings.ToLower(strings.TrimPrefix(filepath.ToSlash(rel), "/"))
	segs := strings.Split(clean, "/")
	base := path.Base(clean)
	stem := fileStemLower(clean)
	stemParts := make(map[string]bool)
	stemParts[stem] = true
	for _, sp := range splitIdentifierParts(stem) {
		stemParts[strings.ToLower(sp)] = true
	}

	for _, raw := range excludeHints {
		h := strings.ToLower(strings.Trim(filepath.ToSlash(strings.TrimSpace(raw)), "/ "))
		if h == "" {
			continue
		}
		if strings.Contains(h, "/") {
			if clean == h || strings.HasPrefix(clean, h+"/") {
				return true
			}
			continue
		}
		for i := 0; i < len(segs)-1; i++ {
			if segs[i] == h {
				return true
			}
		}
		if base == h || stem == h || stemParts[h] {
			return true
		}
		if len(h) >= 4 && strings.Contains(stem, h) {
			return true
		}
	}
	return false
}

func scoreFileAgainstTopicQuery(f FileMap, tq SamplerTopicQuery) (score int, explicitVendored bool, explicitPathMatch bool) {
	clean := strings.TrimPrefix(filepath.ToSlash(f.Path), "/")
	lowerPath := strings.ToLower(clean)
	base := strings.ToLower(path.Base(clean))
	stem := fileStemLower(clean)
	stemParts := make(map[string]bool)
	stemParts[stem] = true
	for _, sp := range splitIdentifierParts(stem) {
		stemParts[strings.ToLower(sp)] = true
	}
	segs := strings.Split(lowerPath, "/")

	for _, rawHint := range tq.FileHints {
		h := strings.ToLower(strings.Trim(filepath.ToSlash(strings.TrimSpace(rawHint)), "/ "))
		if h == "" {
			continue
		}
		if isVendoredPath(h) {
			explicitVendored = true
		}
		for _, s := range segs[:max(0, len(segs)-1)] {
			if vendoredDirSegments[s] && strings.Contains(h, s) {
				explicitVendored = true
			}
		}
		if strings.ContainsAny(h, "*?") && MatchRepoGlob(h, lowerPath) {
			score += 90
			if strings.Contains(h, "/") {
				explicitPathMatch = true
			}
			continue
		}
		if lowerPath == h || (strings.Contains(h, "/") && strings.HasSuffix(lowerPath, "/"+h)) {
			score += 120
			explicitPathMatch = true
			continue
		}
		hBase := path.Base(h)
		hStem := fileStemLower(h)
		if base == hBase {
			score += 100
			continue
		}
		if hStem != "" && (stem == hStem || stemParts[hStem]) {
			score += 75
			continue
		}
		if len(hStem) >= 4 && strings.Contains(stem, hStem) {
			score += 45
		}
	}

	if len(tq.SymbolHints) > 0 {
		syms := effectiveSymbols(f)
		for _, rawSym := range tq.SymbolHints {
			sh := strings.ToLower(strings.TrimSpace(rawSym))
			if sh == "" {
				continue
			}
			if stem == sh || stemParts[sh] {
				score += 55
			}
			score += tokenSymbolScoreWithWeights(sh, f.Types, syms, f.FileDoc, topicSymbolWeights)
		}
	}
	if f.FileDoc != "" && strings.TrimSpace(tq.Topic) != "" {
		for _, tok := range ExtractPromptDomainTokens(tq.Topic) {
			if len(tok) >= 4 && containsFold(f.FileDoc, tok) {
				score += 20
				break
			}
		}
	}
	return score, explicitVendored, explicitPathMatch
}

// RetrieveByStructuredIntent deterministically resolves LLM-unpacked includeTopics and excludeHints
// against the full physical repository leaf list, ranking first-party source strictly ahead of vendored deps.
func RetrieveByStructuredIntent(res *OutlineSamplerResult, leaves []FileMap, scopePrefix string, limit int) ([]FileMap, []ResolvedIntentTopic) {
	if res == nil || len(res.IncludeTopics) == 0 || len(leaves) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = scoutDefaultLimit
	}
	scope := strings.Trim(filepath.ToSlash(scopePrefix), "/ ")

	seenOut := make(map[string]bool, limit)
	out := make([]FileMap, 0, limit)
	topics := make([]ResolvedIntentTopic, 0, len(res.IncludeTopics))

	for _, tq := range res.IncludeTopics {
		topicName := strings.TrimSpace(tq.Topic)
		if topicName == "" {
			continue
		}
		type cand struct {
			file     FileMap
			score    int
			hub      int
			vendored bool
		}
		var cands []cand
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
			sc, explicitVendored, explicitPathMatch := scoreFileAgainstTopicQuery(f, tq)
			if sc == 0 {
				continue
			}
			// Honor negative exclusions unless the topic's fileHints positively named this exact path/glob.
			if !explicitPathMatch && matchesExcludeHint(clean, res.ExcludeHints) {
				continue
			}
			vendored := isVendoredPath(clean) && !explicitVendored
			cands = append(cands, cand{
				file:     f,
				score:    sc,
				hub:      filePhysicalHubScore(f),
				vendored: vendored,
			})
		}
		sort.Slice(cands, func(i, j int) bool {
			if cands[i].vendored != cands[j].vendored {
				return !cands[i].vendored
			}
			if cands[i].score != cands[j].score {
				return cands[i].score > cands[j].score
			}
			if cands[i].hub != cands[j].hub {
				return cands[i].hub > cands[j].hub
			}
			if cands[i].file.LOC != cands[j].file.LOC {
				return cands[i].file.LOC > cands[j].file.LOC
			}
			return cands[i].file.Path < cands[j].file.Path
		})

		hasFirstParty := false
		for _, c := range cands {
			if !c.vendored {
				hasFirstParty = true
				break
			}
		}
		topicFiles := make([]string, 0, min(len(cands), scoutTopicFileCap))
		for _, c := range cands {
			// Never backfill a topic's remaining slots with unrequested vendored shadow copies
			// (e.g. deps/hiredis/sds.c, deps/hiredis/adapters/ae.h) once first-party source matched.
			if hasFirstParty && c.vendored {
				continue
			}
			if len(topicFiles) >= scoutTopicFileCap {
				break
			}
			topicFiles = append(topicFiles, c.file.Path)
			if !seenOut[c.file.Path] && len(out) < limit {
				seenOut[c.file.Path] = true
				out = append(out, c.file)
			}
		}
		if len(topicFiles) > 0 {
			topics = append(topics, ResolvedIntentTopic{
				Topic: topicName,
				Files: topicFiles,
			})
		}
	}
	return out, topics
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
