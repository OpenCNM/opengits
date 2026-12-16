package chapter

import (
	"fmt"
	"path"
	"strings"

	"github.com/opengits/worker-sidecar/internal/cognitive"
	"github.com/opengits/worker-sidecar/internal/mdpat"
)

type SkeletonOptions struct {
	MaxCallSteps    int
	IncludeExternal bool
	AllowedFiles    []string
}

type skeletonCallEdge struct {
	caller     string
	callee     string
	calleeFile string
}

func maxCallEdgeComponentSize(edges []skeletonCallEdge) int {
	adj := make(map[string][]string, len(edges)*2)
	for _, e := range edges {
		adj[e.caller] = append(adj[e.caller], e.callee)
		adj[e.callee] = append(adj[e.callee], e.caller)
	}
	visited := make(map[string]bool, len(adj))
	maxSize := 0
	for node := range adj {
		if visited[node] {
			continue
		}
		queue := []string{node}
		visited[node] = true
		size := 0
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			size++
			for _, nxt := range adj[cur] {
				if !visited[nxt] {
					visited[nxt] = true
					queue = append(queue, nxt)
				}
			}
		}
		if size > maxSize {
			maxSize = size
		}
	}
	return maxSize
}

func BuildModuleArchitectureMermaidSkeleton(title string, cog *cognitive.ModuleCognition, goldenSymbols []cognitive.ModuleGoldenSymbol, opts SkeletonOptions) string {
	maxSteps := opts.MaxCallSteps
	if maxSteps <= 0 {
		maxSteps = 6
	}

	cleanTitle := strings.ReplaceAll(title, `"`, "''")
	cleanTitle = strings.TrimSpace(cleanTitle)
	if cleanTitle == "" {
		cleanTitle = "Module Architecture"
	}

	var b strings.Builder
	b.WriteString("```mermaid\nflowchart TD\n")

	nodeIdMap := make(map[string]string)
	nextId := 1
	getNodeId := func(sym string) string {
		if existing, ok := nodeIdMap[sym]; ok {
			return existing
		}
		newId := fmt.Sprintf("fn%d", nextId)
		nextId++
		nodeIdMap[sym] = newId
		return newId
	}

	subgraphId := "ChapterMod"
	b.WriteString(fmt.Sprintf("  subgraph %s[\"%s\"]\n", subgraphId, cleanTitle))

	var firstNodeId string
	var lastNodeId string
	hasInternalNodes := false

	allowedFileSet := make(map[string]bool, len(opts.AllowedFiles))
	for _, f := range opts.AllowedFiles {
		norm := strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(f, "\\", "/")), "./")
		if norm != "" {
			allowedFileSet[norm] = true
			allowedFileSet[path.Base(norm)] = true
		}
	}
	matchesAllowedFile := func(fp string) bool {
		if len(allowedFileSet) == 0 {
			return true
		}
		norm := strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(fp, "\\", "/")), "./")
		return allowedFileSet[norm] || allowedFileSet[path.Base(norm)]
	}

	declaredNodes := make(map[string]bool)
	seenEdges := make(map[string]bool)

	var callEdges []skeletonCallEdge
	if cog != nil && len(cog.CallFlow) > 0 {
		selectedSteps := make([]cognitive.ModuleCallStep, 0, len(cog.CallFlow))
		if len(allowedFileSet) > 0 {
			for _, step := range cog.CallFlow {
				if step.CalleeFile != "" && matchesAllowedFile(step.CalleeFile) {
					selectedSteps = append(selectedSteps, step)
				}
			}
		}
		if len(selectedSteps) == 0 {
			selectedSteps = cog.CallFlow
		}

		for _, step := range selectedSteps {
			caller := strings.TrimSpace(step.Caller)
			callee := strings.TrimSpace(step.Callee)
			if caller == "" || callee == "" || caller == callee {
				continue
			}
			edgeKey := caller + "->" + callee
			if seenEdges[edgeKey] {
				continue
			}
			seenEdges[edgeKey] = true
			callEdges = append(callEdges, skeletonCallEdge{
				caller:     caller,
				callee:     callee,
				calleeFile: step.CalleeFile,
			})
			if len(callEdges) >= maxSteps {
				break
			}
		}

		// Reject fragmented call lists where every edge is an isolated 2-node island (no two edges share a node);
		// forcing disconnected 1-hop pairs as "Ground Truth" causes prose/diagram mismatch.
		if len(callEdges) >= 2 && maxCallEdgeComponentSize(callEdges) < 3 {
			hasExternal := opts.IncludeExternal && (len(cog.UpstreamModules) > 0 || len(cog.DownstreamModules) > 0)
			if !hasExternal {
				return ""
			}
			callEdges = nil
		}

		for _, edge := range callEdges {
			callerId := getNodeId(edge.caller)
			calleeId := getNodeId(edge.callee)
			callerLabel := strings.ReplaceAll(edge.caller, `"`, "''")
			calleeLabel := strings.ReplaceAll(edge.callee, `"`, "''")

			if !declaredNodes[callerId] {
				declaredNodes[callerId] = true
				b.WriteString(fmt.Sprintf("    %s[\"%s()\"]\n", callerId, callerLabel))
			}
			if !declaredNodes[calleeId] {
				declaredNodes[calleeId] = true
				if edge.calleeFile != "" {
					b.WriteString(fmt.Sprintf("    %s[\"%s()<br/>%s\"]\n", calleeId, calleeLabel, strings.ReplaceAll(edge.calleeFile, `"`, "''")))
				} else {
					b.WriteString(fmt.Sprintf("    %s[\"%s()\"]\n", calleeId, calleeLabel))
				}
			}
			b.WriteString(fmt.Sprintf("    %s --> %s\n", callerId, calleeId))

			if firstNodeId == "" {
				firstNodeId = callerId
			}
			lastNodeId = calleeId
			hasInternalNodes = true
		}
	}

	if !hasInternalNodes {
		symbols := goldenSymbols
		if len(symbols) == 0 && cog != nil {
			symbols = cog.GoldenSymbols
		}
		if len(symbols) > 0 {
			symCount := 0
			var prevId string
			for _, sym := range symbols {
				name := strings.TrimSpace(sym.Name)
				if name == "" {
					continue
				}
				symId := getNodeId(name)
				kindStr := ""
				if sym.Kind != "" {
					kindStr = fmt.Sprintf(" (%s)", sym.Kind)
				}
				label := strings.ReplaceAll(name+kindStr, `"`, "''")
				b.WriteString(fmt.Sprintf("    %s[\"%s\"]\n", symId, label))

				if firstNodeId == "" {
					firstNodeId = symId
				}
				if prevId != "" {
					b.WriteString(fmt.Sprintf("    %s -.-> %s\n", prevId, symId))
				}
				prevId = symId
				lastNodeId = symId
				hasInternalNodes = true

				symCount++
				if symCount >= 4 {
					break
				}
			}
		}
	}

	if !hasInternalNodes {
		// Returns empty string when neither internal AST nodes nor external boundaries exist instead of faking a node.
		if !opts.IncludeExternal || cog == nil || (len(cog.UpstreamModules) == 0 && len(cog.DownstreamModules) == 0) {
			return ""
		}
		singleId := getNodeId(cleanTitle)
		b.WriteString(fmt.Sprintf("    %s[\"%s Core\"]\n", singleId, cleanTitle))
		firstNodeId = singleId
		lastNodeId = singleId
	}

	b.WriteString("  end\n")

	if opts.IncludeExternal && cog != nil {
		upCount := 0
		for _, up := range cog.UpstreamModules {
			upName := strings.TrimSpace(up)
			if upName == "" {
				continue
			}
			upId := fmt.Sprintf("up%d", upCount+1)
			cleanUp := strings.ReplaceAll(upName, `"`, "''")
			b.WriteString(fmt.Sprintf("  %s([\"Prerequisite: %s\"]) --> %s\n", upId, cleanUp, firstNodeId))
			upCount++
			if upCount >= 2 {
				break
			}
		}

		downCount := 0
		for _, down := range cog.DownstreamModules {
			downName := strings.TrimSpace(down)
			if downName == "" {
				continue
			}
			downId := fmt.Sprintf("down%d", downCount+1)
			cleanDown := strings.ReplaceAll(downName, `"`, "''")
			b.WriteString(fmt.Sprintf("  %s --> %s([\"Dependent: %s\"])\n", lastNodeId, downId, cleanDown))
			downCount++
			if downCount >= 2 {
				break
			}
		}
	}

	b.WriteString("```")
	return b.String()
}

