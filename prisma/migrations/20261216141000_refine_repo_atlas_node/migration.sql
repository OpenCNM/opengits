-- Drop redundant index (covered by unique index leftmost prefix on (owner, repo, dirPath))
DROP INDEX IF EXISTS "RepoAtlasNode_owner_repo_idx";

-- Drop derivable/materialized columns (Zero-Materialization) and add prevConfidence + CHECK constraints
ALTER TABLE "RepoAtlasNode"
  DROP COLUMN IF EXISTS "needsRefresh",
  DROP COLUMN IF EXISTS "fileCount",
  DROP COLUMN IF EXISTS "loc",
  ADD COLUMN IF NOT EXISTS "prevConfidence" INTEGER NOT NULL DEFAULT 0,
  ADD CONSTRAINT "RepoAtlasNode_confidence_check" CHECK ("confidence" BETWEEN 0 AND 3),
  ADD CONSTRAINT "RepoAtlasNode_prevConfidence_check" CHECK ("prevConfidence" BETWEEN 0 AND 3);
