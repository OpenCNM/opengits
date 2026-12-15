package ingest

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/platform/db"
)

func (s *PgxStore) StoreOutlineDraft(ctx context.Context, repositoryId string, draft OutlineDraft, isActive bool) (string, error) {
	var outlineId string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var ierr error
		outlineId, ierr = StoreOutlineDraftTx(ctx, tx, repositoryId, draft, isActive)
		return ierr
	})
	if err != nil {
		return "", err
	}
	return outlineId, nil
}

func StoreOutlineDraftTx(ctx context.Context, q TxExec, repositoryId string, draft OutlineDraft, isActive bool) (string, error) {
	maxVersion, err := db.New(q).GetMaxTutorialOutlineVersion(ctx, repositoryId)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	version := int(maxVersion) + 1

	outlineId, err := db.New(q).InsertTutorialOutline(ctx, db.InsertTutorialOutlineParams{
		RepositoryId: repositoryId,
		Version:      int32(version),
		IsActive:     isActive,
	})
	if err != nil {
		return "", err
	}

	if isActive {
		if err := db.New(q).DeactivateOtherOutlines(ctx, db.DeactivateOtherOutlinesParams{
			RepositoryId: repositoryId,
			ID:           outlineId,
		}); err != nil {
			return "", err
		}
	}

	partTitleToId := map[string]string{}
	for _, part := range draft.Parts {
		partId, err := db.New(q).InsertOutlinePart(ctx, db.InsertOutlinePartParams{
			OutlineId:     outlineId,
			Title:         part.Title,
			Summary:       toNonEmptyPgText(part.Summary),
			TeachingOrder: int32(part.TeachingOrder),
		})
		if err != nil {
			return "", err
		}
		partTitleToId[part.Title] = partId
	}

	rows, err := db.New(q).GetDocumentIdsAndOwner(ctx, repositoryId)
	if err != nil {
		return "", err
	}
	pathToDocId := map[string]string{}
	for _, r := range rows {
		if _, exists := pathToDocId[r.Path]; !exists || !r.OwnerUserId.Valid {
			pathToDocId[r.Path] = r.ID
		}
	}

	for _, chapter := range draft.Chapters {
		var partId pgtype.Text
		if chapter.PartTitle != "" {
			if pid, ok := partTitleToId[chapter.PartTitle]; ok {
				partId = pgtype.Text{String: pid, Valid: true}
			}
		}
		chapterId, err := db.New(q).InsertOutlineChapter(ctx, db.InsertOutlineChapterParams{
			OutlineId:     outlineId,
			PartId:        partId,
			Title:         chapter.Title,
			Summary:       toNonEmptyPgText(chapter.Summary),
			ChapterType:   chapter.ChapterType,
			TeachingOrder: int32(chapter.TeachingOrder),
		})
		if err != nil {
			return "", err
		}
		for idx, node := range chapter.Nodes {
			var docId pgtype.Text
			if id, ok := pathToDocId[node.SourcePath]; ok {
				docId = pgtype.Text{String: id, Valid: true}
			}
			nodeType := node.NodeType
			if nodeType == "" {
				nodeType = "doc"
			}
			if err := db.New(q).InsertOutlineNode(ctx, db.InsertOutlineNodeParams{
				ChapterId:     chapterId,
				DocumentId:    docId,
				Title:         node.Title,
				NodeType:      nodeType,
				TeachingOrder: int32(idx),
			}); err != nil {
				return "", err
			}
		}
	}
	return outlineId, nil
}

func (s *PgxStore) ActivateOutline(ctx context.Context, repositoryId, outlineId string) error {
	if s.pool == nil {
		return fmt.Errorf("database pool is not initialized")
	}
	if repositoryId == "" || outlineId == "" {
		return errors.New("repositoryId and outlineId are required")
	}

	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		if err := q.DeactivateOtherOutlines(ctx, db.DeactivateOtherOutlinesParams{
			RepositoryId: repositoryId,
			ID:           outlineId,
		}); err != nil {
			return fmt.Errorf("failed to deactivate other outlines: %w", err)
		}

		rowsAffected, err := q.ActivateOutline(ctx, outlineId)
		if err != nil {
			return fmt.Errorf("failed to activate outline: %w", err)
		}
		if rowsAffected == 0 {
			return errors.New("outline not found")
		}
		return nil
	})
}

func (s *PgxStore) DeactivateAllOutlines(ctx context.Context, repositoryId string) error {
	if s.pool == nil {
		return fmt.Errorf("database pool is not initialized")
	}
	if repositoryId == "" {
		return errors.New("repositoryId is required")
	}

	return db.New(s.pool).DeactivateAllOutlines(ctx, repositoryId)
}
