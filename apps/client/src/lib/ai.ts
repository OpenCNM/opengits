import dotenv from 'dotenv';
import path from 'path';
dotenv.config({ path: path.resolve(process.cwd(), '.env'), override: true });

import { generateObject, generateText, streamText } from 'ai';
import { z } from 'zod';

import { DEFAULT_AI_PROVIDER, DEFAULT_AI_MODEL, AI_PROVIDER_PRESETS, AI_PROVIDER_PRESET_LIST } from '@/lib/constants';
import { getLlmProtocolAdapter } from '@/lib/ai/protocol-adapters';
import * as m from '@/paraglide/messages';
import { trackTokenUsage } from '@/lib/analytics/token-usage';
import {
  buildThinkingProviderOptions,
  recordThinkingParamRejected,
  resolveEffectiveThinkingMode,
  type ThinkingMode,
} from '@/lib/llm-gateway/thinking-adapter';
import { ignoreBestEffort } from '@/lib/best-effort';
import {
  TruncatedOutputError,
  extractUpstreamError,
  isTruncatedFinishReason,
  isUpstreamCallFailure,
} from '@/lib/llm-gateway/upstream-error';
import { fastExtractJsonObject, fastSalvageJson, repairStructuredJsonViaLlm } from '@/lib/ai/salvage-structured';
import type { KeyOrigin, ResolvedModelHandle } from '@/lib/ai/user-model-resolver';

export class MissingApiKeyError extends Error {
  constructor(message = '未配置或未激活 AI 服务商 API Key，请先在个人偏好设置中配置您的自备 API Key。') {
    super(message);
    this.name = 'MissingApiKeyError';
  }
}

async function buildMissingApiKeyMessage(
  fnName: string,
  opts: { userId?: string | null; providerKey: string; modelId?: string }
): Promise<string> {
  if (opts.userId) {
    try {
      const mod = await import('@/lib/ai/user-model-resolver');
      if (typeof mod.inspectUserModelKeyStatus === 'function') {
        const info = await mod.inspectUserModelKeyStatus(opts.userId);
        if (info.status === 'decrypt_failed') {
          return `${fnName}: ${m.toast_key_decrypt_failed()} (provider=${info.provider || opts.providerKey}, model=${info.modelId || opts.modelId || defaultEngineModel})`;
        }
        if (info.status === 'missing') {
          return `${fnName}: ${m.toast_missing_api_key()}`;
        }
      }
    } catch (err) {
      console.warn(`[ai] inspectUserModelKeyStatus failed in ${fnName}:`, err);
    }
  }
  return `${fnName}: ${m.toast_missing_api_key()} (provider=${opts.providerKey}, model=${opts.modelId || defaultEngineModel})`;
}

export const modelName = DEFAULT_AI_MODEL;

interface DynamicModelOptions {
  provider?: string;
  modelId?: string;
  apiKey?: string;
  baseURL?: string;
  apiFormat?: 'openai' | 'anthropic';
}

export function getDynamicModel(options: DynamicModelOptions) {
  const { provider, modelId = DEFAULT_AI_MODEL, apiKey: customKey, baseURL: customBaseUrl, apiFormat = 'openai' } = options;

  if (customKey && customKey.trim()) {
    let cleanBaseUrl = (customBaseUrl || '').trim().replace(/\/+$/, '');
    if (!cleanBaseUrl && provider && provider in AI_PROVIDER_PRESETS) {
      cleanBaseUrl = (AI_PROVIDER_PRESETS[provider]?.baseUrl || '').trim().replace(/\/+$/, '');
    }
    const adapter = getLlmProtocolAdapter(apiFormat);
    return adapter.createModel({
      modelId,
      apiKey: customKey.trim(),
      baseUrl: cleanBaseUrl,
    });
  }

  throw new MissingApiKeyError(
    `调用 AI 模型 [${modelId}] 需要配置 API Key，未检测到有效的用户 Key (provider=${provider || 'custom'})。`
  );
}

