import type { PrismaClient } from '@prisma/client';
import { prisma } from '@/lib/db';
import { ENGINE_CONFIG } from '@/lib/config';
import {
  OFFICIAL_QUEUE_PROCESSING_STATUSES,
  OFFICIAL_QUEUE_STATUS,
  type FreeQueueBoardDTO,
  type FreeQueueQuotaDTO,
} from '@/lib/schemas/free-queue';
import {
  FREE_QUEUE_DAILY_USER_LIMIT,
  REQUEST_SELECT,
  cleanDescSnippet,
  computeNextScheduleWindow,
  encodeQueueDescription,
  getShanghaiDayBounds,
  localizeRepoDescriptionViaPlatformModel,
  parseQueueDescription,
  toFreeQueueItemDTO,
  type FreeQueueServiceDeps,
  type QueueRowWithRelations,
} from './domain';

const DESC_LOCALIZE_COOLDOWN_MS = 5 * 60_000;
const PUBLIC_BOARD_CACHE_TTL_MS = 3_000;
const descLocalizeFailureCooldown = new Map<string, number>();
const descLocalizeInFlight = new Set<string>();
const PROCESSING_STATUS_SET = new Set<string>(OFFICIAL_QUEUE_PROCESSING_STATUSES);

interface PublicBoardSnapshot {
  waitingRows: readonly QueueRowWithRelations[];
  processingRows: readonly QueueRowWithRelations[];
  completedRows: readonly QueueRowWithRelations[];
  waitingCount: number;
  processingCount: number;
  completedCount: number;
}

let publicBoardCache: {
  snapshot: PublicBoardSnapshot;
  expiresAt: number;
} | null = null;
let publicBoardInFlight: Promise<PublicBoardSnapshot> | null = null;
let publicBoardCacheGeneration = 0;

export function invalidateFreeQueueBoardCache(): void {
  publicBoardCacheGeneration += 1;
  publicBoardCache = null;
  publicBoardInFlight = null;
}

export async function computeUserQuota(
  db: PrismaClient,
  userId: string | null,
  now: Date
): Promise<FreeQueueQuotaDTO> {
  if (!userId) {
    return {
      usedToday: 0,
      limitPerDay: FREE_QUEUE_DAILY_USER_LIMIT,
      canSubmitToday: true,
      activeMyRequestId: null,
    };
  }
  const { startUtc, endUtc } = getShanghaiDayBounds(now);
  const [usedToday, activeWaiting] = await Promise.all([
    db.officialQueueRequest.count({
      where: {
        requesterId: userId,
        createdAt: { gte: startUtc, lt: endUtc },
        status: { not: OFFICIAL_QUEUE_STATUS.CANCELLED },
      },
    }),
    db.officialQueueRequest.findFirst({
      where: {
        requesterId: userId,
        status: OFFICIAL_QUEUE_STATUS.WAITING,
      },
      orderBy: { createdAt: 'desc' },
      select: { id: true },
    }),
  ]);

  return {
    usedToday,
    limitPerDay: FREE_QUEUE_DAILY_USER_LIMIT,
    canSubmitToday: usedToday < FREE_QUEUE_DAILY_USER_LIMIT,
    activeMyRequestId: activeWaiting?.id ?? null,
  };
}

const COMPLETED_VISIBLE_WHERE = {
  status: OFFICIAL_QUEUE_STATUS.COMPLETED,
  targetRepositoryId: { not: null },
  targetRepository: { isPublic: true },
};

async function fetchQueueStatusCounts(db: PrismaClient): Promise<{
  waitingCount: number;
  processingCount: number;
  completedCount: number;
}> {
  if (typeof db.officialQueueRequest.groupBy === 'function') {
    const grouped = await db.officialQueueRequest.groupBy({
      by: ['status'],
      where: {
        OR: [
          { status: { not: OFFICIAL_QUEUE_STATUS.COMPLETED } },
          COMPLETED_VISIBLE_WHERE,
        ],
      },
      _count: { _all: true },
    });
    let waitingCount = 0;
    let processingCount = 0;
    let completedCount = 0;
    for (const entry of grouped) {
      const count = entry._count._all;
      if (entry.status === OFFICIAL_QUEUE_STATUS.WAITING) {
        waitingCount += count;
      } else if (PROCESSING_STATUS_SET.has(entry.status)) {
        processingCount += count;
      } else if (entry.status === OFFICIAL_QUEUE_STATUS.COMPLETED) {
        completedCount += count;
      }
    }
    return { waitingCount, processingCount, completedCount };
  }

  // Fallback for minimal test fakes that omit Prisma's groupBy.
  const [waitingCount, processingCount, completedCount] = await Promise.all([
    db.officialQueueRequest.count({ where: { status: OFFICIAL_QUEUE_STATUS.WAITING } }),
    db.officialQueueRequest.count({ where: { status: { in: [...OFFICIAL_QUEUE_PROCESSING_STATUSES] } } }),
    db.officialQueueRequest.count({ where: COMPLETED_VISIBLE_WHERE }),
  ]);
  return { waitingCount, processingCount, completedCount };
}

