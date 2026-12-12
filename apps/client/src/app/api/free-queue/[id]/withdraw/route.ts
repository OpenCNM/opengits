import { defineRoute, ok } from '@/lib/api/server/define-route';
import { ENGINE_CONFIG } from '@/lib/config';
import { withdrawFreeQueueRequest } from '@/lib/free-queue/service';

export const dynamic = 'force-dynamic';

export const POST = defineRoute<{ id: string }>({
  scope: 'POST /api/free-queue/[id]/withdraw',
  auth: 'user',
  capability: 'user:self',
  rateLimit: {
    limit: ENGINE_CONFIG.rateLimit.freeQueueSubmitMaxRequests,
    windowMs: ENGINE_CONFIG.rateLimit.freeQueueSubmitWindowMs,
    identifier: ({ userId }) => `free-queue-withdraw:${userId ?? 'anon'}`,
  },
  handler: async ({ userId, params }) => {
    const result = await withdrawFreeQueueRequest(userId, params.id);
    return ok(result);
  },
});
