package mcp

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type RepoStructuralProjection struct {
	RepoID             string
	Owner              string
	Repo               string
	Branch             string
	Edition            string
	Category           string
	TargetVersionLabel string
	GitSha             string
	IsPublic           bool
	McpStatus          string

	StructuralDigest string
	OutlineVersion   int
	DocCount         int

	PreRenderedListResources string
	PreRenderedOutline       string
	PreRenderedCourseMap     string

	DocByPath map[string]DocMeta

	BuiltAt   time.Time
	ExpiresAt time.Time
}

func computeStructuralDigest(outlineVersion int, docs []DocMeta, conceptCount int) string {
	sortedDocs := make([]DocMeta, len(docs))
	copy(sortedDocs, docs)
	sort.Slice(sortedDocs, func(i, j int) bool {
		return sortedDocs[i].Path < sortedDocs[j].Path
	})

	h := md5.New()
	fmt.Fprintf(h, "outlineVersion:%d|docCount:%d|conceptCount:%d|", outlineVersion, len(sortedDocs), conceptCount)
	for _, d := range sortedDocs {
		fmt.Fprintf(h, "%s#%s;", d.Path, d.Title)
	}
	return hex.EncodeToString(h.Sum(nil))
}

const defaultMaxProjections = 128

type ProjectionStore struct {
	mu           sync.RWMutex
	projections  map[string]*RepoStructuralProjection
	repoIDToKeys map[string]map[string]struct{}
	maxEntries   int
	buildSF      singleflight.Group
	// generation is advanced by every invalidation. It keys the build singleflight and gates the store,
	// so a build that straddled a write is never joined by later callers nor cached.
	generation uint64
}

// GetOrBuild coalesces concurrent cold projection builds per (owner, repo, edition) so
// TTL expirations never trigger thundering-herd 7-query waterfalls.
func (ps *ProjectionStore) GetOrBuild(ctx context.Context, store ReadStore, resolved *ResolvedRepo, edition string) (*RepoStructuralProjection, error) {
	if ps == nil || resolved == nil {
		return nil, nil
	}
	owner, repo := resolved.Repository.Owner, resolved.Repository.Repo
	if existing, found := ps.Get(owner, repo, edition); found && existing != nil {
		return existing, nil
	}
	if resolved.Repository.Edition != edition {
		if existing, found := ps.Get(owner, repo, resolved.Repository.Edition); found && existing != nil {
			ps.SetResolved(existing, edition)
			return existing, nil
		}
	}
	generation := ps.currentGeneration()
	sfKey := joinCacheKey("build", strings.ToLower(owner), strings.ToLower(repo), strings.ToLower(resolved.Repository.Edition), strconv.FormatUint(generation, 10))
	v, err, _ := ps.buildSF.Do(sfKey, func() (any, error) {
		if existing, found := ps.Get(owner, repo, resolved.Repository.Edition); found && existing != nil {
			ps.SetResolved(existing, edition)
			return existing, nil
		}
		buildCtx, cancel := detachedCacheCtx(ctx, 10*time.Second)
		defer cancel()
		proj, berr := BuildRepoProjection(buildCtx, store, resolved)
		if berr != nil || proj == nil {
			return nil, berr
		}
		if generation == ps.currentGeneration() {
			ps.SetResolved(proj, edition)
		}
		return proj, nil
	})
	if err != nil || v == nil {
		return nil, err
	}
	return v.(*RepoStructuralProjection), nil
}

func newProjectionStore() *ProjectionStore {
	return &ProjectionStore{
		projections:  make(map[string]*RepoStructuralProjection),
		repoIDToKeys: make(map[string]map[string]struct{}),
		maxEntries:   defaultMaxProjections,
	}
}

// projectionKey is length-prefixed because the edition is stored as the caller supplied it and may
// contain any character.
func projectionKey(owner, repo, edition string) string {
	return joinCacheKey(strings.ToLower(strings.TrimSpace(owner)), strings.ToLower(strings.TrimSpace(repo)), strings.TrimSpace(edition))
}

