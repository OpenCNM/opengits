package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/opengits/worker-sidecar/internal/platform/db"
	"github.com/opengits/worker-sidecar/internal/platform/httpx"
)

type TranslateEditionDocInput struct {
	Path  string `json:"path"`
	Title string `json:"title"`
}

type TranslateEditionRequest struct {
	UserID             string                     `json:"userId"`
	SourceRepositoryID string                     `json:"sourceRepositoryId"`
	TranslationRootID  string                     `json:"translationRootId"`
	Owner              string                     `json:"owner"`
	Repo               string                     `json:"repo"`
	Branch             string                     `json:"branch"`
	Edition            string                     `json:"edition"`
	GitSha             string                     `json:"gitSha"`
	StarCount          int                        `json:"starCount"`
	Category           string                     `json:"category"`
	Tags               []string                   `json:"tags"`
	IsPublic           bool                       `json:"isPublic"`
	ReviewStatus       string                     `json:"reviewStatus"`
	ReviewPipeline     json.RawMessage            `json:"reviewPipeline"`
	ReviewLlm          json.RawMessage            `json:"reviewLlm"`
	BestUsedFor        []string                   `json:"bestUsedFor"`
	Skeleton           string                     `json:"skeleton"`
	SkeletonHash       string                     `json:"skeletonHash"`
	RepoProfile        json.RawMessage            `json:"repoProfile"`
	Documents          []TranslateEditionDocInput `json:"documents"`
	OutlineDraft       OutlineDraft               `json:"outlineDraft"`
	FocusDocPath       string                     `json:"focusDocPath"`
	Model              string                     `json:"model"`
	TargetLanguage     string                     `json:"targetLanguage"`
}

type TranslateEditionResult struct {
	RepositoryID    string `json:"repositoryId"`
	Edition         string `json:"edition"`
	OutlineID       string `json:"outlineId"`
	QueuedCount     int    `json:"queuedCount"`
	FocusDocumentID string `json:"focusDocumentId,omitempty"`
	ReusedExisting  bool   `json:"reusedExisting,omitempty"`
}

type TranslateEditionStore interface {
	CreateTranslatedEdition(ctx context.Context, req TranslateEditionRequest) (*TranslateEditionResult, error)
}

func (h *Handler) HandleTranslateEdition(w http.ResponseWriter, r *http.Request) {
	var req TranslateEditionRequest
	if !httpx.ReadJSON(w, r, &req, httpx.LimitLarge) {
		return
	}

	req.Owner = strings.ToLower(strings.TrimSpace(req.Owner))
	req.Repo = strings.ToLower(strings.TrimSpace(req.Repo))
	req.Branch = strings.TrimSpace(req.Branch)
	req.Edition = strings.TrimSpace(req.Edition)
	req.TargetLanguage = strings.TrimSpace(req.TargetLanguage)

	if req.UserID == "" || req.Owner == "" || req.Repo == "" || req.Branch == "" || req.Edition == "" || req.TargetLanguage == "" {
		httpx.Error(w, http.StatusBadRequest, "userId, owner, repo, branch, edition and targetLanguage are required")
		return
	}
	if len(req.Documents) == 0 {
		httpx.Error(w, http.StatusBadRequest, "documents must not be empty")
		return
	}
	if h.store == nil {
		httpx.Error(w, http.StatusInternalServerError, "store is not available")
		return
	}

	ts, ok := h.store.(TranslateEditionStore)
	if !ok {
		httpx.Error(w, http.StatusNotImplemented, "translate edition store not available")
		return
	}

	res, err := ts.CreateTranslatedEdition(r.Context(), req)
	if err != nil {
		httpx.Error(w, http.StatusInternalServerError, "create translated edition failed: "+err.Error())
		return
	}

	h.notifyOutlineChanged(res.RepositoryID)
	if res.QueuedCount > 0 {
		h.triggerTranscription()
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"repositoryId":    res.RepositoryID,
		"edition":         res.Edition,
		"outlineId":       res.OutlineID,
		"queuedCount":     res.QueuedCount,
		"focusDocumentId": res.FocusDocumentID,
		"reusedExisting":  res.ReusedExisting,
	})
}

