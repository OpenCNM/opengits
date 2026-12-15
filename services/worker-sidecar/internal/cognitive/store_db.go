package cognitive

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/opengits/worker-sidecar/internal/platform/authscope"
	"github.com/opengits/worker-sidecar/internal/platform/db"
)

const maxDecompressedGraphBytes = 64 << 20 // 64MB decompression cap guards against gzip bomb OOM.

type GraphArtifactRepo interface {
	LoadArtifact(ctx context.Context, owner, repo, sha string) (*SemanticGraphArtifact, error)
	SaveArtifact(ctx context.Context, owner, repo, sha string, artifact *SemanticGraphArtifact) error
}

type IncrementalGraphRepo interface {
	GraphArtifactRepo
	MergeFileSymbols(ctx context.Context, owner, repo, sha string, fileSymbols map[string][]SymbolEntry) (*SemanticGraphArtifact, error)
}

func MergeSymbolsIntoArtifact(base *SemanticGraphArtifact, sha string, fileSymbols map[string][]SymbolEntry) (*SemanticGraphArtifact, bool) {
	if len(fileSymbols) == 0 {
		return base, false
	}
	paths := make([]string, 0, len(fileSymbols))
	for p, syms := range fileSymbols {
		if strings.TrimSpace(p) != "" && len(syms) > 0 {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return base, false
	}
	sort.Strings(paths)

	if base == nil {
		base = &SemanticGraphArtifact{
			Version:       2,
			GitSha:        sha,
			Nodes:         []SemanticGraphArtifactNode{},
			Edges:         []SemanticGraphEdge{},
			SymbolsByFile: make(map[string][]SymbolEntry),
		}
	} else if base.SymbolsByFile == nil {
		base.SymbolsByFile = make(map[string][]SymbolEntry)
	}

	nodeSet := make(map[string]bool, len(base.Nodes))
	for _, n := range base.Nodes {
		if n.Path != "" {
			nodeSet[n.Path] = true
		}
	}

	changed := false
	for _, path := range paths {
		syms := fileSymbols[path]
		if existing, ok := base.SymbolsByFile[path]; !ok || len(existing) == 0 {
			base.SymbolsByFile[path] = syms
			changed = true
		}
		if !nodeSet[path] {
			nodeSet[path] = true
			base.Nodes = append(base.Nodes, SemanticGraphArtifactNode{
				Path:     path,
				Role:     "",
				PageRank: 0,
			})
			changed = true
		}
	}
	return base, changed
}

func EncodeArtifactPayload(artifact *SemanticGraphArtifact) ([]byte, int, error) {
	if artifact == nil {
		return nil, 0, errors.New("artifact is nil")
	}
	v3Bytes, err := encodeSegmentedV3(artifact)
	if err != nil {
		return nil, 0, fmt.Errorf("encode segmented v3: %w", err)
	}
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(v3Bytes); err != nil {
		_ = gw.Close()
		return nil, 0, fmt.Errorf("gzip write artifact: %w", err)
	}
	if err := gw.Close(); err != nil {
		return nil, 0, fmt.Errorf("gzip close artifact: %w", err)
	}
	symbolCount := 0
	for _, list := range artifact.SymbolsByFile {
		symbolCount += len(list)
	}
	if symbolCount == 0 {
		symbolCount = len(artifact.GoldenSymbols)
	}
	return buf.Bytes(), symbolCount, nil
}

func DecodeArtifactPayload(raw []byte) (*SemanticGraphArtifact, error) {
	if len(raw) == 0 {
		return nil, errors.New("empty artifact payload")
	}
	data := raw
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("gzip open artifact: %w", err)
		}
		defer gr.Close()
		decompressed, err := io.ReadAll(io.LimitReader(gr, maxDecompressedGraphBytes+1))
		if err != nil {
			return nil, fmt.Errorf("gzip read artifact: %w", err)
		}
		if len(decompressed) > maxDecompressedGraphBytes {
			return nil, fmt.Errorf("decompressed artifact exceeds limit (%d bytes)", maxDecompressedGraphBytes)
		}
		data = decompressed
	}
	if isSegmentedV3(data) {
		return decodeSegmentedV3(data)
	}
	return nil, errors.New("unsupported persisted semantic graph payload format")
}

