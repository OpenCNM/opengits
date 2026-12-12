import { z } from 'zod';
import { defineRoute, ok } from '@/lib/api/server/define-route';
import { ApiError } from '@/lib/api/server/api-error';
import { assert } from '@/lib/api/server/api-guards';
import { isEmergencyReadOnly } from '@/lib/gateway/policy';
import { ENGINE_CONFIG } from '@/lib/config';
import { executeTranslateEdition } from '@/lib/translate-edition/service';

export const dynamic = 'force-dynamic';

const translateEditionBodySchema = z.object({
  sourceRepositoryId: z.string().trim().min(1),
  targetLanguage: z.string().trim().min(1).max(40),
  focusDocPath: z.string().trim().max(500).optional(),
  model: z.string().trim().max(120).optional(),
});

export const POST = defineRoute({
  scope: 'POST /api/repos/translate-edition',
  auth: 'user',
  capability: 'repo:read',
  rateLimit: {
    limit: ENGINE_CONFIG.rateLimit.ingestMaxRequests,
    windowMs: ENGINE_CONFIG.rateLimit.ingestWindowMs,
    identifier: ({ userId }) => `translate-edition:${userId ?? 'anonymous'}`,
  },
  bodySchema: translateEditionBodySchema,
  handler: async ({ body, userId }) => {
    if (!userId) throw ApiError.unauthorized();
    assert(!(await isEmergencyReadOnly()), 'SERVICE_UNAVAILABLE');

    const result = await executeTranslateEdition(body, userId);
    return ok(result.data, result.status);
  },
});
