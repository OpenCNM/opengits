package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/opengits/worker-sidecar/internal/chunker"
	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/credits"
	"github.com/opengits/worker-sidecar/internal/doc"
	"github.com/opengits/worker-sidecar/internal/ingest"
	"github.com/opengits/worker-sidecar/internal/jobs"
	"github.com/opengits/worker-sidecar/internal/market"
	"github.com/opengits/worker-sidecar/internal/platform/db"
	"github.com/opengits/worker-sidecar/internal/platform/policy"
	"github.com/opengits/worker-sidecar/internal/scheduler"
	"github.com/opengits/worker-sidecar/internal/search"
	"github.com/opengits/worker-sidecar/internal/sse"
	"github.com/opengits/worker-sidecar/internal/transcription"
	"github.com/opengits/worker-sidecar/internal/update"
	"github.com/opengits/worker-sidecar/internal/userinteraction"
)

type pgxUpdateStore struct {
	*update.PgxStore
}

type pgxDocStore struct {
	*doc.PgxStore
}

type pgxTranscriptionStore struct {
	*transcription.PgxStore
}

type pgxIngestStore struct {
	*ingest.PgxStore
}

type pgxJobStore struct {
	*jobs.PgxStore
}

type pgxSchedulerStore struct {
	*scheduler.PgxStore
}

type pgxMarketStore struct {
	*market.PgxStore
}

type pgxUserInteractionStore struct {
	*userinteraction.PgxStore
}

type pgxCreditsStore struct {
	*credits.PgxStore
}

type pgxStore struct {
	pool      *pgxpool.Pool
	repoViews McpCacheInvalidator
	sse.Store
	*search.PgxStore
	pgxUpdateStore
	pgxDocStore
	pgxTranscriptionStore
	pgxIngestStore
	pgxJobStore
	pgxSchedulerStore
	pgxMarketStore
	pgxUserInteractionStore
	pgxCreditsStore
}

// McpCacheInvalidator is the MCP read path, which runs in this process. Every write handled here
// goes through it, because a cached view of a repository is only as fresh as its last announcement.
type McpCacheInvalidator interface {
	InvalidateRepo(repoID, owner, repo string)
	InvalidateUserBookshelf(userID string)
	InvalidateBundles()
	InvalidateAuth(userID string)
}

// SetMcpCacheInvalidator routes post-write invalidation to the MCP read path: the update store drops
// views itself after an apply, and everything else settles here through DropRepoViews.
func (s *pgxStore) SetMcpCacheInvalidator(inv McpCacheInvalidator) {
	s.repoViews = inv
	if s.pgxUpdateStore.PgxStore != nil {
		s.pgxUpdateStore.PgxStore.SetRepoViewInvalidator(inv)
	}
}

func (s *pgxStore) DropRepoViews(repoID, owner, repo string) {
	if s.repoViews != nil {
		s.repoViews.InvalidateRepo(repoID, owner, repo)
	}
}

// SettleImportJob settles an import and drops the cached views of the repository it wrote: lookups
// answered "not found" while the import ran must not outlive it.
func (s *pgxStore) SettleImportJob(ctx context.Context, jobId string, result jobs.ImportSettleResult) error {
	err := s.pgxJobStore.SettleImportJob(ctx, jobId, result)
	if err == nil {
		s.DropRepoViews(result.RepositoryId, result.Owner, result.Repo)
	}
	return err
}

type dbExec interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

func (s *pgxStore) loadEffectiveNavTree(ctx context.Context, q dbExec, repoID, owner, repoName string, fallbackNavTreeJSON []byte) ([]*ingest.NavNode, error) {
	if s.pgxUpdateStore.PgxStore == nil {
		return nil, nil
	}
	return s.pgxUpdateStore.PgxStore.LoadEffectiveNavTree(ctx, q, repoID, owner, repoName, fallbackNavTreeJSON)
}

// Explicit forwarders disambiguate embedded store methods across domain stores.
func (s *pgxStore) EmergencyReadOnly(ctx context.Context) (bool, error) {
	if s.pgxSchedulerStore.PgxStore != nil {
		return s.pgxSchedulerStore.EmergencyReadOnly(ctx)
	}
	if s.pgxJobStore.PgxStore != nil {
		return s.pgxJobStore.EmergencyReadOnly(ctx)
	}
	if s.pgxTranscriptionStore.PgxStore != nil {
		return s.pgxTranscriptionStore.EmergencyReadOnly(ctx)
	}
	return false, nil
}

