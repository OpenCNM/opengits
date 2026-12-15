package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/opengits/worker-sidecar/internal/armor"
	"github.com/opengits/worker-sidecar/internal/rsg"
)

var (
	graphBackfillCache = newTTLCache(5*time.Minute, 256)
	graphBackfillHTTP  = &http.Client{Timeout: 75 * time.Second}
	// graphLoadWaitTimeout bounds an MCP caller's wait for a graph load. The in-process RSG backfill
	// re-parents the build onto its own detached timer, so this deadline only bounds the caller's wait;
	// package-level so tests can shrink it to milliseconds.
	graphLoadWaitTimeout = 65 * time.Second
)

type readSymbolArgs struct {
	Symbol         *string `json:"symbol"`
	ToSymbol       *string `json:"to_symbol"`
	File           *string `json:"file"`
	IncludeCode    *bool   `json:"include_code"`
	IncludeCallers *bool   `json:"include_callers"`
	Aspect         *string `json:"aspect"`
}

const minDocStemMatchLen = 4

func (s *readService) runReadSymbol(ctx context.Context, resolved *ResolvedRepo, userID, clientName string, args readSymbolArgs) readResult {
	startTime := time.Now()
	cleanSym := strings.TrimSpace(deref(args.Symbol))
	if cleanSym == "" {
		return readResult{
			Text:    `Error: "symbol" is required. Pass a code symbol name (e.g. "InitScheduler", "PageRank"). Use browse(view="architecture") to inspect subsystem components and call flows.`,
			IsError: true,
		}
	}
	if toSym := strings.TrimSpace(deref(args.ToSymbol)); toSym != "" {
		return s.runTraceCallPath(ctx, resolved, userID, clientName, cleanSym, toSym, startTime)
	}
	if batchSyms := parseBatchSymbolList(cleanSym); len(batchSyms) >= 2 {
		return s.runBatchReadSymbols(ctx, resolved, userID, clientName, batchSyms, args, startTime)
	}

	cleanFile := strings.TrimSpace(deref(args.File))
	includeCode := true
	if args.IncludeCode != nil {
		includeCode = *args.IncludeCode
	}
	includeCallers := true
	if args.IncludeCallers != nil {
		includeCallers = *args.IncludeCallers
	}
	aspect := "contract"
	if args.Aspect != nil && strings.TrimSpace(*args.Aspect) != "" {
		aspect = strings.ToLower(strings.TrimSpace(*args.Aspect))
	}
	if aspect != "contract" && aspect != "architecture" && aspect != "implementation" {
		aspect = "contract"
	}

	repo := resolved.Repository

	sha := s.resolveRepoSha(ctx, repo)
	graphDir := resolveGraphDir()
	archiveRoot := resolveArchiveRoot()

	var detail *rsg.SymbolLookupDetail
	// Point lookups with an explicit file and no caller/topology requirement read only that file's
	// v3 segment instead of deserializing and caching the entire repository graph.
	if cleanFile != "" && !includeCallers && aspect != "architecture" {
		refs := nonEmptyStrings(sha, repo.Branch)
		for _, ref := range refs {
			if cached := peekCachedSemanticGraph(graphDir, repo.Owner, repo.Repo, ref); cached != nil {
				detail = rsg.LookupSymbolDetail(cached, cleanSym, cleanFile)
				break
			}
		}
		if detail == nil {
			for _, ref := range refs {
				if lazyDetail, ok := rsg.LookupFileSymbolLazy(graphDir, repo.Owner, repo.Repo, ref, cleanSym, cleanFile); ok {
					detail = lazyDetail
					break
				}
			}
		}
	}
	if detail == nil {
		if artifact := s.loadSemanticGraphForMCP(ctx, graphDir, repo.Owner, repo.Repo, sha, repo.Branch); artifact != nil {
			detail = rsg.LookupSymbolDetail(artifact, cleanSym, cleanFile)
		}
	}

	var matchedChapterTitle string
	var matchedChapterOrder int
	var availableCandidates []string
	var clusters []codeClusterRow

	if clusters = parseRepoProfileCached(repo).CodeClusters(); len(clusters) > 0 {
		for i := range clusters {
			c := &clusters[i]
			if c.Cognitive == nil {
				continue
			}

			for _, gs := range c.Cognitive.GoldenSymbols {
				availableCandidates = append(availableCandidates, fmt.Sprintf("%s (%s)", gs.Name, gs.File))
			}
			if detail == nil {
				for _, gs := range c.Cognitive.GoldenSymbols {
					if strings.EqualFold(gs.Name, cleanSym) {
						if cleanFile != "" && !strings.Contains(strings.ToLower(gs.File), strings.ToLower(cleanFile)) {
							continue
						}
						detail = &rsg.SymbolLookupDetail{
							Name:     gs.Name,
							Kind:     gs.Kind,
							File:     gs.File,
							Role:     "core_contract",
							PageRank: 0.05,
						}

						for _, step := range c.Cognitive.CallFlow {
							if strings.Contains(strings.ToLower(step.Callee), strings.ToLower(cleanSym)) && step.Caller != "" {
								detail.Callers = append(detail.Callers, step.Caller)
							}
						}
						matchedChapterTitle = c.Title
						matchedChapterOrder = clusterChapterOrder(*c)
						break
					}
				}
			}
		}
	}

	if detail == nil && cleanFile != "" {
		if onDemand := extractOnDemandFileSymbols(ctx, archiveRoot, repo.Owner, repo.Repo, cleanFile, nonEmptyStrings(sha, repo.Branch)...); len(onDemand) > 0 {
			for _, candidate := range onDemand {
				if strings.EqualFold(candidate.Name, cleanSym) {
					detail = candidate
					break
				}
			}
			if detail == nil {
				symLower := strings.ToLower(cleanSym)
				for _, candidate := range onDemand {
					if strings.Contains(strings.ToLower(candidate.Name), symLower) {
						detail = candidate
						break
					}
				}
			}
			if detail == nil {
				for _, candidate := range onDemand {
					availableCandidates = append(availableCandidates, fmt.Sprintf("%s (%s)", candidate.Name, candidate.File))
				}
			}
		}
	}

	if detail == nil {
		s.recordTelemetry(ctx, CallLogEntry{
			ToolName:       "read_symbol",
			UserID:         userID,
			ClientName:     clientName,
			RepositoryID:   repo.ID,
			Dimension:      "symbols",
			Status:         "EMPTY_RESULT",
			ResultCount:    0,
			ResponseTimeMs: time.Since(startTime).Milliseconds(),
			QuerySnippet:   cleanSym,
		})

		var b strings.Builder
		fmt.Fprintf(&b, "Error: Symbol %q not found in %s/%s.", cleanSym, repo.Owner, repo.Repo)
		if len(availableCandidates) > 0 {

			unique := make(map[string]bool)
			var sortedCandidates []string
			for _, cand := range availableCandidates {
				if !unique[cand] {
					unique[cand] = true
					sortedCandidates = append(sortedCandidates, cand)
				}
			}
			sort.Strings(sortedCandidates)
			if len(sortedCandidates) > 8 {
				sortedCandidates = sortedCandidates[:8]
			}
			b.WriteString("\n\nAvailable golden symbols in this repository:\n")
			for _, cand := range sortedCandidates {
				fmt.Fprintf(&b, "- %s\n", cand)
			}
			b.WriteString("\n(Use browse(view=\"architecture\") to view subsystem component collaboration maps and call flows.)")
		}
		return readResult{Text: b.String(), IsError: true}
	}

	if matchedChapterOrder == 0 && len(clusters) > 0 {
		if title, order := resolveSymbolClusterChapter(clusters, detail.Name, detail.File); title != "" {
			matchedChapterTitle = title
			matchedChapterOrder = order
		}
	}

	if matchedChapterTitle == "" && len(resolved.Documents) > 0 {
		base := filepath.Base(filepath.ToSlash(detail.File))
		stem := strings.ToLower(strings.TrimSuffix(base, filepath.Ext(base)))
		if len(stem) >= minDocStemMatchLen {
			for _, doc := range resolved.Documents {
				if strings.Contains(strings.ToLower(doc.Path), stem) {
					matchedChapterTitle = doc.Title
					break
				}
			}
		}
	}

	sourceSnippet := ""
	rawSourceFile := ""
	matchedRef := ""
	var compactBatch map[string]string
	sibCandidates := siblingTestFileCandidates(detail.File)
	if includeCode || aspect == "architecture" {
		for _, ref := range nonEmptyStrings(sha, repo.Branch) {
			raw := readRawArchiveFileForSymbol(archiveRoot, repo.Owner, repo.Repo, ref, detail.File)
			if raw == "" {
				compactPath := archive.ResolveCompactArchivePath(archiveRoot, repo.Owner, repo.Repo, ref)
				if cst, cerr := os.Stat(compactPath); cerr == nil && !cst.IsDir() {
					// Batch primary source + sibling test candidates into a single tar.gz scan.
					batchPaths := make([]string, 0, 1+len(sibCandidates))
					batchPaths = append(batchPaths, detail.File)
					batchPaths = append(batchPaths, sibCandidates...)
					if files, err := archive.ReadFilesFromCompactArchive(compactPath, batchPaths, maxSourceFileReadBytes); err == nil {
						compactBatch = files
						if content := files[strings.TrimPrefix(filepath.ToSlash(filepath.Clean("/"+detail.File)), "/")]; content != "" {
							raw = content
						}
					}
				}
			}
			if raw == "" && includeCode && aspect != "architecture" {
				raw = fetchImmutableSourceFile(ctx, archiveRoot, repo.Owner, repo.Repo, ref, detail.File)
			}
			if raw != "" {
				rawSourceFile = raw
				matchedRef = ref
				if includeCode && aspect != "architecture" {
					sourceSnippet = sliceSymbolSourceContent(raw, detail.Name, detail.StartLine, detail.EndLine)
				}
				break
			}
		}
	}

	var testContracts []SymbolTestContract
	if rawSourceFile != "" {
		testContracts = extractSymbolTestContracts(rawSourceFile, detail.File, detail.Name, 3)
	}
	if len(testContracts) == 0 && matchedRef != "" && len(sibCandidates) > 0 {
		// Batch all disk-missing sibling test candidates into one compact archive read instead of per-sibling scans.
		var missingFromDisk []string
		sibRawByPath := make(map[string]string, len(sibCandidates))
		for _, sibPath := range sibCandidates {
			sibRaw := ""
			if compactBatch != nil {
				sibRaw = compactBatch[strings.TrimPrefix(filepath.ToSlash(filepath.Clean("/"+sibPath)), "/")]
			}
			if sibRaw == "" {
				sibRaw = readRawArchiveFileForSymbol(archiveRoot, repo.Owner, repo.Repo, matchedRef, sibPath)
			}
			if sibRaw != "" {
				sibRawByPath[sibPath] = sibRaw
			} else if archiveRoot != "" && compactBatch == nil {
				missingFromDisk = append(missingFromDisk, sibPath)
			}
		}
		if len(missingFromDisk) > 0 {
			compactPath := archive.ResolveCompactArchivePath(archiveRoot, repo.Owner, repo.Repo, matchedRef)
			if batch, berr := archive.ReadFilesFromCompactArchive(compactPath, missingFromDisk, maxSourceFileReadBytes); berr == nil {
				for _, sibPath := range missingFromDisk {
					cleanSib := strings.TrimPrefix(filepath.ToSlash(filepath.Clean("/"+sibPath)), "/")
					if content := batch[cleanSib]; content != "" {
						sibRawByPath[sibPath] = content
					}
				}
			}
		}
		for _, sibPath := range sibCandidates {
			if sibRaw := sibRawByPath[sibPath]; sibRaw != "" {
				testContracts = extractSymbolTestContracts(sibRaw, sibPath, detail.Name, 3)
				if len(testContracts) > 0 {
					break
				}
			}
		}
	}

	docGrounding := s.FindSymbolDocGrounding(ctx, resolved, matchedChapterTitle, detail.File, detail.Name)

	var b strings.Builder
	if wm := formatRepoFreshnessWatermark(repo, sha); wm != "" {
		b.WriteString(wm)
	}
	kindStr := detail.Kind
	if kindStr == "" {
		kindStr = "symbol"
	}
	if aspect == "architecture" {
		fmt.Fprintf(&b, "# 🏛️ Architecture Role: `%s` (%s)\n\n", detail.Name, kindStr)
	} else {
		fmt.Fprintf(&b, "# 🔍 Code Symbol: `%s` (%s)\n\n", detail.Name, kindStr)
	}

	lineInfo := ""
	if detail.StartLine > 0 && detail.EndLine >= detail.StartLine {
		lineInfo = fmt.Sprintf(" (Lines %d–%d)", detail.StartLine, detail.EndLine)
	}
	fmt.Fprintf(&b, "- **File**: `%s`%s\n", detail.File, lineInfo)

	roleLabel := roleDisplayLabel(detail.Role)
	fmt.Fprintf(&b, "- **Role**: `%s`", roleLabel)
	if detail.PageRank > 0 {
		fmt.Fprintf(&b, " | **PageRank**: %.3f", detail.PageRank)
	}
	if detail.Importers > 0 {
		fmt.Fprintf(&b, " | **Importers**: %d", detail.Importers)
	}
	b.WriteString("\n")

	if includeCallers && len(detail.Callers) > 0 {
		b.WriteString("- **Cross-Module Callers**: ")
		b.WriteString(strings.Join(detail.Callers, ", "))
		b.WriteString("\n")
	}
	if includeCallers && len(detail.Callees) > 0 {
		b.WriteString("- **Outgoing Callees**: ")
		b.WriteString(strings.Join(detail.Callees, ", "))
		b.WriteString("\n")
	}

	if matchedChapterTitle != "" {
		if matchedChapterOrder > 0 {
			fmt.Fprintf(&b, "- **Curriculum Chapter**: Chapter %d: %s\n", matchedChapterOrder, matchedChapterTitle)
		} else {
			fmt.Fprintf(&b, "- **Curriculum Chapter**: %s\n", matchedChapterTitle)
		}
	}

	if aspect == "architecture" {
		if len(detail.TypeMethods) > 0 || len(detail.TopImporterFiles) > 0 || len(detail.DirectDepFiles) > 0 {
			b.WriteString("\n### 🧱 Type Topology & Consumers\n")
			if len(detail.TypeMethods) > 0 {
				fmt.Fprintf(&b, "- **Co-located Methods & Operations**: `%s`\n", strings.Join(detail.TypeMethods, "`, `"))
			}
			if len(detail.TopImporterFiles) > 0 {
				fmt.Fprintf(&b, "- **Top Upstream Consumers (Importers)**: %s\n", strings.Join(detail.TopImporterFiles, "; "))
			}
			if len(detail.DirectDepFiles) > 0 {
				fmt.Fprintf(&b, "- **Direct Module Dependencies**: %s\n", strings.Join(detail.DirectDepFiles, ", "))
			}
		}
		if len(detail.TwoHopCallers) > 0 || len(detail.TwoHopCallees) > 0 {
			b.WriteString("\n### 💥 2-Hop Causal Blast Radius\n")
			if len(detail.TwoHopCallers) > 0 {
				fmt.Fprintf(&b, "- **2-Hop Upstream Callers** (may break if contract changes): %s\n", strings.Join(detail.TwoHopCallers, ", "))
			}
			if len(detail.TwoHopCallees) > 0 {
				fmt.Fprintf(&b, "- **2-Hop Downstream Callees** (transitive dependencies): %s\n", strings.Join(detail.TwoHopCallees, ", "))
			}
		}
		if len(testContracts) > 0 {
			formatTestContractsBlock(&b, testContracts)
		}
		b.WriteString(formatSymbolDocGrounding(docGrounding))
		b.WriteString("\n*(Architecture mode: implementation code omitted. Pass aspect=\"contract\" for type signatures, or aspect=\"implementation\" for source code.)*\n")
	} else if aspect == "contract" {
		if includeCode {
			b.WriteString("\n### Type & Interface Contract\n\n")
			if sourceSnippet != "" {
				lang := detectSourceLanguage(detail.File)
				outlineFn, syntaxValidFn := buildMcpTreeSitterHooks(ctx)
				sig := armor.SliceCodeSemanticProjectionWithAST(sourceSnippet, detail.Name, lang, armor.AspectContract, detail.StartLine, detail.EndLine, 35, nil, outlineFn, syntaxValidFn)
				if sig == "" {
					sig = armor.ExtractSymbolSignatureForKind(sourceSnippet, detail.Name, lang, detail.Kind)
				}
				if sig == "" {
					sig = sourceSnippet
				}
				fmt.Fprintf(&b, "```%s\n%s\n```\n", lang, sig)
				b.WriteString("\n*(Contract mode: body omitted to preserve context tokens. Pass aspect=\"implementation\" for AST-folded source body, or aspect=\"architecture\" for 2-hop blast radius.)*\n")
			} else {
				b.WriteString("*(Source code archive file not found on disk; refer to file path above)*\n")
			}
		}
		if len(testContracts) > 0 {
			formatTestContractsBlock(&b, testContracts)
		}
		b.WriteString(formatSymbolDocGrounding(docGrounding))
	} else {
		if includeCode {
			b.WriteString("\n### Source Implementation\n\n")
			if sourceSnippet != "" {
				lang := detectSourceLanguage(detail.File)
				renderedCode := sourceSnippet
				folded := false
				if strings.Count(sourceSnippet, "\n")+1 > 80 {
					outlineFn, syntaxValidFn := buildMcpTreeSitterHooks(ctx)
					projected := armor.SliceCodeSemanticProjectionWithAST(sourceSnippet, detail.Name, lang, armor.AspectCore, detail.StartLine, detail.EndLine, 65, nil, outlineFn, syntaxValidFn)
					if projected != "" && projected != sourceSnippet {
						renderedCode = projected
						folded = true
					}
				}
				fmt.Fprintf(&b, "```%s\n%s\n```\n", lang, renderedCode)
				if folded {
					fmt.Fprintf(&b, "\n*(AST-folded view: key control flow preserved; pass path=%q with start_line/end_line to inspect omitted ranges verbatim.)*\n", detail.File)
				}
			} else {
				b.WriteString("*(Source code archive file not found on disk; refer to file path above)*\n")
			}
		}
		if len(testContracts) > 0 {
			formatTestContractsBlock(&b, testContracts)
		}
		b.WriteString(formatSymbolDocGrounding(docGrounding))
	}

	outText := b.String()
	s.recordTelemetry(ctx, CallLogEntry{
		ToolName:       "read_symbol",
		UserID:         userID,
		ClientName:     clientName,
		RepositoryID:   repo.ID,
		Dimension:      "symbols",
		Status:         "SUCCESS",
		ResultCount:    1,
		ResponseTimeMs: time.Since(startTime).Milliseconds(),
		ResponseTokens: EstimateTokens(outText),
		QuerySnippet:   cleanSym,
	})

	return readResult{
		Text:          outText,
		ResourceLinks: buildSymbolResourceLinks(repo, []*rsg.SymbolLookupDetail{detail}, docGrounding != nil && len(docGrounding.Gotchas) > 0, maxToolResourceLinks),
	}
}

