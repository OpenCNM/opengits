-- name: IncrementRepoTranscriptionTokens :exec
UPDATE "Repository" SET "transcriptionTokens" = COALESCE("transcriptionTokens", 0) + $1, "updatedAt" = now() WHERE "id" = $2;

-- name: IncrementRepoMcpCallCount :exec
UPDATE "Repository" SET "mcpCallCount" = "mcpCallCount" + $1 WHERE "id" = $2;

-- name: BatchIncrementRepoMcpCallCount :exec
UPDATE "Repository" SET "mcpCallCount" = "mcpCallCount" + $1 WHERE "id" = ANY($2::text[]);

-- name: IncrementRepoAutoSwapCount :one
UPDATE "Repository" SET "autoSwapCount" = COALESCE("autoSwapCount", 0) + $1, "updatedAt" = now() WHERE "id" = $2 RETURNING "autoSwapCount";

-- name: DeleteRepoById :execrows
DELETE FROM "Repository" WHERE "id" = $1;

-- name: DeleteRepoByTuple :execrows
DELETE FROM "Repository" WHERE "owner" = $1 AND "repo" = $2 AND "branch" = $3 AND "edition" = $4;

-- name: SetRepoUnpublish :execrows
UPDATE "Repository"
SET "isPublic" = false,
    "relayNotifiedAt" = NULL,
    "unpublishCooldownUntil" = NULL,
    "unpublishRequestedAt" = now(),
    "updatedAt" = now()
WHERE "id" = $1;

-- name: GetRepoUnpublishState :one
SELECT "id", "owner", "repo", "isPublic", "unpublishCooldownUntil", "unpublishRequestedAt"
FROM "Repository"
WHERE "id" = $1;

-- name: GetRepoForPromotion :one
SELECT "id", "owner", "repo", "branch", "edition", "isPublic", "reviewStatus", "reviewLlm", "repoProfile"
FROM "Repository"
WHERE "id" = $1
FOR UPDATE;

-- name: GetRepoForPublishLock :one
SELECT "id", "owner", "repo", "isPublic", "reviewStatus", "repoProfile"
FROM "Repository"
WHERE "id" = $1
FOR UPDATE;

-- name: GetDefaultRepoForPromotion :one
SELECT "id", "owner", "repo", "branch", "edition", "isPublic"
FROM "Repository"
WHERE "owner" = $1 AND "repo" = $2 AND "branch" = $3 AND "edition" = '' AND "id" != $4
LIMIT 1
FOR UPDATE;

-- name: MigrateSavedReposForPromotion :execrows
UPDATE "SavedRepo" AS sr
SET "repositoryId" = $1
WHERE sr."repositoryId" = $2
  AND NOT EXISTS (
    SELECT 1 FROM "SavedRepo" AS existing
    WHERE existing."repositoryId" = $1 AND existing."userId" = sr."userId"
  );

-- name: MigrateHelpfulVotesForPromotion :execrows
UPDATE "HelpfulVote" AS hv
SET "repositoryId" = $1
WHERE hv."repositoryId" = $2
  AND NOT EXISTS (
    SELECT 1 FROM "HelpfulVote" AS existing
    WHERE existing."repositoryId" = $1 AND existing."userId" = hv."userId"
  );

-- name: MigrateImportRecordsForPromotion :execrows
UPDATE "ImportRecord" AS ir
SET "repositoryId" = $1
WHERE ir."repositoryId" = $2
  AND NOT EXISTS (
    SELECT 1 FROM "ImportRecord" AS existing
    WHERE existing."repositoryId" = $1 AND existing."userId" = ir."userId" AND existing."branch" = ir."branch"
  );

-- name: MigrateReadingProgressForPromotion :execrows
UPDATE "UserReadingProgress" AS urp
SET "repositoryId" = $1
WHERE urp."repositoryId" = $2
  AND NOT EXISTS (
    SELECT 1 FROM "UserReadingProgress" AS existing
    WHERE existing."repositoryId" = $1 AND existing."userId" = urp."userId"
  );

-- name: MigratePendingCreditGrantsForPromotion :execrows
UPDATE "PendingCreditGrant"
SET "repositoryId" = $1,
    "updatedAt" = now()
WHERE "repositoryId" = $2;

-- name: MigrateConversationsForPromotion :execrows
UPDATE "Conversation"
SET "repositoryId" = $1,
    "updatedAt" = now()
WHERE "repositoryId" = $2;

-- name: MigrateContentReportsForPromotion :execrows
UPDATE "ContentReport"
SET "repositoryId" = $1
WHERE "repositoryId" = $2;

-- name: MigrateFavoriteReposForPromotion :execrows
UPDATE "FavoriteRepo" AS fr
SET "repositoryId" = $1
WHERE fr."repositoryId" = $2
  AND NOT EXISTS (
    SELECT 1 FROM "FavoriteRepo" AS existing
    WHERE existing."repositoryId" = $1 AND existing."userId" = fr."userId"
  );