export function getModel(
  provider: 'dashscope' | 'deepseek' | string,
  modelId: string,
  customOptions?: { apiKey?: string; baseURL?: string; apiFormat?: 'openai' | 'anthropic' }
) {
  if (customOptions?.apiKey && customOptions.apiKey.trim()) {
    return getDynamicModel({
      provider,
      modelId,
      apiKey: customOptions.apiKey,
      baseURL: customOptions.baseURL,
      apiFormat: customOptions.apiFormat,
    });
  }

  throw new MissingApiKeyError(
    `调用 AI 模型 [${modelId}] 需要配置 API Key，未检测到有效的用户 Key。`
  );
}

export const defaultEngineProvider = (process.env.DEFAULT_ENGINE_PROVIDER as 'dashscope' | 'deepseek') || DEFAULT_AI_PROVIDER;
export const defaultEngineModel = process.env.DEFAULT_ENGINE_MODEL || DEFAULT_AI_MODEL;

type LanguageModelLike = Parameters<typeof generateObject>[0]['model'];

// Pre-seeded from config/llm-providers.json capabilities; also caches runtime 400 discoveries.
const jsonSchemaUnsupportedProviders = new Set<string>(
  AI_PROVIDER_PRESET_LIST.filter((p) => !p.capabilities.supportsJsonSchema).map((p) => p.id)
);

// Discriminated model-origin options eliminate silent 'user' / 'platform' billing fallbacks.
type ExplicitModelOriginOptions =
  | { modelHandle: ResolvedModelHandle; keyOrigin?: KeyOrigin }
  | { keyOrigin: KeyOrigin; modelHandle?: ResolvedModelHandle };

interface GenerateStructuredBaseOptions<T> {
  schema: z.ZodType<T>;
  normalizeOutput?: (raw: unknown) => unknown;
  prompt: string;
  provider?: 'deepseek' | 'dashscope' | (string & {});
  modelId?: string;
  temperature?: number;
  maxTokens?: number;
  model?: LanguageModelLike;
  userId?: string | null;
  source?: string;
  apiFormat?: 'openai' | 'anthropic';
  baseURL?: string;
  thinkingMode?: ThinkingMode;
  thinkingBudgetTokens?: number;
  disableThinking?: boolean;
  enableThinking?: boolean;
  abortSignal?: AbortSignal;
}

export type GenerateStructuredOptions<T> = GenerateStructuredBaseOptions<T> & ExplicitModelOriginOptions;

interface GenerateStructuredResult<T> {
  object: T;
  usage: unknown;
  mode: 'json_schema' | 'json_mode';
  finishReason?: unknown;
}

type ProviderOptionsLike = Parameters<typeof generateText>[0]['providerOptions'];

function resolveModelInfo(opts: { modelId?: string; provider?: string; model?: LanguageModelLike }): { modelId?: string; provider?: string } {
  const modelAny = opts.model as any;
  const modelId = opts.modelId || modelAny?.modelId || modelAny?.id || undefined;
  const provider = opts.provider || modelAny?.provider || undefined;
  return { modelId, provider };
}

export function isThinkingParamCompat400(
  err: unknown,
  providerKey: string,
  modelId?: string,
  apiFormat?: 'openai' | 'anthropic'
): boolean {
  const upstream = extractUpstreamError(err, {
    provider: providerKey,
    model: modelId || defaultEngineModel,
  });
  const format = apiFormat || AI_PROVIDER_PRESETS[providerKey]?.apiFormat;
  return (
    upstream.code === 'UPSTREAM_BAD_REQUEST' &&
    getLlmProtocolAdapter(format).isThinkingParamCompatError(upstream.message)
  );
}

function recordThinkingCompatRejection(
  err: unknown,
  opts: {
    providerKey: string;
    modelId?: string;
    baseURL?: string;
    thinkingMode?: ThinkingMode;
    disableThinking?: boolean;
    enableThinking?: boolean;
  }
): void {
  const upstream = extractUpstreamError(err, {
    provider: opts.providerKey,
    model: opts.modelId || defaultEngineModel,
  });
  const effectiveMode = resolveEffectiveThinkingMode({
    mode: opts.thinkingMode,
    disableThinking: opts.disableThinking,
    enableThinking: opts.enableThinking,
  });
  recordThinkingParamRejected(
    { provider: opts.providerKey, baseURL: opts.baseURL, modelId: opts.modelId },
    effectiveMode,
    upstream.message
  );
}