func (ps *ProjectionStore) Get(owner, repo, edition string) (*RepoStructuralProjection, bool) {
	if ps == nil {
		return nil, false
	}
	key := projectionKey(owner, repo, edition)
	ps.mu.RLock()
	proj, ok := ps.projections[key]
	ps.mu.RUnlock()

	if !ok || proj == nil {
		return nil, false
	}
	if !proj.ExpiresAt.IsZero() && time.Now().After(proj.ExpiresAt) {
		ps.mu.Lock()
		if cur, exists := ps.projections[key]; exists && !cur.ExpiresAt.IsZero() && time.Now().After(cur.ExpiresAt) {
			delete(ps.projections, key)
			if cur.RepoID != "" {
				if keys, ok := ps.repoIDToKeys[cur.RepoID]; ok {
					delete(keys, key)
					if len(keys) == 0 {
						delete(ps.repoIDToKeys, cur.RepoID)
					}
				}
			}
		}
		ps.mu.Unlock()
		return nil, false
	}
	return proj, true
}

func (ps *ProjectionStore) Set(proj *RepoStructuralProjection) {
	if ps == nil || proj == nil {
		return
	}
	ps.setAtKey(projectionKey(proj.Owner, proj.Repo, proj.Edition), proj)
}

// SetResolved caches proj under its canonical edition key and, when an omitted edition
// auto-resolved to a single non-empty edition (e.g. ed_fq_*), also indexes the empty-edition lookup key.
func (ps *ProjectionStore) SetResolved(proj *RepoStructuralProjection, requestedEdition string) {
	if ps == nil || proj == nil {
		return
	}
	ps.Set(proj)
	if strings.TrimSpace(requestedEdition) == "" && strings.TrimSpace(proj.Edition) != "" {
		ps.setAtKey(projectionKey(proj.Owner, proj.Repo, ""), proj)
	}
}

func (ps *ProjectionStore) setAtKey(key string, proj *RepoStructuralProjection) {
	if proj.BuiltAt.IsZero() {
		proj.BuiltAt = time.Now()
	}
	if proj.ExpiresAt.IsZero() {
		proj.ExpiresAt = time.Now().Add(60 * time.Second)
	}

	ps.mu.Lock()
	defer ps.mu.Unlock()

	if oldProj, ok := ps.projections[key]; ok && oldProj != nil && oldProj.RepoID != "" && oldProj.RepoID != proj.RepoID {
		if oldKeys, exists := ps.repoIDToKeys[oldProj.RepoID]; exists {
			delete(oldKeys, key)
			if len(oldKeys) == 0 {
				delete(ps.repoIDToKeys, oldProj.RepoID)
			}
		}
	}

	maxCap := ps.maxEntries
	if maxCap <= 0 {
		maxCap = defaultMaxProjections
	}
	if len(ps.projections) >= maxCap {
		now := time.Now()
		var oldestKey string
		var oldestTime time.Time
		for k, p := range ps.projections {
			if !p.ExpiresAt.IsZero() && now.After(p.ExpiresAt) {
				oldestKey = k
				break
			}
			if oldestKey == "" || p.BuiltAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = p.BuiltAt
			}
		}
		if oldestKey != "" {
			if ev, exists := ps.projections[oldestKey]; exists && ev.RepoID != "" {
				if keys, ok := ps.repoIDToKeys[ev.RepoID]; ok {
					delete(keys, oldestKey)
					if len(keys) == 0 {
						delete(ps.repoIDToKeys, ev.RepoID)
					}
				}
			}
			delete(ps.projections, oldestKey)
		}
	}

	ps.projections[key] = proj
	if proj.RepoID != "" {
		keys, ok := ps.repoIDToKeys[proj.RepoID]
		if !ok {
			keys = make(map[string]struct{})
			ps.repoIDToKeys[proj.RepoID] = keys
		}
		keys[key] = struct{}{}
	}
}

func (ps *ProjectionStore) currentGeneration() uint64 {
	ps.mu.RLock()
	defer ps.mu.RUnlock()
	return ps.generation
}