func (s *readService) runTraceCallPath(ctx context.Context, resolved *ResolvedRepo, userID, clientName, fromSym, toSym string, startTime time.Time) readResult {
	repo := resolved.Repository
	sha := s.resolveRepoSha(ctx, repo)
	artifact := s.loadSemanticGraphForMCP(ctx, resolveGraphDir(), repo.Owner, repo.Repo, sha, repo.Branch)
	if artifact == nil {
		return readResult{
			Text:    fmt.Sprintf("Error: Semantic call graph not available for %s/%s to trace %q -> %q.", repo.Owner, repo.Repo, fromSym, toSym),
			IsError: true,
		}
	}

	trace := rsg.TraceCallPath(artifact, fromSym, toSym, 8)
	if trace == nil || trace.From == nil || trace.To == nil {
		missing := fromSym
		if trace != nil && trace.From != nil && trace.To == nil {
			missing = toSym
		}
		return readResult{
			Text:    fmt.Sprintf("Error: Symbol %q not found in %s/%s call graph.", missing, repo.Owner, repo.Repo),
			IsError: true,
		}
	}

	var b strings.Builder
	if wm := formatRepoFreshnessWatermark(repo, sha); wm != "" {
		b.WriteString(wm)
	}
	fmt.Fprintf(&b, "# 🧭 Call Path Trace: `%s` → `%s`\n\n", trace.From.Name, trace.To.Name)
	fmt.Fprintf(&b, "- **From**: `%s#%s` (L%d-L%d)\n", trace.From.File, trace.From.Name, trace.From.StartLine, trace.From.EndLine)
	fmt.Fprintf(&b, "- **To**: `%s#%s` (L%d-L%d)\n", trace.To.File, trace.To.Name, trace.To.StartLine, trace.To.EndLine)

	if !trace.Found {
		b.WriteString("\nNo directed static call path found within 8 hops (may be connected dynamically via trait/interface dispatch, channels, or callbacks).\n")
		if len(trace.From.Callees) > 0 {
			fmt.Fprintf(&b, "- Direct callees of `%s`: %s\n", trace.From.Name, strings.Join(trace.From.Callees, ", "))
		}
		if len(trace.To.Callers) > 0 {
			fmt.Fprintf(&b, "- Direct callers of `%s`: %s\n", trace.To.Name, strings.Join(trace.To.Callers, ", "))
		}
		s.recordTelemetry(ctx, CallLogEntry{
			ToolName: "read_symbol", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
			Dimension: "symbols", Status: "EMPTY_RESULT", ResultCount: 0,
			ResponseTimeMs: time.Since(startTime).Milliseconds(),
		})
		return readResult{Text: b.String()}
	}

	fmt.Fprintf(&b, "- **Hops**: %d\n\n### Execution Chain\n", trace.Hops)
	if trace.Hops == 0 {
		b.WriteString("Source and target resolve to the same symbol.\n")
	} else {
		for i, st := range trace.Steps {
			fromLoc := st.FromFile + "#" + st.FromSymbol
			if st.FromLine > 0 {
				fromLoc += fmt.Sprintf(" (L%d)", st.FromLine)
			}
			toLoc := st.ToFile + "#" + st.ToSymbol
			if st.ToLine > 0 {
				toLoc += fmt.Sprintf(" (L%d)", st.ToLine)
			}
			tag := ""
			if st.CrossFile {
				tag = " [cross-file]"
			}
			fmt.Fprintf(&b, "%d. `%s` → `%s`%s\n", i+1, fromLoc, toLoc, tag)
		}
	}
	b.WriteString("\n*(Pass any symbol above to read_code(symbol=\"...\") to inspect its contract, tests, or AST-folded body.)*\n")

	s.recordTelemetry(ctx, CallLogEntry{
		ToolName: "read_symbol", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
		Dimension: "symbols", Status: "SUCCESS", ResultCount: trace.Hops + 1,
		ResponseTimeMs: time.Since(startTime).Milliseconds(),
		ResponseTokens: EstimateTokens(b.String()),
		QuerySnippet:   NormalizeTelemetryQuery(fromSym + " -> " + toSym),
	})
	traceSyms := make([]*rsg.SymbolLookupDetail, 0, len(trace.Steps)+2)
	traceSyms = append(traceSyms, trace.From)
	for _, st := range trace.Steps {
		traceSyms = append(traceSyms, &rsg.SymbolLookupDetail{
			Name:      st.ToSymbol,
			File:      st.ToFile,
			StartLine: st.ToLine,
		})
	}
	traceSyms = append(traceSyms, trace.To)
	return readResult{
		Text:          b.String(),
		ResourceLinks: buildSymbolResourceLinks(repo, traceSyms, false, maxToolResourceLinks),
	}
}

