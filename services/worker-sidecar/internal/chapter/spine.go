package chapter

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdpat"
)

const (
	spineMaxChains          = 6
	spineMaxContracts       = 8
	spineMaxContractMethods = 5
	spineMaxChainHops       = 4
	spineMaxExternalBounds  = 4
	spineMaxOutputChars     = 2600
)

type SpineEdge struct {
	CallerFile   string
	CallerSymbol string
	CalleeFile   string
	CalleeSymbol string
	CrossFile    bool
}

type ExecutionSpine struct {
	Contracts       []cognitive.SymbolEntry
	ContractFiles   map[string]string
	ContractMethods map[string][]string
	Chains          [][]SpineEdge
	ExternalCallers []SpineEdge
	ExternalCallees []SpineEdge
}

// Builds a deterministic cross-file execution spine from RepoSemanticGraph call edges and AST symbols
// so chapter writers explain end-to-end causality instead of isolated file-by-file summaries.
func BuildExecutionSpine(
	filePaths []string,
	symbolsByFile map[string][]cognitive.SymbolEntry,
	edges []cognitive.CallEdge,
) ExecutionSpine {
	spine := ExecutionSpine{
		ContractFiles:   make(map[string]string),
		ContractMethods: make(map[string][]string),
	}
	if len(filePaths) == 0 {
		return spine
	}

	chapterSet := make(map[string]bool, len(filePaths))
	cleanFiles := make([]string, 0, len(filePaths))
	for _, raw := range filePaths {
		clean, _ := mdpat.SplitPathAnchor(raw)
		if clean == "" {
			clean = strings.TrimSpace(raw)
		}
		if clean != "" && !chapterSet[clean] {
			chapterSet[clean] = true
			cleanFiles = append(cleanFiles, clean)
		}
	}

	// Collect top contract/type declarations across chapter files (structs, enums, traits, interfaces, classes).
	type contractCand struct {
		file  string
		entry cognitive.SymbolEntry
		score int
	}
	var contractCands []contractCand
	for _, f := range cleanFiles {
		for _, sym := range symbolsByFile[f] {
			if sym.Name == "" || sym.StartLine <= 0 {
				continue
			}
			kind := strings.ToLower(strings.TrimSpace(sym.Kind))
			if kind != "type" && kind != "class" && kind != "interface" && kind != "struct" && kind != "enum" && kind != "trait" {
				continue
			}
			span := sym.EndLine - sym.StartLine + 1
			sc := sym.Importers*5 + min(span, 80)
			contractCands = append(contractCands, contractCand{file: f, entry: sym, score: sc})
		}
	}
	sort.SliceStable(contractCands, func(i, j int) bool {
		if contractCands[i].score != contractCands[j].score {
			return contractCands[i].score > contractCands[j].score
		}
		if contractCands[i].file != contractCands[j].file {
			return contractCands[i].file < contractCands[j].file
		}
		return contractCands[i].entry.StartLine < contractCands[j].entry.StartLine
	})
	seenContract := make(map[string]bool)
	for _, c := range contractCands {
		key := c.file + "#" + c.entry.Name
		if seenContract[key] {
			continue
		}
		seenContract[key] = true
		spine.Contracts = append(spine.Contracts, c.entry)
		spine.ContractFiles[c.entry.Name] = c.file
		if len(spine.Contracts) >= spineMaxContracts {
			break
		}
	}

	if len(spine.Contracts) > 0 {
		populateContractMethods(&spine, symbolsByFile, edges)
	}

	if len(edges) == 0 {
		return spine
	}

	// Partition call edges into internal chapter edges and 1-hop external boundaries.
	type nodeKey struct {
		file string
		sym  string
	}
	adj := make(map[nodeKey][]SpineEdge)
	inDeg := make(map[nodeKey]int)
	edgeSeen := make(map[string]bool)
	var extCallersAll, extCalleesAll []SpineEdge

	for _, e := range edges {
		if e.CallerFile == "" || e.CalleeFile == "" || e.CallerSymbol == "" || e.CalleeSymbol == "" {
			continue
		}
		inCaller := chapterSet[e.CallerFile]
		inCallee := chapterSet[e.CalleeFile]
		if !inCaller && !inCallee {
			continue
		}
		se := SpineEdge{
			CallerFile:   e.CallerFile,
			CallerSymbol: e.CallerSymbol,
			CalleeFile:   e.CalleeFile,
			CalleeSymbol: e.CalleeSymbol,
			CrossFile:    e.CallerFile != e.CalleeFile,
		}
		key := se.CallerFile + "#" + se.CallerSymbol + "->" + se.CalleeFile + "#" + se.CalleeSymbol
		if edgeSeen[key] {
			continue
		}
		edgeSeen[key] = true

		switch {
		case inCaller && inCallee:
			from := nodeKey{file: se.CallerFile, sym: se.CallerSymbol}
			to := nodeKey{file: se.CalleeFile, sym: se.CalleeSymbol}
			adj[from] = append(adj[from], se)
			inDeg[to]++
		case !inCaller && inCallee:
			extCallersAll = append(extCallersAll, se)
		case inCaller && !inCallee:
			extCalleesAll = append(extCalleesAll, se)
		}
	}

	spine.ExternalCallers = selectProductionBoundaryEdges(extCallersAll, true, spineMaxExternalBounds)
	spine.ExternalCallees = selectProductionBoundaryEdges(extCalleesAll, false, spineMaxExternalBounds)

	// Sort outgoing edges per node: cross-file edges first, then deterministic path+symbol order.
	for k := range adj {
		list := adj[k]
		sort.Slice(list, func(i, j int) bool {
			if list[i].CrossFile != list[j].CrossFile {
				return list[i].CrossFile
			}
			if list[i].CalleeFile != list[j].CalleeFile {
				return list[i].CalleeFile < list[j].CalleeFile
			}
			return list[i].CalleeSymbol < list[j].CalleeSymbol
		})
		adj[k] = list
	}

	// Prefer root entrypoints (inDeg == 0) that initiate cross-file chains.
	starts := make([]nodeKey, 0, len(adj))
	for k := range adj {
		starts = append(starts, k)
	}
	sort.Slice(starts, func(i, j int) bool {
		di, dj := inDeg[starts[i]], inDeg[starts[j]]
		if (di == 0) != (dj == 0) {
			return di == 0
		}
		ci, cj := hasCrossFileEdge(adj[starts[i]]), hasCrossFileEdge(adj[starts[j]])
		if ci != cj {
			return ci
		}
		if len(adj[starts[i]]) != len(adj[starts[j]]) {
			return len(adj[starts[i]]) > len(adj[starts[j]])
		}
		if starts[i].file != starts[j].file {
			return starts[i].file < starts[j].file
		}
		return starts[i].sym < starts[j].sym
	})

	usedEdge := make(map[string]bool)
	for _, start := range starts {
		if len(spine.Chains) >= spineMaxChains {
			break
		}
		var chain []SpineEdge
		visited := map[nodeKey]bool{start: true}
		cur := start
		for hop := 0; hop < spineMaxChainHops; hop++ {
			var nextEdge *SpineEdge
			for i := range adj[cur] {
				cand := adj[cur][i]
				ek := cand.CallerFile + "#" + cand.CallerSymbol + "->" + cand.CalleeFile + "#" + cand.CalleeSymbol
				nk := nodeKey{file: cand.CalleeFile, sym: cand.CalleeSymbol}
				if visited[nk] || usedEdge[ek] {
					continue
				}
				nextEdge = &cand
				break
			}
			if nextEdge == nil {
				break
			}
			ek := nextEdge.CallerFile + "#" + nextEdge.CallerSymbol + "->" + nextEdge.CalleeFile + "#" + nextEdge.CalleeSymbol
			usedEdge[ek] = true
			chain = append(chain, *nextEdge)
			cur = nodeKey{file: nextEdge.CalleeFile, sym: nextEdge.CalleeSymbol}
			visited[cur] = true
		}
		if len(chain) > 0 {
			spine.Chains = append(spine.Chains, chain)
		}
	}

	// Sort chains so cross-file multi-hop spines appear first.
	sort.SliceStable(spine.Chains, func(i, j int) bool {
		ci, cj := countCrossFileHops(spine.Chains[i]), countCrossFileHops(spine.Chains[j])
		if ci != cj {
			return ci > cj
		}
		return len(spine.Chains[i]) > len(spine.Chains[j])
	})

	return spine
}

