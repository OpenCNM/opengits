import { ADVISORY_LOCK_PREFIX } from '@/lib/generated/contracts';
import { prisma } from '@/lib/db';
import { ENGINE_CONFIG } from '@/lib/config';
import { inspectGithubUrl } from '@/lib/url-inspector';
import { canonicalizeRepo } from '@/lib/repo-dedup';
import { fetchRepoMeta, type RepoMeta } from '@/lib/scout/pipeline/repo-meta';
import { ScoutPipelineError } from '@/lib/scout/pipeline/types';
import { ApiError } from '@/lib/api/server/api-error';
import * as m from '@/paraglide/messages';
import {
  OFFICIAL_QUEUE_STATUS,
  type SubmitFreeQueueInput,
  type SubmitFreeQueueResponseDTO,
  type ToggleFreeQueueVoteResponseDTO,
  type WithdrawFreeQueueResponseDTO,
} from '@/lib/schemas/free-queue';
import {
  FREE_QUEUE_DAILY_USER_LIMIT,
  REQUEST_SELECT,
  cleanDescSnippet,
  computeDirectionFingerprint,
  encodeQueueDescription,
  getShanghaiDayBounds,
  localizeRepoDescriptionViaPlatformModel,
  normalizePrefixFilter,
  resolveDirectionMapping,
  toFreeQueueItemDTO,
  type FreeQueueServiceDeps,
} from './domain';
import { computeUserQuota, invalidateFreeQueueBoardCache } from './board';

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
        if (typeof tx.$executeRaw === 'function') {
          await tx.$executeRaw`SELECT pg_advisory_xact_lock(hashtext(${`${ADVISORY_LOCK_PREFIX.FREE_QUEUE_VOTE}${activeMatch.id}`}))`;
        }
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
    // Per-user transaction advisory lock serializes concurrent quota checks against ReadCommitted races.
    await tx.$executeRaw`SELECT pg_advisory_xact_lock(hashtext(${`${ADVISORY_LOCK_PREFIX.FREE_QUEUE_USER}${userId}`}))`;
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
    if (typeof tx.$executeRaw === 'function') {
      // Serialize per-request vote count recomputation so concurrent voters cannot lose updates.
      await tx.$executeRaw`SELECT pg_advisory_xact_lock(hashtext(${`${ADVISORY_LOCK_PREFIX.FREE_QUEUE_VOTE}${requestId}`}))`;
    }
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

  const updated = await db.officialQueueRequest.updateMany({
    where: {
      id: requestId,
      requesterId: userId,
      status: OFFICIAL_QUEUE_STATUS.WAITING,
    },
    data: { status: OFFICIAL_QUEUE_STATUS.CANCELLED },
  });
  if (updated.count === 0) {
    throw ApiError.fromCode('CONFLICT', {
      message: '该请求已进入官方转录或已完成，无法撤销',
    });
  }

  invalidateFreeQueueBoardCache();
  const quota = await computeUserQuota(db, userId, now);
  return {
    requestId,
    status: OFFICIAL_QUEUE_STATUS.CANCELLED,
    quota,
  };
}