func (s *readService) runHubReadSymbol(ctx context.Context, userID, clientName, repoRef string, args readSymbolArgs) readResult {
	cleanRef := strings.TrimSpace(repoRef)
	if cleanRef == "" {
		return readResult{
			Text:    `On OpenGits Hub mode, pass "repository" (e.g. "owner/repo" or from browse) to specify the target codebase for symbol inspection.`,
			IsError: true,
		}
	}

	resolved, err := s.store.ResolveBookshelfRepo(ctx, userID, cleanRef, "")
	if err != nil || resolved == nil {
		return hubRefNotFoundError(cleanRef)
	}

	if !resolved.Repository.IsPublic {
		allowed, err := s.store.HasSavedRepoAccess(ctx, resolved.Repository.ID, userID)
		if err != nil || !allowed {
			return readResult{
				Text:    fmt.Sprintf(`Forbidden: Repository %q is private.`, cleanRef),
				IsError: true,
			}
		}
	}

	return s.runReadSymbol(ctx, resolved, userID, clientName, args)
}

type searchSymbolsArgs struct {
	Query *string `json:"query"`
	File  *string `json:"file"`
	Limit *int    `json:"limit"`
	Role  *string `json:"role"`
}

func (s *readService) runSearchSymbols(ctx context.Context, resolved *ResolvedRepo, userID, clientName string, args searchSymbolsArgs) readResult {
	startTime := time.Now()
	cleanQuery := strings.TrimSpace(deref(args.Query))
	cleanFile := strings.TrimSpace(deref(args.File))
	cleanRole := strings.TrimSpace(deref(args.Role))

	limit := 10
	if args.Limit != nil && *args.Limit > 0 {
		limit = *args.Limit
	}
	if limit > 30 {
		limit = 30
	}

	repo := resolved.Repository

	sha := s.resolveRepoSha(ctx, repo)
	graphDir := resolveGraphDir()

	opts := rsg.SearchSymbolsOptions{
		Query:      cleanQuery,
		PreferFile: cleanFile,
		RoleFilter: cleanRole,
		Limit:      limit,
	}

	var results []*rsg.SymbolLookupDetail
	if artifact := s.loadSemanticGraphForMCP(ctx, graphDir, repo.Owner, repo.Repo, sha, repo.Branch); artifact != nil {
		results = rsg.SearchSymbols(artifact, opts)
	}

	if len(results) == 0 && len(repo.RepoProfile) > 0 {
		var profile map[string]json.RawMessage
		if json.Unmarshal(repo.RepoProfile, &profile) == nil {
			if raw, ok := profile["codeClusters"]; ok && len(raw) > 0 {
				results = rsg.FallbackSearchClusters(raw, opts)
			}
		}
	}

	if len(results) == 0 && cleanFile != "" {
		archiveRoot := resolveArchiveRoot()
		if onDemand := extractOnDemandFileSymbols(ctx, archiveRoot, repo.Owner, repo.Repo, cleanFile, nonEmptyStrings(sha, repo.Branch)...); len(onDemand) > 0 {
			qLower := strings.ToLower(cleanQuery)
			for _, cand := range onDemand {
				if cleanRole != "" && cleanRole != "all" && cand.Role != cleanRole {
					continue
				}
				if qLower != "" && !strings.Contains(strings.ToLower(cand.Name), qLower) {
					continue
				}
				results = append(results, cand)
				if len(results) >= limit {
					break
				}
			}
		}
	}

	if len(results) == 0 {
		s.recordTelemetry(ctx, CallLogEntry{
			ToolName:       "search_symbols",
			UserID:         userID,
			ClientName:     clientName,
			RepositoryID:   repo.ID,
			Dimension:      "symbols",
			Status:         "EMPTY_RESULT",
			ResultCount:    0,
			ResponseTimeMs: time.Since(startTime).Milliseconds(),
		})

		var b strings.Builder
		if cleanQuery != "" {
			fmt.Fprintf(&b, "No symbols found matching query %q in %s/%s.", cleanQuery, repo.Owner, repo.Repo)
			if cleanFile != "" {
				fmt.Fprintf(&b, " (filtered by file %q)", cleanFile)
			}
			b.WriteString("\n\n(Tip: Call search(filter=\"symbols\") without query to see top architectural anchors, or use browse to explore document structure.)")
		} else {
			fmt.Fprintf(&b, "No symbols found in %s/%s.", repo.Owner, repo.Repo)
		}
		return readResult{Text: b.String()}
	}

	var b strings.Builder
	if cleanQuery == "" {
		fmt.Fprintf(&b, "# 🏛️ Top Architectural Symbols in %s/%s (Found %d)\n\n", repo.Owner, repo.Repo, len(results))
	} else {
		fmt.Fprintf(&b, "# 🔎 Symbol Search: %q in %s/%s (Found %d)\n\n", cleanQuery, repo.Owner, repo.Repo, len(results))
	}

	for _, sym := range results {
		kind := sym.Kind
		if kind == "" {
			kind = "function"
		}
		fmt.Fprintf(&b, "### `%s` (%s)\n", sym.Name, kind)
		lineInfo := ""
		if sym.StartLine > 0 && sym.EndLine >= sym.StartLine {
			lineInfo = fmt.Sprintf(" (Lines %d–%d)", sym.StartLine, sym.EndLine)
		}
		fmt.Fprintf(&b, "- **File**: `%s`%s | **Role**: `%s`", sym.File, lineInfo, roleDisplayLabel(sym.Role))
		if sym.PageRank > 0 {
			fmt.Fprintf(&b, " | **PageRank**: %.3f", sym.PageRank)
		}
		if sym.Importers > 0 {
			fmt.Fprintf(&b, " | **Importers**: %d", sym.Importers)
		}
		b.WriteString("\n")
		if len(sym.Callers) > 0 {
			fmt.Fprintf(&b, "- **Cross-Module Callers**: %s\n", strings.Join(sym.Callers, ", "))
		}
		fmt.Fprintf(&b, "- 👉 Inspect signature: `read_code(symbol=%q, aspect=\"contract\")`\n\n", sym.Name)
	}

	b.WriteString("*(Tip: Pass aspect=\"contract\" to read_code for lightweight type signature (~80% token savings), or aspect=\"implementation\" for full source code.)*\n")

	s.recordTelemetry(ctx, CallLogEntry{
		ToolName:       "search_symbols",
		UserID:         userID,
		ClientName:     clientName,
		RepositoryID:   repo.ID,
		Dimension:      "symbols",
		Status:         "SUCCESS",
		ResultCount:    len(results),
		ResponseTimeMs: time.Since(startTime).Milliseconds(),
		ResponseTokens: EstimateTokens(b.String()),
		QuerySnippet:   NormalizeTelemetryQuery(cleanQuery),
	})

	return readResult{
		Text:          b.String(),
		ResourceLinks: buildSymbolResourceLinks(repo, results, false, maxToolResourceLinks),
	}
}

