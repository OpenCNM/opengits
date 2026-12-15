package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/opengits/worker-sidecar/internal/archive"
	"github.com/opengits/worker-sidecar/internal/rsg"
)

const maxToolResourceLinks = 5

func openGitsRepoSegment(repo RepoRow) string {
	seg := url.PathEscape(repo.Repo)
	if strings.TrimSpace(repo.Edition) != "" {
		seg = url.PathEscape(repo.Repo + "@" + strings.TrimSpace(repo.Edition))
	}
	return fmt.Sprintf("opengits://%s/%s", url.PathEscape(repo.Owner), seg)
}

func buildSymbolResourceLinks(repo RepoRow, syms []*rsg.SymbolLookupDetail, includeGotchas bool, maxLinks int) []ResourceLink {
	if repo.Owner == "" || repo.Repo == "" {
		return nil
	}
	if maxLinks <= 0 || maxLinks > maxToolResourceLinks {
		maxLinks = maxToolResourceLinks
	}
	base := openGitsRepoSegment(repo)
	seen := make(map[string]bool, maxLinks)
	links := make([]ResourceLink, 0, maxLinks)

	if includeGotchas {
		uri := base + "/gotchas"
		seen[uri] = true
		links = append(links, ResourceLink{
			URI:         uri,
			Name:        repo.Owner + "/" + repo.Repo + " gotchas",
			Description: "High-risk breaking changes, invariants, and gotchas",
			MimeType:    "text/markdown",
		})
	}

	for _, sym := range syms {
		if len(links) >= maxLinks {
			break
		}
		if sym == nil || strings.TrimSpace(sym.Name) == "" {
			continue
		}
		uri := base + "/symbol/" + url.PathEscape(sym.Name)
		if seen[uri] {
			continue
		}
		seen[uri] = true
		desc := sym.File
		if sym.StartLine > 0 {
			if sym.EndLine >= sym.StartLine {
				desc = fmt.Sprintf("%s (L%d-L%d)", sym.File, sym.StartLine, sym.EndLine)
			} else {
				desc = fmt.Sprintf("%s (L%d)", sym.File, sym.StartLine)
			}
		}
		links = append(links, ResourceLink{
			URI:         uri,
			Name:        sym.Name,
			Description: desc,
			MimeType:    "text/markdown",
		})
	}
	return links
}

type ResourceTemplateDefinition struct {
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

type ResourceTemplatesListResult struct {
	ResourceTemplates []ResourceTemplateDefinition `json:"resourceTemplates"`
	modernResultFields
}

var NativeResourceTemplatesList = []ResourceTemplateDefinition{
	{
		URITemplate: "opengits://{owner}/{repo}/toc",
		Name:        "repo_toc",
		Description: "Compact navigation tree and document index for a repository.",
		MimeType:    "text/markdown",
	},
	{
		URITemplate: "opengits://{owner}/{repo}/architecture",
		Name:        "repo_architecture",
		Description: "C4 architecture topology and verified cross-file ExecutionSpine.",
		MimeType:    "text/markdown",
	},
	{
		URITemplate: "opengits://{owner}/{repo}/gotchas",
		Name:        "repo_gotchas",
		Description: "High-risk breaking changes, invariants, and gotchas for a repository.",
		MimeType:    "text/markdown",
	},
	{
		URITemplate: "opengits://{owner}/{repo}/symbol/{symbol}",
		Name:        "repo_symbol",
		Description: "Grounded AST contract, callers/callees, test contracts, and tutorial links for a code symbol.",
		MimeType:    "text/markdown",
	},
}

func (s *server) handleResourceTemplatesList(w http.ResponseWriter, id json.RawMessage, era eraInfo) {
	res := ResourceTemplatesListResult{
		ResourceTemplates: NativeResourceTemplatesList,
	}
	res.setModernEnvelope(era, true)
	writeJSONRPCResponse(w, id, res)
}

type parsedOpenGitsURI struct {
	Owner  string
	Repo   string
	Kind   string
	Symbol string
}

func parseOpenGitsResourceURI(rawURI string) (*parsedOpenGitsURI, bool) {
	trimmed := strings.TrimSpace(rawURI)
	if !strings.HasPrefix(trimmed, "opengits://") {
		return nil, false
	}
	rest := strings.TrimPrefix(trimmed, "opengits://")
	parts := strings.Split(rest, "/")
	if len(parts) < 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, false
	}
	owner, err1 := url.PathUnescape(parts[0])
	repo, err2 := url.PathUnescape(parts[1])
	if err1 != nil || err2 != nil {
		return nil, false
	}
	kind := strings.ToLower(strings.TrimSpace(parts[2]))
	parsed := &parsedOpenGitsURI{
		Owner: owner,
		Repo:  repo,
		Kind:  kind,
	}
	if kind == "symbol" {
		if len(parts) < 4 || strings.TrimSpace(parts[3]) == "" {
			return nil, false
		}
		symRaw := strings.Join(parts[3:], "/")
		if decoded, err := url.PathUnescape(symRaw); err == nil {
			parsed.Symbol = strings.TrimSpace(decoded)
		} else {
			parsed.Symbol = strings.TrimSpace(symRaw)
		}
	}
	return parsed, true
}