type PgGraphStore struct {
	pool        *pgxpool.Pool
	mergeShards [64]sync.Mutex
}

func (s *PgGraphStore) mergeMutexFor(o, r, g string) *sync.Mutex {
	var h uint64 = 14695981039346656037
	for _, part := range []string{o, "/", r, "@", g} {
		for i := 0; i < len(part); i++ {
			h ^= uint64(part[i])
			h *= 1099511628211
		}
	}
	return &s.mergeShards[h%64]
}

// Returns nil when pool is nil to allow DB-less mode degradation.
func NewPgGraphStore(pool *pgxpool.Pool) *PgGraphStore {
	if pool == nil {
		return nil
	}
	return &PgGraphStore{pool: pool}
}

// NormalizeGraphKey folds owner, repo and sha the way graph rows and artifacts are keyed on write,
// so a lookup matches regardless of the caller's casing or surrounding whitespace.
func NormalizeGraphKey(owner, repo, sha string) (string, string, string) {
	return strings.ToLower(strings.TrimSpace(owner)),
		strings.ToLower(strings.TrimSpace(repo)),
		strings.ToLower(strings.TrimSpace(sha))
}

func newGraphRowID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "rsg_" + hex.EncodeToString(b[:])
	}
	return "rsg_fallback"
}

func (s *PgGraphStore) LoadArtifact(ctx context.Context, owner, repo, sha string) (*SemanticGraphArtifact, error) {
	if s == nil || s.pool == nil {
		return nil, nil
	}
	o, r, g := NormalizeGraphKey(owner, repo, sha)
	if o == "" || r == "" || g == "" {
		return nil, nil
	}
	row, err := db.New(s.pool).GetRepoSemanticGraph(ctx, db.GetRepoSemanticGraphParams{
		Owner:  o,
		Repo:   r,
		GitSha: g,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return DecodeArtifactPayload(row.Payload)
}

const loadLatestRepoSemanticGraphSQL = `SELECT "payload" FROM "RepoSemanticGraph" WHERE "owner" = $1 AND "repo" = $2 ORDER BY "updatedAt" DESC LIMIT 1`

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *PgGraphStore) LoadLatestArtifact(ctx context.Context, owner, repo string) (*SemanticGraphArtifact, error) {
	if s == nil || s.pool == nil {
		return nil, nil
	}
	return loadLatestArtifactWithQuerier(ctx, s.pool, owner, repo)
}

func loadLatestArtifactWithQuerier(ctx context.Context, q rowQuerier, owner, repo string) (*SemanticGraphArtifact, error) {
	if q == nil {
		return nil, nil
	}
	o, r, _ := NormalizeGraphKey(owner, repo, "")
	if o == "" || r == "" {
		return nil, nil
	}
	var payload []byte
	err := q.QueryRow(ctx, loadLatestRepoSemanticGraphSQL, o, r).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return DecodeArtifactPayload(payload)
}

func (s *PgGraphStore) SaveArtifact(ctx context.Context, owner, repo, sha string, artifact *SemanticGraphArtifact) error {
	if s == nil || s.pool == nil || artifact == nil {
		return nil
	}
	o, r, g := NormalizeGraphKey(owner, repo, sha)
	if o == "" || r == "" || g == "" {
		return nil
	}
	payload, symbolCount, err := EncodeArtifactPayload(artifact)
	if err != nil {
		return err
	}
	return db.New(s.pool).UpsertRepoSemanticGraph(ctx, db.UpsertRepoSemanticGraphParams{
		ID:          newGraphRowID(),
		Owner:       o,
		Repo:        r,
		GitSha:      g,
		Payload:     payload,
		SymbolCount: int32(symbolCount),
	})
}

func (s *PgGraphStore) MergeFileSymbols(ctx context.Context, owner, repo, sha string, fileSymbols map[string][]SymbolEntry) (*SemanticGraphArtifact, error) {
	if s == nil || s.pool == nil || len(fileSymbols) == 0 {
		return nil, nil
	}
	o, r, g := NormalizeGraphKey(owner, repo, sha)
	if o == "" || r == "" || g == "" {
		return nil, nil
	}

	mu := s.mergeMutexFor(o, r, g)
	mu.Lock()
	defer mu.Unlock()

	existing, err := s.LoadArtifact(ctx, o, r, g)
	if err != nil {
		return nil, err
	}
	merged, changed := MergeSymbolsIntoArtifact(existing, g, fileSymbols)
	if !changed || merged == nil {
		return merged, nil
	}
	if err := s.SaveArtifact(ctx, o, r, g, merged); err != nil {
		return nil, err
	}
	return merged, nil
}

func normalizeCuratedPath(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '#'); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	s = strings.ReplaceAll(s, "\\", "/")
	s = strings.TrimPrefix(s, "./")
	return strings.TrimLeft(s, "/")
}

