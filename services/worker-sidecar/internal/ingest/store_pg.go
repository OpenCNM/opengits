package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/opengits/worker-sidecar/internal/chunker"
	"github.com/opengits/worker-sidecar/internal/concept"
	"github.com/opengits/worker-sidecar/internal/jobs"
	"github.com/opengits/worker-sidecar/internal/platform/db"
	"github.com/opengits/worker-sidecar/internal/platform/storeutil"
)

var errStorePoolNil = errors.New("store pool is nil")

type KnowledgeSyncTxFunc func(
	ctx context.Context,
	tx pgx.Tx,
	repoID, docID, docPath, content string,
	chunks []chunker.MarkdownChunk,
	manifest concept.ExtractedManifestResult,
	summary string,
) error

type PgxStore struct {
	pool             *pgxpool.Pool
	contentDualWrite bool
	knowledgeSyncTx  KnowledgeSyncTxFunc
}

func NewPgxStore(pool *pgxpool.Pool) *PgxStore {
	return &PgxStore{
		pool:             pool,
		contentDualWrite: os.Getenv("DOCUMENT_CONTENT_DUAL_WRITE") == "1",
	}
}

func (s *PgxStore) SetContentDualWrite(enabled bool) {
	s.contentDualWrite = enabled
}

func (s *PgxStore) SetKnowledgeSyncTxHandler(h KnowledgeSyncTxFunc) {
	s.knowledgeSyncTx = h
}

type TxExec = storeutil.TxExec

func toPgText(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *s, Valid: true}
}

func toNonEmptyPgText(s *string) pgtype.Text {
	if s == nil || *s == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *s, Valid: true}
}

// Keep navTree NULL so TutorialOutline remains the single source of truth.
const upsertRepositoryRowSQL = `
	INSERT INTO "Repository"
	  (id, owner, repo, branch, edition, skeleton, "skeletonHash", "navTree", "repoProfile",
	   "isPublic", category, tags, "gitSha", "bestUsedFor", "starCount", "createdAt", "updatedAt")
	VALUES (gen_random_uuid()::text, $1, $2, $3, $4, NULLIF($5,''), NULLIF($6,''), NULL, $7::jsonb,
	   $8, $9, $10, $11, $12, GREATEST($13,0), now(), now())
	ON CONFLICT (owner, repo, branch, edition) DO UPDATE SET
	  branch = EXCLUDED.branch,
	  "repoProfile" = EXCLUDED."repoProfile",
	  "isPublic" = EXCLUDED."isPublic",
	  category = EXCLUDED.category,
	  tags = EXCLUDED.tags,
	  skeleton = COALESCE(NULLIF($5,''), "Repository".skeleton),
	  "skeletonHash" = COALESCE(NULLIF($6,''), "Repository"."skeletonHash"),
	  "gitSha" = COALESCE(EXCLUDED."gitSha", "Repository"."gitSha"),
	  "bestUsedFor" = COALESCE(EXCLUDED."bestUsedFor", "Repository"."bestUsedFor"),
	  "starCount" = CASE WHEN EXCLUDED."starCount" > 0 THEN EXCLUDED."starCount" ELSE "Repository"."starCount" END,
	  "updatedAt" = now()
	RETURNING id`

func (s *PgxStore) upsertRepositoryRow(ctx context.Context, q TxExec, p UpsertRepositoryRowParams) (string, error) {
	var bestUsedFor []string = p.BestUsedFor
	if len(p.BestUsedFor) == 0 {
		bestUsedFor = nil
	}

	var id string
	err := q.QueryRow(ctx, upsertRepositoryRowSQL,
		p.Owner, p.Repo, p.Branch, p.Edition, p.Skeleton, p.SkeletonHash,
		p.ProfileJSON, p.IsPublic, p.Category, p.Tags, p.GitSha, bestUsedFor, p.StarCount).
		Scan(&id)
	return id, err
}

func (s *PgxStore) UpsertRepositoryRow(ctx context.Context, p UpsertRepositoryRowParams) (string, error) {
	if s.pool == nil {
		return "", errStorePoolNil
	}
	return s.upsertRepositoryRow(ctx, s.pool, p)
}

func (s *PgxStore) DeleteRepositoryRow(ctx context.Context, owner, repo, branch, edition string) (int64, error) {
	return db.New(s.pool).DeleteRepositoryRow(ctx, db.DeleteRepositoryRowParams{
		Owner:   owner,
		Repo:    repo,
		Branch:  branch,
		Edition: edition,
	})
}

