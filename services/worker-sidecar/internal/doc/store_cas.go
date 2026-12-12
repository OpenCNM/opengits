package doc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/opengits/worker-sidecar/internal/chunker"
	"github.com/opengits/worker-sidecar/internal/platform/contracts"
	db "github.com/opengits/worker-sidecar/internal/platform/db"
)

type UpsertContentInput struct {
	ContentHash        string  `json:"contentHash"`
	RequestFingerprint *string `json:"requestFingerprint,omitempty"`
	Content            string  `json:"content"`
	Lang               string  `json:"lang"`
	GenerationModel    *string `json:"generationModel,omitempty"`
}

type OrphanContentGCInput struct {
	GraceDays int  `json:"graceDays"`
	DryRun    bool `json:"dryRun"`
	MaxPerRun int  `json:"maxPerRun"`
}

type OrphanContentGCResult struct {
	Scanned int  `json:"scanned"`
	Removed int  `json:"removed"`
	DryRun  bool `json:"dryRun"`
}

type StoreChunksInput struct {
	DocumentID    string                  `json:"documentId,omitempty"`
	ContentID     string                  `json:"contentId,omitempty"`
	DocPath       string                  `json:"docPath,omitempty"`
	BlueprintRole string                  `json:"blueprintRole,omitempty"`
	SemVerLabel   string                  `json:"semVerLabel,omitempty"`
	Chunks        []chunker.MarkdownChunk `json:"chunks"`
}

func (s *PgxStore) UpsertContent(ctx context.Context, input UpsertContentInput) (string, error) {
	if s == nil || s.pool == nil {
		return "", errors.New("db pool not configured")
	}
	if strings.TrimSpace(input.ContentHash) == "" {
		return "", errors.New("contentHash is required")
	}

	querier := db.New(s.pool)
	row, err := querier.FindContentHash(ctx, input.ContentHash)
	if err == nil {
		if !row.RequestFingerprint.Valid && input.RequestFingerprint != nil && *input.RequestFingerprint != "" {
			_ = querier.SetContentFingerprint(ctx, db.SetContentFingerprintParams{
				RequestFingerprint: pgtype.Text{String: *input.RequestFingerprint, Valid: true},
				ID:                 row.ID,
			})
		}
		return row.ID, nil
	}

	argFp := pgtype.Text{}
	if input.RequestFingerprint != nil && *input.RequestFingerprint != "" {
		argFp = pgtype.Text{String: *input.RequestFingerprint, Valid: true}
	}
	argModel := pgtype.Text{}
	if input.GenerationModel != nil && *input.GenerationModel != "" {
		argModel = pgtype.Text{String: *input.GenerationModel, Valid: true}
	}

	affected, err := querier.InsertContentHash(ctx, db.InsertContentHashParams{
		ContentHash:        input.ContentHash,
		RequestFingerprint: argFp,
		Content:            input.Content,
		Lang:               input.Lang,
		GenerationModel:    argModel,
	})
	if err != nil {
		return "", err
	}
	if affected > 0 {
		row, err := querier.FindContentHash(ctx, input.ContentHash)
		return row.ID, err
	}

	// Re-query winner on concurrent identical contentHash conflict.
	if row, err := querier.FindContentHash(ctx, input.ContentHash); err == nil && row.ID != "" {
		return row.ID, nil
	}

	// Drop colliding requestFingerprint and retry so distinct content with same fingerprint still persists.
	if input.RequestFingerprint != nil && *input.RequestFingerprint != "" {
		if _, err := querier.InsertContentHashFallback(ctx, db.InsertContentHashFallbackParams{
			ContentHash:     input.ContentHash,
			Content:         input.Content,
			Lang:            input.Lang,
			GenerationModel: argModel,
		}); err == nil {
			if row, err := querier.FindContentHash(ctx, input.ContentHash); err == nil && row.ID != "" {
				return row.ID, nil
			}
		}
	}

	return "", errors.New("content layer conflict unresolved")
}

