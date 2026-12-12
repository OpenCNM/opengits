package transcription

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/opengits/worker-sidecar/internal/chunker"
	"github.com/opengits/worker-sidecar/internal/platform/contracts"
	"github.com/opengits/worker-sidecar/internal/platform/db"
	"github.com/opengits/worker-sidecar/internal/webdoc"
)

type ChunkWriteStore interface {
	ReplaceDocumentChunks(ctx context.Context, documentId string, chunks []chunker.MarkdownChunk, opts ReplaceChunksOpts) (int, error)
}

// PgRunner matches both *pgxpool.Pool and pgx.Tx (nested SAVEPOINT via Begin) so chunk/metadata helpers compose inside single transactions.
type PgRunner interface {
	db.DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
}

type ReplaceChunksOpts = webdoc.ReplaceChunksOpts

const documentChunkMetaSQL = `
	SELECT d.path, r."semVerLabel", r.branch
	FROM "Document" d
	JOIN "Repository" r ON r.id = d."repositoryId"
	WHERE d.id = $1`

// Omits searchVector (DB-generated column) to match raw INSERT semantics.
const insertDocumentChunkRowColumns = `("id", "documentId", "heading", "headingPath", "contentType", "content", "order", "updatedAt", "semVerLabel")`

const chunkBatchSize = 100

var mdxPathMarkerRe = regexp.MustCompile(`<!-- path:\s*(.*?)\s*-->`)

func nullableStrPtr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Preserves <!-- path: --> and "📄 " fallbacks required by read_section chunk addressing.
func ResolveHeadingPath(heading, headingPath, docPath string) string {
	resolved := headingPath
	if resolved == "" {
		if docPath != "" {
			resolved = fmt.Sprintf("%s#%s", docPath, heading)
		} else {
			resolved = heading
		}
	}
	if heading != "" && headingPath == "" {
		if m := mdxPathMarkerRe.FindStringSubmatch(heading); m != nil {
			resolved = m[1]
		} else if strings.HasPrefix(heading, "📄 `") {
			resolved = docPath
		}
	}
	return resolved
}

func resolveHeadingPath(heading, headingPath, docPath string) string {
	return ResolveHeadingPath(heading, headingPath, docPath)
}

func ResolveVersionLabel(semVerLabel, branch, defaultBranch string) string {
	if semVerLabel != "" {
		return semVerLabel
	}
	if branch != "" && branch != defaultBranch {
		return branch
	}
	return ""
}

func resolveVersionLabel(semVerLabel, branch, defaultBranch string) string {
	return ResolveVersionLabel(semVerLabel, branch, defaultBranch)
}

type storedChunkRow struct {
	heading     string
	headingPath string
	contentType string
	content     string
	order       int
}

func buildChunkInsertBatch(documentId string, rows []storedChunkRow, versionLabel string, startOrder int) (string, []any) {
	var sb strings.Builder
	sb.WriteString(`INSERT INTO "DocumentChunk" `)
	sb.WriteString(insertDocumentChunkRowColumns)
	sb.WriteString(` VALUES `)
	args := make([]any, 0, len(rows)*7)
	param := 1
	for i, r := range rows {
		if i > 0 {
			sb.WriteString(", ")
		}
		fmt.Fprintf(&sb, "(gen_random_uuid()::text, $%d, $%d, $%d, $%d, $%d, $%d, NOW(), $%d)",
			param, param+1, param+2, param+3, param+4, param+5, param+6)
		param += 7
		args = append(args,
			documentId,
			nullableStrPtr(r.heading),
			nullableStrPtr(r.headingPath),
			r.contentType,
			r.content,
			startOrder+i,
			nullableStrPtr(versionLabel),
		)
	}
	return sb.String(), args
}

type chunkWritePlan struct {
	contentID       string
	writeContent    bool
	writeDocument   bool
	clearLegacyDocs bool
}

// planChunkWrite enforces CAS chunk single-ownership: committed documents with a non-empty
// contentId materialize chunks under contentId (matching exclusive CAS read joins) and purge
// legacy documentId chunks unless dual-write rollback mode is enabled; pre-commit callers
// (Finalize / book_audit) pass stageForCASCommit=true to stage documentId chunks without
// mutating any prior shared contentId.
func planChunkWrite(contentID string, stageForCASCommit, dualWrite bool) chunkWritePlan {
	cid := strings.TrimSpace(contentID)
	if !stageForCASCommit && cid != "" {
		return chunkWritePlan{
			contentID:       cid,
			writeContent:    true,
			writeDocument:   dualWrite,
			clearLegacyDocs: true,
		}
	}
	return chunkWritePlan{
		writeDocument:   true,
		clearLegacyDocs: true,
	}
}

func (s *PgxStore) ReplaceDocumentChunks(ctx context.Context, documentId string, chunks []chunker.MarkdownChunk, opts ReplaceChunksOpts) (int, error) {
	if s == nil || s.pool == nil {
		return 0, nil
	}
	return ReplaceDocumentChunksWithRunner(ctx, s.pool, documentId, chunks, opts)
}

