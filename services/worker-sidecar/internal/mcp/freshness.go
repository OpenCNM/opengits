package mcp

import (
	"fmt"
	"strings"
)

// Format a 1-line pinned commit & freshness watermark when a concrete gitSha (not a mutable branch name) is pinned.
func formatRepoFreshnessWatermark(repo RepoRow, resolvedSha string) string {
	sha := strings.TrimSpace(resolvedSha)
	if sha == "" {
		sha = strings.TrimSpace(repo.GitSha)
	}
	if repo.Owner == "" || repo.Repo == "" {
		return ""
	}
	hasPinnedSha := len(sha) >= 7 && isHexString(sha)
	if !hasPinnedSha && !repo.HasUpstreamUpdate {
		return ""
	}
	var parts []string
	if hasPinnedSha {
		ref := fmt.Sprintf("%s/%s@%s", repo.Owner, repo.Repo, sha[:7])
		if repo.SemVerLabel != nil && strings.TrimSpace(*repo.SemVerLabel) != "" {
			ref += " (" + strings.TrimSpace(*repo.SemVerLabel) + ")"
		}
		parts = append(parts, "Pinned: "+ref)
	} else {
		parts = append(parts, fmt.Sprintf("Repo: %s/%s", repo.Owner, repo.Repo))
	}
	if !repo.UpdatedAt.IsZero() {
		parts = append(parts, "synced "+repo.UpdatedAt.UTC().Format("2006-01-02"))
	}
	if repo.HasUpstreamUpdate {
		parts = append(parts, "⚠ upstream ahead")
	}
	return "[" + strings.Join(parts, " · ") + "]\n"
}

func isHexString(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}