func populateContractMethods(
	spine *ExecutionSpine,
	symbolsByFile map[string][]cognitive.SymbolEntry,
	edges []cognitive.CallEdge,
) {
	callDeg := make(map[string]int)
	for _, e := range edges {
		if e.CallerFile != "" && e.CallerSymbol != "" {
			callDeg[e.CallerFile+"\x00"+e.CallerSymbol]++
		}
		if e.CalleeFile != "" && e.CalleeSymbol != "" {
			callDeg[e.CalleeFile+"\x00"+e.CalleeSymbol]++
		}
	}

	type methodCand struct {
		name      string
		attached  bool
		deg       int
		exported  bool
		span      int
		startLine int
	}

	for _, c := range spine.Contracts {
		f := spine.ContractFiles[c.Name]
		syms := symbolsByFile[f]
		if len(syms) == 0 {
			continue
		}
		lowerType := strings.ToLower(c.Name)
		seen := make(map[string]bool)
		var cands []methodCand
		for _, s := range syms {
			sk := strings.ToLower(strings.TrimSpace(s.Kind))
			if sk != "function" && sk != "method" {
				continue
			}
			if s.Name == "" || s.Name == c.Name || seen[s.Name] {
				continue
			}
			seen[s.Name] = true
			lowerName := strings.ToLower(s.Name)
			enclosed := s.StartLine > c.StartLine && s.EndLine > 0 && c.EndLine > c.StartLine && s.EndLine <= c.EndLine
			qualified := strings.HasPrefix(lowerName, lowerType+".") || strings.HasPrefix(lowerName, lowerType+"::")
			attached := enclosed || qualified
			deg := callDeg[f+"\x00"+s.Name]
			if !attached && deg == 0 && !s.Exported {
				continue
			}
			span := max(0, s.EndLine-s.StartLine)
			cands = append(cands, methodCand{
				name:      s.Name,
				attached:  attached,
				deg:       deg,
				exported:  s.Exported,
				span:      span,
				startLine: s.StartLine,
			})
		}
		if len(cands) == 0 {
			continue
		}
		sort.SliceStable(cands, func(i, j int) bool {
			if cands[i].attached != cands[j].attached {
				return cands[i].attached
			}
			if cands[i].deg != cands[j].deg {
				return cands[i].deg > cands[j].deg
			}
			if cands[i].exported != cands[j].exported {
				return cands[i].exported
			}
			if cands[i].span != cands[j].span {
				return cands[i].span > cands[j].span
			}
			return cands[i].startLine < cands[j].startLine
		})
		limit := min(len(cands), spineMaxContractMethods)
		methods := make([]string, 0, limit)
		for i := 0; i < limit; i++ {
			methods = append(methods, cands[i].name)
		}
		spine.ContractMethods[c.Name] = methods
	}
}

