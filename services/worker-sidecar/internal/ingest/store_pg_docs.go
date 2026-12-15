package ingest

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/mdpat"
	"github.com/opengits/worker-sidecar/internal/platform/contracts"
	"github.com/opengits/worker-sidecar/internal/platform/db"
	"github.com/opengits/worker-sidecar/internal/platform/metrics"
)

// Serialize public canonical doc inserts (ownerUserId IS NULL) via advisory xact lock because Postgres NULLs are distinct.
const lockCanonicalDocSQL = `SELECT pg_advisory_xact_lock(hashtext('` + contracts.AdvisoryLockPrefixCanonicalDoc + `' || $1 || ':' || $2))`

const upsertContentLayerSQL = `
	INSERT INTO "DocumentContent" (id, "contentHash", content, lang, "createdAt", "updatedAt")
	VALUES (gen_random_uuid()::text, $1, $2, $3, now(), now())
	ON CONFLICT ("contentHash") DO UPDATE SET
		content = COALESCE("DocumentContent".content, EXCLUDED.content),
		"updatedAt" = now()
	RETURNING id`

func (s *PgxStore) upsertContentLayer(ctx context.Context, q TxExec, contentHash, content, lang string) (string, error) {
	var id string
	err := q.QueryRow(ctx, upsertContentLayerSQL, contentHash, content, mdpat.NormalizeContentLang(lang)).Scan(&id)
	return id, err
}

const upsertOwnedDocumentSQL = `
	SELECT id FROM "Document"
	WHERE "repositoryId" = $1 AND path = $2
	  AND (("ownerUserId" IS NULL AND $3::text IS NULL) OR "ownerUserId" = $3)
	LIMIT 1`

func (s *PgxStore) UpsertOwnedDocument(ctx context.Context, a UpsertOwnedDocumentArgs) (string, error) {
	if s.pool == nil {
		return "", errStorePoolNil
	}
	var id string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		id, err = s.upsertOwnedDocument(ctx, tx, a)
		return err
	})
	return id, err
}

func (s *PgxStore) upsertOwnedDocument(ctx context.Context, q TxExec, a UpsertOwnedDocumentArgs) (string, error) {
	id, _, err := s.upsertOwnedDocumentState(ctx, q, a)
	return id, err
}

func (s *PgxStore) upsertOwnedDocumentStatePool(ctx context.Context, a UpsertOwnedDocumentArgs) (string, bool, error) {
	var id string
	var inserted bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		id, inserted, err = s.upsertOwnedDocumentState(ctx, tx, a)
		return err
	})
	return id, inserted, err
}

func (s *PgxStore) upsertOwnedDocumentState(ctx context.Context, q TxExec, a UpsertOwnedDocumentArgs) (string, bool, error) {
	if a.OwnerUserId == nil {
		if _, err := q.Exec(ctx, lockCanonicalDocSQL, a.RepositoryId, a.Path); err != nil {
			return "", false, fmt.Errorf("lock canonical document %s failed: %w", a.Path, err)
		}
	}

	var contentID string
	if a.Content != "" {
		cleanLang := mdpat.NormalizeContentLang(a.Lang)
		contentHash := mdpat.ComputeContentHash(a.Content, cleanLang)
		var err error
		contentID, err = s.upsertContentLayer(ctx, q, contentHash, a.Content, cleanLang)
		if err != nil {
			log.Printf("[ingest-store] upsertContentLayer failed for %s: %v, falling back to direct content", a.Path, err)
			contentID = ""
		}
	}

	var targetContent *string
	if a.Content != "" {
		if s.contentDualWrite || contentID == "" {
			targetContent = &a.Content
		}
	} else if a.Status != "UNPROCESSED" {
		targetContent = &a.Content
	}

	var targetContentID *string
	if contentID != "" {
		targetContentID = &contentID
	}

	var existing string
	err := q.QueryRow(ctx, upsertOwnedDocumentSQL,
		a.RepositoryId, a.Path, a.OwnerUserId).Scan(&existing)
	if err == nil {
		if a.HasUpdate {
			if err := db.New(q).UpdateOwnedDocumentWithContent(ctx, db.UpdateOwnedDocumentWithContentParams{
				Title:     pgtype.Text{String: a.UpdateTitle, Valid: true},
				Content:   toPgText(targetContent),
				ContentId: toPgText(targetContentID),
				Status:    db.DocumentStatus(a.Status),
				ID:        existing,
			}); err != nil {
				return "", false, fmt.Errorf("update owned document %s failed: %w", a.Path, err)
			}
		} else if a.Title != "" {
			// Refresh chapter titles on re-import without overwriting processed content or status.
			if err := db.New(q).UpdateOwnedDocumentTitle(ctx, db.UpdateOwnedDocumentTitleParams{
				Title: pgtype.Text{String: a.Title, Valid: true},
				ID:    existing,
			}); err != nil {
				return "", false, fmt.Errorf("refresh owned document title %s failed: %w", a.Path, err)
			}
		}
		return existing, false, nil
	}

	id, err := db.New(q).InsertOwnedDocument(ctx, db.InsertOwnedDocumentParams{
		RepositoryId: a.RepositoryId,
		Path:         a.Path,
		OwnerUserId:  toPgText(a.OwnerUserId),
		Title:        pgtype.Text{String: a.Title, Valid: true},
		Content:      toPgText(targetContent),
		ContentId:    toPgText(targetContentID),
		Status:       db.DocumentStatus(a.Status),
	})
	return id, err == nil, err
}

