import { createHash } from 'node:crypto';
import type { PrismaClient } from '@prisma/client';
import { generateText } from 'ai';
import { prisma } from '@/lib/db';
import { ENGINE_CONFIG } from '@/lib/config';
import { inspectGithubUrl } from '@/lib/url-inspector';
import { canonicalizeRepo } from '@/lib/repo-dedup';
import { sanitizePromptText } from '@/lib/prompt-safety';
import { fetchRepoMeta, type RepoMeta } from '@/lib/scout/pipeline/repo-meta';
import { ScoutPipelineError } from '@/lib/scout/pipeline/types';
import { ApiError } from '@/lib/api/server/api-error';
import { getDynamicModel } from '@/lib/ai';
import { fastExtractJsonObject } from '@/lib/ai/salvage-structured';
import { tryDecryptApiKey } from '@/lib/crypto/api-key-cipher';
import { ignoreBestEffort } from '@/lib/best-effort';
import * as m from '@/paraglide/messages';
import {
  FREE_QUEUE_CUSTOM_PROMPT_MAX_CHARS,
  OFFICIAL_QUEUE_CURATOR_ID,
  OFFICIAL_QUEUE_PROCESSING_STATUSES,
  OFFICIAL_QUEUE_STATUS,
  type FreeQueueBoardDTO,
  type FreeQueueDirectionKey,
  type FreeQueueItemDTO,
  type FreeQueueQuotaDTO,
  type FreeQueueScheduleDTO,
  type OfficialQueueStatus,
  type SubmitFreeQueueInput,
  type SubmitFreeQueueResponseDTO,
  type ToggleFreeQueueVoteResponseDTO,
  type WithdrawFreeQueueResponseDTO,
} from '@/lib/schemas/free-queue';

export const FREE_QUEUE_TIMEZONE = 'Asia/Shanghai' as const;
export const FREE_QUEUE_UTC_OFFSET_MS = 8 * 60 * 60 * 1000;
export const FREE_QUEUE_PICK_HOUR = 6;
export const FREE_QUEUE_BATCH_SIZE = 3;
export const FREE_QUEUE_DAILY_USER_LIMIT = 1;

export interface ShanghaiDayBounds {
  dateKey: string;
  startUtc: Date;
  endUtc: Date;
}

export function getShanghaiDayBounds(now: Date = new Date()): ShanghaiDayBounds {
  const shifted = new Date(now.getTime() + FREE_QUEUE_UTC_OFFSET_MS);
  const year = shifted.getUTCFullYear();
  const month = shifted.getUTCMonth();
  const day = shifted.getUTCDate();
  const dateKey = `${year}-${String(month + 1).padStart(2, '0')}-${String(day).padStart(2, '0')}`;
  const startUtcMs = Date.UTC(year, month, day, 0, 0, 0, 0) - FREE_QUEUE_UTC_OFFSET_MS;
  const endUtcMs = startUtcMs + 24 * 60 * 60 * 1000;
  return {
    dateKey,
    startUtc: new Date(startUtcMs),
    endUtc: new Date(endUtcMs),
  };
}

export function computeNextScheduleWindow(
  now: Date = new Date(),
  pickHour: number = FREE_QUEUE_PICK_HOUR,
  batchSize: number = FREE_QUEUE_BATCH_SIZE
): FreeQueueScheduleDTO {
  const shifted = new Date(now.getTime() + FREE_QUEUE_UTC_OFFSET_MS);
  const year = shifted.getUTCFullYear();
  const month = shifted.getUTCMonth();
  const day = shifted.getUTCDate();

  let targetUtcMs = Date.UTC(year, month, day, pickHour, 0, 0, 0) - FREE_QUEUE_UTC_OFFSET_MS;
  if (now.getTime() >= targetUtcMs) {
    targetUtcMs += 24 * 60 * 60 * 1000;
  }

  return {
    nextRunAt: new Date(targetUtcMs).toISOString(),
    remainingMs: Math.max(0, targetUtcMs - now.getTime()),
    batchSize,
    pickHour,
    timezone: FREE_QUEUE_TIMEZONE,
  };
}

