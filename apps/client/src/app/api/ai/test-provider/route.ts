import { z } from 'zod';
import { tryDecryptApiKey } from '@/lib/crypto/api-key-cipher';
import { callSidecar } from '@/lib/sidecar-client';
import { isPublicHttpEndpoint } from '@/lib/url-inspector';
import { getLlmProtocolAdapter, ProviderProbeError } from '@/lib/ai/protocol-adapters';
import { defineRoute, ok } from '@/lib/api/server/define-route';
import { ApiError } from '@/lib/api/server/api-error';

const TestProviderSchema = z.object({
  name: z.string().optional(),
  baseUrl: z.string().min(1, 'Base URL is required').refine(isPublicHttpEndpoint, 'Base URL cannot point to private or loopback addresses'),
  apiKey: z.string().optional(),
  providerKey: z.string().optional(),
  apiFormat: z.enum(['openai', 'anthropic']).default('openai'),
  model: z.string().min(1, 'Model name is required'),
});

const ERROR_RULES: Array<{ status?: number; pattern?: RegExp; code: string; message: string }> = [
  { status: 401, code: 'INVALID_API_KEY', message: 'API key authentication failed' },
  { status: 403, code: 'ACCESS_FORBIDDEN', message: 'Provider denied access to this model' },
  { status: 404, code: 'BASE_URL_NOT_FOUND', message: 'Base URL endpoint not found (404)' },
  { status: 429, code: 'QUOTA_EXCEEDED', message: 'Provider quota exceeded or rate limited (429)' },
  { pattern: /unauthorized|incorrect api key|invalid_api_key/i, code: 'INVALID_API_KEY', message: 'API key authentication failed' },
  { pattern: /ENOTFOUND|ECONNREFUSED|fetch failed|timeout/i, code: 'CONNECTION_FAILED', message: 'Cannot connect to Base URL' },
  { pattern: /model_not_found|does not exist/i, code: 'MODEL_NOT_FOUND', message: 'Specified model not found' },
];

function resolveFriendlyError(err: unknown): { code: string; message: string; detail?: string } {
  const raw = err instanceof Error ? err.message : String(err);
  const status = extractErrorStatus(err);
  const byStatus = status !== undefined ? ERROR_RULES.find((r) => r.status === status) : undefined;
  const matched = byStatus ?? ERROR_RULES.find((r) => r.pattern?.test(raw));
  if (!matched) {
    return { code: 'PROVIDER_TEST_FAILED', message: raw };
  }
  return { code: matched.code, message: matched.message, detail: raw };
}

function extractErrorStatus(err: unknown): number | undefined {
  if (err instanceof ProviderProbeError) return err.status;
  if (err instanceof Error && 'statusCode' in err && typeof err.statusCode === 'number') {
    return err.statusCode;
  }
  return undefined;
}

export const POST = defineRoute({
  scope: 'POST /api/ai/test-provider',
  auth: 'user',
  capability: 'user:self',
  bodySchema: TestProviderSchema,
  handler: async ({ body, userId }) => {
    if (!userId) throw ApiError.unauthorized();

    const { baseUrl, apiKey, providerKey, apiFormat, model } = body;
    const sanitizedBaseUrl = baseUrl.trim().replace(/\/+$/, '');
    const sanitizedModel = model.trim();

    let sanitizedApiKey = apiKey?.trim() || '';
    let cloudCipherDecryptFailed = false;
    if (!sanitizedApiKey && providerKey) {
      try {
        const res = await callSidecar<{ ok: boolean; apiKey?: string }>(
          '/v1/user/model-providers/get-cipher',
          { userId, providerKey },
          { label: 'ai/test-provider /v1/user/model-providers/get-cipher' }
        );
        if (res.apiKey) {
          const decrypted = tryDecryptApiKey(res.apiKey);
          if (decrypted) {
            sanitizedApiKey = decrypted;
          } else {
            cloudCipherDecryptFailed = true;
          }
        }
      } catch (err) {
        console.warn('[test-provider] failed to resolve stored API key:', err);
        sanitizedApiKey = '';
      }
    }
    if (!sanitizedApiKey) {
      if (cloudCipherDecryptFailed) {
        throw ApiError.fromCode('KEY_DECRYPT_FAILED');
      }
      throw ApiError.badRequest('apiKey: API Key is required (none found in cloud config)', { code: 'MISSING_API_KEY' });
    }

    const adapter = getLlmProtocolAdapter(apiFormat);
    const startTime = Date.now();

    try {
      const result = await adapter.probeHealth({
        baseUrl: sanitizedBaseUrl,
        apiKey: sanitizedApiKey,
        model: sanitizedModel,
      });

      const latencyMs = Date.now() - startTime;

      return ok({ latencyMs, message: result.message, preview: result.preview });
    } catch (err: unknown) {
      const { code, message, detail } = resolveFriendlyError(err);
      const { sanitizeLogPayload } = await import('@/lib/crypto/sanitize-log-payload');
      throw new ApiError(400, message, { code, detail: sanitizeLogPayload(detail) });
    }
  },
});
