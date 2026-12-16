package atlas

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/opengits/worker-sidecar/internal/platform/contracts"
	"github.com/opengits/worker-sidecar/internal/platform/db"
)

var (
	ErrNodeNotFound       = errors.New("atlas node not found")
	ErrInvalidCurateInput = errors.New("curated responsibility must not be empty")
)

// Reader loads persisted repository directory responsibility cards in a single indexed query.
type Reader interface {
	ListNodes(ctx context.Context, owner, repo string) ([]Node, error)
}

// Store is the single-writer persistence interface for RepoAtlasNode.
type Store interface {
	Reader
	MergeAndUpsertNodes(ctx context.Context, owner, repo string, updates []Node) error
	CurateNode(ctx context.Context, patch CuratePatch) (*Node, error)
	DeleteNodeByID(ctx context.Context, id string) (owner, repo string, err error)
	DeleteOrphans(ctx context.Context, owner, repo string, dirPaths []string) error
}

type PgStore struct {
	pool *pgxpool.Pool
}

func NewPgStore(pool *pgxpool.Pool) *PgStore {
	if pool == nil {
		return nil
	}
	return &PgStore{pool: pool}
}

func atlasLockKey(owner, repo string) string {
	o, r := NormalizeOwnerRepo(owner, repo)
	return string(contracts.AdvisoryLockPrefixRepoAtlas) + o + "/" + r
}

// NodesFromDBRows maps sqlc ListRepoAtlasNodesRow slices into domain Nodes (SSOT shared with MCP).
func NodesFromDBRows(rows []db.ListRepoAtlasNodesRow) []Node {
	out := make([]Node, 0, len(rows))
	for _, row := range rows {
		n := Node{
			ID:             row.ID,
			Owner:          row.Owner,
			Repo:           row.Repo,
			DirPath:        row.DirPath,
			ParentPath:     row.ParentPath,
			Responsibility: row.Responsibility,
			Capabilities:   row.Capabilities,
			EntryFiles:     row.EntryFiles,
			SubGroups:      ParseSubGroupsJSON(row.SubGroups),
			DirStructHash:  row.DirStructHash,
			VerifiedSha:    row.VerifiedSha,
			Confidence:     row.Confidence,
			PrevConfidence: row.PrevConfidence,
			SourceEditions: row.SourceEditions,
		}
		if row.UpdatedAt.Valid {
			n.UpdatedAt = row.UpdatedAt.Time
		}
		out = append(out, n)
	}
	return out
}

func (s *PgStore) ListNodes(ctx context.Context, owner, repo string) ([]Node, error) {
	if s == nil || s.pool == nil {
		return nil, nil
	}
	o, r := NormalizeOwnerRepo(owner, repo)
	if o == "" || r == "" {
		return nil, nil
	}
	rows, err := db.New(s.pool).ListRepoAtlasNodes(ctx, db.ListRepoAtlasNodesParams{
		Owner: o,
		Repo:  r,
	})
	if err != nil {
		return nil, err
	}
	return NodesFromDBRows(rows), nil
}

