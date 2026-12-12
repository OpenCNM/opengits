package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/platform/contracts"
	"github.com/opengits/worker-sidecar/internal/platform/db"
	"github.com/opengits/worker-sidecar/internal/webdoc"
)

// Shared advisory lock namespace serializing initial web ingest and incremental web sync per repository.
const lockWebSyncRepoSQL = `SELECT pg_advisory_xact_lock(hashtext('` + contracts.AdvisoryLockPrefixWebSyncRepo + `' || $1))`

// CommitWebIngestTx atomically commits the Repository row, Documents, chunks, concept graph, import snapshot, and active TutorialOutline.
func (s *PgxStore) CommitWebIngestTx(ctx context.Context, p CommitWebIngestTxParams) (string, error) {
	if s.pool == nil {
		return "", errStorePoolNil
	}
	var repoID string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		id, err := s.upsertRepositoryRow(ctx, tx, p.Repo)
		if err != nil {
			return fmt.Errorf("upsert repository row: %w", err)
		}
		repoID = id
		if _, err := tx.Exec(ctx, lockWebSyncRepoSQL, repoID); err != nil {
			return fmt.Errorf("acquire web ingest repo lock: %w", err)
		}

		for _, d := range p.Docs {
			args := d.Args
			args.RepositoryId = repoID
			docID, err := s.upsertOwnedDocument(ctx, tx, args)
			if err != nil {
				return fmt.Errorf("upsert web document %s: %w", args.Path, err)
			}
			if s.knowledgeSyncTx != nil {
				if err := s.knowledgeSyncTx(ctx, tx, repoID, docID, args.Path, args.Content, d.Chunks, d.Manifest, d.Summary); err != nil {
					return fmt.Errorf("sync web document knowledge %s: %w", args.Path, err)
				}
			}
		}

		snap := p.Snapshot
		snap.RepositoryId = repoID
		if _, err := s.registerImportSnapshot(ctx, tx, snap); err != nil {
			return fmt.Errorf("register web import snapshot: %w", err)
		}

		if len(p.Draft.Chapters) > 0 {
			if _, err := StoreOutlineDraftTx(ctx, tx, repoID, p.Draft, true); err != nil {
				return fmt.Errorf("store web outline draft: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return repoID, nil
}

func (s *PgxStore) GetRepositoryForWebSync(ctx context.Context, owner, repo string) (*WebSyncRepoInfo, error) {
	if s.pool == nil {
		return nil, nil
	}
	row, err := db.New(s.pool).GetRepositoryForWebSync(ctx, db.GetRepositoryForWebSyncParams{
		Owner: strings.ToLower(owner),
		Repo:  strings.ToLower(repo),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("query repository for web sync failed: %w", err)
	}

	id := row.ID
	isPublic := row.IsPublic
	branch := row.Branch
	var upstreamEtag *string
	if row.UpstreamEtag.Valid {
		upstreamEtag = &row.UpstreamEtag.String
	}
	profileJSON := row.RepoProfile

	var docOwnerID *string
	existingOwner, docErr := db.New(s.pool).GetDocumentExistingOwner(ctx, id)
	if docErr == nil && existingOwner.Valid && existingOwner.String != "" {
		docOwnerID = &existingOwner.String
	}

	var profile struct {
		SourceType        string            `json:"sourceType"`
		OriginalURL       string            `json:"originalUrl"`
		SiteTitle         string            `json:"siteTitle"`
		SitemapLastModMap map[string]string `json:"sitemapLastModMap"`
		AllowedPrefixes   []string          `json:"allowedPrefixes"`
		ExcludePrefixes   []string          `json:"excludePrefixes"`
	}
	if len(profileJSON) > 0 {
		_ = json.Unmarshal(profileJSON, &profile)
	}
	if profile.SitemapLastModMap == nil {
		profile.SitemapLastModMap = make(map[string]string)
	}

	return &WebSyncRepoInfo{
		ID:                id,
		IsPublic:          isPublic,
		Branch:            branch,
		UpstreamEtag:      upstreamEtag,
		OriginalURL:       profile.OriginalURL,
		SiteTitle:         profile.SiteTitle,
		SourceType:        profile.SourceType,
		SitemapLastModMap: profile.SitemapLastModMap,
		DocOwnerID:        docOwnerID,
		AllowedPrefixes:   profile.AllowedPrefixes,
		ExcludePrefixes:   profile.ExcludePrefixes,
	}, nil
}

func (s *PgxStore) TouchWebSyncNoChanges(ctx context.Context, repoID, etag string, lastModMap map[string]string) error {
	if s.pool == nil {
		return nil
	}
	var patchJSON []byte
	if len(lastModMap) > 0 {
		patchJSON, _ = json.Marshal(map[string]any{"sitemapLastModMap": lastModMap})
	}
	var err error
	if len(patchJSON) > 0 {
		q := db.New(s.pool)
		err = q.UpdateRepositorySyncStatusWithProfile(ctx, db.UpdateRepositorySyncStatusWithProfileParams{
			ID:           repoID,
			UpstreamEtag: etag,
			ProfilePatch: patchJSON,
		})
	} else {
		q := db.New(s.pool)
		err = q.UpdateRepositorySyncStatus(ctx, db.UpdateRepositorySyncStatusParams{
			ID:           repoID,
			UpstreamEtag: etag,
		})
	}
	return err
}

func syncWebSyncOutlineTx(ctx context.Context, tx pgx.Tx, repositoryID string, docOwnerID *string, savedDocs []WebSyncSavedDoc, docTitlesByID map[string]string, removedPaths []string) error {
	if len(removedPaths) > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM "OutlineNode" n
			USING "Document" d, "OutlineChapter" oc, "TutorialOutline" o
			WHERE n."documentId" = d."id"
			  AND n."chapterId" = oc."id"
			  AND oc."outlineId" = o."id"
			  AND o."repositoryId" = $1
			  AND d."repositoryId" = $1
			  AND (
			    ($3::text IS NULL AND d."ownerUserId" IS NULL)
			    OR ($3::text IS NOT NULL AND d."ownerUserId" = $3::text)
			  )
			  AND d."path" = ANY($2::text[])
		`, repositoryID, removedPaths, toPgText(docOwnerID)); err != nil {
			return fmt.Errorf("prune removed outline nodes: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			DELETE FROM "OutlineChapter" oc
			USING "TutorialOutline" o
			WHERE oc."outlineId" = o."id"
			  AND o."repositoryId" = $1
			  AND NOT EXISTS (SELECT 1 FROM "OutlineNode" n WHERE n."chapterId" = oc."id")
		`, repositoryID); err != nil {
			return fmt.Errorf("prune empty outline chapters: %w", err)
		}
	}

	q := db.New(tx)
	activeOutline, err := q.GetActiveOutlineByRepoID(ctx, repositoryID)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("query active outline: %w", err)
		}
		if len(savedDocs) == 0 {
			return nil
		}
		chapters := make([]StoredOutlineChapter, 0, len(savedDocs))
		for i, sd := range savedDocs {
			title := strings.TrimSpace(docTitlesByID[sd.ID])
			if title == "" {
				title = docFallbackTitle(sd.Path)
			}
			chapters = append(chapters, StoredOutlineChapter{
				Title:         title,
				ChapterType:   "doc",
				TeachingOrder: i + 1,
				Nodes: []OutlineNode{{
					Title:      title,
					NodeType:   "doc",
					SourcePath: sd.Path,
				}},
			})
		}
		_, derr := StoreOutlineDraftTx(ctx, tx, repositoryID, OutlineDraft{Chapters: chapters}, true)
		return derr
	}

	if len(savedDocs) == 0 {
		return nil
	}

	var maxOrder int32
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX("teachingOrder"), 0)::int4 FROM "OutlineChapter" WHERE "outlineId" = $1`, activeOutline.ID).Scan(&maxOrder); err != nil {
		return fmt.Errorf("query max outline chapter order: %w", err)
	}

	for _, sd := range savedDocs {
		title := strings.TrimSpace(docTitlesByID[sd.ID])
		if title == "" {
			title = docFallbackTitle(sd.Path)
		}
		tag, err := tx.Exec(ctx, `
			UPDATE "OutlineNode" n
			SET "title" = $1
			FROM "OutlineChapter" oc
			WHERE n."chapterId" = oc."id"
			  AND oc."outlineId" = $2
			  AND n."documentId" = $3
		`, title, activeOutline.ID, sd.ID)
		if err != nil {
			return fmt.Errorf("update outline node title %s: %w", sd.Path, err)
		}
		if tag.RowsAffected() > 0 {
			continue
		}
		maxOrder++
		chapID, err := q.InsertOutlineChapter(ctx, db.InsertOutlineChapterParams{
			OutlineId:     activeOutline.ID,
			Title:         title,
			ChapterType:   "doc",
			TeachingOrder: maxOrder,
		})
		if err != nil {
			return fmt.Errorf("insert synced outline chapter %s: %w", sd.Path, err)
		}
		if err := q.InsertOutlineNode(ctx, db.InsertOutlineNodeParams{
			ChapterId:     chapID,
			DocumentId:    pgtype.Text{String: sd.ID, Valid: true},
			Title:         title,
			NodeType:      "doc",
			TeachingOrder: 0,
		}); err != nil {
			return fmt.Errorf("insert synced outline node %s: %w", sd.Path, err)
		}
	}
	return nil
}

func (s *PgxStore) ExecuteWebSyncTx(ctx context.Context, p WebSyncTxParams) ([]WebSyncSavedDoc, error) {
	if s.pool == nil {
		return nil, nil
	}
	prepared := p.PreparedDocs
	if len(prepared) == 0 && len(p.UpdatedDocs) > 0 {
		prepared = make([]WebSyncDocPrepared, len(p.UpdatedDocs))
		for i, d := range p.UpdatedDocs {
			cleaned := sanitizeWebDocMarkdown(d.Path, d.Markdown)
			docCopy := d
			docCopy.Markdown = cleaned
			chunks, manifest, summary := webdoc.PrepareWebDocKnowledge(d.Path, cleaned)
			prepared[i] = WebSyncDocPrepared{
				Doc:      docCopy,
				Chunks:   chunks,
				Manifest: manifest,
				Summary:  summary,
			}
		}
	}

	var savedDocs []WebSyncSavedDoc
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, lockWebSyncRepoSQL, p.RepositoryID); err != nil {
			return fmt.Errorf("acquire web sync repo lock: %w", err)
		}
		docTitlesByID := make(map[string]string, len(prepared))
		for _, item := range prepared {
			doc := item.Doc
			cleaned := sanitizeWebDocMarkdown(doc.Path, doc.Markdown)
			docID, err := s.upsertOwnedDocument(ctx, tx, UpsertOwnedDocumentArgs{
				RepositoryId: p.RepositoryID,
				Path:         doc.Path,
				OwnerUserId:  p.DocOwnerID,
				Title:        doc.Title,
				Content:      cleaned,
				Status:       "PROCESSED",
				HasUpdate:    true,
				UpdateTitle:  doc.Title,
			})
			if err != nil {
				return fmt.Errorf("upsert owned document failed for %s: %w", doc.Path, err)
			}
			chunksHandled := false
			if s.knowledgeSyncTx != nil {
				if err := s.knowledgeSyncTx(ctx, tx, p.RepositoryID, docID, doc.Path, cleaned, item.Chunks, item.Manifest, item.Summary); err != nil {
					return fmt.Errorf("sync knowledge failed for %s: %w", doc.Path, err)
				}
				chunksHandled = true
			}
			docTitlesByID[docID] = doc.Title
			savedDocs = append(savedDocs, WebSyncSavedDoc{
				ID:                docID,
				Path:              doc.Path,
				Content:           cleaned,
				ChunksHandledInTx: chunksHandled,
			})
		}

		// Delete OutlineNodes referencing removed documents BEFORE deleting Documents (schema FK is OnDelete: SetNull)
		// and sync active TutorialOutline in the same transaction.
		if err := syncWebSyncOutlineTx(ctx, tx, p.RepositoryID, p.DocOwnerID, savedDocs, docTitlesByID, p.RemovedPaths); err != nil {
			return err
		}

		if len(p.RemovedPaths) > 0 {
			err := db.New(tx).DeleteDocumentsByPaths(ctx, db.DeleteDocumentsByPathsParams{
				RepositoryId: p.RepositoryID,
				OwnerUserId:  toPgText(p.DocOwnerID),
				Paths:        p.RemovedPaths,
			})
			if err != nil {
				return fmt.Errorf("delete removed documents failed: %w", err)
			}
		}

		profilePatch := map[string]any{
			"lastSyncedAt": time.Now().UTC().Format(time.RFC3339),
		}
		if p.SitemapLastModMap != nil {
			profilePatch["sitemapLastModMap"] = p.SitemapLastModMap
		}
		patchJSON, _ := json.Marshal(profilePatch)

		q := db.New(tx)
		err := q.UpdateRepositorySyncStatusWithProfile(ctx, db.UpdateRepositorySyncStatusWithProfileParams{
			ID:           p.RepositoryID,
			UpstreamEtag: p.ETag,
			ProfilePatch: patchJSON,
		})
		if err != nil {
			return fmt.Errorf("update repository row failed: %w", err)
		}

		if p.UserID != "" && p.AggregateSha != "" {
			_, err = s.registerImportSnapshot(ctx, tx, RegisterSnapshotParams{
				UserId:       p.UserID,
				RepositoryId: p.RepositoryID,
				Owner:        strings.ToLower(p.Owner),
				Repo:         strings.ToLower(p.Repo),
				Branch:       p.Branch,
				Sha:          p.AggregateSha,
				DocOwnerId:   p.DocOwnerID,
				SkipReset:    true,
			})
			if err != nil {
				return fmt.Errorf("register import snapshot failed: %w", err)
			}
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	return savedDocs, nil
}
