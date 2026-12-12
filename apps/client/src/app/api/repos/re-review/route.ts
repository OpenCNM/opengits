import { z } from 'zod';
import { prisma } from '@/lib/db';
import { defineRoute, ok } from '@/lib/api/server/define-route';
import { ApiError } from '@/lib/api/server/api-error';
import { reviewTutorialByUser } from '@/lib/review/user-review';
import {
  createReviewHistoryItem,
  appendReviewHistory,
  extractHistoricalContext,
} from '@/lib/review/history';
import { callSidecar } from '@/lib/sidecar-client';
import { verifyRepoMutationAccess } from '@/lib/auth-utils';
import { invalidateWebL1Projection } from '@/lib/docs/web-outline-projection';
import { notifyClientRevalidate } from '@/lib/review/publish-fanout';
import { PUBLIC_HOME_CACHE_TAG } from '@/lib/home/public-home-data';

const ReReviewInputSchema = z.object({
  repositoryId: z.string().optional(),
  owner: z.string().optional(),
  repo: z.string().optional(),
  edition: z.string().optional(),
  appealFocus: z.string().optional(),
});

export const POST = defineRoute({
  scope: 'POST /api/repos/re-review',
  auth: 'user',
  capability: 'repo:write',
  rateLimit: {
    limit: 6,
    windowMs: 3_600_000,
    identifier: ({ userId }) => `re-review:${userId ?? 'anonymous'}`,
  },
  bodySchema: ReReviewInputSchema,
  handler: async ({ body, userId }) => {
    if (!userId) throw ApiError.unauthorized();

    let targetRepo: any = null;
    if (body.repositoryId) {
      targetRepo = await prisma.repository.findUnique({
        where: { id: body.repositoryId },
      });
    } else if (body.owner && body.repo) {
      const edition = body.edition ?? '';
      targetRepo = await prisma.repository.findFirst({
        where: {
          owner: { equals: body.owner.trim(), mode: 'insensitive' },
          repo: { equals: body.repo.trim(), mode: 'insensitive' },
          edition: edition === '' ? '' : edition,
        },
      });
    }

    if (!targetRepo) {
      throw ApiError.notFound('未找到对应的教程版本');
    }

    const profile = (targetRepo.repoProfile ?? {}) as Record<string, unknown>;
    const isOwner = await verifyRepoMutationAccess(targetRepo, userId);

    if (!isOwner) {
      throw ApiError.forbidden('仅教程所有者或维护者拥有申请重评权限');
    }

    // Atomically reserve 1 appeal slot BEFORE the slow LLM call so concurrent requests cannot bypass the 3-appeal cap.
    const reservedRows = await prisma.$queryRaw<Array<{ remaining: number }>>`
      UPDATE "Repository"
      SET "repoProfile" = jsonb_set(
            COALESCE("repoProfile", '{}'::jsonb),
            '{reviewAppealsRemaining}',
            to_jsonb(COALESCE(("repoProfile"->>'reviewAppealsRemaining')::int, 3) - 1),
            true
          ),
          "updatedAt" = NOW()
      WHERE "id" = ${targetRepo.id}
        AND COALESCE(("repoProfile"->>'reviewAppealsRemaining')::int, 3) > 0
      RETURNING ("repoProfile"->>'reviewAppealsRemaining')::int AS remaining
    `;

    if (reservedRows.length === 0) {
      throw ApiError.badRequest('该版本已达申请重新评分的上限次数（最多 3 次机会）');
    }
    const nextRemaining = reservedRows[0].remaining;

    const refundAppealSlot = async () => {
      await prisma.$executeRaw`
        UPDATE "Repository"
        SET "repoProfile" = jsonb_set(
              COALESCE("repoProfile", '{}'::jsonb),
              '{reviewAppealsRemaining}',
              to_jsonb(COALESCE(("repoProfile"->>'reviewAppealsRemaining')::int, 0) + 1),
              true
            ),
            "updatedAt" = NOW()
        WHERE "id" = ${targetRepo.id}
      `.catch((refundErr) => {
        console.warn('[re-review] failed to refund reserved appeal slot:', refundErr);
      });
    };

    const historicalContext = extractHistoricalContext(
      targetRepo.reviewLlm,
      'owner_manual',
      body.appealFocus
    );

    let userReviewRes: Awaited<ReturnType<typeof reviewTutorialByUser>>;
    try {
      userReviewRes = await reviewTutorialByUser(targetRepo.id, userId, {
        appealFocus: body.appealFocus,
        historicalContext,
      });
    } catch (err) {
      await refundAppealSlot();
      throw err;
    }

    const newReview = userReviewRes.review;
    if (newReview.unavailable) {
      await refundAppealSlot();
      throw ApiError.badRequest(newReview.concerns?.[0] || '重评通道暂不可用，请稍后重试');
    }

    const previousScore =
      typeof targetRepo.reviewLlm === 'object' && targetRepo.reviewLlm !== null
        ? ((targetRepo.reviewLlm as Record<string, unknown>).overallScore as number | undefined)
        : undefined;

    const historyItem = createReviewHistoryItem({
      trigger: 'owner_manual',
      operatorId: userId,
      operatorRole: 'owner',
      keyOrigin: 'user',
      model: userReviewRes.model,
      provider: userReviewRes.provider,
      previousScore,
      newScore: newReview.overallScore,
      reason: body.appealFocus?.trim() || '所有者对当前教学画像提出复核诉求',
      reviewResult: newReview,
    });

    const latestRepo = await prisma.repository.findUnique({
      where: { id: targetRepo.id },
      select: { repoProfile: true },
    });
    const latestProfile = ((latestRepo?.repoProfile ?? profile) || {}) as Record<string, unknown>;
    const updatedProfile = appendReviewHistory(
      {
        ...latestProfile,
        reviewAppealsRemaining: nextRemaining,
        lastAppealedAt: historyItem.timestamp,
        lastAppealFocus: historyItem.reason,
      },
      historyItem
    );

    const safetyFlagged = Boolean(newReview.safetyFlag);
    await callSidecar(
      '/v1/repos/patch',
      {
        id: targetRepo.id,
        reviewLlm: newReview,
        repoProfile: updatedProfile,
        touchReviewedAt: true,
        ...(safetyFlagged
          ? {
              isPublic: false,
              reviewStatus: 'PENDING',
              clearPublishedAt: true,
            }
          : {}),
      },
      { label: 're-review-repo-patch' }
    );

    if (safetyFlagged) {
      invalidateWebL1Projection(targetRepo.id);
      await notifyClientRevalidate([PUBLIC_HOME_CACHE_TAG], [targetRepo.id]);
    }

    return ok({
      success: true,
      reviewLlm: newReview,
      demotedForSafety: safetyFlagged,
      reviewAppealsRemaining: nextRemaining,
      overallScore: newReview.overallScore,
      historyItem,
      message: safetyFlagged
        ? '重评检测到潜在安全风险，已撤回至待复核队列'
        : `重评已完成，当前评分 ${newReview.overallScore} 分，已记录审评过程与原因，消耗个人模型流量`,
    });
  },
});
