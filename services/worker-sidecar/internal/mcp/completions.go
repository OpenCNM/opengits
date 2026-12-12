package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/opengits/worker-sidecar/internal/rsg"
)

const maxCompletionValues = 20

type completionCompleteParams struct {
	Ref struct {
		Type string `json:"type"`
		Name string `json:"name,omitempty"`
		URI  string `json:"uri,omitempty"`
	} `json:"ref"`
	Argument struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"argument"`
	Context *struct {
		Arguments map[string]string `json:"arguments,omitempty"`
	} `json:"context,omitempty"`
}

type completionPayload struct {
	Values  []string `json:"values"`
	Total   int      `json:"total"`
	HasMore bool     `json:"hasMore"`
}

type completionCompleteResult struct {
	Completion completionPayload `json:"completion"`
	modernResultFields
}

// handleCompletionComplete implements MCP completion/complete (PR #598 context-aware).
// Runs purely on the control plane using existing bookshelf & RSG caches (zero LLM tokens).
func (s *server) handleCompletionComplete(
	ctx context.Context,
	w http.ResponseWriter,
	rawParams json.RawMessage,
	id json.RawMessage,
	userID string,
	era eraInfo,
) {
	var params completionCompleteParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		writeJSONRPCError(w, http.StatusOK, -32602, "Invalid completion/complete params", id)
		return
	}

	argName := strings.ToLower(strings.TrimSpace(params.Argument.Name))
	prefix := strings.TrimSpace(params.Argument.Value)
	ctxArgs := map[string]string{}
	if params.Context != nil && params.Context.Arguments != nil {
		ctxArgs = params.Context.Arguments
	}

	candidates := s.resolveCompletionCandidates(ctx, userID, argName, prefix, ctxArgs)
	total := len(candidates)
	hasMore := false
	if len(candidates) > maxCompletionValues {
		candidates = candidates[:maxCompletionValues]
		hasMore = true
	}
	if candidates == nil {
		candidates = []string{}
	}

	res := completionCompleteResult{
		Completion: completionPayload{
			Values:  candidates,
			Total:   total,
			HasMore: hasMore,
		},
	}
	res.setModernEnvelope(era, true)
	writeJSONRPCResponse(w, id, res)
}

func (s *server) resolveCompletionCandidates(
	ctx context.Context,
	userID, argName, prefix string,
	ctxArgs map[string]string,
) []string {
	prefixLower := strings.ToLower(prefix)

	switch argName {
	case "detail":
		return filterSortedStrings([]string{"brief", "deep"}, prefixLower)

	case "repository":
		if s.reader == nil || s.reader.store == nil || userID == "" {
			return nil
		}
		rows, err := s.reader.store.ListUserBookshelfRepos(ctx, userID)
		if err != nil || len(rows) == 0 {
			return nil
		}
		seen := make(map[string]bool, len(rows))
		var out []string
		for _, r := range rows {
			ref := r.Owner + "/" + r.Repo
			if r.Edition != "" {
				ref += "@" + r.Edition
			}
			if !seen[ref] {
				seen[ref] = true
				out = append(out, ref)
			}
		}
		return filterSortedStrings(out, prefixLower)

	case "owner":
		if s.reader == nil || s.reader.store == nil || userID == "" {
			return nil
		}
		rows, err := s.reader.store.ListUserBookshelfRepos(ctx, userID)
		if err != nil || len(rows) == 0 {
			return nil
		}
		seen := make(map[string]bool, len(rows))
		var out []string
		for _, r := range rows {
			if r.Owner != "" && !seen[r.Owner] {
				seen[r.Owner] = true
				out = append(out, r.Owner)
			}
		}
		return filterSortedStrings(out, prefixLower)

	case "repo":
		if s.reader == nil || s.reader.store == nil || userID == "" {
			return nil
		}
		rows, err := s.reader.store.ListUserBookshelfRepos(ctx, userID)
		if err != nil || len(rows) == 0 {
			return nil
		}
		ownerFilter := strings.ToLower(strings.TrimSpace(ctxArgs["owner"]))
		seen := make(map[string]bool, len(rows))
		var out []string
		for _, r := range rows {
			if ownerFilter != "" && strings.ToLower(r.Owner) != ownerFilter {
				continue
			}
			val := r.Repo
			if r.Edition != "" {
				val += "@" + r.Edition
			}
			if val != "" && !seen[val] {
				seen[val] = true
				out = append(out, val)
			}
		}
		return filterSortedStrings(out, prefixLower)

	case "symbol":
		if s.reader == nil || s.reader.store == nil {
			return nil
		}
		repoRef := strings.TrimSpace(ctxArgs["repository"])
		if repoRef == "" {
			owner := strings.TrimSpace(ctxArgs["owner"])
			repo := strings.TrimSpace(ctxArgs["repo"])
			if owner != "" && repo != "" {
				repoRef = owner + "/" + repo
			}
		}
		if repoRef == "" {
			return nil
		}
		resolved, err := s.reader.store.ResolveBookshelfRepo(ctx, userID, repoRef, "")
		if err != nil || resolved == nil {
			// Fallback to direct single-repo lookup for public repos.
			if slash := strings.IndexByte(repoRef, '/'); slash > 0 {
				ow := repoRef[:slash]
				rp := repoRef[slash+1:]
				ed := ""
				if at := strings.IndexByte(rp, '@'); at > 0 {
					ed = rp[at+1:]
					rp = rp[:at]
				}
				if single, serr := s.reader.store.ResolveSingleRepo(ctx, ow, rp, defaultBranchFromEnv(), ed, userID); serr == nil && single != nil && single.Repository.IsPublic {
					resolved = single
				}
			}
		}
		if resolved == nil {
			return nil
		}
		artifact := s.reader.loadRepoSemanticGraph(ctx, resolved.Repository)
		if artifact == nil {
			return nil
		}
		syms := rsg.SearchSymbols(artifact, rsg.SearchSymbolsOptions{
			Query: prefix,
			Limit: maxCompletionValues,
		})
		seen := make(map[string]bool, len(syms))
		var out []string
		for _, sym := range syms {
			if sym != nil && sym.Name != "" && !seen[sym.Name] {
				seen[sym.Name] = true
				out = append(out, sym.Name)
			}
		}
		return out
	}

	return nil
}

func filterSortedStrings(items []string, prefixLower string) []string {
	var prefixHits []string
	var substrHits []string
	for _, it := range items {
		low := strings.ToLower(it)
		if prefixLower == "" || strings.HasPrefix(low, prefixLower) {
			prefixHits = append(prefixHits, it)
		} else if strings.Contains(low, prefixLower) {
			substrHits = append(substrHits, it)
		}
	}
	sort.Strings(prefixHits)
	sort.Strings(substrHits)
	return append(prefixHits, substrHits...)
}
