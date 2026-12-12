import { defineRoute, ok } from '@/lib/api/server/define-route';
import { ApiError } from '@/lib/api/server/api-error';
import { checkRateLimit } from '@/lib/rate-limit';

export const dynamic = 'force-dynamic';

export const POST = defineRoute<{ id: string }>({
  scope: 'POST /api/chapter-versions/[id]/pin',
  auth: 'user',
  capability: 'doc:write',
  handler: async ({ params, userId }) => {
    if (!userId) throw ApiError.unauthorized();
    if (!(await checkRateLimit(`version-pin:${userId}`, 10, 60_000))) {
      throw ApiError.tooManyRequests('操作过于频繁');
    }

    const { id } = params;
    const { pinChapterVersion, VersionMarketError } = await import('@/lib/update-market/versions');
    try {
      const result = await pinChapterVersion(id, userId);
      return ok(result);
    } catch (err) {
      if (err instanceof VersionMarketError) {
        throw new ApiError(err.code === 'NOT_FOUND' ? 404 : 403, err.message, { code: err.code });
      }
      throw err;
    }
  },
});
