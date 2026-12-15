import { z } from 'zod';
import { prisma } from '@/lib/db';
import { defineRoute, ok } from '@/lib/api/server/define-route';
import { ApiError } from '@/lib/api/server/api-error';
import { assert, assertFound } from '@/lib/api/server/api-guards';
import { checkDocumentAccess } from '@/lib/auth-utils';

export const maxDuration = 300;
export const dynamic = 'force-dynamic';

export const POST = defineRoute({
  scope: 'POST /api/chapter-versions',
  auth: 'user',
  capability: 'repo:read',
  rateLimit: {
    limit: 5,
    windowMs: 600_000,
    identifier: ({ userId }) => `retranslate:${userId}`,
  },
  bodySchema: z.object({ documentId: z.string().min(1) }),
  handler: async ({ body, userId }) => {
    assertFound(
      await prisma.document.findUnique({
        where: { id: body.documentId },
        select: { id: true },
      })
    );

    assert(await checkDocumentAccess(body.documentId, userId), 'FORBIDDEN');

    const { resolveActiveUserModel } = await import('@/lib/ai/user-model-resolver');
    assert(await resolveActiveUserModel(userId), 'NO_MODEL');

    const { retranslateChapter, VersionMarketError } = await import('@/lib/update-market/versions');
    try {
      const { versionId } = await retranslateChapter(body.documentId, userId);
      return ok({ versionId });
    } catch (err) {
      if (err instanceof VersionMarketError) {
        throw ApiError.fromCode(err.code === 'NOT_FOUND' ? 'NOT_FOUND' : 'CONFLICT', { detail: err.message });
      }
      const message = err instanceof Error ? err.message : '';
      if (message.includes('L0-R')) {
        throw ApiError.fromCode('CONFLICT', { detail: message });
      }
      throw err;
    }
  },
});

export const GET = defineRoute({
  scope: 'GET /api/chapter-versions',
  auth: 'public',
  capability: 'repo:read',
  handler: async ({ request, userId }) => {
    const url = new URL(request.url);
    const documentId = url.searchParams.get('documentId')?.trim();
    if (!documentId) {
      throw ApiError.badRequest('documentId is required');
    }

    const hasAccess = await checkDocumentAccess(documentId, userId ?? undefined);
    if (!hasAccess) {
      throw ApiError.forbidden('Forbidden');
    }

    const { callSidecar } = await import('@/lib/sidecar-client');
    const res = await callSidecar<{
      ok: boolean;
      versions?: unknown[];
      error?: string;
    }>(
      '/v1/chapter-versions/list',
      {
        documentId,
        userId: userId ?? undefined,
        accessScope: { viewerUserId: userId ?? undefined },
      },
      { label: 'chapter-versions /v1/chapter-versions/list', timeoutMs: 5_000 }
    );

    if (!res.ok || !res.versions) {
      throw ApiError.internal(res.error || 'Failed to list chapter versions');
    }

    return ok({ versions: res.versions });
  },
});