func (s *readService) runHubSearchSymbols(ctx context.Context, userID, clientName, repoRef string, args searchSymbolsArgs) readResult {
	cleanRef := strings.TrimSpace(repoRef)
	if cleanRef == "" {
		return readResult{
			Text:    `On OpenGits Hub mode, pass "repository" (e.g. "owner/repo" or from browse) to specify the target codebase for symbol search.`,
			IsError: true,
		}
	}

	resolved, err := s.store.ResolveBookshelfRepo(ctx, userID, cleanRef, "")
	if err != nil || resolved == nil {
		return hubRefNotFoundError(cleanRef)
	}

	if !resolved.Repository.IsPublic {
		allowed, err := s.store.HasSavedRepoAccess(ctx, resolved.Repository.ID, userID)
		if err != nil || !allowed {
			return readResult{
				Text:    fmt.Sprintf(`Forbidden: Repository %q is private.`, cleanRef),
				IsError: true,
			}
		}
	}

	return s.runSearchSymbols(ctx, resolved, userID, clientName, args)
}

func roleDisplayLabel(role string) string {
	switch role {
	case "core_contract":
		return "Core Contract (核心契约)"
	case "entry_point":
		return "Entry Point (系统入口)"
	case "pipeline_flow":
		return "Pipeline Flow (流程管道)"
	case "leaf_utility":
		return "Leaf Utility (基础工具)"
	default:
		if role == "" {
			return "Unindexed (未计算图拓扑)"
		}
		return role
	}
}