const lockCanonicalDocsBatchSQL = `
	SELECT pg_advisory_xact_lock(hashtext('` + contracts.AdvisoryLockPrefixCanonicalDoc + `' || $1 || ':' || p)) FROM unnest($2::text[]) AS p`

const selectOwnedDocsByPathsSQL = `
	SELECT id, path FROM "Document"
	WHERE "repositoryId" = $1 AND path = ANY($2)
	  AND (("ownerUserId" IS NULL AND $3::text IS NULL) OR "ownerUserId" = $3)`

const insertOwnedDocsBatchSQL = `
	INSERT INTO "Document" (id, "repositoryId", path, "ownerUserId", title, content, "contentId", status, "createdAt", "updatedAt")
	SELECT gen_random_uuid()::text, $1, d.path,
	       CASE WHEN $2::text IS NULL THEN NULL ELSE $2 END,
	       NULLIF(d.title, ''), NULLIF(d.direct_content, ''), NULLIF(d.content_id, ''),
	       'UNPROCESSED'::"DocumentStatus", now(), now()
	FROM (
	    SELECT unnest($3::text[]) AS path,
	           unnest($4::text[]) AS title,
	           unnest($5::text[]) AS direct_content,
	           unnest($6::text[]) AS content_id
	) AS d
	RETURNING id, path`

const refreshOwnedDocsTitlesBatchSQL = `
	UPDATE "Document" doc SET title = t.title, "updatedAt" = now()
	FROM (SELECT unnest($1::text[]) AS id, unnest($2::text[]) AS title) AS t
	WHERE doc.id = t.id`

// Deduplicate hashes before unnest upsert to avoid Postgres duplicate conflict row errors.
const upsertContentLayerBatchSQL = `
	INSERT INTO "DocumentContent" (id, "contentHash", content, lang, "createdAt", "updatedAt")
	SELECT gen_random_uuid()::text, c.h, c.content, c.lang, now(), now()
	FROM (SELECT unnest($1::text[]) AS h, unnest($2::text[]) AS content, unnest($3::text[]) AS lang) AS c
	ON CONFLICT ("contentHash") DO UPDATE SET
	    content = COALESCE("DocumentContent".content, EXCLUDED.content),
	    "updatedAt" = now()
	RETURNING "contentHash", id`

const chapterDocsBatchSize = 100

type pendingChapterDoc struct {
	args    UpsertOwnedDocumentArgs
	isAsset bool
}