function resolveProviderOptions(
  opts: {
    thinkingMode?: ThinkingMode;
    thinkingBudgetTokens?: number;
    disableThinking?: boolean;
    enableThinking?: boolean;
    modelId?: string;
    provider?: string;
    baseURL?: string;
    apiFormat?: 'openai' | 'anthropic';
    modelHandle?: ResolvedModelHandle;
    model?: LanguageModelLike;
  },
  modelObj?: LanguageModelLike
): ProviderOptionsLike {
  const effectiveModel = modelObj || opts.model;
  const { modelId, provider } = resolveModelInfo({ ...opts, model: effectiveModel });
  const effectiveApiFormat =
    opts.apiFormat ||
    opts.modelHandle?.apiFormat ||
    (provider ? AI_PROVIDER_PRESETS[provider]?.apiFormat : undefined);
  const effectiveBaseURL = opts.baseURL || opts.modelHandle?.baseURL;
  return buildThinkingProviderOptions({
    modelId,
    provider,
    baseURL: effectiveBaseURL,
    apiFormat: effectiveApiFormat,
    mode: opts.thinkingMode,
    budgetTokens: opts.thinkingBudgetTokens,
    disableThinking: opts.disableThinking,
    enableThinking: opts.enableThinking,
  }) as ProviderOptionsLike;
}