export interface ResolvedFreeQueueDirection {
  directionKey: FreeQueueDirectionKey;
  teachingDepth: 'overview' | 'standard' | 'deep';
  transcriptionPreset: 'standard' | 'deep' | 'cheatsheet';
  customPrompt: string;
}

export interface ParsedQueueDescription {
  raw: string | null;
  zh: string | null;
  en: string | null;
}

const HAN_CHAR_RE = /\p{Script=Han}/u;
const QUEUE_DESC_MAX_CHARS = 300;
const DESC_LOCALIZE_TIMEOUT_MS = 4_500;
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

function cleanDescSnippet(raw?: string | null): string | null {
  if (typeof raw !== 'string') return null;
  const cleaned = raw.replace(/\s+/g, ' ').trim();
  return cleaned ? cleaned.slice(0, QUEUE_DESC_MAX_CHARS) : null;
}

export function encodeQueueDescription(input: {
  raw?: string | null;
  zh?: string | null;
  en?: string | null;
}): string | null {
  const raw = cleanDescSnippet(input.raw);
  const zh = cleanDescSnippet(input.zh);
  const en = cleanDescSnippet(input.en);
  if (!raw && !zh && !en) return null;
  if (!zh && !en) return raw;
  return JSON.stringify({
    ...(zh ? { zh } : {}),
    ...(en ? { en } : {}),
    ...(raw ? { raw } : {}),
  });
}

export function parseQueueDescription(stored?: string | null): ParsedQueueDescription {
  if (typeof stored !== 'string') {
    return { raw: null, zh: null, en: null };
  }
  const trimmed = stored.trim();
  if (!trimmed) {
    return { raw: null, zh: null, en: null };
  }
  if (trimmed.startsWith('{')) {
    try {
      const parsed = JSON.parse(trimmed) as Record<string, unknown>;
      if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
        const zh = cleanDescSnippet(typeof parsed.zh === 'string' ? parsed.zh : null);
        const en = cleanDescSnippet(typeof parsed.en === 'string' ? parsed.en : null);
        const raw = cleanDescSnippet(typeof parsed.raw === 'string' ? parsed.raw : null) || en || zh;
        if (zh || en || raw) {
          return { raw, zh, en };
        }
      }
    } catch {
      ignoreBestEffort();
    }
  }
  const hasHan = HAN_CHAR_RE.test(trimmed);
  return {
    raw: trimmed,
    zh: hasHan ? trimmed : null,
    en: hasHan ? null : trimmed,
  };
}

