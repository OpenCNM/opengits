package mcp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/rsg"
)

const maxBatchReadSymbols = 10

func parseBatchSymbolList(raw string) []string {
	if !strings.Contains(raw, ",") {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, part := range strings.Split(raw, ",") {
		s := strings.TrimSpace(part)
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
		if len(out) >= maxBatchReadSymbols {
			break
		}
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// runBatchReadSymbols resolves multiple symbols in one round-trip against the pinned RSG,
// projecting verified AST contracts/topology, missing-symbol corrections, internal causal edges
// (direct + 1-hop bridges), and deduplicated Gotcha invariants + test assertions.
func (s *readService) runBatchReadSymbols(
	ctx context.Context,
	resolved *ResolvedRepo,
	userID, clientName string,
	symbols []string,
	args readSymbolArgs,
	startTime time.Time,
) readResult {
	repo := resolved.Repository
	sha := s.resolveRepoSha(ctx, repo)
	graphDir := resolveGraphDir()
	archiveRoot := resolveArchiveRoot()
	cleanFile := strings.TrimSpace(deref(args.File))

	aspect := "contract"
	if args.Aspect != nil && strings.TrimSpace(*args.Aspect) != "" {
		aspect = strings.ToLower(strings.TrimSpace(*args.Aspect))
	}
	if aspect != "contract" && aspect != "architecture" && aspect != "implementation" {
		aspect = "contract"
	}

	includeCode := true
	if args.IncludeCode != nil {
		includeCode = *args.IncludeCode
	}

	artifact := s.loadSemanticGraphForMCP(ctx, graphDir, repo.Owner, repo.Repo, sha, repo.Branch)
	if artifact == nil {
		msg := fmt.Sprintf("Error: Semantic graph not available for %s/%s; cannot batch-verify symbols %v.", repo.Owner, repo.Repo, symbols)
		s.recordTelemetry(ctx, CallLogEntry{
			ToolName: "read_symbol", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
			Dimension: "code", Status: "BLIND_SPOT", ResultCount: 0,
			ResponseTimeMs: time.Since(startTime).Milliseconds(),
			ResponseTokens: EstimateTokens(msg),
			QuerySnippet:   strings.Join(symbols, ","),
		})
		return readResult{Text: msg, IsError: true}
	}

	type resolvedItem struct {
		requested   string
		detail      *rsg.SymbolLookupDetail
		suggestions []*rsg.SymbolLookupDetail
	}
	items := make([]resolvedItem, 0, len(symbols))
	var verified []*rsg.SymbolLookupDetail
	neededFiles := make(map[string]bool)

	for _, sym := range symbols {
		det := rsg.LookupSymbolDetail(artifact, sym, cleanFile)
		if det != nil {
			items = append(items, resolvedItem{requested: sym, detail: det})
			verified = append(verified, det)
			if det.File != "" {
				neededFiles[det.File] = true
			}
		} else {
			sug := rsg.SearchSymbols(artifact, rsg.SearchSymbolsOptions{Query: sym, Limit: 3})
			items = append(items, resolvedItem{requested: sym, suggestions: sug})
		}
	}

	// Single-pass batched source read across all verified symbol files (and sibling test files).
	fileContents := make(map[string]string, len(neededFiles))
	if len(verified) > 0 && (includeCode || aspect == "architecture") {
		batchPaths := make([]string, 0, len(neededFiles)*2)
		seenPath := make(map[string]bool)
		for fp := range neededFiles {
			if !seenPath[fp] {
				seenPath[fp] = true
				batchPaths = append(batchPaths, fp)
			}
			for _, sib := range siblingTestFileCandidates(fp) {
				if !seenPath[sib] {
					seenPath[sib] = true
					batchPaths = append(batchPaths, sib)
				}
			}
		}
		for _, ref := range nonEmptyStrings(sha, repo.Branch) {
			for _, p := range batchPaths {
				if _, already := fileContents[p]; already {
					continue
				}
				if raw := readRawArchiveFileForSymbol(archiveRoot, repo.Owner, repo.Repo, ref, p); raw != "" {
					fileContents[p] = raw
				}
			}
			if len(fileContents) < len(neededFiles) && archiveRoot != "" {
				compactPath := archive.ResolveCompactArchivePath(archiveRoot, repo.Owner, repo.Repo, ref)
				if cst, cerr := os.Stat(compactPath); cerr == nil && !cst.IsDir() {
					if files, err := archive.ReadFilesFromCompactArchive(compactPath, batchPaths, maxSourceFileReadBytes); err == nil {
						for k, v := range files {
							if v != "" {
								fileContents[k] = v
							}
						}
					}
				}
			}
			if len(fileContents) >= len(neededFiles) {
				break
			}
		}

		// Reuse SSOT immutable commit-pinned source fetch concurrently for files absent from local archive
		// (e.g. production nodes serving repos transcribed on another host).
		if includeCode && aspect != "architecture" {
			var missingFiles []string
			for fp := range neededFiles {
				norm := strings.TrimPrefix(filepath.ToSlash(filepath.Clean("/"+fp)), "/")
				if fileContents[fp] == "" && fileContents[norm] == "" {
					missingFiles = append(missingFiles, fp)
				}
			}
			if len(missingFiles) > 0 {
				fetchRef := sha
				if fetchRef == "" {
					fetchRef = repo.Branch
				}
				if fetchRef != "" {
					fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
					var mu sync.Mutex
					var wg sync.WaitGroup
					for _, fp := range missingFiles {
						wg.Add(1)
						go func(targetPath string) {
							defer wg.Done()
							if raw := fetchImmutableSourceFile(fetchCtx, archiveRoot, repo.Owner, repo.Repo, fetchRef, targetPath); raw != "" {
								mu.Lock()
								fileContents[targetPath] = raw
								mu.Unlock()
							}
						}(fp)
					}
					wg.Wait()
					cancel()
				}
			}
		}
	}

	lookupFileContent := func(p string) string {
		if c, ok := fileContents[p]; ok && c != "" {
			return c
		}
		norm := strings.TrimPrefix(filepath.ToSlash(filepath.Clean("/"+p)), "/")
		return fileContents[norm]
	}

	var b strings.Builder
	if wm := formatRepoFreshnessWatermark(repo, sha); wm != "" {
		b.WriteString(wm)
	}
	fmt.Fprintf(&b, "# 🔬 Batch Contract Verification & Subgraph (%d/%d verified · mode=%s)\n\n",
		len(verified), len(symbols), aspect)

	outlineFn, syntaxValidFn := buildMcpTreeSitterHooks(ctx)

	for _, it := range items {
		if it.detail == nil {
			fmt.Fprintf(&b, "### ❌ `%s` — NOT FOUND in pinned AST\n", it.requested)
			if len(it.suggestions) > 0 {
				var sugParts []string
				for _, sg := range it.suggestions {
					sugParts = append(sugParts, fmt.Sprintf("`%s` (%s, `%s`)", sg.Name, sg.Kind, sg.File))
				}
				fmt.Fprintf(&b, "- **Closest real symbols**: %s\n\n", strings.Join(sugParts, "; "))
			} else {
				b.WriteString("- *(No close AST match found — check spelling or run `search(filter=\"symbols\")`)*\n\n")
			}
			continue
		}

		d := it.detail
		kind := d.Kind
		if kind == "" {
			kind = "symbol"
		}
		lineInfo := ""
		if d.StartLine > 0 && d.EndLine >= d.StartLine {
			lineInfo = fmt.Sprintf(" (L%d-L%d)", d.StartLine, d.EndLine)
		}
		fmt.Fprintf(&b, "### ✅ `%s` (%s) — `%s`%s\n", d.Name, kind, d.File, lineInfo)
		fmt.Fprintf(&b, "- **Role**: `%s` | **PageRank**: %.3f | **Importers**: %d\n",
			roleDisplayLabel(d.Role), d.PageRank, d.Importers)

		if len(d.TypeMethods) > 0 {
			limit := minInt(6, len(d.TypeMethods))
			fmt.Fprintf(&b, "- **Methods**: `%s`\n", strings.Join(d.TypeMethods[:limit], "`, `"))
		}
		if len(d.TopImporterFiles) > 0 {
			limit := minInt(4, len(d.TopImporterFiles))
			fmt.Fprintf(&b, "- **Top Consumers**: %s\n", strings.Join(d.TopImporterFiles[:limit], "; "))
		}
		if len(d.Callers) > 0 {
			limit := minInt(4, len(d.Callers))
			fmt.Fprintf(&b, "- **Callers**: %s\n", strings.Join(d.Callers[:limit], ", "))
		}
		if len(d.Callees) > 0 {
			limit := minInt(4, len(d.Callees))
			fmt.Fprintf(&b, "- **Callees**: %s\n", strings.Join(d.Callees[:limit], ", "))
		}

		if aspect != "architecture" && includeCode {
			if raw := lookupFileContent(d.File); raw != "" {
				snippet := sliceSymbolSourceContent(raw, d.Name, d.StartLine, d.EndLine)
				if snippet != "" {
					lang := detectSourceLanguage(d.File)
					projMode := armor.AspectContract
					maxLines := 18
					if aspect == "implementation" {
						projMode = armor.AspectCore
						maxLines = 32
					}
					sig := armor.SliceCodeSemanticProjectionWithAST(snippet, d.Name, lang, projMode, d.StartLine, d.EndLine, maxLines, nil, outlineFn, syntaxValidFn)
					if sig == "" {
						sig = armor.ExtractSymbolSignatureForKind(snippet, d.Name, lang, d.Kind)
					}
					if sig != "" {
						fmt.Fprintf(&b, "```%s\n%s\n```\n", lang, sig)
					}
				}
			}
		}
		b.WriteString("\n")
	}

	// Internal causal closure subgraph connecting verified batch symbols/files (direct + 1-hop bridges).
	if len(verified) >= 2 {
		if edges := extractBatchSubgraphEdges(artifact, verified); len(edges) > 0 {
			b.WriteString("### 🔗 Subgraph Closure (Verified Call & Import Edges)\n")
			for _, e := range edges {
				fmt.Fprintf(&b, "- %s\n", e)
			}
			b.WriteString("\n")
		}
	}

	// Deduplicated shared Gotchas and behavioral test assertions across all verified symbols.
	seenGotcha := make(map[string]bool)
	var sharedGotchas []string
	seenTest := make(map[string]bool)
	var sharedTests []SymbolTestContract

	// Reuse fetched DocumentChunk rows across all verified symbols in this batch (at most 6 doc queries total vs 60).
	batchDocChunkCache := make(map[string][]Chunk, 8)
	for _, d := range verified {
		if g := s.findSymbolDocGroundingWithCache(ctx, resolved, "", d.File, d.Name, batchDocChunkCache); g != nil {
			for _, gt := range g.Gotchas {
				key := strings.TrimSpace(gt)
				if key != "" && !seenGotcha[key] {
					seenGotcha[key] = true
					sharedGotchas = append(sharedGotchas, key)
					if len(sharedGotchas) >= 6 {
						break
					}
				}
			}
		}
		if len(sharedTests) < 4 {
			var found []SymbolTestContract
			if raw := lookupFileContent(d.File); raw != "" {
				found = extractSymbolTestContracts(raw, d.File, d.Name, 2)
			}
			if len(found) == 0 {
				for _, sib := range siblingTestFileCandidates(d.File) {
					if sibRaw := lookupFileContent(sib); sibRaw != "" {
						found = extractSymbolTestContracts(sibRaw, sib, d.Name, 2)
						if len(found) > 0 {
							break
						}
					}
				}
			}
			for _, tc := range found {
				tk := tc.File + "::" + tc.Name
				if !seenTest[tk] {
					seenTest[tk] = true
					sharedTests = append(sharedTests, tc)
				}
			}
		}
	}

	if len(sharedGotchas) > 0 {
		b.WriteString("### ⚠️ Shared Architectural Invariants & Gotchas\n")
		for _, g := range sharedGotchas {
			fmt.Fprintf(&b, "- %s\n", g)
		}
		b.WriteString("\n")
	}
	if len(sharedTests) > 0 {
		formatTestContractsBlock(&b, sharedTests)
	}

	outText := strings.TrimRight(b.String(), "\n")
	status := "SUCCESS"
	if len(verified) == 0 {
		status = "BLIND_SPOT"
	}
	s.recordTelemetry(ctx, CallLogEntry{
		ToolName: "read_symbol", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
		Dimension: "code", Status: status, ResultCount: len(verified),
		ResponseTimeMs: time.Since(startTime).Milliseconds(),
		ResponseTokens: EstimateTokens(outText),
		QuerySnippet:   strings.Join(symbols, ","),
	})
	return readResult{
		Text:          outText,
		ResourceLinks: buildSymbolResourceLinks(repo, verified, len(sharedGotchas) > 0, maxToolResourceLinks),
	}
}

// extractBatchSubgraphEdges projects direct call/import edges and 1-hop call bridges
// between the verified symbols in a batch query using only the in-memory RSG.
func extractBatchSubgraphEdges(artifact *rsg.SemanticGraphArtifact, verified []*rsg.SymbolLookupDetail) []string {
	if artifact == nil || len(verified) < 2 {
		return nil
	}
	symSet := make(map[string]string, len(verified)) // lower(sym) -> display name
	fileToSym := make(map[string][]string, len(verified))
	for _, d := range verified {
		symSet[strings.ToLower(d.Name)] = d.Name
		normF := strings.TrimPrefix(filepath.ToSlash(filepath.Clean("/"+d.File)), "/")
		fileToSym[normF] = append(fileToSym[normF], d.Name)
	}

	seen := make(map[string]bool)
	var directCalls []string
	// Build 1-hop adjacency from batch symbols for bridge discovery (A -> X -> B).
	outFromBatch := make(map[string][]string) // bridgeSymLower -> []batchCallerName
	inToBatch := make(map[string][]string)    // bridgeSymLower -> []batchCalleeName
	bridgeDisplay := make(map[string]string)

	for _, ce := range artifact.CallEdges {
		cLow := strings.ToLower(ce.CallerSymbol)
		tLow := strings.ToLower(ce.CalleeSymbol)
		callerName, callerIn := symSet[cLow]
		calleeName, calleeIn := symSet[tLow]

		if callerIn && calleeIn && cLow != tLow {
			line := fmt.Sprintf("`%s` -> `%s` (call in `%s`)", callerName, calleeName, ce.CallerFile)
			if !seen[line] {
				seen[line] = true
				directCalls = append(directCalls, line)
			}
			continue
		}
		if callerIn && !calleeIn && ce.CalleeSymbol != "" {
			outFromBatch[tLow] = append(outFromBatch[tLow], callerName)
			bridgeDisplay[tLow] = ce.CalleeSymbol
		}
		if !callerIn && calleeIn && ce.CallerSymbol != "" {
			inToBatch[cLow] = append(inToBatch[cLow], calleeName)
			bridgeDisplay[cLow] = ce.CallerSymbol
		}
	}

	var bridges []string
	for midLow, callers := range outFromBatch {
		callees := inToBatch[midLow]
		if len(callees) == 0 {
			continue
		}
		midName := bridgeDisplay[midLow]
		for _, a := range callers {
			for _, c := range callees {
				if strings.EqualFold(a, c) {
					continue
				}
				line := fmt.Sprintf("`%s` -> `%s` -> `%s` (1-hop call bridge)", a, midName, c)
				if !seen[line] {
					seen[line] = true
					bridges = append(bridges, line)
				}
			}
		}
	}

	var importEdges []string
	for _, e := range artifact.Edges {
		src := strings.TrimPrefix(filepath.ToSlash(filepath.Clean("/"+e.Source)), "/")
		tgt := strings.TrimPrefix(filepath.ToSlash(filepath.Clean("/"+e.Target)), "/")
		if src == tgt {
			continue
		}
		srcSyms := fileToSym[src]
		tgtSyms := fileToSym[tgt]
		if len(srcSyms) > 0 && len(tgtSyms) > 0 {
			line := fmt.Sprintf("`%s` (%s) imports `%s` (%s)", src, strings.Join(srcSyms, ","), tgt, strings.Join(tgtSyms, ","))
			if !seen[line] {
				seen[line] = true
				importEdges = append(importEdges, line)
			}
		}
	}

	sort.Strings(directCalls)
	sort.Strings(bridges)
	sort.Strings(importEdges)

	var all []string
	all = append(all, directCalls...)
	all = append(all, bridges...)
	all = append(all, importEdges...)
	if len(all) > 12 {
		all = all[:12]
	}
	return all
}