// Projects RSG topology into the physically isomorphic Mermaid diagram type:
// cross-file call chains (>=2 distinct files and >=2 cross-file hops) project as a
// sequenceDiagram with real file participants and AST calls; otherwise falls back to flowchart TD.
func BuildIsomorphicMermaidSkeleton(
	title string,
	spine ExecutionSpine,
	cog *cognitive.ModuleCognition,
	opts SkeletonOptions,
) string {
	maxSteps := opts.MaxCallSteps
	if maxSteps <= 0 {
		maxSteps = 6
	}

	var crossSteps []SpineEdge
	participantFiles := make([]string, 0, 6)
	participantAlias := make(map[string]string)
	addParticipant := func(filePath string) string {
		if a, ok := participantAlias[filePath]; ok {
			return a
		}
		alias := fmt.Sprintf("m%d", len(participantFiles)+1)
		participantAlias[filePath] = alias
		participantFiles = append(participantFiles, filePath)
		return alias
	}

	for _, chain := range spine.Chains {
		for _, e := range chain {
			if !e.CrossFile || e.CallerFile == "" || e.CalleeFile == "" || e.CalleeSymbol == "" {
				continue
			}
			crossSteps = append(crossSteps, e)
			addParticipant(e.CallerFile)
			addParticipant(e.CalleeFile)
			if len(crossSteps) >= maxSteps {
				break
			}
		}
		if len(crossSteps) >= maxSteps {
			break
		}
	}

	if len(crossSteps) >= 2 && len(participantFiles) >= 2 && len(participantFiles) <= 6 {
		var b strings.Builder
		b.WriteString("```mermaid\nsequenceDiagram\n")
		for _, f := range participantFiles {
			alias := participantAlias[f]
			label := strings.ReplaceAll(path.Base(f), `"`, "''")
			if dir := path.Base(path.Dir(f)); dir != "" && dir != "." && dir != "src" {
				label = strings.ReplaceAll(dir+"/"+path.Base(f), `"`, "''")
			}
			fmt.Fprintf(&b, "  participant %s as %s\n", alias, label)
		}
		for _, step := range crossSteps {
			from := participantAlias[step.CallerFile]
			to := participantAlias[step.CalleeFile]
			caller := strings.ReplaceAll(step.CallerSymbol, ":", "_")
			callee := strings.ReplaceAll(step.CalleeSymbol, ":", "_")
			fmt.Fprintf(&b, "  %s->>%s: %s() -> %s()\n", from, to, caller, callee)
		}
		b.WriteString("```")
		return b.String()
	}

	var golden []cognitive.ModuleGoldenSymbol
	if cog != nil {
		golden = cog.GoldenSymbols
	}
	return BuildModuleArchitectureMermaidSkeleton(title, cog, golden, opts)
}