// JSON-mode fallback feeds Zod validation issues back to the model because json_object does not enforce schema fields server-side.
async function generateStructuredViaJsonMode<T>(
  opts: GenerateStructuredOptions<T>,
  model: LanguageModelLike
): Promise<GenerateStructuredResult<T>> {
  const { schema, prompt, provider, temperature } = opts;

  let schemaHint = '';
  try {
    let jsonSchema: unknown;
    try {
      jsonSchema = z.toJSONSchema(schema);
    } catch {
      ignoreBestEffort();
      jsonSchema = z.toJSONSchema(schema, { io: 'input', unrepresentable: 'any' });
    }
    schemaHint = jsonSchema ? `\n\n输出 JSON 必须严格符合以下结构（字段齐全，类型一致）:\n${JSON.stringify(jsonSchema)}` : '';
  } catch {
    ignoreBestEffort();
  }

  const MAX_JSON_MODE_RETRIES = 2;
  let lastText = '';
  let lastIssues: unknown = null;
  let lastUsage: unknown = undefined;
  let lastFinishReason: unknown = undefined;
  let lastTruncated = false;
  let truncationRetries = 0;
  const maxTruncationRetries = 1;
  let providerOptions = resolveProviderOptions(opts, model);
  for (let attempt = 0; attempt <= MAX_JSON_MODE_RETRIES; attempt++) {
    // A cut payload is never echoed back: the model would continue it instead of emitting a self-contained object.
    let feedback = '';
    if (attempt > 0) {
      feedback = lastTruncated
        ? '\n\n上次输出在 JSON 闭合前触及 maxTokens 上限被截断。请精简内容，确保在输出上限内输出完整闭合的单个 JSON 对象。'
        : `\n\n上次输出不符合要求：${JSON.stringify(lastIssues)}\n上次输出：\n${lastText}\n请修正后只输出一个 JSON 对象（字段齐全、类型正确）。`;
    }
    const runJsonModeText = (withProviderOpts: boolean) =>
      generateText({
        model,
        prompt: `${prompt}\n\n必须只输出一个 JSON 对象：不要 Markdown 代码块、不要任何额外说明文字。${schemaHint}${feedback}`,
        ...(temperature !== undefined ? { temperature } : {}),
        ...(opts.maxTokens !== undefined ? { maxOutputTokens: opts.maxTokens } : {}),
        ...(withProviderOpts && providerOptions ? { providerOptions } : {}),
        ...(opts.abortSignal ? { abortSignal: opts.abortSignal } : {}),
      });
    let textResult;
    try {
      textResult = await runJsonModeText(true);
    } catch (err) {
      const effectiveProvider = provider || opts.modelHandle?.provider || defaultEngineProvider;
      const effectiveModelId = opts.modelId || opts.modelHandle?.modelId || defaultEngineModel;
      const effectiveApiFormat = opts.apiFormat || opts.modelHandle?.apiFormat;
      if (providerOptions && isThinkingParamCompat400(err, effectiveProvider, effectiveModelId, effectiveApiFormat)) {
        recordThinkingCompatRejection(err, {
          providerKey: effectiveProvider,
          modelId: effectiveModelId,
          baseURL: opts.baseURL || opts.modelHandle?.baseURL,
          thinkingMode: opts.thinkingMode,
          disableThinking: opts.disableThinking,
          enableThinking: opts.enableThinking,
        });
        providerOptions = undefined;
        textResult = await runJsonModeText(false);
      } else {
        throw err;
      }
    }
    lastUsage = textResult.usage;
    lastText = textResult.text;
    lastFinishReason = textResult.finishReason;
    const rawFinishReason = (textResult as { rawFinishReason?: unknown }).rawFinishReason;

    // The token limit cut the payload before its JSON closed: closing the brackets would validate a shorter object.
    lastTruncated =
      (isTruncatedFinishReason(lastFinishReason) || isTruncatedFinishReason(rawFinishReason)) &&
      fastExtractJsonObject(lastText, { closeTruncated: false }) === undefined;
    if (lastTruncated) {
      truncationRetries++;
      if (truncationRetries > maxTruncationRetries) {
        break;
      }
      continue;
    }

    const extracted = opts.normalizeOutput ? fastExtractJsonObject(lastText) : undefined;
    if (extracted !== undefined && opts.normalizeOutput) {
      const normalized = opts.normalizeOutput(extracted);
      const checked = schema.safeParse(normalized);
      if (checked.success) {
        return { object: checked.data, usage: lastUsage, mode: 'json_mode', finishReason: lastFinishReason };
      }
      lastIssues = checked.error.issues;
    }

    const salvaged = fastSalvageJson(lastText, schema);
    if (salvaged !== null) {
      return { object: salvaged, usage: lastUsage, mode: 'json_mode', finishReason: lastFinishReason };
    }

    const jsonMatch = lastText.match(/\{[\s\S]*\}/);
    if (jsonMatch) {
      try {
        const rawParsed = JSON.parse(jsonMatch[0]);
        const parsed = opts.normalizeOutput ? opts.normalizeOutput(rawParsed) : rawParsed;
        const safe = schema.safeParse(parsed);
        if (safe.success) {
          return { object: safe.data, usage: lastUsage, mode: 'json_mode', finishReason: lastFinishReason };
        }
        lastIssues = safe.error.issues;
      } catch (parseErr) {
        lastIssues = `JSON parse error: ${String(parseErr)}`;
      }
    } else {
      lastIssues = 'No JSON container found in model output';
    }
  }

  // An LLM "repair" of a cut payload can only invent the missing tail.
  if (lastTruncated) {
    throw new TruncatedOutputError(
      `generateStructured: JSON mode 输出在 JSON 闭合前触及 maxTokens 上限（${truncationRetries} 次尝试均被截断，provider=${provider || defaultEngineProvider}）`
    );
  }

  if (lastText) {
    try {
      const repaired = await repairStructuredJsonViaLlm(
        lastText,
        schema,
        typeof lastIssues === 'string' ? lastIssues : JSON.stringify(lastIssues),
        model,
        opts.abortSignal
      );
      if (repaired !== null) {
        return { object: repaired, usage: lastUsage, mode: 'json_mode', finishReason: lastFinishReason };
      }
    } catch {
      ignoreBestEffort();
    }
  }

  throw new Error(`generateStructured: JSON mode 降级失败（${MAX_JSON_MODE_RETRIES + 1} 次尝试均未通过 schema 校验，provider=${provider || defaultEngineProvider}）`);
}