async function fetchPublicBoardSnapshot(db: PrismaClient, limit: number): Promise<PublicBoardSnapshot> {
  const [waitingRows, processingRows, completedRows, counts] = await Promise.all([
    db.officialQueueRequest.findMany({
      where: { status: OFFICIAL_QUEUE_STATUS.WAITING },
      orderBy: [{ voteCount: 'desc' }, { createdAt: 'asc' }],
      take: limit,
      select: REQUEST_SELECT,
    }),
    db.officialQueueRequest.findMany({
      where: { status: { in: [...OFFICIAL_QUEUE_PROCESSING_STATUSES] } },
      orderBy: [{ claimedAt: 'desc' }, { updatedAt: 'desc' }],
      take: limit,
      select: REQUEST_SELECT,
    }),
    db.officialQueueRequest.findMany({
      where: COMPLETED_VISIBLE_WHERE,
      orderBy: [{ finishedAt: 'desc' }, { updatedAt: 'desc' }],
      take: limit,
      select: REQUEST_SELECT,
    }),
    fetchQueueStatusCounts(db),
  ]);

  return {
    waitingRows,
    processingRows,
    completedRows,
    waitingCount: counts.waitingCount,
    processingCount: counts.processingCount,
    completedCount: counts.completedCount,
  };
}

function getCachedPublicBoardSnapshot(db: PrismaClient, limit: number): Promise<PublicBoardSnapshot> {
  const nowMs = Date.now();
  if (publicBoardCache && nowMs < publicBoardCache.expiresAt) {
    return Promise.resolve(publicBoardCache.snapshot);
  }
  if (publicBoardInFlight) {
    return publicBoardInFlight;
  }

  // Track cache generation so a read that raced with a mutation never repopulates stale data.
  const generation = publicBoardCacheGeneration;
  const inflight = fetchPublicBoardSnapshot(db, limit)
    .then((snapshot) => {
      if (generation === publicBoardCacheGeneration) {
        publicBoardCache = {
          snapshot,
          expiresAt: Date.now() + PUBLIC_BOARD_CACHE_TTL_MS,
        };
      }
      return snapshot;
    })
    .finally(() => {
      if (publicBoardInFlight === inflight) {
        publicBoardInFlight = null;
      }
    });

  publicBoardInFlight = inflight;
  return inflight;
}

async function enrichQueueDescriptionsInBackground(
  db: PrismaClient,
  candidates: ReadonlyArray<Pick<QueueRowWithRelations, 'id' | 'owner' | 'repo' | 'description'>>,
  localizeFn: (
    owner: string,
    repo: string,
    rawDescription: string
  ) => Promise<{ zh: string; en: string } | null>,
  nowMs: number
): Promise<void> {
  // Claim row IDs synchronously before awaiting so concurrent reads never duplicate LLM calls.
  const claimed: Array<{
    id: string;
    owner: string;
    repo: string;
    sourceText: string;
  }> = [];

  for (const row of candidates) {
    if (descLocalizeInFlight.has(row.id)) continue;
    const parsed = parseQueueDescription(row.description);
    const sourceText = parsed.raw || parsed.en || parsed.zh;
    if (!sourceText) continue;
    descLocalizeInFlight.add(row.id);
    claimed.push({
      id: row.id,
      owner: row.owner,
      repo: row.repo,
      sourceText,
    });
  }

  if (claimed.length === 0) return;

  await Promise.all(
    claimed.map(async (item) => {
      try {
        const localized = await localizeFn(item.owner, item.repo, item.sourceText);
        if (!localized) {
          descLocalizeFailureCooldown.set(item.id, nowMs + DESC_LOCALIZE_COOLDOWN_MS);
          return;
        }
        const encoded = encodeQueueDescription({
          raw: item.sourceText,
          zh: localized.zh,
          en: localized.en,
        });
        if (!encoded) return;
        await db.officialQueueRequest.update({
          where: { id: item.id },
          data: { description: encoded },
        });
        descLocalizeFailureCooldown.delete(item.id);
        invalidateFreeQueueBoardCache();
      } catch (err) {
        descLocalizeFailureCooldown.set(item.id, nowMs + DESC_LOCALIZE_COOLDOWN_MS);
        console.warn('[FreeQueue] persist localized description warning:', err);
      } finally {
        descLocalizeInFlight.delete(item.id);
      }
    })
  );
}

