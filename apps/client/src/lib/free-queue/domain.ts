import { createHash } from 'node:crypto';
import type { PrismaClient } from '@prisma/client';
import { generateText } from 'ai';
import { ENGINE_CONFIG } from '@/lib/config';
import { sanitizePromptText } from '@/lib/prompt-safety';
import type { RepoMeta } from '@/lib/scout/pipeline/repo-meta';
import { ApiError } from '@/lib/api/server/api-error';
import { getDynamicModel } from '@/lib/ai';
import { fastExtractJsonObject } from '@/lib/ai/salvage-structured';
import { tryDecryptApiKey } from '@/lib/crypto/api-key-cipher';
import { ignoreBestEffort } from '@/lib/best-effort';
import * as m from '@/paraglide/messages';
import {
  FREE_QUEUE_CUSTOM_PROMPT_MAX_CHARS,
  OFFICIAL_QUEUE_CURATOR_ID,
  OFFICIAL_QUEUE_STATUS,
  type FreeQueueDirectionKey,
  type FreeQueueItemDTO,
  type FreeQueueScheduleDTO,
  type OfficialQueueStatus,
} from '@/lib/schemas/free-queue';

export const FREE_QUEUE_TIMEZONE = 'Asia/Shanghai' as const;
export const FREE_QUEUE_UTC_OFFSET_MS = 8 * 60 * 60 * 1000;
export const FREE_QUEUE_PICK_HOUR = 6;
export const FREE_QUEUE_BATCH_SIZE = 3;
export const FREE_QUEUE_DAILY_USER_LIMIT = 1;

const HAN_CHAR_RE = /\p{Script=Han}/u;
const QUEUE_DESC_MAX_CHARS = 300;
const DESC_LOCALIZE_TIMEOUT_MS = 4_500;

export interface ShanghaiDayBounds {
  dateKey: string;
  startUtc: Date;
  endUtc: Date;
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

export interface QueueRowWithRelations {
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

export const REQUEST_SELECT = {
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

export function cleanDescSnippet(raw?: string | null): string | null {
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

export async function localizeRepoDescriptionViaPlatformModel(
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

export function toFreeQueueItemDTO(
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
