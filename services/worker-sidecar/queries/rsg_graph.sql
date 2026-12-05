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
SELECT "edition", COALESCE("gitSha", '')::text AS "gitSha", "repoProfile"
FROM "Repository"
WHERE LOWER("owner") = LOWER(sqlc.arg(owner))
  AND LOWER("repo") = LOWER(sqlc.arg(repo))
  AND "repoProfile" IS NOT NULL
ORDER BY (COALESCE("gitSha", '') = sqlc.arg('gitSha')::text) DESC, "updatedAt" DESC;