func (ps *ProjectionStore) Invalidate(owner, repo string) {
	if ps == nil {
		return
	}
	ownerNorm := strings.ToLower(strings.TrimSpace(owner))
	repoNorm := strings.ToLower(strings.TrimSpace(repo))
	prefix := joinCacheKey(ownerNorm, repoNorm)

	ps.mu.Lock()
	defer ps.mu.Unlock()

	for k, p := range ps.projections {
		matches := strings.HasPrefix(k, prefix) || (strings.EqualFold(p.Owner, ownerNorm) && strings.EqualFold(p.Repo, repoNorm))
		if !matches {
			continue
		}
		delete(ps.projections, k)
		if p.RepoID != "" {
			if keys, ok := ps.repoIDToKeys[p.RepoID]; ok {
				delete(keys, k)
				if len(keys) == 0 {
					delete(ps.repoIDToKeys, p.RepoID)
				}
			}
		}
	}
	// Advanced even when nothing matched: a build can be in flight for an entry that is not cached yet.
	ps.generation++
}

func (ps *ProjectionStore) InvalidateByID(repoID string) {
	if ps == nil || repoID == "" {
		return
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()

	if keys, ok := ps.repoIDToKeys[repoID]; ok {
		for k := range keys {
			delete(ps.projections, k)
		}
		delete(ps.repoIDToKeys, repoID)
	}
	for k, p := range ps.projections {
		if p.RepoID == repoID {
			delete(ps.projections, k)
		}
	}
	ps.generation++
}

func BuildRepoProjection(ctx context.Context, store ReadStore, resolved *ResolvedRepo) (*RepoStructuralProjection, error) {
	if resolved == nil {
		return nil, fmt.Errorf("cannot build projection for nil resolved repo")
	}

	repo := resolved.Repository
	docs := resolved.Documents
	targetVersion := deref(resolved.TargetVersionLabel)
	if targetVersion == "" {
		targetVersion = repo.Branch
	}
	category := repo.Category
	if category == "" {
		category = "General"
	}

	gitSha := repo.GitSha
	outlineVersion := 0
	var taxonomy []taxonomyItem

	if store != nil {
		if gitSha == "" {
			if _, _, sha, ok := store.GetRepoGitSha(ctx, repo.ID); ok {
				gitSha = sha
			}
		}

		if outlineInfo, err := store.GetActiveOutline(ctx, repo.ID); err == nil && outlineInfo != nil {
			outlineVersion = outlineInfo.Version
			if len(outlineInfo.NavTree) > 0 {
				repo.NavTree = outlineInfo.NavTree
			}
		}

		taxonomy = buildConceptTaxonomy(ctx, store, repo.ID)
	}

	if gitSha == "" {
		gitSha = repo.GitSha
	}
	preRenderedListResources := renderListResources(repo, len(docs), targetVersion)
	preRenderedOutline := RenderOutlineFromResolved(repo, docs, taxonomy)
	if wm := formatRepoFreshnessWatermark(repo, gitSha); wm != "" {
		preRenderedOutline = wm + preRenderedOutline
	}
	preRenderedCourseMap := formatCourseMap(repo.RepoProfile, repo.NavTree)

	docByPath := make(map[string]DocMeta, len(docs)*2)
	for _, d := range docs {
		docByPath[d.Path] = d
		docByPath[strings.ToLower(d.Path)] = d
	}

	digest := computeStructuralDigest(outlineVersion, docs, len(taxonomy))

	now := time.Now()
	return &RepoStructuralProjection{
		RepoID:                   repo.ID,
		Owner:                    repo.Owner,
		Repo:                     repo.Repo,
		Branch:                   repo.Branch,
		Edition:                  repo.Edition,
		Category:                 category,
		TargetVersionLabel:       targetVersion,
		GitSha:                   gitSha,
		IsPublic:                 repo.IsPublic,
		McpStatus:                repo.McpStatus,
		StructuralDigest:         digest,
		OutlineVersion:           outlineVersion,
		DocCount:                 len(docs),
		PreRenderedListResources: preRenderedListResources,
		PreRenderedOutline:       preRenderedOutline,
		PreRenderedCourseMap:     preRenderedCourseMap,
		DocByPath:                docByPath,
		BuiltAt:                  now,
		ExpiresAt:                now.Add(60 * time.Second),
	}, nil
}