interface GenerateCompletionTextBaseOptions {
  prompt: string;
  provider?: 'deepseek' | 'dashscope' | (string & {});
  modelId?: string;
  temperature?: number;
  maxTokens?: number;
  model?: LanguageModelLike;
  userId?: string | null;
  source?: string;
  apiFormat?: 'openai' | 'anthropic';
  baseURL?: string;
  thinkingMode?: ThinkingMode;
  thinkingBudgetTokens?: number;
  disableThinking?: boolean;
  enableThinking?: boolean;
  abortSignal?: AbortSignal;
}

export type GenerateCompletionTextOptions = GenerateCompletionTextBaseOptions & ExplicitModelOriginOptions;

async function resolveExecutionModel(
  fnName: string,
  opts: {
    provider?: string;
    modelId?: string;
    model?: LanguageModelLike;
    userId?: string | null;
    keyOrigin?: KeyOrigin;
    modelHandle?: ResolvedModelHandle;
  }
): Promise<{
  model: LanguageModelLike;
  keyOrigin: KeyOrigin;
  providerKey: string;
  modelId: string;
}> {
  const handle = opts.modelHandle;
  const resolvedOrigin = handle?.keyOrigin ?? opts.keyOrigin;
  if (!resolvedOrigin) {
    throw new Error(`${fnName}: keyOrigin or modelHandle must be explicitly supplied`);
  }
  if (handle && opts.keyOrigin && handle.keyOrigin !== opts.keyOrigin) {
    throw new Error(
      `${fnName}: conflicting keyOrigin (${opts.keyOrigin}) vs modelHandle.keyOrigin (${handle.keyOrigin})`
    );
  }

  const providerKey = opts.provider || handle?.provider || defaultEngineProvider;
  const resolvedModelId = opts.modelId || handle?.modelId || defaultEngineModel;

  let model = opts.model;
  if (!model && handle) {
    model = getModel(handle.provider, handle.modelId, {
      apiKey: handle.apiKey,
      baseURL: handle.baseURL,
      apiFormat: handle.apiFormat,
    });
  } else if (!model && resolvedOrigin === 'user' && opts.userId) {
    try {
      const { resolveActiveUserModel, toInjectableStructuredModel } = await import('@/lib/ai/user-model-resolver');
      const userModel = await resolveActiveUserModel(opts.userId);
      model = toInjectableStructuredModel(userModel);
    } catch (err) {
      console.warn('[ai] resolveActiveUserModel failed, falling back to MissingApiKeyError:', err);
    }
  }

  if (!model) {
    throw new MissingApiKeyError(
      await buildMissingApiKeyMessage(fnName, {
        userId: opts.userId,
        providerKey,
        modelId: opts.modelId || handle?.modelId,
      })
    );
  }

  return { model, keyOrigin: resolvedOrigin, providerKey, modelId: resolvedModelId };
}

interface GenerateCompletionTextResult {
  text: string;
  usage: unknown;
  finishReason: unknown;
}

