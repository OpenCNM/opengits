import { defineRoute, ok } from '@/lib/api/server/define-route';
import { ENGINE_CONFIG } from '@/lib/config';
import { toggleFreeQueueVote } from '@/lib/free-queue/service';

export const dynamic = 'force-dynamic';

export const POST = defineRoute<{ id: string }>({
  scope: 'POST /api/free-queue/[id]/vote',
  auth: 'user',
  capability: 'user:self',
  rateLimit: {
    limit: ENGINE_CONFIG.rateLimit.freeQueueVoteMaxRequests,
    windowMs: ENGINE_CONFIG.rateLimit.freeQueueVoteWindowMs,
    identifier: ({ userId }) => `free-queue-vote:${userId ?? 'anon'}`,
  },
  handler: async ({ userId, params }) => {
    const result = await toggleFreeQueueVote(userId, params.id);
    return ok(result);
  },
});
