import { z } from 'zod';
import { defineRoute, ok } from '@/lib/api/server/define-route';
import { ApiError } from '@/lib/api/server/api-error';
import { callSidecar } from '@/lib/sidecar-client';

const pinSchema = z.object({
  repositoryId: z.string().min(1),
  isPinned: z.boolean().optional(),
});

interface SidecarPinResponse {
  ok: boolean;
  pinnedRepoIds: string[];
}

export const POST = defineRoute({
  scope: 'POST /api/repositories/pin',
  auth: 'user',
  capability: 'user:self',
  bodySchema: pinSchema,
  handler: async ({ body, userId }) => {
    if (!userId) throw ApiError.unauthorized();
    const { repositoryId, isPinned } = body;

    const res = await callSidecar<SidecarPinResponse>(
      '/v1/user/pin',
      { userId, repositoryId, isPinned },
      { label: 'user-pin /v1/user/pin', timeoutMs: 5_000 }
    );

    return ok({
      pinnedRepoIds: res.pinnedRepoIds,
    });
  },
});