// Unconstrained text completion sharing gateway routing and budget gates for sentinel-wrapped markdown outputs.
export async function generateCompletionText(opts: GenerateCompletionTextOptions): Promise<GenerateCompletionTextResult> {
  const { temperature } = opts;
  const resolved = await resolveExecutionModel('generateCompletionText', opts);

  const { checkLlmBudget } = await import('@/lib/llm-budget');
  await checkLlmBudget({ userId: opts.userId ?? null, keyOrigin: resolved.keyOrigin, source: opts.source });

  const providerOptions = resolveProviderOptions(opts, resolved.model);
  const runGenerateText = (withProviderOpts: boolean) =>
    generateText({
      model: resolved.model,
      prompt: opts.prompt,
      // Disable AI SDK's implicit 2x retries so upstream 429s defer cleanly via gateway/runner backoff instead of tripling burst RPM.
      maxRetries: 0,
      ...(temperature !== undefined ? { temperature } : {}),
      ...(opts.maxTokens !== undefined ? { maxOutputTokens: opts.maxTokens } : {}),
      ...(withProviderOpts && providerOptions ? { providerOptions } : {}),
      ...(opts.abortSignal ? { abortSignal: opts.abortSignal } : {}),
    });

  let result;
  try {
    result = await runGenerateText(true);
  } catch (err) {
    const effectiveApiFormat = opts.apiFormat || opts.modelHandle?.apiFormat;
    if (providerOptions && isThinkingParamCompat400(err, resolved.providerKey, resolved.modelId, effectiveApiFormat)) {
      recordThinkingCompatRejection(err, {
        providerKey: resolved.providerKey,
        modelId: resolved.modelId,
        baseURL: opts.baseURL || opts.modelHandle?.baseURL,
        thinkingMode: opts.thinkingMode,
        disableThinking: opts.disableThinking,
        enableThinking: opts.enableThinking,
      });
      result = await runGenerateText(false);
    } else {
      throw err;
    }
  }
  return { text: result.text, usage: result.usage, finishReason: result.finishReason };
}

interface StreamCompletionTextResult {
  // textStream omits reasoning deltas; streaming watchdogs must observe fullStream so thinking models are not misclassified as stalled.
  textStream: AsyncIterable<string>;
  fullStream: AsyncIterable<{ type: string; text?: string; delta?: string; id?: string; error?: unknown }>;
  finishReason: Promise<unknown>;
  rawFinishReason?: Promise<unknown>;
  usage: Promise<unknown>;
  // Capture AI SDK onError payload before fullStream collapses to NoOutputGeneratedError.
  getStreamError?: () => unknown;
}

export async function streamCompletionText(
  opts: GenerateCompletionTextOptions
): Promise<StreamCompletionTextResult> {
  const { temperature } = opts;
  const resolved = await resolveExecutionModel('streamCompletionText', opts);

  const { checkLlmBudget } = await import('@/lib/llm-budget');
  await checkLlmBudget({ userId: opts.userId ?? null, keyOrigin: resolved.keyOrigin, source: opts.source });

  const providerOptions = resolveProviderOptions(opts, resolved.model);
  let capturedStreamError: unknown = null;
  const result = streamText({
    model: resolved.model,
    prompt: opts.prompt,
    // Disable AI SDK's implicit 2x retries so upstream 429s defer cleanly via gateway/runner backoff instead of tripling burst RPM.
    maxRetries: 0,
    ...(temperature !== undefined ? { temperature } : {}),
    ...(opts.maxTokens !== undefined ? { maxOutputTokens: opts.maxTokens } : {}),
    ...(providerOptions ? { providerOptions } : {}),
    ...(opts.abortSignal ? { abortSignal: opts.abortSignal } : {}),
    onError({ error }) {
      capturedStreamError = error;
      console.error(`[ai] streamText upstream error (provider=${resolved.providerKey}, model=${resolved.modelId}):`, error);
    },
    onFinish({ usage }) {
      if (opts.userId) {
        trackTokenUsage(usage, {
          userId: opts.userId,
          keyOrigin: resolved.keyOrigin,
          source: opts.source || 'tutor_explanation',
          model: resolved.modelId,
          provider: resolved.providerKey,
        });
      }
    },
  });

  return {
    textStream: result.textStream,
    fullStream: result.fullStream,
    finishReason: Promise.resolve(result.finishReason),
    rawFinishReason: Promise.resolve((result as { rawFinishReason?: Promise<unknown> | unknown }).rawFinishReason),
    usage: Promise.resolve(result.usage),
    getStreamError: () => capturedStreamError,
  };
}

