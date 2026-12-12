-- CreateTable
CREATE TABLE "OfficialQueueRequest" (
    "id" TEXT NOT NULL,
    "requesterId" TEXT NOT NULL,
    "owner" TEXT NOT NULL,
    "repo" TEXT NOT NULL,
    "branch" TEXT NOT NULL DEFAULT 'main',
    "prefixFilter" TEXT NOT NULL DEFAULT '',
    "targetLanguage" TEXT NOT NULL DEFAULT 'zh-CN',
    "directionKey" TEXT NOT NULL DEFAULT 'standard',
    "teachingDepth" TEXT NOT NULL DEFAULT 'standard',
    "transcriptionPreset" TEXT NOT NULL DEFAULT 'standard',
    "customPrompt" TEXT NOT NULL DEFAULT '',
    "directionFingerprint" TEXT NOT NULL,
    "starCount" INTEGER NOT NULL DEFAULT 0,
    "description" TEXT,
    "voteCount" INTEGER NOT NULL DEFAULT 1,
    "status" TEXT NOT NULL DEFAULT 'WAITING',
    "batchDate" TEXT,
    "claimedAt" TIMESTAMP(3),
    "resolvedSha" TEXT,
    "cachedOutline" JSONB,
    "localImportJobId" TEXT,
    "localRepositoryId" TEXT,
    "targetRepositoryId" TEXT,
    "targetEdition" TEXT,
    "outlineAttempts" INTEGER NOT NULL DEFAULT 0,
    "ingestAttempts" INTEGER NOT NULL DEFAULT 0,
    "healerAttempts" INTEGER NOT NULL DEFAULT 0,
    "progressStep" TEXT,
    "processedChapters" INTEGER NOT NULL DEFAULT 0,
    "totalChapters" INTEGER NOT NULL DEFAULT 0,
    "lastError" TEXT,
    "finishedAt" TIMESTAMP(3),
    "createdAt" TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updatedAt" TIMESTAMP(3) NOT NULL,

    CONSTRAINT "OfficialQueueRequest_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "OfficialQueueVote" (
    "id" TEXT NOT NULL,
    "requestId" TEXT NOT NULL,
    "userId" TEXT NOT NULL,
    "createdAt" TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "OfficialQueueVote_pkey" PRIMARY KEY ("id")
);

-- CreateIndex
CREATE INDEX "OfficialQueueRequest_status_voteCount_createdAt_idx" ON "OfficialQueueRequest"("status", "voteCount" DESC, "createdAt" ASC);

-- CreateIndex
CREATE INDEX "OfficialQueueRequest_requesterId_createdAt_idx" ON "OfficialQueueRequest"("requesterId", "createdAt");

-- CreateIndex
CREATE INDEX "OfficialQueueRequest_directionFingerprint_status_idx" ON "OfficialQueueRequest"("directionFingerprint", "status");

-- CreateIndex
CREATE INDEX "OfficialQueueRequest_targetRepositoryId_idx" ON "OfficialQueueRequest"("targetRepositoryId");

-- CreateIndex
CREATE INDEX "OfficialQueueVote_userId_idx" ON "OfficialQueueVote"("userId");

-- CreateIndex
CREATE UNIQUE INDEX "OfficialQueueVote_requestId_userId_key" ON "OfficialQueueVote"("requestId", "userId");

-- AddForeignKey
ALTER TABLE "OfficialQueueRequest" ADD CONSTRAINT "OfficialQueueRequest_requesterId_fkey" FOREIGN KEY ("requesterId") REFERENCES "User"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "OfficialQueueRequest" ADD CONSTRAINT "OfficialQueueRequest_targetRepositoryId_fkey" FOREIGN KEY ("targetRepositoryId") REFERENCES "Repository"("id") ON DELETE SET NULL ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "OfficialQueueVote" ADD CONSTRAINT "OfficialQueueVote_requestId_fkey" FOREIGN KEY ("requestId") REFERENCES "OfficialQueueRequest"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "OfficialQueueVote" ADD CONSTRAINT "OfficialQueueVote_userId_fkey" FOREIGN KEY ("userId") REFERENCES "User"("id") ON DELETE CASCADE ON UPDATE CASCADE;