async function localizeRepoDescriptionViaPlatformModel(
  db: PrismaClient,
  owner: string,
  repo: string,
  rawDescription: string
): Promise<{ zh: string; en: string } | null> {
  const cleanedRaw = cleanDescSnippet(rawDescription);
  if (!cleanedRaw) return null;

  // Fast path: reuse bilingual description if this repo already exists in the catalog.
  try {
    const existingRepo = await db.repository.findFirst({
      where: { owner, repo },
      select: { repoProfile: true },
    });
    if (existingRepo?.repoProfile && typeof existingRepo.repoProfile === 'object') {
      const profile = existingRepo.repoProfile as Record<string, unknown>;
      const existingZh = cleanDescSnippet(typeof profile.descriptionZh === 'string' ? profile.descriptionZh : null);
      const existingEn = cleanDescSnippet(typeof profile.descriptionEn === 'string' ? profile.descriptionEn : null);
      if (existingZh && existingEn) {
        return { zh: existingZh, en: existingEn };
      }
    }
  } catch (err) {
    console.warn('[FreeQueue] fast repoProfile description lookup warning:', err);
  }

  let reviewConfig: {
    isEnabled: boolean;
    provider: string;
    baseUrl: string;
    model: string;
    apiKeyEncrypted: string;
  } | null = null;
  try {
    reviewConfig = await db.platformReviewConfig.findUnique({
      where: { id: 'singleton' },
      select: {
        isEnabled: true,
        provider: true,
        baseUrl: true,
        model: true,
        apiKeyEncrypted: true,
      },
    });
  } catch (err) {
    console.warn('[FreeQueue] platformReviewConfig lookup warning:', err);
    return null;
  }

  if (!reviewConfig?.isEnabled || !reviewConfig.apiKeyEncrypted || !reviewConfig.model) {
    return null;
  }
  const apiKey = tryDecryptApiKey(reviewConfig.apiKeyEncrypted);
  if (!apiKey) return null;

  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    const model = getDynamicModel({
      provider: reviewConfig.provider,
      modelId: reviewConfig.model,
      apiKey,
      baseURL: reviewConfig.baseUrl || undefined,
    });
    const prompt = [
      `Translate and concisely summarize this GitHub repository description for "${owner}/${repo}" into natural Simplified Chinese and English (one concise sentence each, keep proper product/brand names as-is).`,
      `Return strictly a JSON object: {"zh":"...","en":"..."}`,
      `Source description: ${cleanedRaw}`,
    ].join('\n');

    const res = await Promise.race([
      generateText({
        model,
        prompt,
        maxOutputTokens: 1024,
      }),
      new Promise<never>((_, reject) => {
        timer = setTimeout(() => reject(new Error('FreeQueue description localization timeout')), DESC_LOCALIZE_TIMEOUT_MS);
      }),
    ]);

    const extracted = fastExtractJsonObject(res.text || '') as Record<string, unknown> | undefined;
    const zh = cleanDescSnippet(typeof extracted?.zh === 'string' ? extracted.zh : null);
    const en = cleanDescSnippet(typeof extracted?.en === 'string' ? extracted.en : null);
    if (!zh && !en) return null;
    return {
      zh: zh || cleanedRaw,
      en: en || cleanedRaw,
    };
  } catch (err) {
    console.warn(`[FreeQueue] description localization skipped for ${owner}/${repo}:`, err);
    return null;
  } finally {
    if (timer) clearTimeout(timer);
  }
}

export function normalizePrefixFilter(raw?: string | null): string {
  if (!raw) return '';
  return raw
    .trim()
    .replace(/\\/g, '/')
    .replace(/^\/+|\/+$/g, '')
    .replace(/\/{2,}/g, '/');
}

export function resolveDirectionMapping(
  directionKey: FreeQueueDirectionKey,
  rawCustomPrompt?: string | null
): ResolvedFreeQueueDirection {
  const trimmedCustom = (rawCustomPrompt || '').trim();
  const sanitizedCustom = trimmedCustom
    ? sanitizePromptText(trimmedCustom.slice(0, FREE_QUEUE_CUSTOM_PROMPT_MAX_CHARS)).trim()
    : '';

  switch (directionKey) {
    case 'overview':
      return {
        directionKey: 'overview',
        teachingDepth: 'overview',
        transcriptionPreset: 'standard',
        customPrompt: '',
      };
    case 'deep':
      return {
        directionKey: 'deep',
        teachingDepth: 'deep',
        transcriptionPreset: 'deep',
        customPrompt: '',
      };
    case 'cheatsheet':
      return {
        directionKey: 'cheatsheet',
        teachingDepth: 'standard',
        transcriptionPreset: 'cheatsheet',
        customPrompt: '',
      };
    case 'custom':
      if (!sanitizedCustom) {
        throw ApiError.fromCode('VALIDATION_ERROR', {
          message: m.free_queue_err_custom_prompt_required(),
        });
      }
      return {
        directionKey: 'custom',
        teachingDepth: 'standard',
        transcriptionPreset: 'standard',
        customPrompt: sanitizedCustom,
      };
    case 'standard':
    default:
      return {
        directionKey: 'standard',
        teachingDepth: 'standard',
        transcriptionPreset: 'standard',
        customPrompt: '',
      };
  }
}

