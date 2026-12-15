package rsg

import (
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strings"

	"github.com/opengits/worker-sidecar/internal/cognitive"
)

type SymbolLookupRequest struct {
	Owner    string                 `json:"owner"`
	Repo     string                 `json:"repo"`
	Sha      string                 `json:"sha"`
	Name     string                 `json:"name"`
	File     string                 `json:"file,omitempty"`
	Artifact *SemanticGraphArtifact `json:"artifact,omitempty"`
}

type SymbolLookupDetail struct {
	Name          string   `json:"name"`
	Kind          string   `json:"kind"`
	File          string   `json:"file"`
	StartLine     int      `json:"startLine"`
	EndLine       int      `json:"endLine"`
	Role          string   `json:"role"`
	PageRank      float64  `json:"pageRank"`
	Importers     int      `json:"importers"`
	Callers       []string `json:"callers"`
	Callees       []string `json:"callees,omitempty"`
	TwoHopCallers    []string `json:"twoHopCallers,omitempty"`
	TwoHopCallees    []string `json:"twoHopCallees,omitempty"`
	TypeMethods      []string `json:"typeMethods,omitempty"`
	TopImporterFiles []string `json:"topImporterFiles,omitempty"`
	DirectDepFiles   []string `json:"directDepFiles,omitempty"`
}

type SymbolLookupResponse struct {
	Ok     bool                `json:"ok"`
	Found  bool                `json:"found"`
	Symbol *SymbolLookupDetail `json:"symbol,omitempty"`
	Error  string              `json:"error,omitempty"`
}

type SymbolSearchRequest struct {
	Owner      string                 `json:"owner,omitempty"`
	Repo       string                 `json:"repo,omitempty"`
	Sha        string                 `json:"sha,omitempty"`
	Query      string                 `json:"query"`
	File       string                 `json:"file,omitempty"`
	RoleFilter string                 `json:"roleFilter,omitempty"`
	Limit      int                    `json:"limit,omitempty"`
	Artifact   *SemanticGraphArtifact `json:"artifact,omitempty"`
}

type SymbolSearchResponse struct {
	Ok      bool                  `json:"ok"`
	Symbols []*SymbolLookupDetail `json:"symbols"`
	Error   string                `json:"error,omitempty"`
}

type symbolCandidate struct {
	file     string
	sym      SymbolEntry
	pageRank float64
	role     GraphNodeRole
}

func normalizeRepoPath(p string) string {
	clean := strings.Trim(strings.ReplaceAll(p, "\\", "/"), "/")
	return strings.TrimPrefix(clean, "./")
}

func splitQualifiedSymbol(raw string) (qualifier, base string) {
	s := strings.TrimSpace(raw)
	if idx := strings.LastIndex(s, "::"); idx >= 0 && idx+2 < len(s) {
		return strings.TrimSpace(s[:idx]), strings.TrimSpace(s[idx+2:])
	}
	if idx := strings.LastIndex(s, "."); idx >= 0 && idx+1 < len(s) {
		q := strings.Trim(strings.TrimSpace(s[:idx]), "()*")
		return q, strings.TrimSpace(s[idx+1:])
	}
	return "", s
}

