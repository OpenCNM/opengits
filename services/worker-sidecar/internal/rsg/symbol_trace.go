package rsg

import (
	"sort"
	"strings"
)

type CallPathStep struct {
	FromFile   string `json:"fromFile"`
	FromSymbol string `json:"fromSymbol"`
	FromLine   int    `json:"fromLine,omitempty"`
	ToFile     string `json:"toFile"`
	ToSymbol   string `json:"toSymbol"`
	ToLine     int    `json:"toLine,omitempty"`
	CrossFile  bool   `json:"crossFile"`
}

type CallPathResult struct {
	Found bool                `json:"found"`
	From  *SymbolLookupDetail `json:"from,omitempty"`
	To    *SymbolLookupDetail `json:"to,omitempty"`
	Hops  int                 `json:"hops"`
	Steps []CallPathStep      `json:"steps,omitempty"`
}

// TraceCallPath computes the shortest directed call chain from fromSym to toSym over RSG CallEdges via BFS.
func TraceCallPath(artifact *SemanticGraphArtifact, fromSym, toSym string, maxDepth int) *CallPathResult {
	if artifact == nil {
		return nil
	}
	fromDetail := LookupSymbolDetail(artifact, fromSym, "")
	toDetail := LookupSymbolDetail(artifact, toSym, "")
	res := &CallPathResult{
		From: fromDetail,
		To:   toDetail,
	}
	if fromDetail == nil || toDetail == nil {
		return res
	}
	if maxDepth <= 0 {
		maxDepth = 8
	}

	type nodeKey struct {
		file string
		sym  string
	}

	startNode := nodeKey{file: normalizeRepoPath(fromDetail.File), sym: fromDetail.Name}
	targetNode := nodeKey{file: normalizeRepoPath(toDetail.File), sym: toDetail.Name}

	if startNode == targetNode {
		res.Found = true
		res.Hops = 0
		return res
	}

	// Build line lookup for fast coordinate annotation.
	lineOf := make(map[nodeKey]int)
	for f, syms := range artifact.SymbolsByFile {
		cf := normalizeRepoPath(f)
		for _, s := range syms {
			if s.StartLine > 0 {
				lineOf[nodeKey{file: cf, sym: s.Name}] = s.StartLine
			}
		}
	}

	// Build deterministic adjacency list keyed by (file, symbol) plus symbol-only fallback when edge omits file.
	type edgeOut struct {
		to   nodeKey
		rawF string
		rawT string
	}
	adj := make(map[nodeKey][]edgeOut)
	adjBySym := make(map[string][]edgeOut)

	for _, e := range artifact.CallEdges {
		if e.CallerSymbol == "" || e.CalleeSymbol == "" {
			continue
		}
		cf := normalizeRepoPath(e.CallerFile)
		tf := normalizeRepoPath(e.CalleeFile)
		if tf == "" {
			tf = cf
		}
		src := nodeKey{file: cf, sym: e.CallerSymbol}
		dst := nodeKey{file: tf, sym: e.CalleeSymbol}
		if src == dst {
			continue
		}
		eo := edgeOut{to: dst, rawF: e.CallerFile, rawT: e.CalleeFile}
		adj[src] = append(adj[src], eo)
		adjBySym[strings.ToLower(e.CallerSymbol)] = append(adjBySym[strings.ToLower(e.CallerSymbol)], eo)
	}

	sortEdges := func(list []edgeOut) {
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].to.file != list[j].to.file {
				return list[i].to.file < list[j].to.file
			}
			return list[i].to.sym < list[j].to.sym
		})
	}
	for k := range adj {
		sortEdges(adj[k])
	}
	for k := range adjBySym {
		sortEdges(adjBySym[k])
	}

	type queueItem struct {
		node  nodeKey
		depth int
	}
	type parentLink struct {
		prev nodeKey
		edge edgeOut
	}

	visited := map[nodeKey]bool{startNode: true}
	parent := make(map[nodeKey]parentLink)
	queue := []queueItem{{node: startNode, depth: 0}}

	var hitNode *nodeKey
	var nameFallbackHit *nodeKey
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		if curr.depth >= maxDepth {
			continue
		}

		neighbors := adj[curr.node]
		if len(neighbors) == 0 {
			neighbors = adjBySym[strings.ToLower(curr.node.sym)]
		}
		for _, eo := range neighbors {
			next := eo.to
			if visited[next] {
				continue
			}
			visited[next] = true
			parent[next] = parentLink{prev: curr.node, edge: eo}

			sameSym := strings.EqualFold(next.sym, targetNode.sym)
			sameFile := next.file == targetNode.file || next.file == "" || targetNode.file == ""
			if sameSym && sameFile {
				hit := next
				hitNode = &hit
				break
			}
			if sameSym && nameFallbackHit == nil {
				hit := next
				nameFallbackHit = &hit
			}
			queue = append(queue, queueItem{node: next, depth: curr.depth + 1})
		}
		if hitNode != nil {
			break
		}
	}

	if hitNode == nil && nameFallbackHit != nil {
		hitNode = nameFallbackHit
		if hitNode.file != "" {
			if reached := LookupSymbolDetail(artifact, hitNode.sym, hitNode.file); reached != nil {
				res.To = reached
			}
		}
	}

	if hitNode == nil {
		return res
	}

	var rev []CallPathStep
	cur := *hitNode
	for cur != startNode {
		link, ok := parent[cur]
		if !ok {
			break
		}
		fromF := link.edge.rawF
		if fromF == "" {
			fromF = link.prev.file
		}
		toF := link.edge.rawT
		if toF == "" {
			toF = cur.file
		}
		rev = append(rev, CallPathStep{
			FromFile:   fromF,
			FromSymbol: link.prev.sym,
			FromLine:   lineOf[link.prev],
			ToFile:     toF,
			ToSymbol:   cur.sym,
			ToLine:     lineOf[cur],
			CrossFile:  normalizeRepoPath(fromF) != normalizeRepoPath(toF),
		})
		cur = link.prev
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}

	res.Found = true
	res.Hops = len(rev)
	res.Steps = rev
	return res
}