const upsertTranslatedRepositorySQL = `
	INSERT INTO "Repository"
	  (id, owner, repo, branch, edition, skeleton, "skeletonHash", "navTree", "repoProfile",
	   "isPublic", category, tags, "gitSha", "bestUsedFor", "starCount",
	   "reviewStatus", "reviewAutoApproved", "publishedAt", "reviewPipeline", "reviewLlm",
	   "translationRootId", "targetLanguage",
	   "createdAt", "updatedAt")
	VALUES (
	  gen_random_uuid()::text, $1, $2, $3, $4, NULLIF($5, ''), NULLIF($6, ''), NULL, $7::jsonb,
	  $8, NULLIF($9, ''), $10, NULLIF($11, ''), $12, GREATEST($13, 0),
	  $14, $15, CASE WHEN $8 THEN now() ELSE NULL END, $16::jsonb, $17::jsonb,
	  NULLIF($18, ''), NULLIF($19, ''),
	  now(), now()
	)
	ON CONFLICT (owner, repo, branch, edition) DO UPDATE SET
	  "repoProfile" = EXCLUDED."repoProfile",
	  category = COALESCE(EXCLUDED.category, "Repository".category),
	  tags = CASE WHEN cardinality(EXCLUDED.tags) > 0 THEN EXCLUDED.tags ELSE "Repository".tags END,
	  "gitSha" = COALESCE(EXCLUDED."gitSha", "Repository"."gitSha"),
	  "bestUsedFor" = COALESCE(EXCLUDED."bestUsedFor", "Repository"."bestUsedFor"),
	  "starCount" = CASE WHEN EXCLUDED."starCount" > 0 THEN EXCLUDED."starCount" ELSE "Repository"."starCount" END,
	  "translationRootId" = COALESCE("Repository"."translationRootId", EXCLUDED."translationRootId"),
	  "targetLanguage" = COALESCE("Repository"."targetLanguage", EXCLUDED."targetLanguage"),
	  "updatedAt" = now()
	RETURNING id`

const listOwnedDocStatesByPathSQL = `
	SELECT id, path, status::text
	FROM "Document"
	WHERE "repositoryId" = $1
	  AND (("ownerUserId" IS NULL AND $2::text IS NULL) OR "ownerUserId" = $2)`

const upsertSingleTranslationJobSQL = `
	INSERT INTO "TranscriptionJob"
	  ("id", "documentId", "requestedBy", "priority", "status", "options", "createdAt", "updatedAt")
	VALUES (gen_random_uuid()::text, $1, $2, $3, 'QUEUED', $4::jsonb, now(), now())
	ON CONFLICT ("documentId") DO UPDATE SET
	  "priority" = CASE
	    WHEN "TranscriptionJob"."status" = 'RUNNING' THEN "TranscriptionJob"."priority"
	    WHEN "TranscriptionJob"."status" = 'QUEUED' THEN GREATEST("TranscriptionJob"."priority", EXCLUDED."priority")
	    ELSE EXCLUDED."priority"
	  END,
	  "status" = CASE
	    WHEN "TranscriptionJob"."status" = 'RUNNING' THEN 'RUNNING'
	    ELSE 'QUEUED'
	  END,
	  "options" = CASE
	    WHEN "TranscriptionJob"."status" = 'RUNNING' THEN "TranscriptionJob"."options"
	    ELSE EXCLUDED."options"
	  END,
	  "lastError" = CASE
	    WHEN "TranscriptionJob"."status" = 'RUNNING' THEN "TranscriptionJob"."lastError"
	    ELSE NULL
	  END,
	  "finishedAt" = CASE
	    WHEN "TranscriptionJob"."status" = 'RUNNING' THEN "TranscriptionJob"."finishedAt"
	    ELSE NULL
	  END,
	  "updatedAt" = now()`

func nullableRawJSONText(raw json.RawMessage) *string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	return &trimmed
}