func detectSourceLanguage(path string) string {
	return armor.DetectSourceLanguage(path)
}

func readSymbolSourceCode(archiveRoot, owner, repo, ref, relPath, symName string, startLine, endLine int) string {
	if archiveRoot == "" || owner == "" || repo == "" || ref == "" || relPath == "" {
		return ""
	}
	raw := readRawArchiveFileForSymbol(archiveRoot, owner, repo, ref, relPath)
	if raw == "" {
		compactPath := archive.ResolveCompactArchivePath(archiveRoot, owner, repo, ref)
		if cst, cerr := os.Stat(compactPath); cerr == nil && !cst.IsDir() {
			if startLine > 0 && endLine >= startLine {
				if content, err := archive.ReadSingleFileFromCompactArchive(compactPath, relPath, startLine, endLine, maxSourceFileReadBytes); err == nil {
					return content
				}
				return ""
			}
			content, err := archive.ReadSingleFileFromCompactArchive(compactPath, relPath, 0, 0, maxSourceFileReadBytes)
			if err != nil || content == "" {
				return ""
			}
			raw = content
		}
	}
	if raw == "" {
		return ""
	}
	return sliceSymbolSourceContent(raw, symName, startLine, endLine)
}

func sliceSymbolSourceContent(raw, symName string, startLine, endLine int) string {
	lines := strings.Split(raw, "\n")
	if len(lines) == 0 {
		return ""
	}

	if startLine > 0 && endLine >= startLine && startLine <= len(lines) {
		if endLine > len(lines) {
			endLine = len(lines)
		}
		return strings.Join(lines[startLine-1:endLine], "\n")
	}

	if symName != "" {
		symLower := strings.ToLower(symName)
		matchLine := -1
		for idx, line := range lines {
			lineLower := strings.ToLower(line)
			if strings.Contains(lineLower, symLower) &&
				(strings.Contains(lineLower, "func ") ||
					strings.Contains(lineLower, "fn ") ||
					strings.Contains(lineLower, "type ") ||
					strings.Contains(lineLower, "struct ") ||
					strings.Contains(lineLower, "enum ") ||
					strings.Contains(lineLower, "trait ") ||
					strings.Contains(lineLower, "def ") ||
					strings.Contains(lineLower, "class ") ||
					strings.Contains(lineLower, "function ") ||
					strings.Contains(lineLower, "interface ")) {
				matchLine = idx + 1
				break
			}
		}
		if matchLine > 0 {
			targetEnd := matchLine + 40
			if targetEnd > len(lines) {
				targetEnd = len(lines)
			}
			return strings.Join(lines[matchLine-1:targetEnd], "\n")
		}
	}

	if len(lines) <= 120 {
		return raw
	}

	return strings.Join(lines[:60], "\n") + "\n\n// ... [Truncated: specify symbol start_line/end_line for targeted inspection]"
}