func (s *server) handleOpenGitsResourceRead(
	ctx context.Context,
	w http.ResponseWriter,
	id json.RawMessage,
	userID, clientName, rawURI string,
	quota UserQuota,
	era eraInfo,
) bool {
	if s.reader == nil {
		return false
	}
	parsed, ok := parseOpenGitsResourceURI(rawURI)
	if !ok {
		return false
	}

	repoBase, edition := parsed.Repo, ""
	if at := strings.IndexByte(repoBase, '@'); at > 0 {
		edition = strings.TrimSpace(repoBase[at+1:])
		repoBase = strings.TrimSpace(repoBase[:at])
	}
	var resolved *ResolvedRepo
	var err error
	branch := defaultBranchFromEnv()
	// Always prefer branch-agnostic bookshelf/public-catalog lookup first (including explicit @edition)
	// so master-branch repos never fail on hardcoded DEFAULT_BRANCH="main".
	if bs, berr := s.reader.store.ResolveBookshelfRepo(ctx, userID, parsed.Owner+"/"+repoBase, edition); berr == nil && bs != nil {
		resolved = bs
	} else {
		resolved, err = s.reader.store.ResolveSingleRepo(ctx, parsed.Owner, repoBase, branch, edition, userID)
	}
	if err != nil || resolved == nil {
		writeJSONRPCError(w, http.StatusOK, -32602, fmt.Sprintf("Resource repository not found: %s/%s", parsed.Owner, parsed.Repo), id)
		return true
	}
	if resolved.Repository.McpStatus == "PAUSED" {
		writeJSONRPCError(w, http.StatusServiceUnavailable, -32000,
			"MCP service for this repository is currently paused by administrator", id)
		return true
	}
	if !resolved.Repository.IsPublic {
		allowed, aerr := s.reader.store.HasSavedRepoAccess(ctx, resolved.Repository.ID, userID)
		if aerr != nil || !allowed {
			writeJSONRPCError(w, http.StatusOK, -32602, fmt.Sprintf("Resource forbidden: %s/%s", parsed.Owner, parsed.Repo), id)
			return true
		}
	}

	var out readResult
	var canonical string
	ctx, deferredTel := withDeferredTelemetry(ctx)
	switch parsed.Kind {
	case "toc":
		canonical = "browse"
		out = s.reader.runOutline(ctx, resolved, userID, clientName, "")
	case "architecture":
		canonical = "browse"
		out = s.reader.runConceptArchitecture(ctx, resolved.Repository, userID, clientName, "system")
	case "gotchas":
		canonical = "search"
		out = s.reader.runStructuralGotchasResource(ctx, resolved, userID, clientName)
	case "symbol":
		canonical = "read_code"
		sym := parsed.Symbol
		aspect := "contract"
		out = s.reader.runReadSymbol(ctx, resolved, userID, clientName, readSymbolArgs{Symbol: &sym, Aspect: &aspect})
	default:
		writeJSONRPCError(w, http.StatusOK, -32602, "Unsupported opengits resource kind: "+parsed.Kind, id)
		return true
	}

	if out.IsError {
		s.reader.flushDeferredTelemetry(ctx, deferredTel, EstimateTokens(out.Text), false)
		writeJSONRPCError(w, http.StatusOK, -32602, out.Text, id)
		return true
	}

	budgetedRes := s.reader.applyCognitiveBudgetWithStats(ctx, canonical, out.Text, quota, 0, nil, rawURI)
	budgeted := budgetedRes.Text
	s.reader.flushDeferredTelemetry(ctx, deferredTel, budgetedRes.FinalTokens, budgetedRes.WasTruncated)
	setMCPCors(w)
	res := map[string]any{
		"contents": []map[string]any{
			{
				"uri":      rawURI,
				"mimeType": "text/markdown",
				"text":     budgeted,
			},
		},
	}
	if era.Modern {
		res["resultType"] = resultTypeComplete
		res["ttlMs"] = modernListTTLMs
		res["cacheScope"] = modernCacheScope
		res["_meta"] = map[string]any{
			metaKeyServerInfo: ServerInfo{Name: era.ServerName, Version: "1.0.0"},
		}
	}
	writeJSONRPCResponse(w, id, res)
	return true
}