var skeletonLabelRe = mdpat.SkeletonLabelRe

// Skips subgraph containers and fallback Core nodes so only real AST entities enter grounding checks.
func ExtractSymbolsFromSkeleton(skeleton string) []string {
	lines := strings.Split(skeleton, "\n")
	var symbols []string
	seen := make(map[string]bool)

	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "subgraph ") {
			continue
		}
		if strings.HasSuffix(trim, ` Core"]`) || strings.HasSuffix(trim, ` Core"])`) {
			continue
		}

		matches := skeletonLabelRe.FindAllStringSubmatch(trim, -1)
		for _, m := range matches {
			raw := m[1]
			if raw == "" {
				raw = m[2]
			}
			raw = strings.TrimSpace(raw)
			if idx := strings.Index(raw, "<br/>"); idx >= 0 {
				raw = raw[:idx]
			}
			raw = strings.TrimSuffix(raw, "()")
			if idx := strings.Index(raw, " ("); idx >= 0 {
				raw = raw[:idx]
			}
			raw = strings.TrimPrefix(raw, "Prerequisite: ")
			raw = strings.TrimPrefix(raw, "Dependent: ")
			clean := strings.TrimSpace(raw)
			if len(clean) >= 2 && !isReservedMermaidLabel(clean) && !seen[clean] {
				seen[clean] = true
				symbols = append(symbols, clean)
			}
		}
	}
	return symbols
}