func splitIdentifierWords(s string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	runes := []rune(s)
	for i, r := range runes {
		isLetter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		if !isLetter && !isDigit {
			flush()
			continue
		}
		isUpper := r >= 'A' && r <= 'Z'
		if isUpper && len(cur) > 0 {
			prev := runes[i-1]
			prevLower := prev >= 'a' && prev <= 'z'
			nextLower := i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z'
			if prevLower || nextLower {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

func LookupSymbolDetail(artifact *SemanticGraphArtifact, name, preferFile string) *SymbolLookupDetail {
	if artifact == nil {
		return nil
	}
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		return nil
	}

	nodeMap := make(map[string]SemanticGraphArtifactNode, len(artifact.Nodes)*2)
	for _, node := range artifact.Nodes {
		nodeMap[node.Path] = node
		cleanP := normalizeRepoPath(node.Path)
		if cleanP != "" {
			nodeMap[cleanP] = node
		}
	}

	qualifier, baseName := splitQualifiedSymbol(cleanName)
	targetNames := []string{cleanName}
	if baseName != "" && baseName != cleanName {
		targetNames = append(targetNames, baseName)
	}

	var chosenFile string
	var chosenSym SymbolEntry
	var hasChosen bool

	sortedFiles := sortedSymbolFiles(artifact.SymbolsByFile)

	cleanPrefer := normalizeRepoPath(preferFile)
	if cleanPrefer != "" {
		for _, matchFold := range []bool{false, true} {
			for _, tn := range targetNames {
				for _, f := range sortedFiles {
					syms := artifact.SymbolsByFile[f]
					cleanF := normalizeRepoPath(f)
					if f == preferFile || cleanF == cleanPrefer || strings.HasSuffix(cleanF, "/"+cleanPrefer) {
						for _, s := range syms {
							matched := (!matchFold && s.Name == tn) || (matchFold && strings.EqualFold(s.Name, tn))
							if matched {
								chosenFile = f
								chosenSym = s
								hasChosen = true
								break
							}
						}
					}
					if hasChosen {
						break
					}
				}
				if hasChosen {
					break
				}
				for _, gs := range artifact.GoldenSymbols {
					cleanF := normalizeRepoPath(gs.File)
					matched := (!matchFold && gs.Name == tn) || (matchFold && strings.EqualFold(gs.Name, tn))
					if (gs.File == preferFile || cleanF == cleanPrefer || strings.HasSuffix(cleanF, "/"+cleanPrefer)) && matched {
						chosenFile = gs.File
						chosenSym = SymbolEntry{
							Name:      gs.Name,
							Kind:      gs.Kind,
							Importers: gs.Importers,
						}
						populateSymbolSpan(&chosenSym, artifact.SymbolsByFile[gs.File], gs.Name)
						hasChosen = true
						break
					}
				}
				if hasChosen {
					break
				}
			}
			if hasChosen {
				break
			}
		}
	}

	if !hasChosen {
		qualLower := strings.ToLower(qualifier)
		findCandidates := func(tn string, fold bool) []symbolCandidate {
			var candidates []symbolCandidate
			seenFile := make(map[string]bool)

			for _, f := range sortedFiles {
				syms := artifact.SymbolsByFile[f]
				cleanF := normalizeRepoPath(f)
				for _, s := range syms {
					if (!fold && s.Name != tn) || (fold && !strings.EqualFold(s.Name, tn)) {
						continue
					}
					node, role := resolveNodeRoleAndRank(nodeMap, f, cleanF)
					pr := node.PageRank
					if qualLower != "" && strings.Contains(strings.ToLower(cleanF), qualLower) {
						pr += 1.0
					}
					candidates = append(candidates, symbolCandidate{
						file:     f,
						sym:      s,
						pageRank: pr,
						role:     role,
					})
					seenFile[cleanF] = true
				}
			}

			for _, gs := range artifact.GoldenSymbols {
				if (!fold && gs.Name != tn) || (fold && !strings.EqualFold(gs.Name, tn)) {
					continue
				}
				cleanF := normalizeRepoPath(gs.File)
				if seenFile[cleanF] {
					continue
				}
				node, role := resolveNodeRoleAndRank(nodeMap, gs.File, cleanF)
				sym := SymbolEntry{
					Name:      gs.Name,
					Kind:      gs.Kind,
					Importers: gs.Importers,
				}
				populateSymbolSpan(&sym, artifact.SymbolsByFile[gs.File], gs.Name)
				pr := node.PageRank
				if qualLower != "" && strings.Contains(strings.ToLower(cleanF), qualLower) {
					pr += 1.0
				}
				candidates = append(candidates, symbolCandidate{
					file:     gs.File,
					sym:      sym,
					pageRank: pr,
					role:     role,
				})
				seenFile[cleanF] = true
			}
			return candidates
		}

		var candidates []symbolCandidate
		for _, fold := range []bool{false, true} {
			for _, tn := range targetNames {
				candidates = findCandidates(tn, fold)
				if len(candidates) > 0 {
					break
				}
			}
			if len(candidates) > 0 {
				break
			}
		}

		if len(candidates) == 0 {
			return nil
		}

		sort.SliceStable(candidates, func(i, j int) bool {
			if preferFile == "" {
				auxI := cognitive.IsAuxiliaryPath(candidates[i].file)
				auxJ := cognitive.IsAuxiliaryPath(candidates[j].file)
				if auxI != auxJ {
					return !auxI
				}
			}
			if candidates[i].pageRank != candidates[j].pageRank {
				return candidates[i].pageRank > candidates[j].pageRank
			}
			if candidates[i].sym.Importers != candidates[j].sym.Importers {
				return candidates[i].sym.Importers > candidates[j].sym.Importers
			}
			if candidates[i].sym.Exported != candidates[j].sym.Exported {
				return candidates[i].sym.Exported && !candidates[j].sym.Exported
			}
			return candidates[i].file < candidates[j].file
		})

		chosenFile = candidates[0].file
		chosenSym = candidates[0].sym
		hasChosen = true
	}

	if !hasChosen {
		return nil
	}

	cleanChosenFile := normalizeRepoPath(chosenFile)
	node, ok := nodeMap[chosenFile]
	if !ok {
		node = nodeMap[cleanChosenFile]
	}

	role := string(node.Role)
	roundedPR := math.Round(node.PageRank*1000) / 1000

	kind := chosenSym.Kind
	if kind == "" {
		kind = "function"
	}

	callers := extractCallers(artifact, chosenFile, chosenSym.Name)
	callees := extractCallees(artifact, chosenFile, chosenSym.Name)
	twoHopCallers, twoHopCallees := extractTwoHopImpact(artifact, chosenFile, chosenSym.Name)
	var typeMethods, topImporters, directDeps []string
	if isTypeSymbolKind(kind) {
		typeMethods, topImporters, directDeps = extractTypeTopology(artifact, nodeMap, chosenFile, chosenSym.Name)
	}

	return &SymbolLookupDetail{
		Name:             chosenSym.Name,
		Kind:             kind,
		File:             chosenFile,
		StartLine:        chosenSym.StartLine,
		EndLine:          chosenSym.EndLine,
		Role:             role,
		PageRank:         roundedPR,
		Importers:        chosenSym.Importers,
		Callers:          callers,
		Callees:          callees,
		TwoHopCallers:    twoHopCallers,
		TwoHopCallees:    twoHopCallees,
		TypeMethods:      typeMethods,
		TopImporterFiles: topImporters,
		DirectDepFiles:   directDeps,
	}
}

// LookupFileSymbolLazy resolves a single symbol within a known file directly from a v3 segmented
// artifact without deserializing the full repo graph (symbolsData for other files, edges, callEdges).
// Intended for point lookups when caller/call-graph topology is not requested.
func LookupFileSymbolLazy(storeDir, owner, repo, sha, name, preferFile string) (*SymbolLookupDetail, bool) {
	cleanName := strings.TrimSpace(name)
	cleanPrefer := normalizeRepoPath(preferFile)
	if cleanName == "" || cleanPrefer == "" || owner == "" || repo == "" || sha == "" {
		return nil, false
	}

	lazy, err := OpenSemanticGraphArtifactLazy(storeDir, owner, repo, sha)
	if err != nil || lazy == nil {
		return nil, false
	}
	defer lazy.Close()

	allFiles := lazy.Files()
	var matchedFiles []string
	for _, f := range allFiles {
		cleanF := normalizeRepoPath(f)
		if f == preferFile || cleanF == cleanPrefer || strings.HasSuffix(cleanF, "/"+cleanPrefer) {
			matchedFiles = append(matchedFiles, f)
		}
	}
	if len(matchedFiles) == 0 {
		return nil, false
	}
	sort.Strings(matchedFiles)

	_, baseName := splitQualifiedSymbol(cleanName)
	targetNames := []string{cleanName}
	if baseName != "" && baseName != cleanName {
		targetNames = append(targetNames, baseName)
	}

	loadedSyms := make(map[string][]SymbolEntry, len(matchedFiles))
	var chosenFile string
	var chosenSym SymbolEntry
	var hasChosen bool

	for _, matchFold := range []bool{false, true} {
		for _, tn := range targetNames {
			for _, f := range matchedFiles {
				syms, ok := loadedSyms[f]
				if !ok {
					var readErr error
					syms, readErr = lazy.SymbolsForFile(f)
					if readErr != nil {
						continue
					}
					loadedSyms[f] = syms
				}
				for _, s := range syms {
					if (!matchFold && s.Name == tn) || (matchFold && strings.EqualFold(s.Name, tn)) {
						chosenFile = f
						chosenSym = s
						hasChosen = true
						break
					}
				}
				if hasChosen {
					break
				}
			}
			if hasChosen {
				break
			}
		}
		if hasChosen {
			break
		}
	}
	if !hasChosen {
		return nil, false
	}

	var role string
	var roundedPR float64
	if nodes, err := lazy.Nodes(); err == nil {
		cleanChosen := normalizeRepoPath(chosenFile)
		for _, n := range nodes {
			if n.Path == chosenFile || normalizeRepoPath(n.Path) == cleanChosen {
				role = string(n.Role)
				roundedPR = math.Round(n.PageRank*1000) / 1000
				break
			}
		}
	}

	kind := chosenSym.Kind
	if kind == "" {
		kind = "function"
	}

	return &SymbolLookupDetail{
		Name:      chosenSym.Name,
		Kind:      kind,
		File:      chosenFile,
		StartLine: chosenSym.StartLine,
		EndLine:   chosenSym.EndLine,
		Role:      role,
		PageRank:  roundedPR,
		Importers: chosenSym.Importers,
	}, true
}

func isTypeSymbolKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "type", "struct", "class", "interface", "trait", "enum":
		return true
	default:
		return false
	}
}

// extractTypeTopology projects co-located methods, high-PageRank importing consumer modules,
// and direct outbound dependencies for type/struct/enum/trait symbols from the RSG import DAG.
func extractTypeTopology(
	artifact *SemanticGraphArtifact,
	nodeMap map[string]SemanticGraphArtifactNode,
	chosenFile, typeName string,
) (methods []string, topImporters []string, directDeps []string) {
	if artifact == nil || chosenFile == "" {
		return nil, nil, nil
	}
	cleanChosen := normalizeRepoPath(chosenFile)

	// 1. Co-located methods/operations in the defining file, prioritizing qualified Type.Method / Type::method
	// and higher call-graph degree.
	callDeg := make(map[string]int)
	for _, ce := range artifact.CallEdges {
		if normalizeRepoPath(ce.CallerFile) == cleanChosen {
			callDeg[ce.CallerSymbol]++
		}
		if normalizeRepoPath(ce.CalleeFile) == cleanChosen {
			callDeg[ce.CalleeSymbol]++
		}
	}

	type methodCand struct {
		name      string
		qualified bool
		exported  bool
		deg       int
		span      int
	}
	var mCands []methodCand
	lowerType := strings.ToLower(typeName)
	seenM := make(map[string]bool)
	for fPath, syms := range artifact.SymbolsByFile {
		if normalizeRepoPath(fPath) != cleanChosen {
			continue
		}
		for _, s := range syms {
			sk := strings.ToLower(s.Kind)
			if sk != "function" && sk != "method" {
				continue
			}
			if s.Name == "" || s.Name == typeName || seenM[s.Name] {
				continue
			}
			seenM[s.Name] = true
			lowerName := strings.ToLower(s.Name)
			qual := strings.HasPrefix(lowerName, lowerType+".") || strings.HasPrefix(lowerName, lowerType+"::")
			span := s.EndLine - s.StartLine
			if span < 0 {
				span = 0
			}
			mCands = append(mCands, methodCand{
				name:      s.Name,
				qualified: qual,
				exported:  s.Exported,
				deg:       callDeg[s.Name],
				span:      span,
			})
		}
	}
	sort.Slice(mCands, func(i, j int) bool {
		if mCands[i].qualified != mCands[j].qualified {
			return mCands[i].qualified
		}
		if mCands[i].deg != mCands[j].deg {
			return mCands[i].deg > mCands[j].deg
		}
		if mCands[i].exported != mCands[j].exported {
			return mCands[i].exported
		}
		if mCands[i].span != mCands[j].span {
			return mCands[i].span > mCands[j].span
		}
		return mCands[i].name < mCands[j].name
	})
	for i := 0; i < len(mCands) && i < 10; i++ {
		methods = append(methods, mCands[i].name)
	}

	// 2. Top upstream consumer files (importers) and direct outbound dependencies from the file import DAG.
	type fileCand struct {
		path string
		pr   float64
	}
	seenImp := make(map[string]bool)
	seenDep := make(map[string]bool)
	var impCands, depCands []fileCand
	for _, edge := range artifact.Edges {
		src := normalizeRepoPath(edge.Source)
		tgt := normalizeRepoPath(edge.Target)
		if src == "" || tgt == "" || src == tgt {
			continue
		}
		if tgt == cleanChosen && !seenImp[src] {
			seenImp[src] = true
			impCands = append(impCands, fileCand{path: src, pr: nodeMap[src].PageRank})
		}
		if src == cleanChosen && !seenDep[tgt] {
			seenDep[tgt] = true
			depCands = append(depCands, fileCand{path: tgt, pr: nodeMap[tgt].PageRank})
		}
	}
	sort.Slice(impCands, func(i, j int) bool {
		auxI := cognitive.IsAuxiliaryPath(impCands[i].path)
		auxJ := cognitive.IsAuxiliaryPath(impCands[j].path)
		if auxI != auxJ {
			return !auxI
		}
		if impCands[i].pr != impCands[j].pr {
			return impCands[i].pr > impCands[j].pr
		}
		return impCands[i].path < impCands[j].path
	})
	sort.Slice(depCands, func(i, j int) bool {
		if depCands[i].pr != depCands[j].pr {
			return depCands[i].pr > depCands[j].pr
		}
		return depCands[i].path < depCands[j].path
	})

	fileKeySyms := func(cleanPath string) string {
		for fp, syms := range artifact.SymbolsByFile {
			if normalizeRepoPath(fp) != cleanPath {
				continue
			}
			var picks []string
			for _, s := range syms {
				if s.Exported && s.Name != "" {
					picks = append(picks, s.Name)
					if len(picks) >= 3 {
						break
					}
				}
			}
			if len(picks) > 0 {
				return strings.Join(picks, ", ")
			}
			break
		}
		return ""
	}

	for i := 0; i < len(impCands) && i < 8; i++ {
		entry := "`" + impCands[i].path + "`"
		if syms := fileKeySyms(impCands[i].path); syms != "" {
			entry += " (" + syms + ")"
		}
		topImporters = append(topImporters, entry)
	}
	for i := 0; i < len(depCands) && i < 8; i++ {
		directDeps = append(directDeps, "`"+depCands[i].path+"`")
	}
	return methods, topImporters, directDeps
}

func (h *Handler) HandleSymbolLookup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(SymbolLookupResponse{
			Ok:    false,
			Error: "method not allowed",
		})
		return
	}

	var req SymbolLookupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(SymbolLookupResponse{
			Ok:    false,
			Error: "invalid json body: " + err.Error(),
		})
		return
	}

	if strings.TrimSpace(req.Name) == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(SymbolLookupResponse{
			Ok:    false,
			Error: "symbol name is required",
		})
		return
	}

	var artifact *SemanticGraphArtifact
	if req.Artifact != nil {
		artifact = req.Artifact
	} else {
		if err := AssertSafeSegment(req.Owner); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(SymbolLookupResponse{
				Ok:    false,
				Error: err.Error(),
			})
			return
		}
		if err := AssertSafeSegment(req.Repo); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(SymbolLookupResponse{
				Ok:    false,
				Error: err.Error(),
			})
			return
		}
		if err := AssertSafeSegment(req.Sha); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(SymbolLookupResponse{
				Ok:    false,
				Error: err.Error(),
			})
			return
		}

		loaded, err := h.LoadOrBuildSemanticGraph(r.Context(), req.Owner, req.Repo, req.Sha)
		if err != nil || loaded == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(SymbolLookupResponse{
				Ok:    false,
				Found: false,
				Error: "semantic graph artifact not found",
			})
			return
		}
		artifact = loaded
	}

	detail := LookupSymbolDetail(artifact, req.Name, req.File)
	if detail == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(SymbolLookupResponse{
			Ok:    true,
			Found: false,
		})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(SymbolLookupResponse{
		Ok:     true,
		Found:  true,
		Symbol: detail,
	})
}