func (s *readService) runStructuralGotchasResource(ctx context.Context, resolved *ResolvedRepo, userID, clientName string) readResult {
	startTime := time.Now()
	repo := resolved.Repository
	var uidPtr *string
	if userID != "" {
		uidPtr = &userID
	}
	rawHits, err := s.locateRepositorySections(ctx, SearchChunksRequest{
		RepositoryID:   repo.ID,
		GotchasOnly:    true,
		SnippetMaxLen:  320,
		IncludeContent: false,
		UserID:         uidPtr,
	}, 15)
	if err != nil {
		s.recordTelemetry(ctx, CallLogEntry{
			ToolName: "check_breaking_changes", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
			Dimension: "documents", Status: "BACKEND_ERROR", ResultCount: 0,
			ResponseTimeMs: time.Since(startTime).Milliseconds(),
		})
		return readResult{
			Text:    fmt.Sprintf("Error loading structural gotchas for %s/%s: %v", repo.Owner, repo.Repo, err),
			IsError: true,
		}
	}
	hits := filterGotchaLocatorHits(rawHits)
	if len(hits) > 10 {
		hits = hits[:10]
	}
	scope := repo.Owner + "/" + repo.Repo
	testContracts := s.collectTopRepoTestContracts(ctx, repo, 5)
	if len(hits) == 0 && len(testContracts) == 0 {
		noRes := fmt.Sprintf("No explicit breaking changes or gotchas found in %s.", scope)
		s.recordTelemetry(ctx, CallLogEntry{
			ToolName: "check_breaking_changes", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
			Dimension: "documents", Status: "BLIND_SPOT", ResultCount: 0,
			ResponseTimeMs: time.Since(startTime).Milliseconds(),
			ResponseTokens: EstimateTokens(noRes),
			QuerySnippet:   "gotchas:" + scope,
		})
		return readResult{Text: noRes}
	}
	wm := formatRepoFreshnessWatermark(repo, s.resolveRepoSha(ctx, repo))
	var b strings.Builder
	b.WriteString(wm)
	if len(hits) > 0 {
		b.WriteString(formatLocatorOutput("Breaking Changes & Structural Gotchas in "+scope, hits))
	} else {
		fmt.Fprintf(&b, "# Breaking Changes & Behavioral Invariants in %s\n", scope)
	}
	if len(testContracts) > 0 {
		b.WriteString("\n")
		formatTestContractsBlock(&b, testContracts)
	}
	outText := strings.TrimRight(b.String(), "\n")
	s.recordTelemetry(ctx, CallLogEntry{
		ToolName: "check_breaking_changes", UserID: userID, ClientName: clientName, RepositoryID: repo.ID,
		Dimension: "documents", Status: "SUCCESS", ResultCount: len(hits) + len(testContracts),
		ResponseTimeMs: time.Since(startTime).Milliseconds(),
		ResponseTokens: EstimateTokens(outText),
		QuerySnippet:   "gotchas:" + scope,
	})
	return readResult{Text: outText}
}