func (s *PgxStore) PeekRepositoryForCommit(ctx context.Context, owner, repo, branch, edition string) (*PeekRepoResult, error) {
	row, err := db.New(s.pool).PeekRepositoryForCommit(ctx, db.PeekRepositoryForCommitParams{
		Owner:   owner,
		Repo:    repo,
		Branch:  branch,
		Edition: edition,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	var sha *string
	if row.GitSha.Valid {
		v := row.GitSha.String
		sha = &v
	}
	return &PeekRepoResult{
		Id:     row.ID,
		GitSha: sha,
	}, nil
}

func (s *PgxStore) RestoreRepositoryGitSha(ctx context.Context, repoId string, restoreSha, expectSha *string) (int64, error) {
	return db.New(s.pool).RestoreRepositoryGitSha(ctx, db.RestoreRepositoryGitShaParams{
		ID:         repoId,
		RestoreSha: toPgText(restoreSha),
		ExpectSha:  toPgText(expectSha),
	})
}

func (s *PgxStore) RegisterImportSnapshot(ctx context.Context, p RegisterSnapshotParams) (bool, error) {
	if p.UserId == "" || p.Sha == "" {
		return false, nil
	}

	var shaChanged bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var ierr error
		shaChanged, ierr = s.registerImportSnapshot(ctx, tx, p)
		return ierr
	})
	if err != nil {
		return shaChanged, err
	}
	return shaChanged, nil
}

func (s *PgxStore) registerImportSnapshot(ctx context.Context, tx TxExec, p RegisterSnapshotParams) (bool, error) {
	prev, err := db.New(tx).GetImportRecordSha(ctx, db.GetImportRecordShaParams{
		UserId:       p.UserId,
		RepositoryId: p.RepositoryId,
		Branch:       p.Branch,
	})
	shaChanged := err == nil && prev != "" && prev != p.Sha

	if shaChanged && !p.SkipReset {
		if err := s.resetSnapshotDocuments(ctx, tx, p); err != nil {
			return false, err
		}
	}

	err = db.New(tx).UpsertImportRecord(ctx, db.UpsertImportRecordParams{
		UserId:       p.UserId,
		RepositoryId: p.RepositoryId,
		Owner:        p.Owner,
		Repo:         p.Repo,
		Branch:       p.Branch,
		Sha:          p.Sha,
	})
	return shaChanged, err
}

func (s *PgxStore) resetSnapshotDocuments(ctx context.Context, tx TxExec, p RegisterSnapshotParams) error {
	if len(p.Changed) > 0 || len(p.Removed) > 0 {
		if len(p.Changed) > 0 {
			if _, err := s.resetDocumentsUnprocessed(ctx, tx, p.RepositoryId, p.DocOwnerId, p.Changed); err != nil {
				return err
			}
		}
		if len(p.Removed) > 0 {
			if err := db.New(tx).DeleteDocumentsByPaths(ctx, db.DeleteDocumentsByPathsParams{
				RepositoryId: p.RepositoryId,
				OwnerUserId:  toPgText(p.DocOwnerId),
				Paths:        p.Removed,
			}); err != nil {
				return err
			}
		}
		return nil
	}
	_, err := s.resetDocumentsUnprocessed(ctx, tx, p.RepositoryId, p.DocOwnerId, nil)
	return err
}

func (s *PgxStore) UpdateImportJobProgress(ctx context.Context, jobId string, step string, progress int) error {
	if s.pool == nil {
		return errStorePoolNil
	}
	return jobs.UpdateImportJobProgress(ctx, s.pool, jobId, step, progress)
}

func (s *PgxStore) BatchEnqueueTranscription(ctx context.Context, repoId string, requestedBy string, options any) (int64, error) {
	if s.pool == nil {
		return 0, errStorePoolNil
	}
	optsJSON, err := json.Marshal(options)
	if err != nil || len(optsJSON) == 0 {
		optsJSON = []byte("{}")
	}
	if requestedBy == "" {
		requestedBy = "system"
	}
	return db.New(s.pool).TranscriptionBatchEnqueueJobs(ctx, db.TranscriptionBatchEnqueueJobsParams{
		RepositoryID: repoId,
		RequestedBy:  requestedBy,
		Options:      optsJSON,
	})
}
