package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// FileCommitIntent holds a high-signal historical commit whose author wrote a multi-line body
// explaining WHY a file was changed (design rationale, deadlock/race fix, invariant).
type FileCommitIntent struct {
	File    string
	Sha     string
	Subject string
	Body    string
}

const (
	commitIntentTimeout        = 2500 * time.Millisecond
	commitIntentMaxFiles       = 3
	commitIntentHistoryPerFile = 10
	commitIntentMaxPerFile     = 2
	commitIntentMaxTotal       = 3
	commitIntentMinBodyChars   = 45
	commitIntentCacheMax       = 512
)

var (
	commitIntentCacheMu sync.RWMutex
	commitIntentCache   = make(map[string][]FileCommitIntent)
)

// FetchMultiLineFileCommits performs a single best-effort GitHub GraphQL request (2.5s hard timeout)
// to collect commits with substantive multi-line bodies for up to 3 core chapter files.
// Requires a non-empty token so anonymous rate limits are never burned; returns nil on any error.
func FetchMultiLineFileCommits(
	ctx context.Context,
	apiBase, token, owner, repo, ref string,
	filePaths []string,
) []FileCommitIntent {
	token = strings.TrimSpace(token)
	owner = strings.TrimSpace(owner)
	repo = strings.TrimSpace(repo)
	ref = strings.TrimSpace(ref)
	if token == "" || owner == "" || repo == "" || ref == "" || len(filePaths) == 0 {
		return nil
	}
	if strings.TrimSpace(apiBase) == "" {
		apiBase = "https://api.github.com"
	}

	selected := make([]string, 0, commitIntentMaxFiles)
	seen := make(map[string]bool, commitIntentMaxFiles)
	for _, raw := range filePaths {
		clean := strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/")), "./")
		if idx := strings.IndexByte(clean, '#'); idx > 0 {
			clean = clean[:idx]
		}
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		selected = append(selected, clean)
		if len(selected) >= commitIntentMaxFiles {
			break
		}
	}
	if len(selected) == 0 {
		return nil
	}

	var cachedOut []FileCommitIntent
	var missing []string
	commitIntentCacheMu.RLock()
	for _, f := range selected {
		key := commitIntentCacheKey(owner, repo, ref, f)
		if items, ok := commitIntentCache[key]; ok {
			cachedOut = append(cachedOut, items...)
		} else {
			missing = append(missing, f)
		}
	}
	commitIntentCacheMu.RUnlock()

	if len(missing) > 0 {
		fetched := queryGitHubGraphQLFileCommits(ctx, apiBase, token, owner, repo, ref, missing)
		byFile := make(map[string][]FileCommitIntent, len(missing))
		for _, f := range missing {
			byFile[f] = nil
		}
		for _, item := range fetched {
			byFile[item.File] = append(byFile[item.File], item)
		}
		commitIntentCacheMu.Lock()
		if len(commitIntentCache)+len(missing) > commitIntentCacheMax {
			commitIntentCache = make(map[string][]FileCommitIntent)
		}
		for _, f := range missing {
			commitIntentCache[commitIntentCacheKey(owner, repo, ref, f)] = byFile[f]
			cachedOut = append(cachedOut, byFile[f]...)
		}
		commitIntentCacheMu.Unlock()
	}

	if len(cachedOut) == 0 {
		return nil
	}
	// Deduplicate same commit touching multiple chapter files, preserving file priority order.
	dedup := make([]FileCommitIntent, 0, min(len(cachedOut), commitIntentMaxTotal))
	seenSha := make(map[string]bool, len(cachedOut))
	for _, item := range cachedOut {
		if seenSha[item.Sha] {
			continue
		}
		seenSha[item.Sha] = true
		dedup = append(dedup, item)
		if len(dedup) >= commitIntentMaxTotal {
			break
		}
	}
	return dedup
}

func commitIntentCacheKey(owner, repo, ref, file string) string {
	return owner + "/" + repo + "@" + ref + "|" + file
}