// collectTopRepoTestContracts extracts real behavioral test assertions from source/sibling tests
// of the repository's top Golden Symbols so /gotchas pairs prose invariants with physical test contracts.
func (s *readService) collectTopRepoTestContracts(ctx context.Context, repo RepoRow, maxContracts int) []SymbolTestContract {
	if maxContracts <= 0 {
		return nil
	}
	artifact := s.loadRepoSemanticGraph(ctx, repo)
	if artifact == nil {
		return nil
	}
	topSyms := rsg.SearchSymbols(artifact, rsg.SearchSymbolsOptions{Query: "", Limit: 6})
	if len(topSyms) == 0 {
		return nil
	}

	archiveRoot := resolveArchiveRoot()
	sha := s.resolveRepoSha(ctx, repo)
	batchPaths := make([]string, 0, len(topSyms)*2)
	seenPath := make(map[string]bool)
	for _, sym := range topSyms {
		if sym.File != "" && !seenPath[sym.File] {
			seenPath[sym.File] = true
			batchPaths = append(batchPaths, sym.File)
		}
		for _, sib := range siblingTestFileCandidates(sym.File) {
			if !seenPath[sib] {
				seenPath[sib] = true
				batchPaths = append(batchPaths, sib)
			}
		}
	}

	fileContents := make(map[string]string)
	for _, ref := range nonEmptyStrings(sha, repo.Branch) {
		for _, p := range batchPaths {
			if _, ok := fileContents[p]; ok {
				continue
			}
			if raw := readRawArchiveFileForSymbol(archiveRoot, repo.Owner, repo.Repo, ref, p); raw != "" {
				fileContents[p] = raw
			}
		}
		if len(fileContents) == 0 && archiveRoot != "" {
			compactPath := archive.ResolveCompactArchivePath(archiveRoot, repo.Owner, repo.Repo, ref)
			if cst, err := os.Stat(compactPath); err == nil && !cst.IsDir() {
				if files, ferr := archive.ReadFilesFromCompactArchive(compactPath, batchPaths, maxSourceFileReadBytes); ferr == nil {
					for k, v := range files {
						if v != "" {
							fileContents[k] = v
						}
					}
				}
			}
		}
		if len(fileContents) > 0 {
			break
		}
	}
	if len(fileContents) == 0 {
		return nil
	}

	seen := make(map[string]bool)
	var out []SymbolTestContract
	for _, sym := range topSyms {
		if len(out) >= maxContracts {
			break
		}
		candidates := append([]string{sym.File}, siblingTestFileCandidates(sym.File)...)
		for _, p := range candidates {
			norm := strings.TrimPrefix(filepath.ToSlash(filepath.Clean("/"+p)), "/")
			raw := fileContents[p]
			if raw == "" {
				raw = fileContents[norm]
			}
			if raw == "" {
				continue
			}
			for _, tc := range extractSymbolTestContracts(raw, p, sym.Name, 2) {
				key := tc.File + "::" + tc.Name
				if !seen[key] {
					seen[key] = true
					out = append(out, tc)
					if len(out) >= maxContracts {
						break
					}
				}
			}
			if len(out) >= maxContracts {
				break
			}
		}
	}
	return out
}
