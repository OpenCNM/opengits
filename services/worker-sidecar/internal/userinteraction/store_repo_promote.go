package userinteraction

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/market"
	"github.com/opengits/worker-sidecar/internal/platform/db"
)

func (s *PgxStore) UnpublishRepo(ctx context.Context, input RepoUnpublishInput) (*RepoUnpublishResult, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("database pool is not initialized")
	}
	repoID := strings.TrimSpace(input.ID)
	if repoID == "" {
		return nil, errors.New("id is required")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to begin unpublish transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	txQueries := s.getQueries().WithTx(tx)

	repoState, err := txQueries.GetRepoUnpublishState(ctx, repoID)
	if err != nil {
		return nil, ErrRepositoryNotFound
	}
	if _, err := ValidateRepoTransition(RepoEventUnpublish, RepoLifecycleSnapshot{
		IsPublic: repoState.IsPublic,
	}); err != nil {
		return nil, err
	}

	if _, err := txQueries.SetRepoUnpublish(ctx, repoID); err != nil {
		return nil, fmt.Errorf("failed to set repository unpublish state: %w", err)
	}

	cancelledCount, err := txQueries.CancelPendingCreditGrantsByRepo(ctx, repoID)
	if err != nil {
		return nil, fmt.Errorf("failed to cancel pending credits: %w", err)
	}

	detachedCount, err := txQueries.DetachSavedReposByRepo(ctx, repoID)
	if err != nil {
		return nil, fmt.Errorf("failed to detach reader saved repos: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("failed to commit unpublish transaction: %w", err)
	}

	return &RepoUnpublishResult{
		OK:                          true,
		IsPublic:                    false,
		CancelledPendingGrantsCount: cancelledCount,
		DetachedSavedReposCount:     detachedCount,
	}, nil
}

func validateTargetPromotionEligibility(targetRepo db.GetRepoForPromotionRow) error {
	_, err := ValidateRepoTransition(RepoEventPromoteDefault, RepoLifecycleSnapshot{
		Edition:      targetRepo.Edition,
		IsPublic:     targetRepo.IsPublic,
		ReviewStatus: targetRepo.ReviewStatus,
		ReviewLlm:    targetRepo.ReviewLlm,
		RepoProfile:  targetRepo.RepoProfile,
	})
	return err
}

type promotionMigrationStep struct {
	label string
	run   func() (int64, error)
}

func (s *PgxStore) PromoteEditionRepo(ctx context.Context, input RepoPromoteEditionInput) (*RepoPromoteEditionResult, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("database pool is not initialized")
	}
	targetID := strings.TrimSpace(input.ID)
	if targetID == "" {
		return nil, errors.New("id is required")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to begin promote edition transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	txQueries := s.getQueries().WithTx(tx)

	targetRepo, err := txQueries.GetRepoForPromotion(ctx, targetID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrRepositoryNotFound
		}
		return nil, fmt.Errorf("failed to load target repository: %w", err)
	}
	if err := validateTargetPromotionEligibility(targetRepo); err != nil {
		return nil, err
	}

	// Deduplicate and share target docs first so ChapterUpdateJob/ChapterVersion reparenting can match target shared Document ids.
	if _, err := txQueries.DeleteDuplicatePrivateDocsForPromotion(ctx, targetRepo.ID); err != nil {
		return nil, fmt.Errorf("failed to clean duplicate documents for promotion: %w", err)
	}
	if _, err := txQueries.TransferRepoDocsToSharedForPromotion(ctx, targetRepo.ID); err != nil {
		return nil, fmt.Errorf("failed to transfer documents to shared: %w", err)
	}

	var oldDefaultRepoID string
	var migratedSaves int64

	defaultRepo, err := txQueries.GetDefaultRepoForPromotion(ctx, db.GetDefaultRepoForPromotionParams{
		Owner:  targetRepo.Owner,
		Repo:   targetRepo.Repo,
		Branch: targetRepo.Branch,
		ID:     targetRepo.ID,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("failed to check existing default repository: %w", err)
	}
	if err == nil && defaultRepo.ID != "" {
		oldDefaultRepoID = defaultRepo.ID

		// Ordered FK reparenting table synced with config/repo-relations.json before DeleteRepoById.
		steps := []promotionMigrationStep{
			{
				label: "saved repositories",
				run: func() (int64, error) {
					n, err := txQueries.MigrateSavedReposForPromotion(ctx, db.MigrateSavedReposForPromotionParams{
						RepositoryId: targetRepo.ID, RepositoryId_2: oldDefaultRepoID,
					})
					migratedSaves = n
					return n, err
				},
			},
			{
				label: "helpful votes",
				run: func() (int64, error) {
					return txQueries.MigrateHelpfulVotesForPromotion(ctx, db.MigrateHelpfulVotesForPromotionParams{
						RepositoryId: targetRepo.ID, RepositoryId_2: oldDefaultRepoID,
					})
				},
			},
			{
				label: "import records",
				run: func() (int64, error) {
					return txQueries.MigrateImportRecordsForPromotion(ctx, db.MigrateImportRecordsForPromotionParams{
						RepositoryId: targetRepo.ID, RepositoryId_2: oldDefaultRepoID,
					})
				},
			},
			{
				label: "reading progress",
				run: func() (int64, error) {
					return txQueries.MigrateReadingProgressForPromotion(ctx, db.MigrateReadingProgressForPromotionParams{
						RepositoryId: targetRepo.ID, RepositoryId_2: oldDefaultRepoID,
					})
				},
			},
			{
				label: "pending credit grants",
				run: func() (int64, error) {
					return txQueries.MigratePendingCreditGrantsForPromotion(ctx, db.MigratePendingCreditGrantsForPromotionParams{
						RepositoryId: targetRepo.ID, RepositoryId_2: oldDefaultRepoID,
					})
				},
			},
			{
				label: "conversations",
				run: func() (int64, error) {
					return txQueries.MigrateConversationsForPromotion(ctx, db.MigrateConversationsForPromotionParams{
						RepositoryId: targetRepo.ID, RepositoryId_2: oldDefaultRepoID,
					})
				},
			},
			{
				label: "content reports",
				run: func() (int64, error) {
					return txQueries.MigrateContentReportsForPromotion(ctx, db.MigrateContentReportsForPromotionParams{
						RepositoryId: targetRepo.ID, RepositoryId_2: oldDefaultRepoID,
					})
				},
			},
			{
				label: "chapter update jobs",
				run: func() (int64, error) {
					return market.MigrateChapterUpdateJobsForPromotionTx(ctx, tx, targetRepo.ID, oldDefaultRepoID)
				},
			},
			{
				label: "chapter versions",
				run: func() (int64, error) {
					return txQueries.MigrateChapterVersionsForPromotion(ctx, db.MigrateChapterVersionsForPromotionParams{
						RepositoryId: targetRepo.ID, RepositoryId_2: oldDefaultRepoID,
					})
				},
			},
			{
				label: "favorite repositories",
				run: func() (int64, error) {
					return txQueries.MigrateFavoriteReposForPromotion(ctx, db.MigrateFavoriteReposForPromotionParams{
						RepositoryId: targetRepo.ID, RepositoryId_2: oldDefaultRepoID,
					})
				},
			},
			{
				label: "bundle repositories",
				run: func() (int64, error) {
					return txQueries.MigrateBundleRepositoriesForPromotion(ctx, db.MigrateBundleRepositoriesForPromotionParams{
						B: targetRepo.ID, B_2: oldDefaultRepoID,
					})
				},
			},
			{
				label: "credit grant ledgers",
				run: func() (int64, error) {
					return txQueries.MigrateCreditGrantLedgersForPromotion(ctx, db.MigrateCreditGrantLedgersForPromotionParams{
						RepositoryId:   pgtype.Text{String: targetRepo.ID, Valid: true},
						RepositoryId_2: pgtype.Text{String: oldDefaultRepoID, Valid: true},
					})
				},
			},
			{
				label: "official queue requests",
				run: func() (int64, error) {
					return txQueries.MigrateOfficialQueueRequestsForPromotion(ctx, db.MigrateOfficialQueueRequestsForPromotionParams{
						TargetRepositoryId:   pgtype.Text{String: targetRepo.ID, Valid: true},
						TargetRepositoryId_2: pgtype.Text{String: oldDefaultRepoID, Valid: true},
					})
				},
			},
			{
				label: "translation roots",
				run: func() (int64, error) {
					return txQueries.ReparentTranslationRootsForPromotion(ctx, db.ReparentTranslationRootsForPromotionParams{
						ID:                targetRepo.ID,
						TranslationRootId: pgtype.Text{String: oldDefaultRepoID, Valid: true},
					})
				},
			},
		}

		for _, step := range steps {
			if _, err := step.run(); err != nil {
				return nil, fmt.Errorf("failed to migrate %s: %w", step.label, err)
			}
		}

		if _, err := txQueries.DeleteRepoById(ctx, oldDefaultRepoID); err != nil {
			return nil, fmt.Errorf("failed to delete old default repository: %w", err)
		}
	}

	if _, err := txQueries.PromoteRepoToDefault(ctx, targetRepo.ID); err != nil {
		return nil, fmt.Errorf("failed to promote repository to default: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("failed to commit promote edition transaction: %w", err)
	}

	return &RepoPromoteEditionResult{
		OK:               true,
		PromotedRepoID:   targetRepo.ID,
		OldDefaultRepoID: oldDefaultRepoID,
		MigratedSaves:    migratedSaves,
	}, nil
}