export function computeDirectionFingerprint(input: {
  owner: string;
  repo: string;
  branch: string;
  prefixFilter?: string | null;
  targetLanguage: string;
  directionKey: FreeQueueDirectionKey;
  customPrompt?: string | null;
}): string {
  const normalizedPrompt = (input.customPrompt || '')
    .trim()
    .toLowerCase()
    .replace(/\s+/g, ' ');
  const raw = [
    input.owner.trim().toLowerCase(),
    input.repo.trim().toLowerCase(),
    input.branch.trim() || ENGINE_CONFIG.defaultBranch,
    normalizePrefixFilter(input.prefixFilter).toLowerCase(),
    input.targetLanguage.trim().toLowerCase() || 'zh-cn',
    input.directionKey,
    normalizedPrompt,
  ].join('|');

  return createHash('sha256').update(raw).digest('hex').slice(0, 32);
}

interface QueueRowWithRelations {
  id: string;
  requesterId: string;
  owner: string;
  repo: string;
  branch: string;
  prefixFilter: string;
  targetLanguage: string;
  directionKey: string;
  teachingDepth: string;
  transcriptionPreset: string;
  customPrompt: string;
  starCount: number;
  description: string | null;
  voteCount: number;
  status: string;
  batchDate: string | null;
  claimedAt: Date | null;
  targetEdition: string | null;
  outlineAttempts: number;
  healerAttempts: number;
  progressStep: string | null;
  processedChapters: number;
  totalChapters: number;
  lastError: string | null;
  finishedAt: Date | null;
  createdAt: Date;
  requester: {
    id: string;
    name: string | null;
    image: string | null;
  };
  targetRepository?: {
    repoProfile: unknown;
  } | null;
}

function toFreeQueueItemDTO(
  row: QueueRowWithRelations,
  opts: {
    viewerUserId: string | null;
    votedIds: Set<string>;
    rank: number | null;
  }
): FreeQueueItemDTO {
  const isMine = Boolean(opts.viewerUserId && row.requesterId === opts.viewerUserId);
  const isOfficial = row.requesterId === OFFICIAL_QUEUE_CURATOR_ID;
  const status = row.status as OfficialQueueStatus;
  const docUrl =
    status === OFFICIAL_QUEUE_STATUS.COMPLETED
      ? `/docs/${row.owner}/${row.repo}${
          row.targetEdition ? `?edition=${encodeURIComponent(row.targetEdition)}` : ''
        }`
      : null;

  const parsedDesc = parseQueueDescription(row.description);
  const targetProfile =
    row.targetRepository?.repoProfile && typeof row.targetRepository.repoProfile === 'object'
      ? (row.targetRepository.repoProfile as Record<string, unknown>)
      : null;
  const targetDescZh = cleanDescSnippet(
    typeof targetProfile?.descriptionZh === 'string' ? targetProfile.descriptionZh : null
  );
  const targetDescEn = cleanDescSnippet(
    typeof targetProfile?.descriptionEn === 'string' ? targetProfile.descriptionEn : null
  );
  const targetDescRaw = cleanDescSnippet(
    typeof targetProfile?.description === 'string' ? targetProfile.description : null
  );

  return {
    id: row.id,
    owner: row.owner,
    repo: row.repo,
    branch: row.branch,
    prefixFilter: row.prefixFilter,
    targetLanguage: row.targetLanguage,
    directionKey: (row.directionKey as FreeQueueDirectionKey) || 'standard',
    teachingDepth: row.teachingDepth,
    transcriptionPreset: row.transcriptionPreset,
    customPrompt: row.customPrompt,
    starCount: row.starCount,
    description: parsedDesc.raw || targetDescRaw || targetDescEn || targetDescZh,
    descriptionZh: parsedDesc.zh || targetDescZh,
    descriptionEn: parsedDesc.en || targetDescEn,
    voteCount: row.voteCount,
    status,
    rank: opts.rank,
    isTopCandidate: opts.rank !== null && opts.rank <= FREE_QUEUE_BATCH_SIZE,
    hasVoted: opts.votedIds.has(row.id),
    isMine,
    isOfficial,
    canWithdraw: isMine && status === OFFICIAL_QUEUE_STATUS.WAITING,
    progressStep: row.progressStep,
    processedChapters: row.processedChapters,
    totalChapters: row.totalChapters,
    outlineAttempts: row.outlineAttempts,
    healerAttempts: row.healerAttempts,
    lastError: row.lastError,
    batchDate: row.batchDate,
    docUrl,
    requester: isOfficial
      ? {
          id: row.requester.id,
          name: null,
          image: null,
        }
      : {
          id: row.requester.id,
          name: row.requester.name,
          image: row.requester.image,
        },
    createdAt: row.createdAt.toISOString(),
    claimedAt: row.claimedAt ? row.claimedAt.toISOString() : null,
    finishedAt: row.finishedAt ? row.finishedAt.toISOString() : null,
  };
}