-- name: MigrateBundleRepositoriesForPromotion :execrows
UPDATE "_BundleRepositories" AS br
SET "B" = $1
WHERE br."B" = $2
  AND NOT EXISTS (
    SELECT 1 FROM "_BundleRepositories" AS existing
    WHERE existing."A" = br."A" AND existing."B" = $1
  );

-- name: MigrateCreditGrantLedgersForPromotion :execrows
UPDATE "CreditGrantLedger"
SET "repositoryId" = $1
WHERE "repositoryId" = $2;

-- name: MigrateOfficialQueueRequestsForPromotion :execrows
UPDATE "OfficialQueueRequest"
SET "targetRepositoryId" = $1,
    "updatedAt" = now()
WHERE "targetRepositoryId" = $2;

-- name: ReparentTranslationRootsForPromotion :execrows
UPDATE "Repository"
SET "translationRootId" = CASE WHEN "id" = $1 THEN NULL ELSE $1 END,
    "updatedAt" = now()
WHERE "translationRootId" = $2;

-- name: MigrateChapterVersionsForPromotion :execrows
UPDATE "ChapterVersion" AS cv
SET "repositoryId" = $1,
    "documentId" = target_doc."id",
    "isCanonical" = false,
    "updatedAt" = now()
FROM "Document" AS old_doc, "Document" AS target_doc
WHERE cv."repositoryId" = $2
  AND cv."documentId" = old_doc."id"
  AND target_doc."repositoryId" = $1
  AND target_doc."path" = old_doc."path"
  AND target_doc."ownerUserId" IS NULL;

-- name: PromoteRepoToDefault :execrows
UPDATE "Repository"
SET "edition" = '',
    "isPublic" = true,
    "reviewStatus" = 'APPROVED',
    "publishedAt" = COALESCE("publishedAt", now()),
    "helpfulCount" = (SELECT COUNT(*)::int FROM "HelpfulVote" WHERE "repositoryId" = $1),
    "unpublishCooldownUntil" = NULL,
    "unpublishRequestedAt" = NULL,
    "updatedAt" = now()
WHERE "id" = $1;

-- name: DeleteDuplicatePrivateDocsForPromotion :execrows
-- Deduplicate all per-path documents down to a single winner before TransferRepoDocsToSharedForPromotion
-- nulls ownerUserId (PostgreSQL UNIQUE treats NULL != NULL).
DELETE FROM "Document" d1
WHERE d1."repositoryId" = $1
  AND d1."ownerUserId" IS NOT NULL
  AND d1."id" NOT IN (
    SELECT DISTINCT ON (d2."path") d2."id"
    FROM "Document" d2
    WHERE d2."repositoryId" = $1
    ORDER BY d2."path", (d2."ownerUserId" IS NULL) DESC, (d2."status" = 'PROCESSED') DESC, d2."updatedAt" DESC, d2."id" ASC
  );

-- name: TransferRepoDocsToSharedForPromotion :execrows
UPDATE "Document"
SET "ownerUserId" = NULL,
    "updatedAt" = now()
WHERE "repositoryId" = $1
  AND "ownerUserId" IS NOT NULL;

-- name: GetUserRoleByID :one
SELECT "role" FROM "User" WHERE "id" = $1 LIMIT 1;

-- name: CheckUnhandledContentReport :one
SELECT "id" FROM "ContentReport"
WHERE "repositoryId" = $1 AND "reporterId" = $2 AND "handledAt" IS NULL
LIMIT 1;

-- name: CreateContentReport :one
INSERT INTO "ContentReport" ("id", "repositoryId", "reporterId", "reason", "detail", "createdAt")
VALUES ($1, $2, $3, $4, $5, now())
RETURNING "id";

-- name: GetEarliestImportRecordUser :one
SELECT "userId" FROM "ImportRecord"
WHERE "repositoryId" = $1
ORDER BY "createdAt" ASC, "id" ASC
LIMIT 1;

-- name: IsSolePersonalRepoOwner :one
SELECT (
  (
    EXISTS (SELECT 1 FROM "Document" d WHERE d."repositoryId" = $1 AND d."ownerUserId" = $2)
    OR EXISTS (SELECT 1 FROM "SavedRepo" sr WHERE sr."repositoryId" = $1 AND sr."userId" = $2)
  )
  AND NOT EXISTS (SELECT 1 FROM "Document" d2 WHERE d2."repositoryId" = $1 AND d2."ownerUserId" IS NOT NULL AND d2."ownerUserId" != $2)
  AND NOT EXISTS (SELECT 1 FROM "SavedRepo" sr2 WHERE sr2."repositoryId" = $1 AND sr2."userId" != $2)
)::boolean AS is_sole_owner;