func extractOnDemandFileSymbols(ctx context.Context, archiveRoot, owner, repo, relPath string, refs ...string) []*rsg.SymbolLookupDetail {
	cleanRel := strings.Trim(strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relPath)), "./"), "/")
	if cleanRel == "" || strings.Contains(cleanRel, "..") {
		return nil
	}
	var raw string
	resolvedRel := cleanRel
	for _, ref := range refs {
		if ref == "" {
			continue
		}
		raw = readRawArchiveFileForSymbol(archiveRoot, owner, repo, ref, cleanRel)
		if raw == "" && archiveRoot != "" {
			compactPath := archive.ResolveCompactArchivePath(archiveRoot, owner, repo, ref)
			if content, err := archive.ReadSingleFileFromCompactArchive(compactPath, cleanRel, 0, 0, maxSourceFileReadBytes); err == nil {
				raw = content
			} else if suffixPath, serr := archive.ResolveCompactArchivePathSuffix(compactPath, cleanRel); serr == nil && suffixPath != "" {
				if content, rerr := archive.ReadSingleFileFromCompactArchive(compactPath, suffixPath, 0, 0, maxSourceFileReadBytes); rerr == nil {
					raw = content
					resolvedRel = suffixPath
				}
			}
		}
		if raw == "" {
			raw = fetchImmutableSourceFile(ctx, archiveRoot, owner, repo, ref, cleanRel)
		}
		if raw != "" {
			break
		}
	}
	if raw == "" {
		return nil
	}
	defs := getMcpLanguageDefs()
	if defs == nil {
		return nil
	}
	ast := defs.ExtractFileAst(raw, resolvedRel)
	if len(ast.Symbols) == 0 {
		return nil
	}
	out := make([]*rsg.SymbolLookupDetail, 0, len(ast.Symbols))
	for _, sym := range ast.Symbols {
		out = append(out, &rsg.SymbolLookupDetail{
			Name:      sym.Name,
			Kind:      sym.Kind,
			File:      resolvedRel,
			StartLine: sym.StartLine,
			EndLine:   sym.EndLine,
			Role:      "",
		})
	}
	return out
}