// Demotes test/example/bench/fuzzy files so production external callers and callees always win boundary slots.
func selectProductionBoundaryEdges(edges []SpineEdge, checkCaller bool, limit int) []SpineEdge {
	if len(edges) == 0 || limit <= 0 {
		return nil
	}
	extFileOf := func(e SpineEdge) string {
		if checkCaller {
			return e.CallerFile
		}
		return e.CalleeFile
	}
	var prod, aux []SpineEdge
	for _, e := range edges {
		if cognitive.IsAuxiliaryPath(extFileOf(e)) {
			aux = append(aux, e)
		} else {
			prod = append(prod, e)
		}
	}
	sortEdges := func(list []SpineEdge) {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].CallerFile != list[j].CallerFile {
				return list[i].CallerFile < list[j].CallerFile
			}
			if list[i].CallerSymbol != list[j].CallerSymbol {
				return list[i].CallerSymbol < list[j].CallerSymbol
			}
			if list[i].CalleeFile != list[j].CalleeFile {
				return list[i].CalleeFile < list[j].CalleeFile
			}
			return list[i].CalleeSymbol < list[j].CalleeSymbol
		})
	}
	sortEdges(prod)
	if len(prod) > 0 {
		if len(prod) > limit {
			return prod[:limit]
		}
		return prod
	}
	sortEdges(aux)
	if len(aux) > limit {
		return aux[:limit]
	}
	return aux
}

func hasCrossFileEdge(edges []SpineEdge) bool {
	for _, e := range edges {
		if e.CrossFile {
			return true
		}
	}
	return false
}

func countCrossFileHops(chain []SpineEdge) int {
	n := 0
	for _, e := range chain {
		if e.CrossFile {
			n++
		}
	}
	return n
}