func queryGitHubGraphQLFileCommits(
	ctx context.Context,
	apiBase, token, owner, repo, ref string,
	files []string,
) []FileCommitIntent {
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, commitIntentTimeout)
	defer cancel()

	var varDecls []string
	var fieldBlocks []string
	variables := map[string]any{
		"owner": owner,
		"repo":  repo,
		"expr":  ref,
	}
	varDecls = append(varDecls, "$owner: String!", "$repo: String!", "$expr: String!")
	for i, f := range files {
		varName := fmt.Sprintf("p%d", i)
		alias := fmt.Sprintf("f%d", i)
		varDecls = append(varDecls, fmt.Sprintf("$%s: String!", varName))
		variables[varName] = f
		fieldBlocks = append(fieldBlocks, fmt.Sprintf(
			`%s: history(first: %d, path: $%s) { nodes { oid messageHeadline messageBody } }`,
			alias, commitIntentHistoryPerFile, varName,
		))
	}

	query := fmt.Sprintf(
		`query(%s) { repository(owner: $owner, name: $repo) { object(expression: $expr) { ... on Commit { %s } } } }`,
		strings.Join(varDecls, ", "),
		strings.Join(fieldBlocks, " "),
	)
	payload, err := json.Marshal(map[string]any{
		"query":     query,
		"variables": variables,
	})
	if err != nil {
		return nil
	}

	endpoint := strings.TrimRight(apiBase, "/") + "/graphql"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "OpenGits-Engine/1.0")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := GithubProbeHTTP.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil
	}

	type commitNode struct {
		OID             string `json:"oid"`
		MessageHeadline string `json:"messageHeadline"`
		MessageBody     string `json:"messageBody"`
	}
	type historyConn struct {
		Nodes []commitNode `json:"nodes"`
	}
	var envelope struct {
		Data struct {
			Repository struct {
				Object map[string]historyConn `json:"object"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil
	}

	var out []FileCommitIntent
	for i, f := range files {
		alias := fmt.Sprintf("f%d", i)
		conn, ok := envelope.Data.Repository.Object[alias]
		if !ok {
			continue
		}
		kept := 0
		for _, node := range conn.Nodes {
			subj := strings.TrimSpace(node.MessageHeadline)
			if subj == "" || isBoilerplateCommitHeadline(subj) {
				continue
			}
			body := cleanCommitBody(node.MessageBody)
			if len(body) < commitIntentMinBodyChars {
				continue
			}
			sha := node.OID
			if len(sha) > 7 {
				sha = sha[:7]
			}
			out = append(out, FileCommitIntent{
				File:    f,
				Sha:     sha,
				Subject: subj,
				Body:    body,
			})
			kept++
			if kept >= commitIntentMaxPerFile {
				break
			}
		}
	}
	return out
}

func isBoilerplateCommitHeadline(subject string) bool {
	lower := strings.ToLower(strings.TrimSpace(subject))
	return strings.HasPrefix(lower, "merge pull request") ||
		strings.HasPrefix(lower, "merge branch") ||
		strings.HasPrefix(lower, "merge remote-tracking") ||
		strings.HasPrefix(lower, "chore(deps)") ||
		strings.HasPrefix(lower, "bump ")
}

// Strips git trailers (Signed-off-by, Co-authored-by, etc.) and bare URL lines so only
// substantive author-written rationale remains.
func cleanCommitBody(raw string) string {
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		lower := strings.ToLower(t)
		if strings.HasPrefix(lower, "signed-off-by:") ||
			strings.HasPrefix(lower, "co-authored-by:") ||
			strings.HasPrefix(lower, "reviewed-by:") ||
			strings.HasPrefix(lower, "acked-by:") ||
			strings.HasPrefix(lower, "tested-by:") ||
			strings.HasPrefix(lower, "change-id:") ||
			strings.HasPrefix(lower, "cherry picked from") ||
			strings.HasPrefix(lower, "http://") ||
			strings.HasPrefix(lower, "https://") {
			continue
		}
		lines = append(lines, t)
	}
	return strings.Join(lines, " ")
}
