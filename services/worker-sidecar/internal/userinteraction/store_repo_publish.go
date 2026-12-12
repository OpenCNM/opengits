package userinteraction

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/platform/db"
)

func verifyPublishContentUnderLock(ctx context.Context, tx pgx.Tx, repoID, publisherUserID string, requireReady bool, expectedDigest *string) error {
	if !requireReady && expectedDigest == nil {
		return nil
	}
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ON (d."path")
			d."path",
			d."status",
			COALESCE(dc."content", d."content", '') AS "content"
		FROM "Document" d
		LEFT JOIN "DocumentContent" dc ON dc."id" = d."contentId"
		WHERE d."repositoryId" = $1
		  AND (d."ownerUserId" IS NULL OR d."ownerUserId" = $2)
		ORDER BY d."path" ASC, (d."ownerUserId" IS NULL) DESC
	`, repoID, publisherUserID)
	if err != nil {
		return fmt.Errorf("failed to verify publication content: %w", err)
	}
	defer rows.Close()

	type docEntry struct {
		path    string
		status  string
		content string
	}
	var entries []docEntry
	for rows.Next() {
		var path, status, content string
		if err := rows.Scan(&path, &status, &content); err != nil {
			return fmt.Errorf("failed to scan publication document: %w", err)
		}
		trimmed := strings.TrimSpace(content)
		if requireReady && (status != "PROCESSED" || trimmed == "" || trimmed == "Content not found.") {
			return ErrPublishContentChanged
		}
		entries = append(entries, docEntry{path: path, status: status, content: content})
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("failed reading publication documents: %w", err)
	}
	if requireReady && len(entries) == 0 {
		return ErrPublishContentChanged
	}
	if expectedDigest != nil && *expectedDigest != "" {
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].path < entries[j].path
		})
		outer := sha256.New()
		for _, item := range entries {
			entry := sha256.New()
			entry.Write([]byte(item.path))
			entry.Write([]byte{0})
			entry.Write([]byte(item.status))
			entry.Write([]byte{0})
			entry.Write([]byte(item.content))
			outer.Write(entry.Sum(nil))
		}
		actual := hex.EncodeToString(outer.Sum(nil))
		if actual != *expectedDigest {
			return ErrPublishContentChanged
		}
	}
	return nil
}

func (s *PgxStore) PublishRepo(ctx context.Context, input RepoPublishInput) (*RepoPublishResult, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("database pool is not initialized")
	}
	repoID := strings.TrimSpace(input.ID)
	publisherUserID := strings.TrimSpace(input.PublisherUserID)
	if repoID == "" || publisherUserID == "" {
		return nil, errors.New("id and publisherUserId are required")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to begin publish transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	txQueries := s.getQueries().WithTx(tx)
	current, err := txQueries.GetRepoForPublishLock(ctx, repoID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrRepositoryNotFound
		}
		return nil, fmt.Errorf("failed to lock repository for publish: %w", err)
	}

	if input.AllowAlreadyApproved && current.ReviewStatus == "APPROVED" {
		return &RepoPublishResult{
			OK:              true,
			AlreadyApproved: true,
			IsPublic:        current.IsPublic,
			ReviewStatus:    current.ReviewStatus,
		}, nil
	}
	if len(input.ExpectedReviewStatuses) > 0 && !slices.Contains(input.ExpectedReviewStatuses, current.ReviewStatus) {
		return nil, ErrRepoStateConflict
	}

	if err := verifyPublishContentUnderLock(ctx, tx, repoID, publisherUserID, input.RequireReadyDocs, input.ExpectedCanonicalDigest); err != nil {
		return nil, err
	}

	sharedPaths, err := txQueries.GetSharedDocumentPaths(ctx, repoID)
	if err != nil {
		return nil, fmt.Errorf("failed to query shared document paths: %w", err)
	}
	var deletedDocs int64
	if len(sharedPaths) > 0 {
		deletedDocs, err = txQueries.DeleteUserDocumentsByPaths(ctx, db.DeleteUserDocumentsByPathsParams{
			RepositoryId: repoID,
			OwnerUserId:  pgtype.Text{String: publisherUserID, Valid: true},
			Paths:        sharedPaths,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to deduplicate private documents: %w", err)
		}
	}
	transferredDocs, err := txQueries.TransferUserDocumentsToShared(ctx, db.TransferUserDocumentsToSharedParams{
		RepositoryId: repoID,
		OwnerUserId:  pgtype.Text{String: publisherUserID, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to share publication documents: %w", err)
	}

	isPublic := true
	if input.IsPublic != nil {
		isPublic = *input.IsPublic
	}
	reviewStatus := "APPROVED"
	if input.ReviewStatus != nil {
		reviewStatus = *input.ReviewStatus
	}

	patchQuery, patchArgs := buildRepoPatchQuery(repoID, RepoPatchInput{
		ID:                   repoID,
		IsPublic:             &isPublic,
		ReviewStatus:         &reviewStatus,
		ReviewAutoApproved:   input.ReviewAutoApproved,
		ClearRejectionReason: input.ClearRejectionReason,
		TouchReviewedAt:      input.TouchReviewedAt,
		TouchPublishedAt:     input.TouchPublishedAt,
		RelayEnabled:         input.RelayEnabled,
		ReviewPipeline:       input.ReviewPipeline,
		ReviewLlm:            input.ReviewLlm,
		ClearReviewLlm:       input.ClearReviewLlm,
		SourceClusterKey:     input.SourceClusterKey,
		RepoProfile:          input.RepoProfile,
		SetRepoLicense:       input.SetRepoLicense,
		RepoLicense:          input.RepoLicense,
	})
	tag, err := tx.Exec(ctx, patchQuery, patchArgs...)
	if err != nil {
		return nil, fmt.Errorf("failed to update repository publish state: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrRepositoryNotFound
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("failed to commit publish transaction: %w", err)
	}

	return &RepoPublishResult{
		OK:              true,
		DeletedDocs:     deletedDocs,
		TransferredDocs: transferredDocs,
		IsPublic:        isPublic,
		ReviewStatus:    reviewStatus,
	}, nil
}