func isReservedMermaidLabel(s string) bool {
	lower := strings.ToLower(s)
	return lower == "flowchart" || lower == "td" || lower == "lr" ||
		lower == "subgraph" || lower == "end" || lower == "graph" ||
		lower == "empty" || lower == "module architecture"
}

// Counts how many extracted Mermaid symbols/identifiers match the chapter's verified AST symbol set.
// Supports flowchart labels (including dual-label "中文 (SymbolName)"), sequenceDiagram calls, and stateDiagram-v2 states.
func VerifyMermaidAgainstSymbols(mermaidBlock string, knownSymbols map[string]bool) (matched, total int) {
	if len(knownSymbols) == 0 || strings.TrimSpace(mermaidBlock) == "" {
		return 0, 0
	}
	syms := ExtractSymbolsFromSkeleton(mermaidBlock)
	seen := make(map[string]bool, len(syms))
	for _, s := range syms {
		seen[s] = true
		total++
		if knownSymbols[s] {
			matched++
		}
	}

	// Scan raw lines for embedded AST identifiers in dual-labels ("中文 (submission_loop)"),
	// sequenceDiagram calls ("A->>B: fn()"), and stateDiagram-v2 transitions ("Idle --> ActiveTurn: ev").
	for _, rawLine := range strings.Split(mermaidBlock, "\n") {
		trim := strings.TrimSpace(rawLine)
		if trim == "" || strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "%%") || strings.HasPrefix(trim, "subgraph ") {
			continue
		}
		for _, m := range skeletonLabelRe.FindAllStringSubmatch(trim, -1) {
			rawLabel := m[1]
			if rawLabel == "" {
				rawLabel = m[2]
			}
			for _, tok := range extractIdentWords(rawLabel) {
				if !seen[tok] && knownSymbols[tok] {
					seen[tok] = true
					total++
					matched++
				}
			}
		}
		if idx := strings.Index(trim, ":"); idx > 0 && (strings.Contains(trim[:idx], "->>") || strings.Contains(trim[:idx], "-->>")) {
			msg := strings.TrimSpace(trim[idx+1:])
			for _, tok := range extractIdentWords(msg) {
				if !seen[tok] && knownSymbols[tok] {
					seen[tok] = true
					total++
					matched++
				}
			}
		}
		if strings.Contains(trim, "-->") && !strings.Contains(trim, "[") {
			leftRight := trim
			if colon := strings.Index(leftRight, ":"); colon >= 0 {
				leftRight = leftRight[:colon]
			}
			for _, side := range strings.Split(leftRight, "-->") {
				tok := strings.TrimSpace(side)
				if tok == "" || tok == "[*]" || seen[tok] {
					continue
				}
				if knownSymbols[tok] {
					seen[tok] = true
					total++
					matched++
				}
			}
		}
	}
	return matched, total
}
