package mcp

import (
	"strings"
)

// InvalidateRepo drops every cached view of one repository. Any write that changes a repository's
// visibility, status, editions, documents or saved-repo membership must go through it (directly or via
// POST /v1/repo-cache/invalidate): a cached "is public" would otherwise keep granting access until its
// TTL expires. Entries are matched by repository ID when the cached value carries one and by owner/repo
// otherwise, because a negative entry has no value to inspect.
func (m *MCPServer) InvalidateRepo(repoID, owner, repo string) {
	if m == nil || m.server == nil {
		return
	}
	m.server.invalidateRepoViews(repoID, owner, repo)
}

// InvalidateAtlas drops ONLY the single owner/repo entry from atlasNodesCache without disturbing
// bookshelf, hub, bundle, resolve, or graph-position caches.
func (m *MCPServer) InvalidateAtlas(owner, repo string) {
	key := atlasCacheKey(owner, repo)
	if key == "" {
		return
	}
	atlasNodesCache.deleteIf(func(k string, _ any) bool { return k == key })
}

// InvalidateUserBookshelf drops one user's bookshelf views so the owner of the shelf reads their own
// saved-repo write instead of a list up to 45s old.
func (m *MCPServer) InvalidateUserBookshelf(userID string) {
	if m == nil || m.server == nil {
		return
	}
	m.server.invalidateUserBookshelf(userID)
}

// InvalidateAuth drops what the gateway cached about a user's right to call: their API tokens and
// their quota, which carries the ban. A token revocation, a ban and a user deletion all reach the
// database before this; without it the cached answers keep granting access for up to five minutes.
// An empty userID drops every token entry, because a negative entry records no user to match.
func (m *MCPServer) InvalidateAuth(userID string) {
	if m == nil || m.server == nil {
		return
	}
	m.server.tokenCache.deleteIf(func(_ string, value any) bool {
		if userID == "" {
			return true
		}
		rec, ok := value.(*TokenRecord)
		return ok && rec != nil && rec.UserID == userID
	})
	if userID != "" {
		m.server.userQuotaCache.deleteIf(func(key string, _ any) bool { return key == userID })
	}
}

// InvalidateBundles drops the cached bundle index after a bundle is created, edited or deleted.
func (m *MCPServer) InvalidateBundles() {
	if m == nil || m.server == nil {
		return
	}
	m.server.bundleCache.deleteIf(dropAll)
}

// cachedRepoID returns the repository a cached view was built for, or "" when the value carries none.
func cachedRepoID(value any) string {
	switch v := value.(type) {
	case *ResolvedRepo:
		if v != nil {
			return v.Repository.ID
		}
	case *RepoRow:
		if v != nil {
			return v.ID
		}
	}
	return ""
}

func dropAll(string, any) bool { return true }

// bookshelfEntryTargets reports whether a bookshelf entry was looked up for the repository. A negative
// entry has no value, so entries are also matched by the ref they were looked up with.
func bookshelfEntryTargets(key string, value any, repoID, owner, repo string) bool {
	if repoID != "" && cachedRepoID(value) == repoID {
		return true
	}
	parts := splitCacheKey(key)
	if len(parts) != 4 || parts[0] != "bookshelf-repo" {
		return false
	}
	return (repoID != "" && parts[2] == repoID) || (owner != "" && repo != "" && parts[2] == owner+"/"+repo)
}

func (s *server) invalidateRepoViews(repoID, owner, repo string) {
	repoID = strings.TrimSpace(repoID)
	owner = strings.ToLower(strings.TrimSpace(owner))
	repo = strings.ToLower(strings.TrimSpace(repo))
	// An unidentified call would wipe every view; refuse it instead of guessing a target.
	if repoID == "" && (owner == "" || repo == "") {
		return
	}
	byName := owner != "" && repo != ""

	// Per-user shelf views can mention any repository, and the bundle index is not mapped from its
	// members, so both are dropped whole rather than guessed; both are small.
	bookshelfListCache.deleteIf(dropAll)
	hubOverviewCache.deleteIf(dropAll)
	hubManifestsCache.deleteIf(dropAll)
	s.bundleCache.deleteIf(dropAll)
	bookshelfRepoCache.deleteIf(func(key string, value any) bool {
		return bookshelfEntryTargets(key, value, repoID, owner, repo)
	})

	namePrefix := joinCacheKey("repo", owner, repo)
	resolveCache.deleteIf(func(key string, value any) bool {
		return (repoID != "" && cachedRepoID(value) == repoID) || (byName && strings.HasPrefix(key, namePrefix))
	})
	s.routeCheckCache.deleteIf(func(key string, value any) bool {
		return (repoID != "" && cachedRepoID(value) == repoID) || (byName && key == joinCacheKey("route", owner, repo))
	})
	if byName {
		s.projectionStore.Invalidate(owner, repo)
		atlasNodesCache.deleteIf(func(key string, _ any) bool { return key == atlasCacheKey(owner, repo) })
	}
	if repoID == "" {
		// A name does not reveal which repository IDs were cached for it, because ID-keyed entries carry
		// no name: a name-only invalidation drops them whole rather than leaving some behind.
		resolveByIDCache.deleteIf(dropAll)
		s.privateDocsCache.deleteIf(dropAll)
		s.reader.deleteGraphPositions(func(string) bool { return true })
		return
	}
	prefix := joinCacheKey("repo-by-id", repoID)
	resolveByIDCache.deleteIf(func(key string, _ any) bool { return strings.HasPrefix(key, prefix) })
	graphPrefix := joinCacheKey("graph-pos", repoID)
	s.reader.deleteGraphPositions(func(key string) bool { return strings.HasPrefix(key, graphPrefix) })
	privPrefix := joinCacheKey("priv-docs", repoID)
	s.privateDocsCache.deleteIf(func(key string, _ any) bool { return strings.HasPrefix(key, privPrefix) })
	s.projectionStore.InvalidateByID(repoID)
}

func (s *server) invalidateUserBookshelf(userID string) {
	if userID == "" {
		return
	}
	bookshelfListCache.deleteIf(func(key string, _ any) bool { return key == userID })
	bookshelfRepoCache.deleteIf(func(key string, _ any) bool {
		return strings.HasPrefix(key, joinCacheKey("bookshelf-repo", userID))
	})
	hubOverviewCache.deleteIf(func(key string, _ any) bool { return key == hubOverviewKey(userID) })
	hubManifestsCache.deleteIf(func(key string, _ any) bool { return key == hubManifestsKey(userID) })
}

func (s *readService) deleteGraphPositions(pred func(key string) bool) {
	if s == nil {
		return
	}
	s.graphPosCache.deleteIf(func(key string, _ any) bool { return pred(key) })
}
