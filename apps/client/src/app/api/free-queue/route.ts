import { defineRoute, ok } from '@/lib/api/server/define-route';
import { ENGINE_CONFIG } from '@/lib/config';
import { SubmitFreeQueueSchema } from '@/lib/schemas/free-queue';
import { listFreeQueueBoard, submitFreeQueueRequest } from '@/lib/free-queue/service';

export const dynamic = 'force-dynamic';

export const GET = defineRoute({
  scope: 'GET /api/free-queue',
  auth: 'public',
  capability: 'public-read',
  handler: async ({ userId }) => {
    const board = await listFreeQueueBoard(userId);
    return ok(board);
  },
});

export const POST = defineRoute({
  scope: 'POST /api/free-queue',
  auth: 'user',
  capability: 'user:self',
  bodySchema: SubmitFreeQueueSchema,
  rateLimit: {
    limit: ENGINE_CONFIG.rateLimit.freeQueueSubmitMaxRequests,
    windowMs: ENGINE_CONFIG.rateLimit.freeQueueSubmitWindowMs,
    identifier: ({ userId }) => `free-queue-submit:${userId ?? 'anon'}`,
  },
  handler: async ({ userId, body }) => {
    const result = await submitFreeQueueRequest(userId, body);
    return ok(result, result.action === 'created' ? 201 : 200);
  },
});