func (s *pgxStore) ReadRuntimePolicy(ctx context.Context) (policy.RuntimePolicy, error) {
	if s.pgxTranscriptionStore.PgxStore != nil {
		return s.pgxTranscriptionStore.ReadRuntimePolicy(ctx)
	}
	ro, err := s.EmergencyReadOnly(ctx)
	return policy.RuntimePolicy{EmergencyReadOnly: ro}, err
}

func (s *pgxStore) UpdateImportJobProgress(ctx context.Context, jobId string, step string, progress int) error {
	if s.pgxJobStore.PgxStore != nil {
		return s.pgxJobStore.UpdateImportJobProgress(ctx, jobId, step, progress)
	}
	if s.pgxIngestStore.PgxStore != nil {
		return s.pgxIngestStore.UpdateImportJobProgress(ctx, jobId, step, progress)
	}
	return nil
}

func (s *pgxStore) LeaseUpdateIfHeldOrExpired(ctx context.Context, key, owner string, until time.Time) (int64, error) {
	return s.pgxSchedulerStore.LeaseUpdateIfHeldOrExpired(ctx, key, owner, until)
}

func (s *pgxStore) UnlockDuePendingCredits(ctx context.Context) (*credits.VestingUnlockResult, error) {
	if s.pgxCreditsStore.PgxStore != nil {
		return s.pgxCreditsStore.PgxStore.UnlockDuePendingCredits(ctx)
	}
	return nil, nil
}

func (s *pgxStore) LeaseInsert(ctx context.Context, key, owner string, until time.Time) error {
	return s.pgxSchedulerStore.LeaseInsert(ctx, key, owner, until)
}

func (s *pgxStore) LeaseDelete(ctx context.Context, key, owner string) error {
	return s.pgxSchedulerStore.LeaseDelete(ctx, key, owner)
}

func (s *pgxStore) CleanExpiredLeases(ctx context.Context, expiredBefore time.Time) (int64, error) {
	return s.pgxSchedulerStore.CleanExpiredLeases(ctx, expiredBefore)
}

func (s *pgxStore) ReleaseExpiredClaims(ctx context.Context) (int64, error) {
	return s.pgxMarketStore.ReleaseExpiredClaims(ctx)
}

func (s *pgxStore) FailTrialsWithoutStaging(ctx context.Context) (int64, error) {
	return s.pgxMarketStore.FailTrialsWithoutStaging(ctx)
}

func (s *pgxStore) postSwapDocumentWithRunner(ctx context.Context, runner transcription.PgRunner, repoID, docID, content string, strictTx bool) error {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	d, err := db.New(runner).LoadDocumentForPrepare(ctx, docID)
	if err != nil {
		return err
	}
	req := chunker.MarkdownChunkRequest{
		Content:     content,
		DocPath:     d.Path,
		ParentTitle: doc.ExtractParentTitleFromNavTree(json.RawMessage(d.NavTree), d.Path),
	}
	chunks := chunker.ChunkMarkdown(req)
	if len(chunks) > 0 {
		if _, err := transcription.ReplaceDocumentChunksWithRunner(ctx, runner, docID, chunks, transcription.ReplaceChunksOpts{DocPath: d.Path}); err != nil {
			if strictTx {
				return fmt.Errorf("replace document chunks: %w", err)
			}
			log.Printf("[market-settle] chunk rebuild degraded for %s: %v", docID, err)
		}
	} else {
		if err := transcription.ClearDocumentChunksWithRunner(ctx, runner, docID); err != nil {
			if strictTx {
				return fmt.Errorf("clear empty document chunks: %w", err)
			}
			log.Printf("[market-settle] clear empty chunks degraded for %s: %v", docID, err)
		}
	}
	manifest := concept.ExtractConceptManifest(content, d.Path)
	if err := transcription.StoreDocumentMetadataWithRunner(ctx, s.pgxTranscriptionStore.PgxStore, runner, repoID, docID, d.Path, content, manifest, "", strictTx); err != nil {
		if strictTx {
			return fmt.Errorf("concept metadata sync: %w", err)
		}
		log.Printf("[market-settle] concept sync degraded for %s: %v", d.Path, err)
	}
	return nil
}