func (h *Handler) HandleSymbolSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(SymbolSearchResponse{
			Ok:    false,
			Error: "method not allowed",
		})
		return
	}

	var req SymbolSearchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(SymbolSearchResponse{
			Ok:    false,
			Error: "invalid json body: " + err.Error(),
		})
		return
	}

	var artifact *SemanticGraphArtifact
	if req.Artifact != nil {
		artifact = req.Artifact
	} else {
		if err := AssertSafeSegment(req.Owner); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(SymbolSearchResponse{
				Ok:    false,
				Error: err.Error(),
			})
			return
		}
		if err := AssertSafeSegment(req.Repo); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(SymbolSearchResponse{
				Ok:    false,
				Error: err.Error(),
			})
			return
		}
		if err := AssertSafeSegment(req.Sha); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(SymbolSearchResponse{
				Ok:    false,
				Error: err.Error(),
			})
			return
		}

		loaded, err := h.LoadOrBuildSemanticGraph(r.Context(), req.Owner, req.Repo, req.Sha)
		if err != nil || loaded == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(SymbolSearchResponse{
				Ok:    false,
				Error: "semantic graph artifact not found",
			})
			return
		}
		artifact = loaded
	}

	results := SearchSymbols(artifact, SearchSymbolsOptions{
		Query:      req.Query,
		PreferFile: req.File,
		RoleFilter: req.RoleFilter,
		Limit:      req.Limit,
	})

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(SymbolSearchResponse{
		Ok:      true,
		Symbols: results,
	})
}