func (s *PgxStore) OrphanContentGC(ctx context.Context, input OrphanContentGCInput) (OrphanContentGCResult, error) {
	result := OrphanContentGCResult{DryRun: input.DryRun}
	if s == nil || s.pool == nil {
		return result, errors.New("db pool not configured")
	}

	graceDays := input.GraceDays
	if graceDays <= 0 {
		graceDays = 7
	}
	maxPerRun := input.MaxPerRun
	if maxPerRun <= 0 {
		maxPerRun = 50000
	}
	batchSize := 2000

	cutoff := time.Now().Add(-time.Duration(graceDays) * 24 * time.Hour)
	querier := db.New(s.pool)

	if input.DryRun {
		dryLimit := batchSize
		if maxPerRun < dryLimit {
			dryLimit = maxPerRun
		}
		orphanIDs, err := querier.FindOrphanContent(ctx, db.FindOrphanContentParams{
			UpdatedAt: pgtype.Timestamp{Time: cutoff, Valid: true},
			Limit:     int32(dryLimit),
		})
		if err != nil {
			return result, fmt.Errorf("scan orphan content: %w", err)
		}
		result.Scanned = len(orphanIDs)
		result.Removed = len(orphanIDs)
		return result, nil
	}

	for result.Removed < maxPerRun {
		remaining := maxPerRun - result.Removed
		limit := batchSize
		if remaining < limit {
			limit = remaining
		}

		affected, err := querier.DeleteOrphanContentBatch(ctx, db.DeleteOrphanContentBatchParams{
			UpdatedAt: pgtype.Timestamp{Time: cutoff, Valid: true},
			Limit:     int32(limit),
		})
		if err != nil {
			return result, fmt.Errorf("delete orphan content batch: %w", err)
		}
		deletedCount := int(affected)
		result.Scanned += deletedCount
		result.Removed += deletedCount
		if deletedCount < limit {
			break
		}
	}

	return result, nil
}

type CommitCASProcessedParams struct {
	DocumentID      string
	DonorDocumentID string
	ContentID       string
	Content         string
	GitSha          *string
	Model           string
	GenerationLevel string
	DualWrite       bool
}

// CommitCASProcessedTx atomically attaches CAS chunks (when absent), stamps the Document row,
// and purges legacy documentId chunks within one transaction to uphold single-ownership.
func CommitCASProcessedTx(ctx context.Context, pool *pgxpool.Pool, p CommitCASProcessedParams) (bool, error) {
	if pool == nil {
		return false, errors.New("db pool not configured")
	}
	if p.DocumentID == "" {
		return false, errors.New("documentId is required")
	}

	var gitShaStr string
	if p.GitSha != nil {
		gitShaStr = *p.GitSha
	}

	var stamped bool
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		querier := db.New(tx)
		if p.ContentID != "" {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, contracts.AdvisoryLockPrefixCasChunks+p.ContentID); err != nil {
				return err
			}
			existingCount, err := querier.CountContentChunks(ctx, pgtype.Text{String: p.ContentID, Valid: true})
			if err != nil {
				return err
			}
			if existingCount == 0 && p.DonorDocumentID != "" {
				if _, err := querier.CopyDocumentChunksToContent(ctx, db.CopyDocumentChunksToContentParams{
					ContentId:  pgtype.Text{String: p.ContentID, Valid: true},
					DocumentId: pgtype.Text{String: p.DonorDocumentID, Valid: true},
				}); err != nil {
					return err
				}
			}
			if !p.DualWrite && p.DonorDocumentID != "" && p.DonorDocumentID != p.DocumentID {
				if _, err := tx.Exec(ctx,
					`DELETE FROM "DocumentChunk" dc USING "Document" d WHERE dc."documentId" = d.id AND d.id = $1 AND d."contentId" = $2`,
					p.DonorDocumentID, p.ContentID); err != nil {
					return err
				}
			}
		}

		rows, err := querier.StampDocumentProcessed(ctx, db.StampDocumentProcessedParams{
			DualWrite:       p.DualWrite,
			ContentID:       p.ContentID,
			Content:         p.Content,
			GitSha:          gitShaStr,
			GenerationModel: p.Model,
			GenerationLevel: p.GenerationLevel,
			DocumentID:      p.DocumentID,
		})
		if err != nil {
			return err
		}
		stamped = rows > 0
		if stamped && !p.DualWrite && p.ContentID != "" {
			if _, err := querier.DeleteDocumentChunks(ctx, pgtype.Text{String: p.DocumentID, Valid: true}); err != nil {
				return err
			}
		}
		return nil
	})
	return stamped, err
}

