-- CreateTable
CREATE TABLE "RepoAtlasNode" (
    "id" TEXT NOT NULL,
    "owner" TEXT NOT NULL,
    "repo" TEXT NOT NULL,
    "dirPath" TEXT NOT NULL,
    "parentPath" TEXT NOT NULL DEFAULT '',
    "responsibility" TEXT NOT NULL DEFAULT '',
    "capabilities" TEXT[] DEFAULT ARRAY[]::TEXT[],
    "entryFiles" TEXT[] DEFAULT ARRAY[]::TEXT[],
    "subGroups" JSONB NOT NULL DEFAULT '[]'::jsonb,
    "dirStructHash" TEXT NOT NULL DEFAULT '',
    "verifiedSha" TEXT NOT NULL DEFAULT '',
    "confidence" INTEGER NOT NULL DEFAULT 0,
    "needsRefresh" BOOLEAN NOT NULL DEFAULT false,
    "sourceEditions" TEXT[] DEFAULT ARRAY[]::TEXT[],
    "fileCount" INTEGER NOT NULL DEFAULT 0,
    "loc" INTEGER NOT NULL DEFAULT 0,
    "createdAt" TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updatedAt" TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "RepoAtlasNode_pkey" PRIMARY KEY ("id")
);

-- CreateIndex
CREATE UNIQUE INDEX "RepoAtlasNode_owner_repo_dirPath_key" ON "RepoAtlasNode"("owner", "repo", "dirPath");

-- CreateIndex
CREATE INDEX "RepoAtlasNode_owner_repo_idx" ON "RepoAtlasNode"("owner", "repo");