// ClearDocumentChunksWithRunner removes legacy document chunks and unlinks concept chunk refs inside a caller runner/tx.
func ClearDocumentChunksWithRunner(ctx context.Context, runner PgRunner, documentId string) error {
	if runner == nil || strings.TrimSpace(documentId) == "" {
		return nil
	}
	return pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
		txQueries := db.New(tx)
		_, _ = txQueries.LockDocumentForUpdate(ctx, documentId)
		if err := txQueries.ClearTutorialConceptChunkRef(ctx, pgtype.Text{String: documentId, Valid: true}); err != nil {
			return err
		}
		return txQueries.ClearDocumentChunks(ctx, pgtype.Text{String: documentId, Valid: true})
	})
}

func ReplaceDocumentChunksWithRunner(ctx context.Context, runner PgRunner, documentId string, chunks []chunker.MarkdownChunk, opts ReplaceChunksOpts) (int, error) {
	if len(chunks) == 0 {
		return 0, nil
	}
	if runner == nil {
		return 0, fmt.Errorf("replace document chunks: runner is nil")
	}

	queries := db.New(runner)
	meta, err := queries.GetDocumentChunkMeta(ctx, documentId)
	if err != nil {
		return 0, fmt.Errorf("resolve chunk meta: %w", err)
	}

	docPath := meta.Path
	if docPath == "" {
		docPath = opts.DocPath
	}
	var semVerLabel string
	if meta.SemVerLabel.Valid {
		semVerLabel = meta.SemVerLabel.String
	}
	branch := meta.Branch
	versionLabel := ResolveVersionLabel(semVerLabel, branch, opts.DefaultBranch)

	var headings, headingPaths, contentTypes, contents []string
	var chunkOrders []int32
	for i, c := range chunks {
		hp := ResolveHeadingPath(c.Heading, derefStrPtr(c.HeadingPath), docPath)
		contentType := strings.TrimSpace(c.ContentType)
		if contentType == "" {
			contentType = chunker.ClassifyChunk(c.Content, hp, opts.BlueprintRole)
		}
		headings = append(headings, c.Heading)
		headingPaths = append(headingPaths, hp)
		contentTypes = append(contentTypes, contentType)
		contents = append(contents, c.Content)
		chunkOrders = append(chunkOrders, int32(i))
	}

	dualWrite := os.Getenv("DOCUMENT_CONTENT_DUAL_WRITE") == "1"

	err = pgx.BeginFunc(ctx, runner, func(tx pgx.Tx) error {
		txQueries := db.New(tx)
		// Acquires document row lock after building batch params to minimize exclusive lock duration.
		_, _ = txQueries.LockDocumentForUpdate(ctx, documentId)

		// Re-read contentId under the row lock so concurrent CAS promotion never splits ownership.
		liveMeta, merr := txQueries.GetDocumentChunkMeta(ctx, documentId)
		if merr != nil {
			return fmt.Errorf("reload chunk meta: %w", merr)
		}
		liveContentID := ""
		if liveMeta.ContentId.Valid {
			liveContentID = liveMeta.ContentId.String
		}
		plan := planChunkWrite(liveContentID, opts.StageForCASCommit, dualWrite)

		if plan.writeContent {
			if _, lerr := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, contracts.AdvisoryLockPrefixCasChunks+plan.contentID); lerr != nil {
				return lerr
			}
		}

		if err := txQueries.ClearTutorialConceptChunkRef(ctx, pgtype.Text{String: documentId, Valid: documentId != ""}); err != nil {
			return err
		}
		if plan.clearLegacyDocs {
			if err := txQueries.ClearDocumentChunks(ctx, pgtype.Text{String: documentId, Valid: documentId != ""}); err != nil {
				return err
			}
		}

		if plan.writeContent {
			existingCount, cerr := txQueries.CountContentChunks(ctx, pgtype.Text{String: plan.contentID, Valid: true})
			if cerr != nil {
				return cerr
			}
			// Immutable contentId chunks are materialized once; skip re-inserting if sibling docs already populated them.
			if existingCount == 0 {
				for start := 0; start < len(chunks); start += chunkBatchSize {
					end := start + chunkBatchSize
					if end > len(chunks) {
						end = len(chunks)
					}
					if err := txQueries.BatchInsertContentChunks(ctx, db.BatchInsertContentChunksParams{
						ContentID:    plan.contentID,
						SemVerLabel:  versionLabel,
						Headings:     headings[start:end],
						HeadingPaths: headingPaths[start:end],
						ContentTypes: contentTypes[start:end],
						Contents:     contents[start:end],
						ChunkOrders:  chunkOrders[start:end],
					}); err != nil {
						return err
					}
				}
			}
		}

		if plan.writeDocument {
			for start := 0; start < len(chunks); start += chunkBatchSize {
				end := start + chunkBatchSize
				if end > len(chunks) {
					end = len(chunks)
				}

				if err := txQueries.BatchInsertDocumentChunks(ctx, db.BatchInsertDocumentChunksParams{
					DocumentID:   documentId,
					SemVerLabel:  versionLabel,
					Headings:     headings[start:end],
					HeadingPaths: headingPaths[start:end],
					ContentTypes: contentTypes[start:end],
					Contents:     contents[start:end],
					ChunkOrders:  chunkOrders[start:end],
				}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("replace document chunks: %w", err)
	}
	return len(chunks), nil
}