func FormatExecutionSpineSection(spine ExecutionSpine) string {
	if len(spine.Chains) == 0 && len(spine.Contracts) == 0 && len(spine.ExternalCallers) == 0 && len(spine.ExternalCallees) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("### Verified Cross-File Execution Spine (AST/RSG Ground Truth)\n")
	sb.WriteString("Use these verified call chains and data contracts to explain end-to-end runtime causality across files rather than isolated file summaries:\n")

	if len(spine.Contracts) > 0 {
		sb.WriteString("- Core Contracts & State Types:\n")
		for _, c := range spine.Contracts {
			f := spine.ContractFiles[c.Name]
			if methods := spine.ContractMethods[c.Name]; len(methods) > 0 {
				fmt.Fprintf(&sb, "  - `%s` (%s) in `%s` (L%d-L%d) — key methods: `%s`\n",
					c.Name, c.Kind, f, c.StartLine, c.EndLine, strings.Join(methods, "`, `"))
			} else {
				fmt.Fprintf(&sb, "  - `%s` (%s) in `%s` (L%d-L%d)\n", c.Name, c.Kind, f, c.StartLine, c.EndLine)
			}
		}
	}

	if len(spine.Chains) > 0 {
		sb.WriteString("- End-to-End Call Chains:\n")
		for idx, chain := range spine.Chains {
			if len(chain) == 0 {
				continue
			}
			var parts []string
			parts = append(parts, fmt.Sprintf("`%s::%s`", path.Base(chain[0].CallerFile), chain[0].CallerSymbol))
			for _, e := range chain {
				parts = append(parts, fmt.Sprintf("`%s::%s`", path.Base(e.CalleeFile), e.CalleeSymbol))
			}
			fmt.Fprintf(&sb, "  %d. %s\n", idx+1, strings.Join(parts, " -> "))
		}
	}

	if len(spine.ExternalCallers) > 0 {
		sb.WriteString("- Inbound Callers (Upstream Triggers):\n")
		for _, e := range spine.ExternalCallers {
			fmt.Fprintf(&sb, "  - `%s::%s` -> `%s::%s`\n", e.CallerFile, e.CallerSymbol, path.Base(e.CalleeFile), e.CalleeSymbol)
		}
	}

	if len(spine.ExternalCallees) > 0 {
		sb.WriteString("- Outbound Dependencies (Downstream Sinks):\n")
		for _, e := range spine.ExternalCallees {
			fmt.Fprintf(&sb, "  - `%s::%s` -> `%s::%s`\n", path.Base(e.CallerFile), e.CallerSymbol, e.CalleeFile, e.CalleeSymbol)
		}
	}

	out := strings.TrimSpace(sb.String())
	if len(out) > spineMaxOutputChars {
		return mdpat.TruncateRunes(out, spineMaxOutputChars, "…")
	}
	return out
}

// Extracts verified AST call steps from an ExecutionSpine so Mermaid skeletons render real cross-file call flows when cog.CallFlow is empty.
func ExtractSpineCallFlowSteps(spine ExecutionSpine, maxSteps int) []cognitive.ModuleCallStep {
	if maxSteps <= 0 {
		maxSteps = 6
	}
	var steps []cognitive.ModuleCallStep
	seen := make(map[string]bool)
	addEdge := func(e SpineEdge) {
		if len(steps) >= maxSteps {
			return
		}
		key := e.CallerSymbol + "->" + e.CalleeSymbol + "@" + e.CalleeFile
		if seen[key] {
			return
		}
		seen[key] = true
		steps = append(steps, cognitive.ModuleCallStep{
			Caller:     e.CallerSymbol,
			Callee:     e.CalleeSymbol,
			CalleeFile: path.Base(e.CalleeFile),
		})
	}
	for _, chain := range spine.Chains {
		for _, e := range chain {
			addEdge(e)
		}
	}
	for _, e := range spine.ExternalCallees {
		addEdge(e)
	}
	return steps
}

// Returns the deduplicated set of core AST symbol names participating in the chapter's execution spine
// (contracts, cross-file call chains, and boundary triggers) for semantic code projection and intent mining.
func SpineFocusSymbols(spine ExecutionSpine) map[string]bool {
	out := make(map[string]bool)
	add := func(name string) {
		name = strings.TrimSpace(name)
		if len(name) >= 2 {
			out[name] = true
		}
	}
	for _, c := range spine.Contracts {
		add(c.Name)
	}
	for _, chain := range spine.Chains {
		for _, e := range chain {
			add(e.CallerSymbol)
			add(e.CalleeSymbol)
		}
	}
	for _, e := range spine.ExternalCallers {
		add(e.CalleeSymbol)
	}
	for _, e := range spine.ExternalCallees {
		add(e.CallerSymbol)
	}
	return out
}

func SpineFocusSymbolList(spine ExecutionSpine) []string {
	set := SpineFocusSymbols(spine)
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