func resolveNodeRoleAndRank(nodeMap map[string]SemanticGraphArtifactNode, file, cleanFile string) (SemanticGraphArtifactNode, GraphNodeRole) {
	node, ok := nodeMap[file]
	if !ok {
		node = nodeMap[cleanFile]
	}
	return node, node.Role
}

func populateSymbolSpan(target *SymbolEntry, syms []SymbolEntry, name string) {
	for _, s := range syms {
		if s.Name == name {
			target.StartLine = s.StartLine
			target.EndLine = s.EndLine
			target.Exported = s.Exported
			break
		}
	}
}

func extractCallers(artifact *SemanticGraphArtifact, chosenFile, symName string) []string {
	if artifact == nil || len(artifact.CallEdges) == 0 {
		return nil
	}
	cleanChosenFile := normalizeRepoPath(chosenFile)
	callers := make([]string, 0, 4)
	seenCaller := make(map[string]bool)
	for _, edge := range artifact.CallEdges {
		cleanCalleeFile := normalizeRepoPath(edge.CalleeFile)
		cleanCallerFile := normalizeRepoPath(edge.CallerFile)
		matchFile := cleanCalleeFile != "" && (edge.CalleeFile == chosenFile || cleanCalleeFile == cleanChosenFile)

		isTarget := false
		if edge.CalleeSymbol != "" {
			if edge.CalleeSymbol == symName && (edge.CalleeFile == "" || matchFile) {
				isTarget = true
			}
		} else if matchFile {
			isTarget = true
		}

		if !isTarget {
			continue
		}

		caller := edge.CallerFile
		if caller == "" || (cleanCallerFile == cleanChosenFile && edge.CallerSymbol != "") {
			caller = edge.CallerSymbol
		}
		if caller != "" && !seenCaller[caller] {
			seenCaller[caller] = true
			callers = append(callers, caller)
			if len(callers) >= 4 {
				break
			}
		}
	}
	return callers
}