// ExtractCuratedPathsFromProfiles unions codeClusters[*].files across ordered repoProfile JSON payloads.
func ExtractCuratedPathsFromProfiles(profiles [][]byte) []string {
	seen := make(map[string]bool)
	var out []string
	for _, raw := range profiles {
		if len(raw) == 0 {
			continue
		}
		var profile struct {
			CodeClusters []struct {
				Files []string `json:"files"`
			} `json:"codeClusters"`
		}
		if err := json.Unmarshal(raw, &profile); err != nil {
			continue
		}
		for _, c := range profile.CodeClusters {
			for _, f := range c.Files {
				clean := normalizeCuratedPath(f)
				if clean != "" && !seen[clean] {
					seen[clean] = true
					out = append(out, clean)
				}
			}
		}
	}
	return out
}

func (s *PgGraphStore) LoadCuratedPaths(ctx context.Context, owner, repo string) ([]string, error) {
	return s.LoadCuratedPathsForSha(ctx, owner, repo, "")
}

// LoadCuratedPathsForSha unions curated cluster files across all editions of (owner, repo), prioritizing matching gitSha.
func (s *PgGraphStore) LoadCuratedPathsForSha(ctx context.Context, owner, repo, gitSha string) ([]string, error) {
	if s == nil || s.pool == nil {
		return nil, nil
	}
	rows, err := db.New(s.pool).GetRepositoryCuratedProfiles(ctx, db.GetRepositoryCuratedProfilesParams{
		Owner:  strings.TrimSpace(owner),
		Repo:   strings.TrimSpace(repo),
		GitSha: strings.TrimSpace(gitSha),
	})
	if errors.Is(err, pgx.ErrNoRows) || len(rows) == 0 {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	profiles := make([][]byte, 0, len(rows))
	for _, r := range rows {
		profiles = append(profiles, r.RepoProfile)
	}
	return ExtractCuratedPathsFromProfiles(profiles), nil
}

// WithGraphLock coordinates concurrent multi-edition RSG builds for the same (owner, repo, sha) via PG advisory lock.
func (s *PgGraphStore) WithGraphLock(ctx context.Context, owner, repo, sha string, fn func() error) error {
	if fn == nil {
		return nil
	}
	if s == nil || s.pool == nil {
		return fn()
	}
	o, r, g := NormalizeGraphKey(owner, repo, sha)
	if o == "" || r == "" || g == "" {
		return fn()
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	lockKey := "rsg:" + o + "/" + r + "@" + g
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext($1))`, lockKey); err != nil {
		return fmt.Errorf("acquire rsg lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext($1))`, lockKey)
	}()
	return fn()
}

// CanReadRepository verifies Repository visibility (isPublic or SavedRepo) in PostgreSQL.
func (s *PgGraphStore) CanReadRepository(ctx context.Context, owner, repo, gitSha string, scope authscope.AccessScope) (bool, error) {
	if s == nil || s.pool == nil {
		return false, errors.New("graph store database pool is not initialized")
	}
	o := strings.TrimSpace(owner)
	r := strings.TrimSpace(repo)
	if o == "" || r == "" {
		return false, nil
	}
	var viewer pgtype.Text
	if viewerID := scope.ViewerID(); viewerID != "" {
		viewer = pgtype.Text{String: viewerID, Valid: true}
	}
	return db.New(s.pool).CanReadRepositoryByOwnerRepo(ctx, db.CanReadRepositoryByOwnerRepoParams{
		Owner:        o,
		Repo:         r,
		GitSha:       strings.TrimSpace(gitSha),
		ViewerUserId: viewer,
	})
}