func (s *pgxStore) postSwapDocument(ctx context.Context, repoID, docID, content string) error {
	if s.pool == nil {
		return nil
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return s.postSwapDocumentWithRunner(ctx, tx, repoID, docID, content, true)
	})
}

func (s *pgxStore) postSwapDocumentTx(ctx context.Context, tx pgx.Tx, repoID, docID, content string) error {
	return s.postSwapDocumentWithRunner(ctx, tx, repoID, docID, content, true)
}

func (s *pgxStore) syncWebDocKnowledgeTx(
	ctx context.Context,
	tx pgx.Tx,
	repoID, docID, docPath, content string,
	chunks []chunker.MarkdownChunk,
	manifest concept.ExtractedManifestResult,
	summary string,
) error {
	if len(chunks) > 0 {
		if _, err := transcription.ReplaceDocumentChunksWithRunner(ctx, tx, docID, chunks, transcription.ReplaceChunksOpts{
			DocPath:       docPath,
			BlueprintRole: chunker.DeriveDocumentRole(content),
		}); err != nil {
			return err
		}
	} else {
		if err := transcription.ClearDocumentChunksWithRunner(ctx, tx, docID); err != nil {
			return err
		}
	}
	return transcription.StoreDocumentMetadataWithRunner(
		ctx,
		s.pgxTranscriptionStore.PgxStore,
		tx,
		repoID,
		docID,
		docPath,
		content,
		manifest,
		summary,
		true,
	)
}

func (s *pgxStore) Pool() *pgxpool.Pool {
	if s == nil {
		return nil
	}
	return s.pool
}

func (s *pgxStore) PostSwapDocument(ctx context.Context, repoID, docID, content string) error {
	return s.postSwapDocument(ctx, repoID, docID, content)
}

func (s *pgxStore) BatchEnqueueTranscription(ctx context.Context, repoId string, requestedBy string, options any) (int64, error) {
	return s.pgxTranscriptionStore.BatchEnqueueTranscription(ctx, repoId, requestedBy, options)
}

func newPgxStoreWithPool(pool *pgxpool.Pool) *pgxStore {
	ms := market.NewPgxStore(pool)
	is := ingest.NewPgxStore(pool)
	s := &pgxStore{
		pool:                    pool,
		Store:                   sse.NewPgxStore(pool),
		PgxStore:                search.NewPgxStore(pool),
		pgxUpdateStore:          pgxUpdateStore{PgxStore: update.NewPgxStore(pool)},
		pgxDocStore:             pgxDocStore{PgxStore: doc.NewPgxStore(pool)},
		pgxTranscriptionStore:   pgxTranscriptionStore{PgxStore: transcription.NewPgxStore(pool)},
		pgxIngestStore:          pgxIngestStore{PgxStore: is},
		pgxJobStore:             pgxJobStore{PgxStore: jobs.NewPgxStore(pool)},
		pgxSchedulerStore:       pgxSchedulerStore{PgxStore: scheduler.NewPgxStore(pool)},
		pgxMarketStore:          pgxMarketStore{PgxStore: ms},
		pgxUserInteractionStore: pgxUserInteractionStore{PgxStore: userinteraction.NewPgxStore(pool)},
		pgxCreditsStore:         pgxCreditsStore{PgxStore: credits.NewPgxStore(pool)},
	}
	ms.SetPostSwapHandler(s.postSwapDocument)
	ms.SetPostSwapTxHandler(s.postSwapDocumentTx)
	is.SetKnowledgeSyncTxHandler(s.syncWebDocKnowledgeTx)
	return s
}

func newPgxStore(ctx context.Context, cfg Config) (*pgxStore, error) {
	poolCfg, err := pgxpool.ParseConfig(sanitizeDatabaseURL(cfg.DatabaseURL))
	if err != nil {
		return nil, err
	}
	poolCfg.MaxConns = int32(cfg.PoolMax)
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, err
	}
	return newPgxStoreWithPool(pool), nil
}

// Strip Prisma-specific query parameters before passing DATABASE_URL to pgxpool.
func sanitizeDatabaseURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	if cl := q.Get("connection_limit"); cl != "" && q.Get("pool_max_conns") == "" {
		q.Set("pool_max_conns", cl)
	}
	for _, key := range []string{"schema", "connection_limit", "pool_timeout"} {
		q.Del(key)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func isNoRows(err error) bool { return err == pgx.ErrNoRows }