func formatEdgeEndpoint(file, sym, baseFile string) string {
	cleanFile := normalizeRepoPath(file)
	cleanBase := normalizeRepoPath(baseFile)
	if sym == "" {
		return file
	}
	if file == "" || cleanFile == cleanBase {
		return sym
	}
	return file + "#" + sym
}

func extractCallees(artifact *SemanticGraphArtifact, chosenFile, symName string) []string {
	if artifact == nil || len(artifact.CallEdges) == 0 {
		return nil
	}
	cleanChosenFile := normalizeRepoPath(chosenFile)
	callees := make([]string, 0, 6)
	seen := make(map[string]bool)
	for _, edge := range artifact.CallEdges {
		cleanCallerFile := normalizeRepoPath(edge.CallerFile)
		matchFile := cleanCallerFile != "" && (edge.CallerFile == chosenFile || cleanCallerFile == cleanChosenFile)
		if !matchFile {
			continue
		}
		if edge.CallerSymbol != "" && edge.CallerSymbol != symName {
			continue
		}
		if edge.CallerSymbol == "" {
			continue
		}
		callee := formatEdgeEndpoint(edge.CalleeFile, edge.CalleeSymbol, chosenFile)
		if callee != "" && callee != symName && !seen[callee] {
			seen[callee] = true
			callees = append(callees, callee)
			if len(callees) >= 6 {
				break
			}
		}
	}
	return callees
}