// MergeAndUpsertNodes executes atomically inside a PG transaction guarded by a per-(owner,repo)
// advisory xact lock: lock -> SELECT -> deterministic physical-anchor merge -> UNNEST batch UPSERT.
func (s *PgStore) MergeAndUpsertNodes(ctx context.Context, owner, repo string, updates []Node) error {
	if s == nil || s.pool == nil || len(updates) == 0 {
		return nil
	}
	o, r := NormalizeOwnerRepo(owner, repo)
	if o == "" || r == "" || IsWebDocOwner(o) {
		return nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin atlas tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	if err := q.AcquireRepoAtlasLock(ctx, atlasLockKey(o, r)); err != nil {
		return fmt.Errorf("acquire atlas xact lock: %w", err)
	}

	existingRows, err := q.ListRepoAtlasNodes(ctx, db.ListRepoAtlasNodesParams{Owner: o, Repo: r})
	if err != nil {
		return fmt.Errorf("list existing atlas nodes: %w", err)
	}
	existingList := NodesFromDBRows(existingRows)
	existingByPath := make(map[string]*Node, len(existingList))
	for i := range existingList {
		existingByPath[existingList[i].DirPath] = &existingList[i]
	}

	// Fold duplicate dirPaths inside updates first, then merge onto locked DB snapshot.
	folded := make(map[string]Node, len(updates))
	for _, raw := range updates {
		raw.Owner = o
		raw.Repo = r
		norm := sanitizeIncomingNode(raw)
		if prev, ok := folded[norm.DirPath]; ok {
			folded[norm.DirPath] = MergeNode(&prev, norm)
		} else {
			folded[norm.DirPath] = norm
		}
	}

	dirPaths := make([]string, 0, len(folded))
	for dp := range folded {
		dirPaths = append(dirPaths, dp)
	}
	sort.Strings(dirPaths)

	n := len(dirPaths)
	params := db.BatchUpsertRepoAtlasNodesParams{
		Owner:              o,
		Repo:               r,
		Ids:                make([]string, n),
		DirPaths:           make([]string, n),
		ParentPaths:        make([]string, n),
		Responsibilities:   make([]string, n),
		CapabilitiesJson:   make([][]byte, n),
		EntryFilesJson:     make([][]byte, n),
		SubGroupsList:      make([][]byte, n),
		DirStructHashes:    make([]string, n),
		VerifiedShas:       make([]string, n),
		Confidences:        make([]int32, n),
		PrevConfidences:    make([]int32, n),
		SourceEditionsJson: make([][]byte, n),
	}

	for i, dp := range dirPaths {
		merged := MergeNode(existingByPath[dp], folded[dp])
		id := merged.ID
		if id == "" {
			id = newAtlasNodeID()
		}
		params.Ids[i] = id
		params.DirPaths[i] = merged.DirPath
		params.ParentPaths[i] = merged.ParentPath
		params.Responsibilities[i] = merged.Responsibility
		params.CapabilitiesJson[i] = marshalStringSliceJSON(merged.Capabilities)
		params.EntryFilesJson[i] = marshalStringSliceJSON(merged.EntryFiles)
		params.SubGroupsList[i] = MarshalSubGroupsJSON(merged.SubGroups)
		params.DirStructHashes[i] = merged.DirStructHash
		params.VerifiedShas[i] = merged.VerifiedSha
		params.Confidences[i] = merged.Confidence
		params.PrevConfidences[i] = merged.PrevConfidence
		params.SourceEditionsJson[i] = marshalStringSliceJSON(merged.SourceEditions)
	}

	if err := q.BatchUpsertRepoAtlasNodes(ctx, params); err != nil {
		return fmt.Errorf("batch upsert atlas nodes: %w", err)
	}
	return tx.Commit(ctx)
}

// CurateNode applies an Admin L3 edit or lock/unlock under the same per-(owner,repo) advisory xact lock.
// Locking records the pre-lock confidence in PrevConfidence; unlocking restores PrevConfidence cleanly
// so an L1 node is never silently promoted to L2_VERIFIED.
func (s *PgStore) CurateNode(ctx context.Context, patch CuratePatch) (*Node, error) {
	if s == nil || s.pool == nil {
		return nil, fmt.Errorf("atlas store unavailable")
	}
	id := strings.TrimSpace(patch.ID)
	if id == "" {
		return nil, ErrNodeNotFound
	}

	// Look up owner/repo first to acquire the matching repo-level advisory lock inside the transaction.
	probe, err := db.New(s.pool).GetRepoAtlasNodeByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNodeNotFound
	}
	if err != nil {
		return nil, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin curate tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	if err := q.AcquireRepoAtlasLock(ctx, atlasLockKey(probe.Owner, probe.Repo)); err != nil {
		return nil, fmt.Errorf("acquire atlas xact lock: %w", err)
	}

	cur, err := q.GetRepoAtlasNodeByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNodeNotFound
	}
	if err != nil {
		return nil, err
	}

	resp := cur.Responsibility
	if patch.Responsibility != nil {
		trimmed := strings.TrimSpace(*patch.Responsibility)
		if trimmed == "" {
			return nil, ErrInvalidCurateInput
		}
		resp = trimmed
	}
	caps := cur.Capabilities
	if patch.Capabilities != nil {
		caps = normalizeTagList(*patch.Capabilities, contracts.AtlasMaxCapabilities)
	}
	entryFiles := cur.EntryFiles
	if patch.EntryFiles != nil {
		entryFiles = mergeFileListExact(nil, *patch.EntryFiles, contracts.AtlasMaxEntryFiles)
	}
	subGroups := ParseSubGroupsJSON(cur.SubGroups)
	if patch.SubGroups != nil {
		subGroups = *patch.SubGroups
	}

	nextConf := cur.Confidence
	nextPrev := cur.PrevConfidence
	if patch.LockCurated != nil {
		if *patch.LockCurated {
			if strings.TrimSpace(resp) == "" {
				return nil, ErrInvalidCurateInput
			}
			if cur.Confidence < ConfidenceCurated {
				nextPrev = cur.Confidence
			}
			nextConf = ConfidenceCurated
		} else if cur.Confidence >= ConfidenceCurated {
			// Restore exact pre-lock confidence (only guarding against corrupted >= CURATED values).
			restored := cur.PrevConfidence
			if restored >= ConfidenceCurated {
				restored = ConfidenceScout
			}
			nextConf = restored
			nextPrev = restored
		}
	}

	updated, err := q.UpdateCuratedRepoAtlasNode(ctx, db.UpdateCuratedRepoAtlasNodeParams{
		ID:             id,
		Responsibility: resp,
		Capabilities:   nonNilStrings(caps),
		EntryFiles:     nonNilStrings(entryFiles),
		SubGroups:      MarshalSubGroupsJSON(subGroups),
		Confidence:     nextConf,
		PrevConfidence: nextPrev,
	})
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	out := &Node{
		ID:             updated.ID,
		Owner:          updated.Owner,
		Repo:           updated.Repo,
		DirPath:        updated.DirPath,
		ParentPath:     updated.ParentPath,
		Responsibility: updated.Responsibility,
		Capabilities:   updated.Capabilities,
		EntryFiles:     updated.EntryFiles,
		SubGroups:      ParseSubGroupsJSON(updated.SubGroups),
		DirStructHash:  updated.DirStructHash,
		VerifiedSha:    updated.VerifiedSha,
		Confidence:     updated.Confidence,
		PrevConfidence: updated.PrevConfidence,
		SourceEditions: updated.SourceEditions,
	}
	if updated.UpdatedAt.Valid {
		out.UpdatedAt = updated.UpdatedAt.Time
	}
	return out, nil
}