const REQUEST_SELECT = {
  id: true,
  requesterId: true,
  owner: true,
  repo: true,
  branch: true,
  prefixFilter: true,
  targetLanguage: true,
  directionKey: true,
  teachingDepth: true,
  transcriptionPreset: true,
  customPrompt: true,
  starCount: true,
  description: true,
  voteCount: true,
  status: true,
  batchDate: true,
  claimedAt: true,
  targetEdition: true,
  outlineAttempts: true,
  healerAttempts: true,
  progressStep: true,
  processedChapters: true,
  totalChapters: true,
  lastError: true,
  finishedAt: true,
  createdAt: true,
  requester: {
    select: {
      id: true,
      name: true,
      image: true,
    },
  },
  targetRepository: {
    select: {
      repoProfile: true,
    },
  },
} as const;

export interface FreeQueueServiceDeps {
  db?: PrismaClient;
  now?: () => Date;
  probeRepoMeta?: (owner: string, repo: string, userId: string) => Promise<RepoMeta>;
  localizeDescription?: (
    owner: string,
    repo: string,
    rawDescription: string
  ) => Promise<{ zh: string; en: string } | null>;
}

async function computeUserQuota(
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

async function fetchQueueStatusCounts(db: PrismaClient): Promise<{
  waitingCount: number;
  processingCount: number;
  completedCount: number;
}> {
  if (typeof db.officialQueueRequest.groupBy === 'function') {
    const grouped = await db.officialQueueRequest.groupBy({
      by: ['status'],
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
    db.officialQueueRequest.count({ where: { status: OFFICIAL_QUEUE_STATUS.COMPLETED } }),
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
      where: { status: OFFICIAL_QUEUE_STATUS.COMPLETED },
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

export async function submitFreeQueueRequest(
  userId: string,
  input: SubmitFreeQueueInput,
  deps?: FreeQueueServiceDeps
): Promise<SubmitFreeQueueResponseDTO> {
  const db = deps?.db ?? prisma;
  const now = deps?.now ? deps.now() : new Date();

  const inspection = inspectGithubUrl(input.repoUrl.trim());
  if (
    !inspection.isValid ||
    inspection.resourceType === 'web-doc' ||
    !inspection.owner ||
    !inspection.repo
  ) {
    throw ApiError.fromCode('VALIDATION_ERROR', {
      message: m.free_queue_err_invalid_github_url(),
    });
  }

  const canonical = canonicalizeRepo(inspection.owner, inspection.repo);
  const owner = canonical.owner.toLowerCase();
  const repo = canonical.repo.toLowerCase();
  const resolvedDirection = resolveDirectionMapping(input.directionKey, input.customPrompt);
  const prefixFilter = normalizePrefixFilter(input.prefixFilter || inspection.filePath || '');
  const targetLanguage = input.targetLanguage.trim() || 'zh-CN';

  let meta: RepoMeta;
  try {
    if (deps?.probeRepoMeta) {
      meta = await deps.probeRepoMeta(owner, repo, userId);
    } else {
      const res = await fetchRepoMeta(owner, repo, userId);
      meta = res.meta;
    }
  } catch (err) {
    if (err instanceof ScoutPipelineError) {
      if (
        err.scoutStatus === 'NOT_FOUND' ||
        err.scoutStatus === 'FORBIDDEN' ||
        err.httpStatus === 404 ||
        err.httpStatus === 403
      ) {
        throw ApiError.fromCode('NOT_FOUND', {
          message: m.free_queue_err_repo_not_found(),
        });
      }
      if (err.scoutStatus === 'RATE_LIMITED' || err.httpStatus === 429) {
        throw ApiError.fromCode('RATE_LIMITED', {
          message: 'GitHub 接口请求过于频繁，请稍后重试',
        });
      }
      throw ApiError.fromCode('VALIDATION_ERROR', {
        message: err.displayError || '无法探测该 GitHub 仓库，请稍后重试',
      });
    }
    throw err;
  }

  const branch = (inspection.explicitBranch || meta.defaultBranch || ENGINE_CONFIG.defaultBranch).trim();
  const directionFingerprint = computeDirectionFingerprint({
    owner,
    repo,
    branch,
    prefixFilter,
    targetLanguage,
    directionKey: resolvedDirection.directionKey,
    customPrompt: resolvedDirection.customPrompt,
  });

  const activeMatch = await db.officialQueueRequest.findFirst({
    where: {
      directionFingerprint,
      status: {
        in: [
          OFFICIAL_QUEUE_STATUS.WAITING,
          OFFICIAL_QUEUE_STATUS.OUTLINE_RUNNING,
          OFFICIAL_QUEUE_STATUS.INGEST_RUNNING,
          OFFICIAL_QUEUE_STATUS.TRANSCRIBING,
        ],
      },
    },
    select: REQUEST_SELECT,
  });

  if (activeMatch) {
    let voteAdded = false;
    let updatedRow = activeMatch;

    if (activeMatch.status === OFFICIAL_QUEUE_STATUS.WAITING) {
      const res = await db.$transaction(async (tx) => {
        const existingVote = await tx.officialQueueVote.findUnique({
          where: { requestId_userId: { requestId: activeMatch.id, userId } },
          select: { id: true },
        });
        if (!existingVote) {
          await tx.officialQueueVote.create({
            data: { requestId: activeMatch.id, userId },
          });
          const count = await tx.officialQueueVote.count({
            where: { requestId: activeMatch.id },
          });
          const updated = await tx.officialQueueRequest.update({
            where: { id: activeMatch.id },
            data: { voteCount: count },
            select: REQUEST_SELECT,
          });
          return { voteAdded: true, row: updated };
        }
        return { voteAdded: false, row: activeMatch };
      });
      voteAdded = res.voteAdded;
      updatedRow = res.row;
      if (voteAdded) {
        invalidateFreeQueueBoardCache();
      }
    }

    const quota = await computeUserQuota(db, userId, now);
    const votedIds = new Set<string>([updatedRow.id]);
    return {
      action: 'coalesced',
      voteAdded,
      item: toFreeQueueItemDTO(updatedRow, { viewerUserId: userId, votedIds, rank: null }),
      quota,
    };
  }

  let encodedDescription: string | null = meta.description ? cleanDescSnippet(meta.description) : null;
  if (encodedDescription) {
    const localizeFn =
      deps?.localizeDescription ??
      ((o: string, r: string, rawDesc: string) =>
        localizeRepoDescriptionViaPlatformModel(db, o, r, rawDesc));
    const localized = await localizeFn(owner, repo, encodedDescription);
    if (localized) {
      encodedDescription = encodeQueueDescription({
        raw: encodedDescription,
        zh: localized.zh,
        en: localized.en,
      });
    }
  }

  const { startUtc, endUtc } = getShanghaiDayBounds(now);
  const createdRow = await db.$transaction(async (tx) => {
    const usedToday = await tx.officialQueueRequest.count({
      where: {
        requesterId: userId,
        createdAt: { gte: startUtc, lt: endUtc },
        status: { not: OFFICIAL_QUEUE_STATUS.CANCELLED },
      },
    });
    if (usedToday >= FREE_QUEUE_DAILY_USER_LIMIT) {
      throw ApiError.fromCode('RATE_LIMITED', {
        message: m.free_queue_err_quota_exceeded(),
      });
    }

    const reqRow = await tx.officialQueueRequest.create({
      data: {
        requesterId: userId,
        owner,
        repo,
        branch,
        prefixFilter,
        targetLanguage,
        directionKey: resolvedDirection.directionKey,
        teachingDepth: resolvedDirection.teachingDepth,
        transcriptionPreset: resolvedDirection.transcriptionPreset,
        customPrompt: resolvedDirection.customPrompt,
        directionFingerprint,
        starCount: meta.starCount || 0,
        description: encodedDescription,
        voteCount: 1,
        status: OFFICIAL_QUEUE_STATUS.WAITING,
        createdAt: now,
      },
      select: REQUEST_SELECT,
    });

    await tx.officialQueueVote.create({
      data: { requestId: reqRow.id, userId },
    });

    return reqRow;
  });

  invalidateFreeQueueBoardCache();
  const quota = await computeUserQuota(db, userId, now);
  return {
    action: 'created',
    voteAdded: true,
    item: toFreeQueueItemDTO(createdRow, {
      viewerUserId: userId,
      votedIds: new Set([createdRow.id]),
      rank: null,
    }),
    quota,
  };
}

export async function toggleFreeQueueVote(
  userId: string,
  requestId: string,
  deps?: FreeQueueServiceDeps
): Promise<ToggleFreeQueueVoteResponseDTO> {
  const db = deps?.db ?? prisma;

  const result = await db.$transaction(async (tx) => {
    const target = await tx.officialQueueRequest.findUnique({
      where: { id: requestId },
      select: { id: true, status: true },
    });
    if (!target) {
      throw ApiError.fromCode('NOT_FOUND', { message: '队列请求不存在' });
    }
    if (target.status !== OFFICIAL_QUEUE_STATUS.WAITING) {
      throw ApiError.fromCode('CONFLICT', {
        message: '该请求已离开排队阶段，无法修改点赞',
      });
    }

    const existing = await tx.officialQueueVote.findUnique({
      where: { requestId_userId: { requestId, userId } },
      select: { id: true },
    });

    let hasVoted: boolean;
    if (existing) {
      await tx.officialQueueVote.delete({ where: { id: existing.id } });
      hasVoted = false;
    } else {
      await tx.officialQueueVote.create({ data: { requestId, userId } });
      hasVoted = true;
    }

    const voteCount = await tx.officialQueueVote.count({ where: { requestId } });
    await tx.officialQueueRequest.update({
      where: { id: requestId },
      data: { voteCount },
    });

    return { requestId, hasVoted, voteCount };
  });

  invalidateFreeQueueBoardCache();
  return result;
}

export async function withdrawFreeQueueRequest(
  userId: string,
  requestId: string,
  deps?: FreeQueueServiceDeps
): Promise<WithdrawFreeQueueResponseDTO> {
  const db = deps?.db ?? prisma;
  const now = deps?.now ? deps.now() : new Date();

  const target = await db.officialQueueRequest.findUnique({
    where: { id: requestId },
    select: { id: true, requesterId: true, status: true },
  });
  if (!target) {
    throw ApiError.fromCode('NOT_FOUND', { message: '队列请求不存在' });
  }
  if (target.requesterId !== userId) {
    throw ApiError.fromCode('FORBIDDEN', { message: '仅发起人本人可撤销该排队请求' });
  }
  if (target.status !== OFFICIAL_QUEUE_STATUS.WAITING) {
    throw ApiError.fromCode('CONFLICT', {
      message: '该请求已进入官方转录或已完成，无法撤销',
    });
  }

  await db.officialQueueRequest.update({
    where: { id: requestId },
    data: { status: OFFICIAL_QUEUE_STATUS.CANCELLED },
  });

  invalidateFreeQueueBoardCache();
  const quota = await computeUserQuota(db, userId, now);
  return {
    requestId,
    status: OFFICIAL_QUEUE_STATUS.CANCELLED,
    quota,
  };
}
