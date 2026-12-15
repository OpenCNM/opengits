import { z } from 'zod';
import { prisma } from '@/lib/db';
import { checkRateLimit } from '@/lib/rate-limit';
import { REPORT_REASONS } from '@/lib/review/config';
import { callSidecar } from '@/lib/sidecar-client';
import { defineRoute, ok } from '@/lib/api/server/define-route';
import { ApiError } from '@/lib/api/server/api-error';

const reportSchema = z.object({
  repositoryId: z.string().min(1).optional(),
  owner: z.string().min(1).optional(),
  repo: z.string().min(1).optional(),
  reason: z.enum(REPORT_REASONS),
  detail: z.string().trim().max(300).optional(),
}).refine((d) => Boolean(d.repositoryId || (d.owner && d.repo)), {
  message: 'repositoryId or owner+repo is required',
});

export const POST = defineRoute({
  scope: 'POST /api/reports',
  auth: 'user',
  capability: 'user:self',
  bodySchema: reportSchema,
  handler: async ({ body, userId }) => {
    if (!userId) throw ApiError.unauthorized();

    if (!(await checkRateLimit(`report:${userId}`, 3, 60000))) {
      throw ApiError.tooManyRequests('举报过于频繁，请稍后再试', { code: 'RATE_LIMITED' });
    }

    const { repositoryId, owner, repo, reason, detail } = body;

    const repository = repositoryId
      ? await prisma.repository.findFirst({
          where: { id: repositoryId, isPublic: true },
          select: { id: true, isPublic: true },
        })
      : await prisma.repository.findFirst({
          where: {
            owner: { equals: owner!, mode: 'insensitive' },
            repo: { equals: repo!, mode: 'insensitive' },
            isPublic: true,
          },
          select: { id: true, isPublic: true },
        });
    if (!repository) {
      throw ApiError.notFound('Repository not found');
    }

    const reportRes = await callSidecar<{
      ok: boolean;
      alreadyReported?: boolean;
      reportId?: string;
    }>(
      '/v1/reports/create',
      {
        repositoryId: repository.id,
        reporterId: userId,
        reason,
        detail: detail || null,
      },
      { label: 'create-content-report' }
    );
    if (reportRes.alreadyReported) {
      return ok({ alreadyReported: true, message: '你已举报过该教程，管理员处理中。' });
    }

    return ok({ message: '举报已提交，管理员将尽快处理。' });
  },
});
