-- name: AcquireRepoAtlasLock :exec
SELECT pg_advisory_xact_lock(hashtextextended(@lock_key::text, 0));

-- name: ListRepoAtlasNodes :many
SELECT
  "id",
  "owner",
  "repo",
  "dirPath",
  "parentPath",
  "responsibility",
  "capabilities",
  "entryFiles",
  "subGroups",
  "dirStructHash",
  "verifiedSha",
  "confidence",
  "prevConfidence",
  "sourceEditions",
  "updatedAt"
FROM "RepoAtlasNode"
WHERE "owner" = $1 AND "repo" = $2
ORDER BY "dirPath" ASC;

-- name: GetRepoAtlasNodeByID :one
SELECT
  "id",
  "owner",
  "repo",
  "dirPath",
  "parentPath",
  "responsibility",
  "capabilities",
  "entryFiles",
  "subGroups",
  "dirStructHash",
  "verifiedSha",
  "confidence",
  "prevConfidence",
  "sourceEditions",
  "updatedAt"
FROM "RepoAtlasNode"
WHERE "id" = $1
LIMIT 1;

-- name: BatchUpsertRepoAtlasNodes :exec
INSERT INTO "RepoAtlasNode" (
  "id",
  "owner",
  "repo",
  "dirPath",
  "parentPath",
  "responsibility",
  "capabilities",
  "entryFiles",
  "subGroups",
  "dirStructHash",
  "verifiedSha",
  "confidence",
  "prevConfidence",
  "sourceEditions",
  "createdAt",
  "updatedAt"
)
SELECT
  u.id,
  @owner::text,
  @repo::text,
  u.dir_path,
  u.parent_path,
  u.responsibility,
  (SELECT COALESCE(array_agg(x), ARRAY[]::text[]) FROM jsonb_array_elements_text(u.capabilities_j) AS x),
  (SELECT COALESCE(array_agg(x), ARRAY[]::text[]) FROM jsonb_array_elements_text(u.entry_files_j) AS x),
  u.sub_groups,
  u.dir_struct_hash,
  u.verified_sha,
  u.confidence,
  u.prev_confidence,
  (SELECT COALESCE(array_agg(x), ARRAY[]::text[]) FROM jsonb_array_elements_text(u.source_editions_j) AS x),
  NOW(),
  NOW()
FROM (
  SELECT
    unnest(@ids::text[]) AS id,
    unnest(@dir_paths::text[]) AS dir_path,
    unnest(@parent_paths::text[]) AS parent_path,
    unnest(@responsibilities::text[]) AS responsibility,
    unnest(@capabilities_json::jsonb[]) AS capabilities_j,
    unnest(@entry_files_json::jsonb[]) AS entry_files_j,
    unnest(@sub_groups_list::jsonb[]) AS sub_groups,
    unnest(@dir_struct_hashes::text[]) AS dir_struct_hash,
    unnest(@verified_shas::text[]) AS verified_sha,
    unnest(@confidences::int4[]) AS confidence,
    unnest(@prev_confidences::int4[]) AS prev_confidence,
    unnest(@source_editions_json::jsonb[]) AS source_editions_j
) AS u
ON CONFLICT ("owner", "repo", "dirPath")
DO UPDATE SET
  "parentPath" = CASE WHEN EXCLUDED."parentPath" <> '' THEN EXCLUDED."parentPath" ELSE "RepoAtlasNode"."parentPath" END,
  "responsibility" = CASE
    WHEN "RepoAtlasNode"."confidence" >= 3 AND EXCLUDED."confidence" < 3 THEN "RepoAtlasNode"."responsibility"
    ELSE EXCLUDED."responsibility"
  END,
  "capabilities" = CASE
    WHEN "RepoAtlasNode"."confidence" >= 3 AND EXCLUDED."confidence" < 3 THEN "RepoAtlasNode"."capabilities"
    ELSE EXCLUDED."capabilities"
  END,
  "entryFiles" = CASE
    WHEN "RepoAtlasNode"."confidence" >= 3 AND EXCLUDED."confidence" < 3 THEN "RepoAtlasNode"."entryFiles"
    ELSE EXCLUDED."entryFiles"
  END,
  "subGroups" = CASE
    WHEN "RepoAtlasNode"."confidence" >= 3 AND EXCLUDED."confidence" < 3 THEN "RepoAtlasNode"."subGroups"
    ELSE EXCLUDED."subGroups"
  END,
  "dirStructHash" = CASE WHEN EXCLUDED."dirStructHash" <> '' THEN EXCLUDED."dirStructHash" ELSE "RepoAtlasNode"."dirStructHash" END,
  "verifiedSha" = CASE
    WHEN EXCLUDED."verifiedSha" <> '' AND EXCLUDED."confidence" >= "RepoAtlasNode"."confidence" THEN EXCLUDED."verifiedSha"
    ELSE "RepoAtlasNode"."verifiedSha"
  END,
  "confidence" = GREATEST("RepoAtlasNode"."confidence", EXCLUDED."confidence"),
  "prevConfidence" = CASE
    WHEN EXCLUDED."confidence" >= 3 AND "RepoAtlasNode"."confidence" < 3 THEN "RepoAtlasNode"."confidence"
    ELSE "RepoAtlasNode"."prevConfidence"
  END,
  "sourceEditions" = EXCLUDED."sourceEditions",
  "updatedAt" = NOW();

-- name: UpdateCuratedRepoAtlasNode :one
UPDATE "RepoAtlasNode"
SET
  "responsibility" = @responsibility::text,
  "capabilities" = @capabilities::text[],
  "entryFiles" = @entry_files::text[],
  "subGroups" = @sub_groups::jsonb,
  "confidence" = @confidence::int4,
  "prevConfidence" = @prev_confidence::int4,
  "updatedAt" = NOW()
WHERE "id" = @id::text
RETURNING
  "id",
  "owner",
  "repo",
  "dirPath",
  "parentPath",
  "responsibility",
  "capabilities",
  "entryFiles",
  "subGroups",
  "dirStructHash",
  "verifiedSha",
  "confidence",
  "prevConfidence",
  "sourceEditions",
  "updatedAt";

-- name: DeleteRepoAtlasNodeByID :one
DELETE FROM "RepoAtlasNode"
WHERE "id" = $1
RETURNING "owner", "repo";

-- name: DeleteOrphanRepoAtlasNodes :exec
DELETE FROM "RepoAtlasNode"
WHERE "owner" = $1
  AND "repo" = $2
  AND "confidence" < 3
  AND "dirPath" = ANY(@dir_paths::text[]);