func (s *PgStore) DeleteNodeByID(ctx context.Context, id string) (string, string, error) {
	if s == nil || s.pool == nil {
		return "", "", fmt.Errorf("atlas store unavailable")
	}
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return "", "", ErrNodeNotFound
	}
	probe, err := db.New(s.pool).GetRepoAtlasNodeByID(ctx, cleanID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNodeNotFound
	}
	if err != nil {
		return "", "", err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	if err := q.AcquireRepoAtlasLock(ctx, atlasLockKey(probe.Owner, probe.Repo)); err != nil {
		return "", "", err
	}
	row, err := q.DeleteRepoAtlasNodeByID(ctx, cleanID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNodeNotFound
	}
	if err != nil {
		return "", "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", err
	}
	return row.Owner, row.Repo, nil
}

// DeleteOrphans removes non-curated directory cards that no longer exist in the canonical repository tree.
func (s *PgStore) DeleteOrphans(ctx context.Context, owner, repo string, dirPaths []string) error {
	if s == nil || s.pool == nil || len(dirPaths) == 0 {
		return nil
	}
	o, r := NormalizeOwnerRepo(owner, repo)
	if o == "" || r == "" || IsWebDocOwner(o) {
		return nil
	}
	clean := make([]string, 0, len(dirPaths))
	seen := make(map[string]struct{}, len(dirPaths))
	for _, dp := range dirPaths {
		norm := NormalizeDirPath(dp)
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		clean = append(clean, norm)
	}
	if len(clean) == 0 {
		return nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	if err := q.AcquireRepoAtlasLock(ctx, atlasLockKey(o, r)); err != nil {
		return err
	}
	if err := q.DeleteOrphanRepoAtlasNodes(ctx, db.DeleteOrphanRepoAtlasNodesParams{
		Owner:    o,
		Repo:     r,
		DirPaths: clean,
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func marshalStringSliceJSON(items []string) []byte {
	if len(items) == 0 {
		return []byte("[]")
	}
	b, err := json.Marshal(items)
	if err != nil {
		return []byte("[]")
	}
	return b
}

func newAtlasNodeID() string {
	var raw [12]byte
	_, _ = rand.Read(raw[:])
	return "atlas_" + hex.EncodeToString(raw[:])
}
