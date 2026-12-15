-- name: GetRepoSemanticGraph :one
SELECT "id", "owner", "repo", "gitSha", "payload", "symbolCount", "updatedAt"
FROM "RepoSemanticGraph"
WHERE "owner" = $1 AND "repo" = $2 AND "gitSha" = $3
LIMIT 1;

-- name: UpsertRepoSemanticGraph :exec
INSERT INTO "RepoSemanticGraph" ("id", "owner", "repo", "gitSha", "payload", "symbolCount", "createdAt", "updatedAt")
VALUES ($1, $2, $3, $4, $5, $6, NOW(), NOW())
ON CONFLICT ("owner", "repo", "gitSha")
DO UPDATE SET
  "payload" = EXCLUDED."payload",
  "symbolCount" = EXCLUDED."symbolCount",
  "updatedAt" = NOW();

-- name: GetRepositoryCuratedProfile :one
SELECT "repoProfile"
FROM "Repository"
WHERE LOWER("owner") = LOWER(sqlc.arg(owner)) AND LOWER("repo") = LOWER(sqlc.arg(repo))
ORDER BY "updatedAt" DESC
LIMIT 1;

-- name: GetRepositoryCuratedProfiles :many
SELECT "edition",
       COALESCE("gitSha", '')::text AS "gitSha",
       jsonb_build_object('codeClusters', "repoProfile"->'codeClusters')::jsonb AS "repoProfile"
FROM "Repository"
WHERE LOWER("owner") = LOWER(sqlc.arg(owner))
  AND LOWER("repo") = LOWER(sqlc.arg(repo))
  AND "repoProfile" IS NOT NULL
ORDER BY (COALESCE("gitSha", '') = sqlc.arg('gitSha')::text) DESC, "updatedAt" DESC;

-- name: CanReadRepositoryByOwnerRepo :one
SELECT EXISTS (
  SELECT 1 FROM "Repository" r
  WHERE LOWER(r."owner") = LOWER(sqlc.arg('owner')::text)
    AND LOWER(r."repo") = LOWER(sqlc.arg('repo')::text)
    AND (
      sqlc.arg('gitSha')::text = ''
      OR LOWER(COALESCE(r."gitSha", '')) = LOWER(sqlc.arg('gitSha')::text)
      OR NOT EXISTS (
        SELECT 1 FROM "Repository" r2
        WHERE LOWER(r2."owner") = LOWER(sqlc.arg('owner')::text)
          AND LOWER(r2."repo") = LOWER(sqlc.arg('repo')::text)
          AND LOWER(COALESCE(r2."gitSha", '')) = LOWER(sqlc.arg('gitSha')::text)
      )
    )
    AND (
      r."isPublic" = true
      OR (
        sqlc.narg('viewerUserId')::text IS NOT NULL
        AND EXISTS (
          SELECT 1 FROM "SavedRepo" sr
          WHERE sr."repositoryId" = r."id"
            AND sr."userId" = sqlc.narg('viewerUserId')::text
        )
      )
    )
)::boolean AS allowed;