func resolveTranslationDocByFocusPath(docs []TranslateEditionDocInput, focusDocPath string) string {
	target := strings.TrimSpace(focusDocPath)
	if target == "" {
		return docs[0].Path
	}
	for _, d := range docs {
		if d.Path == target {
			return d.Path
		}
	}
	normTarget := strings.Trim(strings.ToLower(target), "/")
	for _, d := range docs {
		normDoc := strings.Trim(strings.ToLower(d.Path), "/")
		if normDoc == normTarget || strings.TrimSuffix(normDoc, ".mdx") == normTarget || strings.TrimSuffix(normDoc, ".md") == normTarget {
			return d.Path
		}
	}
	return docs[0].Path
}

func reviewLlmHasSafetyFlag(raw json.RawMessage) bool {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return false
	}
	var parsed struct {
		SafetyFlag bool `json:"safetyFlag"`
	}
	return json.Unmarshal(raw, &parsed) == nil && parsed.SafetyFlag
}

func resolveTranslatedEditionPublishState(isPublic bool, reviewStatus string, reviewLlm json.RawMessage) (bool, string, bool) {
	if isPublic && reviewStatus == "APPROVED" && !reviewLlmHasSafetyFlag(reviewLlm) {
		return true, "APPROVED", true
	}
	if reviewStatus == "PENDING" || reviewStatus == "REJECTED" {
		return false, reviewStatus, false
	}
	return false, "NONE", false
}