export async function listFreeQueueBoard(
  viewerUserId: string | null,
  deps?: FreeQueueServiceDeps
): Promise<FreeQueueBoardDTO> {
  const db = deps?.db ?? prisma;
  const now = deps?.now ? deps.now() : new Date();
  const limit = ENGINE_CONFIG.pagination.freeQueueListLimit;
  const usePublicSnapshotCache = !deps?.db && !deps?.now;

  const [snapshot, quota] = await Promise.all([
    usePublicSnapshotCache
      ? getCachedPublicBoardSnapshot(db, limit)
      : fetchPublicBoardSnapshot(db, limit),
    computeUserQuota(db, viewerUserId, now),
  ]);

  const {
    waitingRows,
    processingRows,
    completedRows,
    waitingCount,
    processingCount,
    completedCount,
  } = snapshot;

  const allIds = [...waitingRows, ...processingRows, ...completedRows].map((r) => r.id);
  const votedIds = new Set<string>();
  if (viewerUserId && allIds.length > 0) {
    const votes = await db.officialQueueVote.findMany({
      where: { userId: viewerUserId, requestId: { in: allIds } },
      select: { requestId: true },
    });
    for (const v of votes) votedIds.add(v.requestId);
  }

  // Enrich legacy plain-text rows asynchronously so board reads never block on LLM latency.
  const localizeFn =
    deps?.localizeDescription ??
    ((owner: string, repo: string, rawDesc: string) =>
      localizeRepoDescriptionViaPlatformModel(db, owner, repo, rawDesc));
  const nowMs = now.getTime();
  const candidatesToEnrich = [...waitingRows, ...processingRows, ...completedRows]
    .filter((row) => {
      if (!row.description) return false;
      if (descLocalizeInFlight.has(row.id)) return false;
      const parsed = parseQueueDescription(row.description);
      const targetProfile =
        row.targetRepository?.repoProfile && typeof row.targetRepository.repoProfile === 'object'
          ? (row.targetRepository.repoProfile as Record<string, unknown>)
          : null;
      const hasZh = Boolean(
        parsed.zh || cleanDescSnippet(typeof targetProfile?.descriptionZh === 'string' ? targetProfile.descriptionZh : null)
      );
      const hasEn = Boolean(
        parsed.en || cleanDescSnippet(typeof targetProfile?.descriptionEn === 'string' ? targetProfile.descriptionEn : null)
      );
      if (hasZh && hasEn) return false;
      const retryAfter = descLocalizeFailureCooldown.get(row.id) ?? 0;
      return nowMs >= retryAfter;
    })
    .slice(0, 2);

  if (candidatesToEnrich.length > 0) {
    void enrichQueueDescriptionsInBackground(db, candidatesToEnrich, localizeFn, nowMs).catch((err) => {
      console.warn('[FreeQueue] background description enrichment failed:', err);
    });
  }

  return {
    waiting: waitingRows.map((row, idx) =>
      toFreeQueueItemDTO(row, { viewerUserId, votedIds, rank: idx + 1 })
    ),
    processing: processingRows.map((row) =>
      toFreeQueueItemDTO(row, { viewerUserId, votedIds, rank: null })
    ),
    completed: completedRows.map((row) =>
      toFreeQueueItemDTO(row, { viewerUserId, votedIds, rank: null })
    ),
    waitingCount,
    processingCount,
    completedCount,
    quota,
    schedule: computeNextScheduleWindow(now),
  };
}