func clusterChapterOrder(c codeClusterRow) int {
	if c.TeachingOrder > 0 {
		return c.TeachingOrder
	}
	return c.ChapterNo
}

func normalizeClusterPath(p string) string {
	return strings.ToLower(strings.Trim(strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(p)), "./"), "/"))
}

func clusterPathMatches(candidate, targetClean string) bool {
	cleanCand := normalizeClusterPath(candidate)
	if cleanCand == "" || targetClean == "" {
		return false
	}
	return cleanCand == targetClean ||
		strings.HasSuffix(targetClean, "/"+cleanCand) ||
		strings.HasSuffix(cleanCand, "/"+targetClean)
}

func resolveSymbolClusterChapter(clusters []codeClusterRow, symName, symFile string) (string, int) {
	cleanFile := normalizeClusterPath(symFile)

	if cleanFile != "" {
		for i := range clusters {
			c := &clusters[i]
			for _, f := range c.Files {
				if clusterPathMatches(f, cleanFile) {
					return c.Title, clusterChapterOrder(*c)
				}
			}
		}
	}

	if symName != "" {
		for i := range clusters {
			c := &clusters[i]
			if c.Cognitive == nil {
				continue
			}
			for _, gs := range c.Cognitive.GoldenSymbols {
				if strings.EqualFold(gs.Name, symName) && (cleanFile == "" || clusterPathMatches(gs.File, cleanFile)) {
					return c.Title, clusterChapterOrder(*c)
				}
			}
		}
	}

	if cleanFile != "" {
		bestLen := 0
		var bestTitle string
		var bestOrder int
		for i := range clusters {
			c := &clusters[i]
			for _, dir := range c.Directories {
				cleanDir := normalizeClusterPath(dir)
				if cleanDir == "" {
					continue
				}
				if cleanFile == cleanDir || strings.HasPrefix(cleanFile, cleanDir+"/") {
					if len(cleanDir) > bestLen {
						bestLen = len(cleanDir)
						bestTitle = c.Title
						bestOrder = clusterChapterOrder(*c)
					}
				}
			}
		}
		if bestLen > 0 {
			return bestTitle, bestOrder
		}
	}

	return "", 0
}

func readRawArchiveFileForSymbol(archiveRoot, owner, repo, ref, relPath string) string {
	if archiveRoot == "" || owner == "" || repo == "" || ref == "" || relPath == "" {
		return ""
	}
	for _, base := range []string{
		filepath.Join(archiveRoot, owner, repo, ref),
		archive.ArchiveDirFor(archiveRoot, owner, repo, ref),
	} {
		full := filepath.Join(base, filepath.FromSlash(relPath))
		rel, err := filepath.Rel(base, full)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		f, err := os.Open(full)
		if err != nil {
			continue
		}
		st, err := f.Stat()
		if err != nil || st.IsDir() || st.Size() > maxSourceFileReadBytes {
			_ = f.Close()
			continue
		}
		b, err := io.ReadAll(io.LimitReader(f, maxSourceFileReadBytes+1))
		_ = f.Close()
		if err == nil && int64(len(b)) <= maxSourceFileReadBytes {
			return string(b)
		}
	}
	return ""
}