func (s *PgxStore) AttachChunks(ctx context.Context, contentId, documentId string) (int, error) {
	if s == nil || s.pool == nil {
		return 0, errors.New("db pool not configured")
	}
	if contentId == "" || documentId == "" {
		return 0, errors.New("contentId and documentId are required")
	}

	dualWrite := os.Getenv("DOCUMENT_CONTENT_DUAL_WRITE") == "1"
	var count int
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, contracts.AdvisoryLockPrefixCasChunks+contentId); err != nil {
			return err
		}
		querier := db.New(tx)
		existingCount, err := querier.CountContentChunks(ctx, pgtype.Text{String: contentId, Valid: true})
		if err != nil {
			return err
		}
		if existingCount > 0 {
			count = int(existingCount)
		} else {
			affected, err := querier.CopyDocumentChunksToContent(ctx, db.CopyDocumentChunksToContentParams{
				ContentId:  pgtype.Text{String: contentId, Valid: true},
				DocumentId: pgtype.Text{String: documentId, Valid: true},
			})
			if err != nil {
				return err
			}
			count = int(affected)
		}
		if !dualWrite {
			var docContentID pgtype.Text
			if err := tx.QueryRow(ctx, `SELECT "contentId" FROM "Document" WHERE id = $1`, documentId).Scan(&docContentID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if docContentID.Valid && docContentID.String == contentId {
				if _, err := querier.DeleteDocumentChunks(ctx, pgtype.Text{String: documentId, Valid: true}); err != nil {
					return err
				}
			}
		}
		return nil
	})

	return count, err
}

func (s *PgxStore) StoreDocumentChunks(ctx context.Context, input StoreChunksInput) (int, error) {
	if s == nil || s.pool == nil {
		return 0, errors.New("db pool not configured")
	}
	if input.DocumentID == "" && input.ContentID == "" {
		return 0, errors.New("either documentId or contentId is required")
	}

	dualWrite := os.Getenv("DOCUMENT_CONTENT_DUAL_WRITE") == "1"
	var batches []db.InsertDocumentChunkParams

	if len(input.Chunks) > 0 {
		batchSize := 100
		for start := 0; start < len(input.Chunks); start += batchSize {
			end := start + batchSize
			if end > len(input.Chunks) {
				end = len(input.Chunks)
			}
			batch := input.Chunks[start:end]

			for i, c := range batch {
				idx := start + i
				heading := c.Heading
				var hpVal *string
				if c.HeadingPath != nil && *c.HeadingPath != "" {
					hpVal = c.HeadingPath
				}
				contentType := strings.TrimSpace(c.ContentType)
				if contentType == "" {
					contentType = "prose"
				}

				var docIDArg *string
				if input.DocumentID != "" && (input.ContentID == "" || dualWrite) {
					docIDArg = &input.DocumentID
				}
				var cntIDArg *string
				if input.ContentID != "" {
					cntIDArg = &input.ContentID
				}
				var semVerArg *string
				if input.SemVerLabel != "" {
					semVerArg = &input.SemVerLabel
				}

				argDoc := pgtype.Text{}
				if docIDArg != nil {
					argDoc = pgtype.Text{String: *docIDArg, Valid: true}
				}
				argCnt := pgtype.Text{}
				if cntIDArg != nil {
					argCnt = pgtype.Text{String: *cntIDArg, Valid: true}
				}

				argHp := pgtype.Text{}
				if hpVal != nil {
					argHp = pgtype.Text{String: *hpVal, Valid: true}
				}
				argSemVer := pgtype.Text{}
				if semVerArg != nil {
					argSemVer = pgtype.Text{String: *semVerArg, Valid: true}
				}
				batches = append(batches, db.InsertDocumentChunkParams{
					ArgDocumentId:  argDoc,
					ArgContentId:   argCnt,
					ArgHeading:     heading,
					ArgHeadingPath: argHp,
					ArgContentType: contentType,
					ArgContent:     c.Content,
					ArgOrder:       int32(idx),
					ArgSemVerLabel: argSemVer,
				})
			}
		}
	}

	inserted := 0
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		querier := db.New(tx)
		if input.DocumentID != "" {
			_, _ = querier.LockDocumentForUpdate(ctx, input.DocumentID)
			if err := querier.UnlinkTutorialConceptNodeChunks(ctx, pgtype.Text{String: input.DocumentID, Valid: true}); err != nil {
				return err
			}
			if _, err := querier.DeleteDocumentChunks(ctx, pgtype.Text{String: input.DocumentID, Valid: true}); err != nil {
				return err
			}
		}
		if input.ContentID != "" {
			// Serialize chunk replacement per contentId against concurrent AttachChunks/CommitCASProcessedTx.
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, contracts.AdvisoryLockPrefixCasChunks+input.ContentID); err != nil {
				return fmt.Errorf("lock content chunks: %w", err)
			}
			if _, err := querier.DeleteContentChunks(ctx, pgtype.Text{String: input.ContentID, Valid: true}); err != nil {
				return err
			}
		}

		for _, b := range batches {
			affected, err := querier.InsertDocumentChunk(ctx, b)
			if err != nil {
				return fmt.Errorf("insert document chunk: %w", err)
			}
			inserted += int(affected)
		}
		return nil
	})

	return inserted, err
}
