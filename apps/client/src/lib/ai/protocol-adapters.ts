import { createOpenAI } from '@ai-sdk/openai';
import { createOpenAICompatible } from '@ai-sdk/openai-compatible';
import { generateText } from 'ai';
import { fetch as nativeFetch } from 'undici';
import { ignoreBestEffort } from '@/lib/best-effort';
import { safeExternalFetch, SafeExternalFetchError } from '@/lib/security/safe-external-fetch';

export type LlmApiFormat = 'openai' | 'anthropic';

export interface CreateAdapterModelParams {
  modelId: string;
  apiKey: string;
  baseUrl?: string;
}

export interface ProbeProviderHealthParams {
  baseUrl: string;
  apiKey: string;
  model: string;
}

export interface ProbeProviderHealthResult {
  message: string;
  preview?: string;
}

export class ProviderProbeError extends Error {
  readonly status?: number;

  constructor(message: string, status?: number) {
    super(message);
    this.name = 'ProviderProbeError';
    this.status = status;
  }
}

export interface LlmProtocolAdapter {
  readonly format: LlmApiFormat;
  createModel(params: CreateAdapterModelParams): ReturnType<ReturnType<typeof createOpenAI>['chat']> | ReturnType<ReturnType<typeof createOpenAICompatible>>;
  probeHealth(params: ProbeProviderHealthParams): Promise<ProbeProviderHealthResult>;
  isThinkingParamCompatError(message: string): boolean;
}

function toProviderProbeError(err: unknown): ProviderProbeError {
  if (err instanceof ProviderProbeError) return err;
  if (err instanceof SafeExternalFetchError) return new ProviderProbeError(err.message, 400);
  const message = err instanceof Error ? err.message : String(err);
  const status =
    err instanceof Error && 'statusCode' in err && typeof err.statusCode === 'number'
      ? err.statusCode
      : undefined;
  return new ProviderProbeError(message, status);
}

const THINKING_COMPAT_PATTERN =
  /reasoning_effort|reasoningEffort|enable_thinking|thinking.*budget|始终思考|不支持关闭思考/i;

const OpenAIProtocolAdapter: LlmProtocolAdapter = {
  format: 'openai',

  createModel({ modelId, apiKey, baseUrl }) {
    // Bypass Next.js globalThis.fetch SSE buffering with undici native fetch;
    // custom baseURLs use openai-compatible so reasoning_content deltas are preserved.
    const nativeFetchTyped = (async (...a: Parameters<typeof globalThis.fetch>) => {
      const res = await (nativeFetch as unknown as (...args: Parameters<typeof globalThis.fetch>) => Promise<Response>)(...a);
      return res;
    }) as unknown as typeof globalThis.fetch;

    const cleanBaseUrl = (baseUrl || '').trim().replace(/\/+$/, '');
    if (cleanBaseUrl) {
      const compatible = createOpenAICompatible({
        name: 'compatible',
        apiKey: apiKey.trim(),
        baseURL: cleanBaseUrl,
        fetch: nativeFetchTyped,
        supportsStructuredOutputs: true,
      });
      return compatible(modelId);
    }

    const customOpenAI = createOpenAI({
      apiKey: apiKey.trim(),
      fetch: nativeFetchTyped,
    });
    return customOpenAI.chat(modelId);
  },

  async probeHealth({ baseUrl, apiKey, model }) {
    const customProvider = createOpenAI({
      apiKey,
      baseURL: baseUrl,
      fetch: ((url, init) => safeExternalFetch(url, { ...(init ?? {}), timeoutMs: 15000 })) as typeof globalThis.fetch,
    });

    const aiModel = customProvider.chat(model);
    try {
      const textResult = await generateText({
        model: aiModel,
        prompt: 'Say OK',
      });
      return {
        message: 'Connection successful, model responded',
        preview: textResult.text?.trim() || 'OK',
      };
    } catch (err) {
      throw toProviderProbeError(err);
    }
  },

  isThinkingParamCompatError(message: string) {
    return THINKING_COMPAT_PATTERN.test(message);
  },
};

const AnthropicProtocolAdapter: LlmProtocolAdapter = {
  format: 'anthropic',

  createModel({ modelId, apiKey, baseUrl }) {
    // Fallback to OpenAI-compatible bridge if invoked via Vercel AI SDK model factory.
    return OpenAIProtocolAdapter.createModel({ modelId, apiKey, baseUrl });
  },

  async probeHealth({ baseUrl, apiKey, model }) {
    const endpointUrl = baseUrl.endsWith('/messages') ? baseUrl : `${baseUrl}/v1/messages`;
    const response = await safeExternalFetch(endpointUrl, {
      method: 'POST',
      headers: {
        'x-api-key': apiKey,
        'anthropic-version': '2023-06-01',
        'content-type': 'application/json',
      },
      body: JSON.stringify({
        model,
        max_tokens: 5,
        messages: [{ role: 'user', content: 'Hi' }],
      }),
      timeoutMs: 15000,
    });

    if (!response.ok) {
      const errorJson = await response.json().catch(() => null);
      const errorText = errorJson?.error?.message || response.statusText || `HTTP ${response.status}`;
      throw new ProviderProbeError(errorText, response.status);
    }

    await response.body?.cancel().catch(ignoreBestEffort);
    return {
      message: 'Connection successful, model responded',
    };
  },

  isThinkingParamCompatError(message: string) {
    return THINKING_COMPAT_PATTERN.test(message);
  },
};

export const LLM_PROTOCOL_ADAPTERS: Record<LlmApiFormat, LlmProtocolAdapter> = {
  openai: OpenAIProtocolAdapter,
  anthropic: AnthropicProtocolAdapter,
};

export function getLlmProtocolAdapter(format?: string | null): LlmProtocolAdapter {
  if (format === 'anthropic') {
    return LLM_PROTOCOL_ADAPTERS.anthropic;
  }
  return LLM_PROTOCOL_ADAPTERS.openai;
}