export async function generateStructured<T>(opts: GenerateStructuredOptions<T>): Promise<GenerateStructuredResult<T>> {
  const { schema, prompt, temperature } = opts;
  const resolved = await resolveExecutionModel('generateStructured', opts);

  const { checkLlmBudget } = await import('@/lib/llm-budget');
  await checkLlmBudget({ userId: opts.userId ?? null, keyOrigin: resolved.keyOrigin, source: opts.source });

  if (jsonSchemaUnsupportedProviders.has(resolved.providerKey)) {
    return generateStructuredViaJsonMode(opts, resolved.model);
  }

  const providerOptions = resolveProviderOptions(opts, resolved.model);
  const runGenerateObject = (withProviderOpts: boolean) =>
    generateObject({
      model: resolved.model,
      schema,
      prompt,
      ...(temperature !== undefined ? { temperature } : {}),
      ...(opts.maxTokens !== undefined ? { maxOutputTokens: opts.maxTokens } : {}),
      ...(withProviderOpts && providerOptions ? { providerOptions } : {}),
      ...(opts.abortSignal ? { abortSignal: opts.abortSignal } : {}),
    });

  try {
    let result;
    try {
      result = await runGenerateObject(true);
    } catch (firstErr) {
      const effectiveApiFormat = opts.apiFormat || opts.modelHandle?.apiFormat;
      if (providerOptions && isThinkingParamCompat400(firstErr, resolved.providerKey, resolved.modelId, effectiveApiFormat)) {
        recordThinkingCompatRejection(firstErr, {
          providerKey: resolved.providerKey,
          modelId: resolved.modelId,
          baseURL: opts.baseURL || opts.modelHandle?.baseURL,
          thinkingMode: opts.thinkingMode,
          disableThinking: opts.disableThinking,
          enableThinking: opts.enableThinking,
        });
        result = await runGenerateObject(false);
      } else {
        throw firstErr;
      }
    }
    const candidateObj = opts.normalizeOutput ? opts.normalizeOutput(result.object) : result.object;
    // JSON Schema cannot express Zod .refine() constraints; re-validate and route failures into json_mode retry.
    const checked = schema.safeParse(candidateObj);
    if (!checked.success) {
      return generateStructuredViaJsonMode(opts, resolved.model);
    }
    return { object: checked.data, usage: result.usage, mode: 'json_schema', finishReason: result.finishReason };
  } catch (err) {
    if (opts.abortSignal?.aborted || err instanceof TruncatedOutputError) {
      throw err;
    }
    // Token-limit truncation in json_schema mode is an output budget fault, not schema incompatibility:
    // never blacklist the provider in jsonSchemaUnsupportedProviders for a truncated response.
    const errWithFinish = err as { finishReason?: unknown; rawFinishReason?: unknown; cause?: { finishReason?: unknown; rawFinishReason?: unknown } } | null;
    const finishFromErr = errWithFinish?.finishReason ?? errWithFinish?.cause?.finishReason;
    const rawFinishFromErr = errWithFinish?.rawFinishReason ?? errWithFinish?.cause?.rawFinishReason;
    if (isTruncatedFinishReason(finishFromErr) || isTruncatedFinishReason(rawFinishFromErr)) {
      throw new TruncatedOutputError(
        `generateStructured: json_schema 输出在 JSON 闭合前触及输出上限 (finishReason=${String(finishFromErr ?? rawFinishFromErr)}, provider=${resolved.providerKey})`
      );
    }
    const upstream = extractUpstreamError(err, {
      provider: resolved.providerKey,
      model: resolved.modelId,
    });
    // Rethrow upstream HTTP/auth/quota/rate-limit/network errors fail-closed; only format-compat 400s fall back to json_mode.
    const isFormatCompat400 =
      upstream.code === 'UPSTREAM_BAD_REQUEST' &&
      /response_format|json_schema|始终思考|不支持关闭思考/i.test(upstream.message);
    if (isUpstreamCallFailure(upstream) && !isFormatCompat400) {
      throw err;
    }

    const msg = String((err as Error)?.message || err);
    if (!isFormatCompat400 && !/response_format|json_schema|no object generated|could not parse|syntaxerror|始终思考|不支持关闭思考/i.test(msg)) {
      throw err;
    }

    jsonSchemaUnsupportedProviders.add(resolved.providerKey);
    return generateStructuredViaJsonMode(opts, resolved.model);
  }
}

export { trackTokenUsage } from '@/lib/analytics/token-usage';

