-- name: MCPLookupBookshelfRepo :one
-- owner/repo 精确等值（Go 侧 ResolveBookshelfRepo 已 ToLower 归一，存储行全小写）：
-- 消除 ILIKE 下划线/百分号通配逃逸，且可吃 (owner, repo) 索引。
WITH user_saved AS (
  SELECT sr."repositoryId", lower(r0.owner) AS owner_key, lower(r0.repo) AS repo_key
  FROM "SavedRepo" sr
  JOIN "Repository" r0 ON r0.id = sr."repositoryId"
  WHERE sr."userId" = sqlc.arg('userId')::text
)
SELECT r.id, r.owner, r.repo, r.branch, r.edition, r."semVerLabel", r."mcpStatus", r.category, r."isPublic", r."navTree", r."repoProfile", r."reviewLlm", r."gitSha", r."hasUpstreamUpdate", r."updatedAt"
FROM "Repository" r
JOIN "User" u ON u.id = sqlc.arg('userId')::text
WHERE r."mcpStatus" != 'PAUSED'
  AND NOT (r.id = ANY(COALESCE(u."disabledMcpRepoIds", '{}')))
  AND (
    EXISTS (SELECT 1 FROM user_saved us WHERE us."repositoryId" = r.id)
    OR (
      r."isPublic" = true
      AND EXISTS (
        SELECT 1 FROM user_saved us
        WHERE us.owner_key = lower(r.owner) AND us.repo_key = lower(r.repo)
      )
    )
  )
  AND (
    r.id = sqlc.arg('id')::text
    OR (r.owner = sqlc.arg('owner')::text AND r.repo = sqlc.arg('repo')::text)
  )
  AND (sqlc.arg('edition')::text = '' OR r.edition = sqlc.arg('edition')::text)
ORDER BY
  (CASE WHEN COALESCE(r."repoProfile"->>'translationOfRepositoryId', '') = '' THEN 0 ELSE 1 END) ASC,
  (CASE WHEN EXISTS (SELECT 1 FROM user_saved us WHERE us."repositoryId" = r.id) THEN 0 ELSE 1 END) ASC,
  r.edition ASC,
  r."updatedAt" DESC
LIMIT 1;

-- name: MCPLookupPublicApprovedRepo :one
-- Read-only fallback when a user explicitly addresses an approved public catalog repository
-- (owner/repo) not yet saved to their bookshelf; private or unapproved repos are never returned.
SELECT r.id, r.owner, r.repo, r.branch, r.edition, r."semVerLabel", r."mcpStatus", r.category, r."isPublic", r."navTree", r."repoProfile", r."reviewLlm", r."gitSha", r."hasUpstreamUpdate", r."updatedAt"
FROM "Repository" r
LEFT JOIN "User" u ON u.id = sqlc.arg('userId')::text
WHERE r."mcpStatus" != 'PAUSED'
  AND r."isPublic" = true
  AND r."reviewStatus" = 'APPROVED'
  AND NOT (r.id = ANY(COALESCE(u."disabledMcpRepoIds", '{}')))
  AND lower(r.owner) = sqlc.arg('owner')::text
  AND lower(r.repo) = sqlc.arg('repo')::text
  AND (sqlc.arg('edition')::text = '' OR r.edition = sqlc.arg('edition')::text)
ORDER BY
  (CASE WHEN COALESCE(r."repoProfile"->>'translationOfRepositoryId', '') = '' THEN 0 ELSE 1 END) ASC,
  r."updatedAt" DESC
LIMIT 1;

-- name: MCPFindConceptAcrossBookshelf :many
WITH user_saved AS (
  SELECT sr."repositoryId", lower(r0.owner) AS owner_key, lower(r0.repo) AS repo_key
  FROM "SavedRepo" sr
  JOIN "Repository" r0 ON r0.id = sr."repositoryId"
  WHERE sr."userId" = sqlc.arg('userId')::text
)
SELECT n.id as concept_id, n."conceptName", n.category, n."globalConceptId", n."headingPath",
       d.path as doc_path, r.id as repo_id, r.owner as repo_owner, r.repo as repo_name
FROM "TutorialConceptNode" n
JOIN "Repository" r ON n."repositoryId" = r.id
JOIN "User" u ON u.id = sqlc.arg('userId')::text
LEFT JOIN "Document" d ON n."documentId" = d.id
WHERE r."mcpStatus" != 'PAUSED'
  AND NOT (r.id = ANY(COALESCE(u."disabledMcpRepoIds", '{}')))
  AND COALESCE(r."repoProfile"->>'translationOfRepositoryId', '') = ''
  AND (
    EXISTS (SELECT 1 FROM user_saved us WHERE us."repositoryId" = r.id)
    OR (
      r."isPublic" = true
      AND EXISTS (
        SELECT 1 FROM user_saved us
        WHERE us.owner_key = lower(r.owner) AND us.repo_key = lower(r.repo)
      )
    )
  )
  AND (d."ownerUserId" IS NULL OR d."ownerUserId" = sqlc.arg('userId')::text)
  AND (
    n."conceptName" ILIKE '%' || sqlc.arg('query')::text || '%'
    OR n."principlesText" ILIKE '%' || sqlc.arg('query')::text || '%'
    OR n.summary ILIKE '%' || sqlc.arg('query')::text || '%'
  )
ORDER BY r.owner ASC, r.repo ASC, n."conceptName" ASC
LIMIT sqlc.arg('limit')::int;

-- name: MCPGlobalConceptsByIDs :many
SELECT id, "canonicalName", aliases FROM "GlobalConcept" WHERE id = ANY($1::text[]);