func (s *PgxStore) upsertOwnedDocsBatch(ctx context.Context, repositoryId string, docOwnerId *string, batch []pendingChapterDoc) (map[string]string, map[string]bool, error) {
	idsByPath := make(map[string]string, len(batch))
	insertedPaths := make(map[string]bool)
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		paths := make([]string, len(batch))
		for i, d := range batch {
			paths[i] = d.args.Path
		}
		if docOwnerId == nil {
			if _, err := tx.Exec(ctx, lockCanonicalDocsBatchSQL, repositoryId, paths); err != nil {
				return fmt.Errorf("lock canonical documents batch failed: %w", err)
			}
		}
		contentIDByHash := make(map[string]string)
		seenHash := make(map[string]bool)
		var hashes, contents, langs []string
		for _, d := range batch {
			if d.args.Content == "" {
				continue
			}
			cleanLang := mdpat.NormalizeContentLang(d.args.Lang)
			h := mdpat.ComputeContentHash(d.args.Content, cleanLang)
			if seenHash[h] {
				continue
			}
			seenHash[h] = true
			hashes = append(hashes, h)
			contents = append(contents, d.args.Content)
			langs = append(langs, cleanLang)
		}
		if len(hashes) > 0 {
			rows, err := tx.Query(ctx, upsertContentLayerBatchSQL, hashes, contents, langs)
			if err == nil {
				var h, cid string
				_, err = pgx.ForEachRow(rows, []any{&h, &cid}, func() error {
					contentIDByHash[h] = cid
					return nil
				})
			}
			if err != nil {
				log.Printf("[ingest-store] batch upsertContentLayer failed (%d assets), falling back to direct content: %v", len(hashes), err)
				contentIDByHash = map[string]string{}
			}
		}

		existingByPath := make(map[string]string)
		rows, err := tx.Query(ctx, selectOwnedDocsByPathsSQL, repositoryId, paths, docOwnerId)
		if err != nil {
			return fmt.Errorf("select existing documents batch failed: %w", err)
		}
		var eid, epath string
		if _, err := pgx.ForEachRow(rows, []any{&eid, &epath}, func() error {
			existingByPath[epath] = eid
			return nil
		}); err != nil {
			return err
		}

		var insPaths, insTitles, insDirect, insContentIDs []string
		for _, d := range batch {
			if _, exists := existingByPath[d.args.Path]; exists {
				continue
			}
			var direct, contentID string
			if d.args.Content != "" {
				cleanLang := mdpat.NormalizeContentLang(d.args.Lang)
				h := mdpat.ComputeContentHash(d.args.Content, cleanLang)
				if cid, ok := contentIDByHash[h]; ok {
					contentID = cid
				}
				if s.contentDualWrite || contentID == "" {
					direct = d.args.Content
				}
			}
			insPaths = append(insPaths, d.args.Path)
			insTitles = append(insTitles, d.args.Title)
			insDirect = append(insDirect, direct)
			insContentIDs = append(insContentIDs, contentID)
		}
		if len(insPaths) > 0 {
			irows, err := tx.Query(ctx, insertOwnedDocsBatchSQL, repositoryId, docOwnerId, insPaths, insTitles, insDirect, insContentIDs)
			if err != nil {
				return fmt.Errorf("insert documents batch failed: %w", err)
			}
			var nid, npath string
			if _, err := pgx.ForEachRow(irows, []any{&nid, &npath}, func() error {
				idsByPath[npath] = nid
				insertedPaths[npath] = true
				return nil
			}); err != nil {
				return err
			}
		}

		var refIDs, refTitles []string
		for _, d := range batch {
			if eid, exists := existingByPath[d.args.Path]; exists && d.args.Title != "" {
				idsByPath[d.args.Path] = eid
				refIDs = append(refIDs, eid)
				refTitles = append(refTitles, d.args.Title)
			}
		}
		if len(refIDs) > 0 {
			if _, err := tx.Exec(ctx, refreshOwnedDocsTitlesBatchSQL, refIDs, refTitles); err != nil {
				return fmt.Errorf("refresh documents titles batch failed: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return idsByPath, insertedPaths, nil
}

type CodeAssetDoc struct {
	Id      string
	Path    string
	Content string
}

// Keep new md/asset docs UNPROCESSED; fail closed only if all attempted paths fail.
func (s *PgxStore) CreateDocsForChapters(ctx context.Context, repositoryId string, docOwnerId *string, owner, repo, branch string, gitSha *string, chapters []ChapterInput, archiveRoot string, patterns *IngestPatterns) (int, []CodeAssetDoc, error) {
	created := 0
	seenPaths := make(map[string]bool, len(chapters)*4)
	var codeAssets []CodeAssetDoc
	shaOrBranch := branch
	if gitSha != nil && *gitSha != "" {
		shaOrBranch = *gitSha
	}
	attempted := 0
	failed := 0

	var batch []pendingChapterDoc
	replayDoc := func(d pendingChapterDoc) {
		a := d.args
		id, inserted, err := s.upsertOwnedDocumentStatePool(ctx, a)
		if err != nil {
			failed++
			metrics.IncLabel("ingest.doc_write_failed", "replay")
			log.Printf("[ingest-store] chapter doc upsert failed, skipped %s: %v", a.Path, err)
			return
		}
		if d.isAsset {
			codeAssets = append(codeAssets, CodeAssetDoc{Id: id, Path: a.Path, Content: a.Content})
		}
		if inserted {
			created++
		}
	}
	flushBatch := func() {
		if len(batch) == 0 {
			return
		}
		idsByPath, insertedPaths, err := s.upsertOwnedDocsBatch(ctx, repositoryId, docOwnerId, batch)
		if err != nil {
			metrics.Inc("ingest.batch_write_fallbacks")
			log.Printf("[ingest-store] batch write failed (%d docs), falling back to per-doc replay: %v", len(batch), err)
			for _, d := range batch {
				replayDoc(d)
			}
			batch = batch[:0]
			return
		}
		for _, d := range batch {
			if insertedPaths[d.args.Path] {
				created++
			}
			if d.isAsset {
				codeAssets = append(codeAssets, CodeAssetDoc{Id: idsByPath[d.args.Path], Path: d.args.Path, Content: d.args.Content})
			}
		}
		batch = batch[:0]
	}

	for _, chapter := range chapters {
		for _, file := range chapter.Files {
			if file.Path == "" {
				continue
			}
			cleanPath, anchor := mdpat.SplitPathAnchor(file.Path)
			if anchor == "" && file.Anchor != "" {
				anchor = file.Anchor
			}
			docPath := mdpat.JoinPathAnchor(cleanPath, anchor)
			if docPath == "" || seenPaths[docPath] {
				continue
			}
			seenPaths[docPath] = true
			isDoc := false
			if patterns != nil {
				isDoc = patterns.IsDocFile(cleanPath)
				if !isDoc {
					lower := lowerASCII(cleanPath)
					for _, ext := range patterns.Sniffer.MarkdownExtensions {
						if strings.HasSuffix(lower, lowerASCII(ext)) {
							isDoc = true
							break
						}
					}
				}
			} else {
				isDoc = mdpat.MdMarkdownExtRe.MatchString(cleanPath)
			}

			if !isDoc {
				attempted++
				raw, readErr := readLocalArchiveFile(archiveRoot, owner, repo, shaOrBranch, cleanPath)
				if readErr != nil {
					failed++
					log.Printf("[ingest-store] code asset archive read failed, skipped %s: %v", cleanPath, readErr)
					continue
				}
				if raw == "" {
					failed++
					log.Printf("[ingest-store] code asset empty in archive, skipped %s", cleanPath)
					continue
				}
				parts := strings.Split(cleanPath, "/")
				title := cleanPath
				if len(parts) > 0 && parts[len(parts)-1] != "" {
					title = parts[len(parts)-1]
				}
				if anchor != "" {
					title = fmt.Sprintf("%s (%s)", title, anchor)
				}
				batch = append(batch, pendingChapterDoc{
					args: UpsertOwnedDocumentArgs{
						RepositoryId: repositoryId, Path: docPath, OwnerUserId: docOwnerId,
						Title: title, Content: raw, Status: "UNPROCESSED",
					},
					isAsset: true,
				})
			} else {
				attempted++
				title := docFallbackTitle(cleanPath)
				if t := strings.TrimSpace(file.ShortTitle); t != "" {
					title = t
				} else if anchor != "" {
					title = anchor
				}
				batch = append(batch, pendingChapterDoc{
					args: UpsertOwnedDocumentArgs{
						RepositoryId: repositoryId, Path: docPath, OwnerUserId: docOwnerId,
						Title: title, Content: "", Status: "UNPROCESSED",
					},
				})
			}
			if len(batch) >= chapterDocsBatchSize {
				flushBatch()
			}
		}
	}
	flushBatch()
	if attempted > 0 && failed == attempted {
		return created, codeAssets, fmt.Errorf("all %d chapter document writes failed for %s/%s (archive or database unavailable)", attempted, owner, repo)
	}
	return created, codeAssets, nil
}

const registerResetSQL = `
	UPDATE "Document" SET content = NULL, "contentId" = NULL, status = 'UNPROCESSED',
	    "errorMessage" = NULL, "gitSha" = NULL, "updatedAt" = now()
	WHERE "repositoryId" = $1 AND (("ownerUserId" IS NULL AND $2::text IS NULL) OR "ownerUserId" = $2)
	  AND (content IS NOT NULL OR "contentId" IS NOT NULL)`

func (s *PgxStore) ResetDocumentsUnprocessed(ctx context.Context, repositoryId string, docOwnerId *string, paths []string) (int64, error) {
	if s.pool == nil {
		return 0, errStorePoolNil
	}
	var count int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		count, err = s.resetDocumentsUnprocessed(ctx, tx, repositoryId, docOwnerId, paths)
		return err
	})
	return count, err
}

func (s *PgxStore) resetDocumentsUnprocessed(ctx context.Context, q TxExec, repositoryId string, docOwnerId *string, paths []string) (int64, error) {
	if len(paths) > 0 {
		return db.New(q).ResetDocumentsUnprocessedPaths(ctx, db.ResetDocumentsUnprocessedPathsParams{
			RepositoryId: repositoryId,
			OwnerUserId:  toPgText(docOwnerId),
			Paths:        paths,
		})
	}
	tag, err := q.Exec(ctx, registerResetSQL, repositoryId, docOwnerId)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *PgxStore) DeleteOwnedDocumentsByPaths(ctx context.Context, repoID string, docOwnerID *string, paths []string) error {
	if s.pool == nil || len(paths) == 0 {
		return nil
	}
	return db.New(s.pool).DeleteDocumentsByPaths(ctx, db.DeleteDocumentsByPathsParams{
		RepositoryId: repoID,
		OwnerUserId:  toPgText(docOwnerID),
		Paths:        paths,
	})
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}