func extractTwoHopImpact(artifact *SemanticGraphArtifact, chosenFile, symName string) (twoHopCallers, twoHopCallees []string) {
	if artifact == nil || len(artifact.CallEdges) == 0 {
		return nil, nil
	}
	cleanChosen := normalizeRepoPath(chosenFile)
	type nodeRef struct {
		file string
		sym  string
	}
	directCallers := make(map[nodeRef]bool)
	directCallees := make(map[nodeRef]bool)
	for _, e := range artifact.CallEdges {
		cf := normalizeRepoPath(e.CallerFile)
		tf := normalizeRepoPath(e.CalleeFile)
		if e.CalleeSymbol == symName && (tf == "" || tf == cleanChosen) && e.CallerSymbol != "" {
			directCallers[nodeRef{file: cf, sym: e.CallerSymbol}] = true
		}
		if e.CallerSymbol == symName && cf == cleanChosen && e.CalleeSymbol != "" {
			directCallees[nodeRef{file: tf, sym: e.CalleeSymbol}] = true
		}
	}

	seenUp := make(map[string]bool)
	seenDown := make(map[string]bool)
	for _, e := range artifact.CallEdges {
		cf := normalizeRepoPath(e.CallerFile)
		tf := normalizeRepoPath(e.CalleeFile)
		if len(twoHopCallers) < 6 && e.CallerSymbol != "" && e.CalleeSymbol != "" {
			if directCallers[nodeRef{file: tf, sym: e.CalleeSymbol}] && !(cf == cleanChosen && e.CallerSymbol == symName) {
				label := formatEdgeEndpoint(e.CallerFile, e.CallerSymbol, chosenFile)
				if !seenUp[label] && !directCallers[nodeRef{file: cf, sym: e.CallerSymbol}] {
					seenUp[label] = true
					twoHopCallers = append(twoHopCallers, label)
				}
			}
		}
		if len(twoHopCallees) < 6 && e.CallerSymbol != "" && e.CalleeSymbol != "" {
			if directCallees[nodeRef{file: cf, sym: e.CallerSymbol}] && !(tf == cleanChosen && e.CalleeSymbol == symName) {
				label := formatEdgeEndpoint(e.CalleeFile, e.CalleeSymbol, chosenFile)
				if !seenDown[label] && !directCallees[nodeRef{file: tf, sym: e.CalleeSymbol}] {
					seenDown[label] = true
					twoHopCallees = append(twoHopCallees, label)
				}
			}
		}
	}
	return twoHopCallers, twoHopCallees
}