// awaitGraphBackfill bounds the caller's wait on the in-process RSG backfill to ctx's own deadline:
// the backfiller re-parents the build onto a detached timer that drops caller cancellation, so the
// buffered channel lets that build finish in the background while this wait gives up. A deadline miss
// returns an error rather than a nil artifact because ttlcache skips error results, keeping timeouts
// out of the negative cache so the next caller retries.
func awaitGraphBackfill(ctx context.Context, backfiller func(context.Context, string, string, string) *rsg.SemanticGraphArtifact, owner, repo, sha string) (*rsg.SemanticGraphArtifact, error) {
	built := make(chan *rsg.SemanticGraphArtifact, 1)
	go func() {
		built <- backfiller(ctx, owner, repo, sha)
	}()
	select {
	case art := <-built:
		return art, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for graph backfill %s/%s@%s: %w", owner, repo, sha, ctx.Err())
	}
}

func (s *readService) loadSemanticGraphForMCP(ctx context.Context, graphDir, owner, repo, sha, branch string) *rsg.SemanticGraphArtifact {
	if owner == "" || repo == "" {
		return nil
	}
	refs := nonEmptyStrings(sha, branch)

	// Fast path: check canonical RAM LRU before entering singleflight.
	for _, ref := range refs {
		if cached := peekCachedSemanticGraph(graphDir, owner, repo, ref); cached != nil {
			return cached
		}
	}

	sfKey := strings.ToLower(owner) + "/" + strings.ToLower(repo) + "@" + strings.ToLower(firstNonEmpty(sha, branch))
	loadFn := func() (any, error) {
		loadCtx, cancel := detachedCacheCtx(ctx, graphLoadWaitTimeout)
		defer cancel()

		for _, ref := range refs {
			if artifact := loadCachedSemanticGraph(graphDir, owner, repo, ref); artifact != nil {
				return artifact, nil
			}
		}

		if s != nil && s.store != nil {
			for _, ref := range refs {
				if persisted, err := s.store.LoadSemanticGraph(loadCtx, owner, repo, ref); err == nil && persisted != nil {
					putCachedSemanticGraph(graphDir, owner, repo, ref, persisted)
					return persisted, nil
				}
			}
		}

		// Prefer in-process RSG backfill in the unified sidecar; fall back to HTTP only for standalone MCP.
		if s != nil && sha != "" && !strings.EqualFold(owner, "web-docs") && (s.graphBackfiller != nil || s.workerSidecarURL != "") {
			res, err := graphBackfillCache.getOrLoadWithCustomTTL(sfKey, func() (any, time.Duration, error) {
				if s.graphBackfiller != nil {
					built, berr := awaitGraphBackfill(loadCtx, s.graphBackfiller, owner, repo, sha)
					if berr != nil {
						return (*rsg.SemanticGraphArtifact)(nil), 0, berr
					}
					if built != nil {
						return built, 10 * time.Minute, nil
					}
					return (*rsg.SemanticGraphArtifact)(nil), 2 * time.Minute, nil
				}

				payload, _ := json.Marshal(struct {
					Owner string `json:"owner"`
					Repo  string `json:"repo"`
					Sha   string `json:"sha"`
					Query string `json:"query"`
					Limit int    `json:"limit"`
				}{
					Owner: owner,
					Repo:  repo,
					Sha:   sha,
					Query: "",
					Limit: 1,
				})

				req, err := http.NewRequestWithContext(loadCtx, http.MethodPost, s.workerSidecarURL+"/v1/graph/symbol-search", bytes.NewReader(payload))
				if err != nil {
					return (*rsg.SemanticGraphArtifact)(nil), 1 * time.Minute, nil
				}
				req.Header.Set("Content-Type", "application/json")
				if s.internalToken != "" {
					req.Header.Set("x-internal-token", s.internalToken)
				}

				resp, err := graphBackfillHTTP.Do(req)
				if err != nil {
					return (*rsg.SemanticGraphArtifact)(nil), 1 * time.Minute, nil
				}
				defer resp.Body.Close()
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))

				if resp.StatusCode != http.StatusOK {
					return (*rsg.SemanticGraphArtifact)(nil), 5 * time.Minute, nil
				}

				if s.store != nil {
					if persisted, err := s.store.LoadSemanticGraph(loadCtx, owner, repo, sha); err == nil && persisted != nil {
						putCachedSemanticGraph(graphDir, owner, repo, sha, persisted)
						return persisted, 10 * time.Minute, nil
					}
				}
				if artifact, err := rsg.LoadSemanticGraphArtifact(graphDir, owner, repo, sha); err == nil && artifact != nil {
					return artifact, 10 * time.Minute, nil
				}
				return (*rsg.SemanticGraphArtifact)(nil), 1 * time.Minute, nil
			})
			if err == nil {
				if artifact, _ := res.(*rsg.SemanticGraphArtifact); artifact != nil {
					return artifact, nil
				}
			}
		}

		if s != nil && s.store != nil {
			if loader, ok := s.store.(LatestSemanticGraphLoader); ok {
				latestKey := strings.ToLower(owner) + "/" + strings.ToLower(repo)
				if s.latestGraphCache != nil {
					v, _ := s.latestGraphCache.getOrLoadWithCustomTTL(latestKey, func() (any, time.Duration, error) {
						latest, lerr := loader.LoadLatestSemanticGraph(loadCtx, owner, repo)
						if lerr != nil || latest == nil {
							return (*rsg.SemanticGraphArtifact)(nil), 30 * time.Second, nil
						}
						return latest, 2 * time.Minute, nil
					})
					if latest, _ := v.(*rsg.SemanticGraphArtifact); latest != nil {
						return latest, nil
					}
				} else if latest, err := loader.LoadLatestSemanticGraph(loadCtx, owner, repo); err == nil && latest != nil {
					return latest, nil
				}
			}
		}
		return (*rsg.SemanticGraphArtifact)(nil), nil
	}

	if s != nil {
		v, _, _ := s.graphLoadSF.Do(sfKey, loadFn)
		art, _ := v.(*rsg.SemanticGraphArtifact)
		return art
	}
	v, _ := loadFn()
	art, _ := v.(*rsg.SemanticGraphArtifact)
	return art
}