func (s *PgxStore) CreateTranslatedEdition(ctx context.Context, req TranslateEditionRequest) (*TranslateEditionResult, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("store pool is nil")
	}

	translationRootID := strings.TrimSpace(req.TranslationRootID)
	sourceRepoID := strings.TrimSpace(req.SourceRepositoryID)
	if translationRootID == "" {
		translationRootID = sourceRepoID
	}

	profileBytes := []byte("{}")
	if len(strings.TrimSpace(string(req.RepoProfile))) > 0 {
		profileBytes = req.RepoProfile
	}
	tags := req.Tags
	if tags == nil {
		tags = []string{}
	}
	var bestUsedFor []string
	if len(req.BestUsedFor) > 0 {
		bestUsedFor = req.BestUsedFor
	}

	jobOptsPayload := map[string]any{
		"targetLanguage": req.TargetLanguage,
	}
	if strings.TrimSpace(req.Model) != "" {
		jobOptsPayload["model"] = strings.TrimSpace(req.Model)
	}
	jobOptsJSON, err := json.Marshal(jobOptsPayload)
	if err != nil {
		return nil, err
	}

	var result TranslateEditionResult
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if translationRootID != "" && req.TargetLanguage != "" {
			lockKey := fmt.Sprintf("translate-edition:%s:%s", translationRootID, req.TargetLanguage)
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, lockKey); err != nil {
				return fmt.Errorf("acquire translation lock: %w", err)
			}

			var existingID, existingEdition, existingOutlineID string
			err := tx.QueryRow(ctx, `
				SELECT r."id", r."edition", COALESCE(
					(SELECT o."id" FROM "TutorialOutline" o WHERE o."repositoryId" = r."id" AND o."isActive" = true ORDER BY o."version" DESC LIMIT 1),
					''
				)
				FROM "Repository" r
				WHERE r."translationRootId" = $1 AND r."targetLanguage" = $2
				LIMIT 1
			`, translationRootID, req.TargetLanguage).Scan(&existingID, &existingEdition, &existingOutlineID)
			if err == nil && existingID != "" {
				// Ensure a concurrent caller who already passed source-repo access checks can read the reused private edition.
				if req.UserID != "" {
					if _, saveErr := tx.Exec(ctx, `
						INSERT INTO "SavedRepo" ("id", "userId", "repositoryId", "createdAt")
						VALUES ($1, $2, $3, NOW())
						ON CONFLICT ("userId", "repositoryId") DO NOTHING
					`, uuid.NewString(), req.UserID, existingID); saveErr != nil {
						return fmt.Errorf("grant saved repo on reused translation: %w", saveErr)
					}
				}
				result = TranslateEditionResult{
					RepositoryID:   existingID,
					Edition:        existingEdition,
					OutlineID:      existingOutlineID,
					ReusedExisting: true,
				}
				return nil
			}
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("check existing translated edition: %w", err)
			}
		}

		effectivePublic := req.IsPublic
		effectiveReviewStatus := req.ReviewStatus
		effectiveReviewPipeline := req.ReviewPipeline
		effectiveReviewLlm := req.ReviewLlm
		if sourceRepoID != "" {
			var srcPublic bool
			var srcStatus string
			var srcPipeline, srcLlm []byte
			if err := tx.QueryRow(ctx, `
				SELECT "isPublic", "reviewStatus", "reviewPipeline", "reviewLlm"
				FROM "Repository" WHERE "id" = $1
			`, sourceRepoID).Scan(&srcPublic, &srcStatus, &srcPipeline, &srcLlm); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return fmt.Errorf("source repository %s not found", sourceRepoID)
				}
				return fmt.Errorf("load source repository review state: %w", err)
			}
			effectivePublic = srcPublic
			effectiveReviewStatus = srcStatus
			if len(srcPipeline) > 0 {
				effectiveReviewPipeline = srcPipeline
			}
			if len(srcLlm) > 0 {
				effectiveReviewLlm = srcLlm
			} else {
				effectiveReviewLlm = nil
			}
		}

		targetPublic, reviewStatus, reviewAutoApproved := resolveTranslatedEditionPublishState(
			effectivePublic, effectiveReviewStatus, effectiveReviewLlm,
		)
		docOwnerID := DocOwnerIdFor(targetPublic, req.UserID)

		var repoID string
		if err := tx.QueryRow(ctx, upsertTranslatedRepositorySQL,
			req.Owner, req.Repo, req.Branch, req.Edition,
			req.Skeleton, req.SkeletonHash, string(profileBytes),
			targetPublic, req.Category, tags, req.GitSha, bestUsedFor, req.StarCount,
			reviewStatus, reviewAutoApproved,
			nullableRawJSONText(effectiveReviewPipeline), nullableRawJSONText(effectiveReviewLlm),
			translationRootID, req.TargetLanguage,
		).Scan(&repoID); err != nil {
			return fmt.Errorf("upsert translated repository: %w", err)
		}

		// Deduplicate incoming document paths while preserving curriculum ordering for batch priority.
		seen := make(map[string]bool, len(req.Documents))
		orderedDocs := make([]TranslateEditionDocInput, 0, len(req.Documents))
		for _, d := range req.Documents {
			p := strings.TrimSpace(d.Path)
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			title := strings.TrimSpace(d.Title)
			if title == "" {
				title = docFallbackTitle(p)
			}
			orderedDocs = append(orderedDocs, TranslateEditionDocInput{Path: p, Title: title})
		}
		if len(orderedDocs) == 0 {
			return errors.New("no valid document paths supplied")
		}

		paths := make([]string, len(orderedDocs))
		for i, d := range orderedDocs {
			paths[i] = d.Path
		}
		if docOwnerID == nil {
			if _, err := tx.Exec(ctx, lockCanonicalDocsBatchSQL, repoID, paths); err != nil {
				return fmt.Errorf("lock canonical docs batch: %w", err)
			}
		}

		existingStatusByPath := make(map[string]string, len(orderedDocs))
		docIDByPath := make(map[string]string, len(orderedDocs))
		rows, err := tx.Query(ctx, listOwnedDocStatesByPathSQL, repoID, docOwnerID)
		if err != nil {
			return fmt.Errorf("query existing docs: %w", err)
		}
		var eid, epath, estatus string
		if _, err := pgx.ForEachRow(rows, []any{&eid, &epath, &estatus}, func() error {
			docIDByPath[epath] = eid
			existingStatusByPath[epath] = estatus
			return nil
		}); err != nil {
			return err
		}

		var insPaths, insTitles, insDirect, insContentIDs []string
		for _, d := range orderedDocs {
			if _, exists := docIDByPath[d.Path]; exists {
				continue
			}
			insPaths = append(insPaths, d.Path)
			insTitles = append(insTitles, d.Title)
			insDirect = append(insDirect, "")
			insContentIDs = append(insContentIDs, "")
		}
		if len(insPaths) > 0 {
			irows, err := tx.Query(ctx, insertOwnedDocsBatchSQL, repoID, docOwnerID, insPaths, insTitles, insDirect, insContentIDs)
			if err != nil {
				return fmt.Errorf("insert translated doc skeletons: %w", err)
			}
			var nid, npath string
			if _, err := pgx.ForEachRow(irows, []any{&nid, &npath}, func() error {
				docIDByPath[npath] = nid
				existingStatusByPath[npath] = "UNPROCESSED"
				return nil
			}); err != nil {
				return err
			}
		}

		q := db.New(tx)
		effectiveSha := strings.TrimSpace(req.GitSha)
		if effectiveSha == "" {
			effectiveSha = req.Branch
		}
		if req.UserID != "" && effectiveSha != "" {
			if err := q.UpsertImportRecord(ctx, db.UpsertImportRecordParams{
				UserId:       req.UserID,
				RepositoryId: repoID,
				Owner:        req.Owner,
				Repo:         req.Repo,
				Branch:       req.Branch,
				Sha:          effectiveSha,
			}); err != nil {
				return fmt.Errorf("upsert import record: %w", err)
			}
		}
		if req.UserID != "" {
			if err := q.UpsertSavedRepo(ctx, db.UpsertSavedRepoParams{
				UserId:       req.UserID,
				RepositoryId: repoID,
				PaidCredits:  0,
			}); err != nil {
				return fmt.Errorf("upsert saved repo: %w", err)
			}
		}

		outlineID, err := StoreOutlineDraftTx(ctx, tx, repoID, req.OutlineDraft, true)
		if err != nil {
			return fmt.Errorf("store translated outline: %w", err)
		}

		focusPath := resolveTranslationDocByFocusPath(orderedDocs, req.FocusDocPath)
		focusDocID := docIDByPath[focusPath]
		queuedCount := 0

		for idx, d := range orderedDocs {
			docID := docIDByPath[d.Path]
			if docID == "" || existingStatusByPath[d.Path] == "PROCESSED" {
				continue
			}
			prio := 10000 - idx*20
			if prio < 0 {
				prio = 0
			}
			if d.Path == focusPath {
				prio = 15000
			}
			if _, err := tx.Exec(ctx, upsertSingleTranslationJobSQL,
				docID, req.UserID, prio, string(jobOptsJSON)); err != nil {
				return fmt.Errorf("enqueue translation job %s: %w", d.Path, err)
			}
			queuedCount++
		}

		result = TranslateEditionResult{
			RepositoryID:    repoID,
			Edition:         req.Edition,
			OutlineID:       outlineID,
			QueuedCount:     queuedCount,
			FocusDocumentID: focusDocID,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

type HealOutlineItemUpdate struct {
	ID      string  `json:"id"`
	Title   string  `json:"title"`
	Summary *string `json:"summary,omitempty"`
}

type HealNodeItemUpdate struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type HealDocItemUpdate struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type HealEditionMetadataRequest struct {
	RepositoryID     string                  `json:"repositoryId"`
	Parts            []HealOutlineItemUpdate `json:"parts"`
	Chapters         []HealOutlineItemUpdate `json:"chapters"`
	Nodes            []HealNodeItemUpdate    `json:"nodes"`
	Documents        []HealDocItemUpdate     `json:"documents"`
	RepoProfilePatch json.RawMessage         `json:"repoProfilePatch"`
}

type HealEditionMetadataStore interface {
	HealTranslatedEditionMetadata(ctx context.Context, req HealEditionMetadataRequest) error
}

func (h *Handler) HandleHealEditionMetadata(w http.ResponseWriter, r *http.Request) {
	var req HealEditionMetadataRequest
	if !httpx.ReadJSON(w, r, &req, httpx.LimitLarge) {
		return
	}

	req.RepositoryID = strings.TrimSpace(req.RepositoryID)
	if req.RepositoryID == "" {
		httpx.Error(w, http.StatusBadRequest, "repositoryId is required")
		return
	}
	if h.store == nil {
		httpx.Error(w, http.StatusInternalServerError, "store is not available")
		return
	}

	hs, ok := h.store.(HealEditionMetadataStore)
	if !ok {
		httpx.Error(w, http.StatusNotImplemented, "heal edition metadata store not available")
		return
	}

	if err := hs.HealTranslatedEditionMetadata(r.Context(), req); err != nil {
		httpx.Error(w, http.StatusInternalServerError, "heal edition metadata failed: "+err.Error())
		return
	}

	h.notifyOutlineChanged(req.RepositoryID)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

const (
	healOutlinePartSQL = `
		UPDATE "OutlinePart" AS op
		SET "title" = $2, "summary" = COALESCE($3, op."summary")
		FROM "TutorialOutline" AS o
		WHERE op."id" = $1
		  AND op."outlineId" = o."id"
		  AND o."repositoryId" = $4`
	healOutlineChapterSQL = `
		UPDATE "OutlineChapter" AS oc
		SET "title" = $2, "summary" = COALESCE($3, oc."summary")
		FROM "TutorialOutline" AS o
		WHERE oc."id" = $1
		  AND oc."outlineId" = o."id"
		  AND o."repositoryId" = $4`
	healOutlineNodeSQL = `
		UPDATE "OutlineNode" AS onode
		SET "title" = $2
		FROM "OutlineChapter" AS oc
		JOIN "TutorialOutline" AS o ON o."id" = oc."outlineId"
		WHERE onode."id" = $1
		  AND onode."chapterId" = oc."id"
		  AND o."repositoryId" = $3`
	healDocumentTitleSQL = `
		UPDATE "Document"
		SET "title" = $2, "updatedAt" = now()
		WHERE "id" = $1 AND "repositoryId" = $3`
	healRepoProfilePatchSQL = `
		UPDATE "Repository"
		SET "repoProfile" = (CASE WHEN jsonb_typeof("repoProfile") = 'object' THEN "repoProfile" ELSE '{}'::jsonb END) || $2::jsonb,
		    "updatedAt" = now()
		WHERE "id" = $1`
)

func (s *PgxStore) HealTranslatedEditionMetadata(ctx context.Context, req HealEditionMetadataRequest) error {
	if s == nil || s.pool == nil {
		return errors.New("store pool is nil")
	}
	repoID := strings.TrimSpace(req.RepositoryID)
	if repoID == "" {
		return errors.New("repositoryId is required")
	}

	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, p := range req.Parts {
			id := strings.TrimSpace(p.ID)
			title := strings.TrimSpace(p.Title)
			if id == "" || title == "" {
				continue
			}
			if _, err := tx.Exec(ctx, healOutlinePartSQL, id, title, p.Summary, repoID); err != nil {
				return fmt.Errorf("heal OutlinePart %s: %w", id, err)
			}
		}

		for _, c := range req.Chapters {
			id := strings.TrimSpace(c.ID)
			title := strings.TrimSpace(c.Title)
			if id == "" || title == "" {
				continue
			}
			if _, err := tx.Exec(ctx, healOutlineChapterSQL, id, title, c.Summary, repoID); err != nil {
				return fmt.Errorf("heal OutlineChapter %s: %w", id, err)
			}
		}

		for _, n := range req.Nodes {
			id := strings.TrimSpace(n.ID)
			title := strings.TrimSpace(n.Title)
			if id == "" || title == "" {
				continue
			}
			if _, err := tx.Exec(ctx, healOutlineNodeSQL, id, title, repoID); err != nil {
				return fmt.Errorf("heal OutlineNode %s: %w", id, err)
			}
		}

		for _, d := range req.Documents {
			id := strings.TrimSpace(d.ID)
			title := strings.TrimSpace(d.Title)
			if id == "" || title == "" {
				continue
			}
			if _, err := tx.Exec(ctx, healDocumentTitleSQL, id, title, repoID); err != nil {
				return fmt.Errorf("heal Document %s: %w", id, err)
			}
		}

		patchStr := strings.TrimSpace(string(req.RepoProfilePatch))
		if patchStr != "" && patchStr != "null" && patchStr != "{}" {
			if _, err := tx.Exec(ctx, healRepoProfilePatchSQL, repoID, patchStr); err != nil {
				return fmt.Errorf("heal Repository repoProfile %s: %w", repoID, err)
			}
		}
		return nil
	})
}