type SearchSymbolsOptions struct {
	Query      string `json:"query"`
	PreferFile string `json:"preferFile,omitempty"`
	RoleFilter string `json:"roleFilter,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

type searchCandidate struct {
	file      string
	sym       SymbolEntry
	pageRank  float64
	role      GraphNodeRole
	relevance float64
	score     float64
}

func SearchSymbols(artifact *SemanticGraphArtifact, opts SearchSymbolsOptions) []*SymbolLookupDetail {
	if artifact == nil {
		return nil
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}

	qClean := strings.ToLower(strings.TrimSpace(opts.Query))
	_, qBaseRaw := splitQualifiedSymbol(qClean)
	qBase := strings.ToLower(strings.TrimSpace(qBaseRaw))
	qWords := splitIdentifierWords(qClean)
	preferClean := normalizeRepoPath(opts.PreferFile)
	roleFilter := strings.ToLower(strings.TrimSpace(opts.RoleFilter))

	nodeMap := make(map[string]SemanticGraphArtifactNode, len(artifact.Nodes)*2)
	for _, node := range artifact.Nodes {
		nodeMap[node.Path] = node
		cleanP := normalizeRepoPath(node.Path)
		if cleanP != "" {
			nodeMap[cleanP] = node
		}
	}

	goldenByKey := make(map[string]GoldenSymbol, len(artifact.GoldenSymbols))
	for _, gs := range artifact.GoldenSymbols {
		key := normalizeRepoPath(gs.File) + "@" + gs.Name
		if prev, exists := goldenByKey[key]; !exists || gs.Score > prev.Score || gs.Importers > prev.Importers {
			goldenByKey[key] = gs
		}
	}

	// Pre-compute undirected call-graph degree per symbol so connected architectural hubs outrank unreferenced constants.
	callDegree := make(map[string]int, len(artifact.CallEdges)*2)
	for _, edge := range artifact.CallEdges {
		if edge.CallerSymbol != "" {
			callDegree[edge.CallerSymbol]++
		}
		if edge.CalleeSymbol != "" {
			callDegree[edge.CalleeSymbol]++
		}
	}

	seenKey := make(map[string]bool)
	var candidates []searchCandidate

	evalSymbol := func(f string, s SymbolEntry) {
		cleanF := normalizeRepoPath(f)
		if preferClean != "" && !strings.Contains(cleanF, preferClean) {
			return
		}

		key := cleanF + "@" + s.Name
		if seenKey[key] {
			return
		}

		node, role := resolveNodeRoleAndRank(nodeMap, f, cleanF)
		if roleFilter != "" && roleFilter != "all" && strings.ToLower(string(role)) != roleFilter {
			return
		}

		gs, isGolden := goldenByKey[key]
		if isGolden {
			if gs.Importers > s.Importers {
				s.Importers = gs.Importers
			}
			if s.Kind == "" && gs.Kind != "" {
				s.Kind = gs.Kind
			}
		}

		sLower := strings.ToLower(s.Name)
		relevance := 0.0
		if qClean == "" {
			relevance = 0.5
		} else if sLower == qClean || (qBase != "" && sLower == qBase) {
			relevance = 1.0
		} else if strings.HasPrefix(sLower, qClean) || (qBase != "" && strings.HasPrefix(sLower, qBase)) {
			relevance = 0.7
		} else if strings.Contains(sLower, qClean) || (qBase != "" && len(qBase) >= 2 && strings.Contains(sLower, qBase)) {
			relevance = 0.45
		} else if len(qWords) > 0 {
			symWords := splitIdentifierWords(s.Name)
			fileLower := strings.ToLower(cleanF)
			matchedWords := 0
			for _, qw := range qWords {
				if len(qw) < 2 {
					continue
				}
				hit := false
				for _, sw := range symWords {
					if sw == qw || strings.HasPrefix(sw, qw) || (len(qw) >= 3 && strings.Contains(sw, qw)) {
						hit = true
						break
					}
				}
				if !hit && strings.Contains(fileLower, qw) {
					hit = true
				}
				if hit {
					matchedWords++
				}
			}
			// Require matching at least one strong identifier token and >= 50% of query identifier words.
			nonTrivial := 0
			for _, qw := range qWords {
				if len(qw) >= 2 {
					nonTrivial++
				}
			}
			if matchedWords > 0 && nonTrivial > 0 && matchedWords*2 >= nonTrivial {
				relevance = 0.25 + 0.35*(float64(matchedWords)/float64(nonTrivial))
			} else {
				return
			}
		} else {
			return
		}

		score := relevance*3.0 + node.PageRank*1.0 + float64(s.Importers)/100.0
		if s.Exported {
			score += 0.05
		}
		if isGolden {
			score += 0.18 + gs.Score*0.15
		}
		if deg := callDegree[s.Name]; deg > 0 {
			boost := float64(deg) * 0.03
			if boost > 0.24 {
				boost = 0.24
			}
			score += boost
		}
		switch role {
		case RoleCoreContract:
			score += 0.15
		case RoleEntryPoint:
			score += 0.12
		case RolePipelineFlow:
			score += 0.08
		}
		// Demote auxiliary/test/script/fuzz/bench paths so production architecture symbols always lead
		// unless the caller explicitly prefers that auxiliary path.
		if cognitive.IsAuxiliaryPath(f) && (opts.PreferFile == "" || !strings.Contains(strings.ToLower(f), strings.ToLower(opts.PreferFile))) {
			if qClean == "" {
				score -= 0.80
			} else {
				score -= 0.40
			}
		}
		// During architectural discovery (empty query), penalize 1-line ALL_CAPS constants so structs/traits/functions lead.
		if qClean == "" {
			if isAllCapsConstantName(s.Name) && s.EndLine-s.StartLine <= 1 {
				score -= 0.25
			} else if s.EndLine-s.StartLine >= 3 {
				score += 0.08
			}
		}

		candidates = append(candidates, searchCandidate{
			file:      f,
			sym:       s,
			pageRank:  node.PageRank,
			role:      role,
			relevance: relevance,
			score:     score,
		})
		seenKey[key] = true
	}

	// Iterate files in sorted order so equal-score candidates produce deterministic output.
	for _, f := range sortedSymbolFiles(artifact.SymbolsByFile) {
		for _, s := range artifact.SymbolsByFile[f] {
			evalSymbol(f, s)
		}
	}

	for _, gs := range artifact.GoldenSymbols {
		sym := SymbolEntry{
			Name:      gs.Name,
			Kind:      gs.Kind,
			Importers: gs.Importers,
			Exported:  true,
		}
		populateSymbolSpan(&sym, artifact.SymbolsByFile[gs.File], gs.Name)
		evalSymbol(gs.File, sym)
	}

	if len(candidates) == 0 {
		return nil
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		if candidates[i].pageRank != candidates[j].pageRank {
			return candidates[i].pageRank > candidates[j].pageRank
		}
		if candidates[i].sym.Importers != candidates[j].sym.Importers {
			return candidates[i].sym.Importers > candidates[j].sym.Importers
		}
		return candidates[i].sym.Name < candidates[j].sym.Name
	})

	if len(candidates) > limit {
		candidates = candidates[:limit]
	}

	callersByIdx, calleesByIdx := extractBatchCallersAndCallees(artifact, candidates)

	results := make([]*SymbolLookupDetail, 0, len(candidates))
	for i, c := range candidates {
		kind := c.sym.Kind
		if kind == "" {
			kind = "function"
		}
		results = append(results, &SymbolLookupDetail{
			Name:      c.sym.Name,
			Kind:      kind,
			File:      c.file,
			StartLine: c.sym.StartLine,
			EndLine:   c.sym.EndLine,
			Role:      string(c.role),
			PageRank:  math.Round(c.pageRank*1000) / 1000,
			Importers: c.sym.Importers,
			Callers:   callersByIdx[i],
			Callees:   calleesByIdx[i],
		})
	}

	return results
}

func extractBatchCallersAndCallees(artifact *SemanticGraphArtifact, candidates []searchCandidate) ([][]string, [][]string) {
	n := len(candidates)
	callersOut := make([][]string, n)
	calleesOut := make([][]string, n)
	if artifact == nil || len(artifact.CallEdges) == 0 || n == 0 {
		return callersOut, calleesOut
	}

	cleanFiles := make([]string, n)
	bySymName := make(map[string][]int, n)
	byCleanFile := make(map[string][]int, n)
	seenCallers := make([]map[string]bool, n)
	seenCallees := make([]map[string]bool, n)

	for i, c := range candidates {
		cf := normalizeRepoPath(c.file)
		cleanFiles[i] = cf
		if c.sym.Name != "" {
			bySymName[c.sym.Name] = append(bySymName[c.sym.Name], i)
		}
		if cf != "" {
			byCleanFile[cf] = append(byCleanFile[cf], i)
		}
	}

	for _, edge := range artifact.CallEdges {
		cleanCalleeFile := normalizeRepoPath(edge.CalleeFile)
		cleanCallerFile := normalizeRepoPath(edge.CallerFile)

		if edge.CalleeSymbol != "" {
			if idxs := bySymName[edge.CalleeSymbol]; len(idxs) > 0 {
				for _, i := range idxs {
					if len(callersOut[i]) >= 4 {
						continue
					}
					if edge.CalleeFile != "" && edge.CalleeFile != candidates[i].file && cleanCalleeFile != cleanFiles[i] {
						continue
					}
					caller := edge.CallerFile
					if caller == "" || (cleanCallerFile == cleanFiles[i] && edge.CallerSymbol != "") {
						caller = edge.CallerSymbol
					}
					if caller == "" {
						continue
					}
					if seenCallers[i] == nil {
						seenCallers[i] = make(map[string]bool, 4)
					}
					if !seenCallers[i][caller] {
						seenCallers[i][caller] = true
						callersOut[i] = append(callersOut[i], caller)
					}
				}
			}
		} else if cleanCalleeFile != "" {
			if idxs := byCleanFile[cleanCalleeFile]; len(idxs) > 0 {
				for _, i := range idxs {
					if len(callersOut[i]) >= 4 {
						continue
					}
					caller := edge.CallerFile
					if caller == "" || (cleanCallerFile == cleanFiles[i] && edge.CallerSymbol != "") {
						caller = edge.CallerSymbol
					}
					if caller == "" {
						continue
					}
					if seenCallers[i] == nil {
						seenCallers[i] = make(map[string]bool, 4)
					}
					if !seenCallers[i][caller] {
						seenCallers[i][caller] = true
						callersOut[i] = append(callersOut[i], caller)
					}
				}
			}
		}

		if cleanCallerFile != "" && edge.CallerSymbol != "" {
			if idxs := byCleanFile[cleanCallerFile]; len(idxs) > 0 {
				for _, i := range idxs {
					if len(calleesOut[i]) >= 6 || candidates[i].sym.Name != edge.CallerSymbol {
						continue
					}
					callee := formatEdgeEndpoint(edge.CalleeFile, edge.CalleeSymbol, candidates[i].file)
					if callee == "" || callee == candidates[i].sym.Name {
						continue
					}
					if seenCallees[i] == nil {
						seenCallees[i] = make(map[string]bool, 6)
					}
					if !seenCallees[i][callee] {
						seenCallees[i][callee] = true
						calleesOut[i] = append(calleesOut[i], callee)
					}
				}
			}
		}
	}
	return callersOut, calleesOut
}

func isAllCapsConstantName(name string) bool {
	if len(name) < 2 {
		return false
	}
	hasUpper := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' {
			return false
		}
		if c >= 'A' && c <= 'Z' {
			hasUpper = true
		}
	}
	return hasUpper
}

func FallbackSearchClusters(profileClustersRaw []byte, opts SearchSymbolsOptions) []*SymbolLookupDetail {
	if len(profileClustersRaw) == 0 {
		return nil
	}
	var clusters []struct {
		Title         string `json:"title"`
		TeachingOrder int    `json:"teachingOrder"`
		Cognitive     *struct {
			GoldenSymbols []struct {
				Name string `json:"name"`
				File string `json:"file"`
				Kind string `json:"kind"`
			} `json:"goldenSymbols"`
			CallFlow []struct {
				Caller string `json:"caller"`
				Callee string `json:"callee"`
			} `json:"callFlow"`
		} `json:"cognitive"`
	}
	if err := json.Unmarshal(profileClustersRaw, &clusters); err != nil {
		return nil
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}

	qClean := strings.ToLower(strings.TrimSpace(opts.Query))
	preferClean := normalizeRepoPath(opts.PreferFile)

	seen := make(map[string]bool)
	var candidates []*SymbolLookupDetail

	for _, c := range clusters {
		if c.Cognitive == nil {
			continue
		}
		for _, gs := range c.Cognitive.GoldenSymbols {
			cleanF := normalizeRepoPath(gs.File)
			if preferClean != "" && !strings.Contains(cleanF, preferClean) {
				continue
			}
			key := cleanF + "@" + gs.Name
			if seen[key] {
				continue
			}

			sLower := strings.ToLower(gs.Name)
			match := false
			if qClean == "" || sLower == qClean || strings.HasPrefix(sLower, qClean) || strings.Contains(sLower, qClean) {
				match = true
			}
			if !match {
				continue
			}

			var callers []string
			for _, step := range c.Cognitive.CallFlow {
				if strings.Contains(strings.ToLower(step.Callee), sLower) && step.Caller != "" {
					callers = append(callers, step.Caller)
				}
			}

			kind := gs.Kind
			if kind == "" {
				kind = "function"
			}

			candidates = append(candidates, &SymbolLookupDetail{
				Name:      gs.Name,
				Kind:      kind,
				File:      gs.File,
				Role:      "core_contract",
				PageRank:  0.05,
				Importers: 1,
				Callers:   callers,
			})
			seen[key] = true
		}
	}

	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	return candidates
}

func sortedSymbolFiles(m map[string][]SymbolEntry) []string {
	out := make([]string, 0, len(m))
	for f := range m {
		out = append(out, f)
	}
	sort.Strings(out)
	return out
}
