import { PromptRegistry } from '@/lib/prompt-registry';
import { ignoreBestEffort } from '@/lib/best-effort';
import { z } from 'zod';
import {
  generateStructured,
  generateCompletionText,
  streamCompletionText,
  isThinkingParamCompat400,
  MissingApiKeyError,
  type GenerateStructuredOptions,
  type GenerateCompletionTextOptions,
} from '@/lib/ai';
import { BudgetExceededError } from '@/lib/llm-budget';
import {
  DEFAULT_AI_PROVIDER,
  DEFAULT_AI_MODEL,
} from '@/lib/constants';
import { lookupLlmPurpose, type MetaBriefState } from './registry';
import * as m from '@/paraglide/messages';
import { fastExtractJsonObject } from '@/lib/ai/salvage-structured';
import { StreamSession } from './stream-session';
import { executeWithCascade } from './cascade-runner';
import {
  ConcurrencyCoordinator,
  defaultCoordinator,
  translationFastCoordinator,
} from './concurrency-coordinator';
import {
  getEffectiveRuntimeConcurrency,
  type EffectiveRuntimeConcurrency,
} from '@/lib/gateway/policy';
import {
  CircuitBreaker,
  defaultCircuitBreaker,
} from './circuit-breaker';
import {
  LLM_GATEWAY_ERROR_CODES,
  TruncatedOutputError,
  extractUpstreamError,
  isTruncatedFinishReason,
  type LlmGatewayErrorCode,
} from './upstream-error';
import {
  type ModelCandidate,
  type PreferredUserModelOverride,
  DEFAULT_TRANSCRIPTION_CASCADE,
  prioritizeUserModelCandidates,
  resolveUserModelCascade,
  inspectUserModelKeyStatus,
  toInjectableStructuredModel,
} from '@/lib/ai/user-model-resolver';

import {
  recordObservedReasoning,
  recordThinkingParamRejected,
  type ThinkingMode,
} from './thinking-adapter';
import {
  extractCompletionTokensFromUsage,
  extractReasoningTokensFromUsage,
  formatThinkingDecisionLog,
  formatThinkingOutcomeLog,
  resolveThinkingSchedule,
  type ThinkingAdvice,
  type ThinkingDecision,
} from './thinking-scheduler';

export const llmGenerateRequestSchema = z.object({
  purpose: z.string().min(1).max(64),
  variables: z.record(z.string(), z.unknown()).default({}),
  userId: z.string().nullable().optional(),
  preferredProvider: z.string().trim().max(40).nullable().optional(),
  preferredModel: z.string().trim().max(120).nullable().optional(),
  strictPreferredModel: z.boolean().optional(),
  thinkingHint: z
    .object({
      level: z.enum(['off', 'light', 'deep']).optional(),
      escalation: z.enum(['up', 'down']).optional(),
      reason: z.string().max(120).optional(),
    })
    .optional(),
});

type LlmGenerateRequest = z.infer<typeof llmGenerateRequestSchema>;

export { LLM_GATEWAY_ERROR_CODES };
export type { LlmGatewayErrorCode };

// Fail-closed on missing or undecryptable user BYOK keys; never fall back silently to platform models.
export class UserKeyUnavailableError extends Error {
  readonly code: 'MISSING_API_KEY' | 'KEY_DECRYPT_FAILED';
  constructor(code: 'MISSING_API_KEY' | 'KEY_DECRYPT_FAILED', message: string) {
    super(message);
    this.name = 'UserKeyUnavailableError';
    this.code = code;
  }
}

export async function resolveCascadeCandidates(
  purpose: string,
  userId?: string | null,
  preferred?: PreferredUserModelOverride | null
): Promise<ModelCandidate[]> {
  const purposeDef = lookupLlmPurpose(purpose);
  if (userId) {
    const userModels = await resolveUserModelCascade(userId);
    if (userModels.length > 0) {
      const prioritized = prioritizeUserModelCandidates(userModels, preferred);
      if (prioritized.length === 0 && preferred?.strict) {
        const target = [preferred.provider, preferred.model].filter(Boolean).join('/') || 'unknown';
        throw new UserKeyUnavailableError(
          'MISSING_API_KEY',
          `严格指定模型 ${target} 不在当前用户可用密钥池中`
        );
      }
      return prioritized;
    }
    const keyStatus = await inspectUserModelKeyStatus(userId);
    if (keyStatus.status === 'decrypt_failed') {
      throw new UserKeyUnavailableError(
        'KEY_DECRYPT_FAILED',
        `${m.toast_key_decrypt_failed()} (provider=${keyStatus.provider || 'unknown'}, model=${keyStatus.modelId || DEFAULT_AI_MODEL})`
      );
    }
    throw new UserKeyUnavailableError('MISSING_API_KEY', m.toast_missing_api_key());
  }
  if (purposeDef?.keyOrigin === 'platform') {
    if (purposeDef.preferFastFallback) {
      const fastHead: ModelCandidate = {
        provider: DEFAULT_AI_PROVIDER,
        modelId: DEFAULT_AI_MODEL,
        label: `${DEFAULT_AI_PROVIDER}/${DEFAULT_AI_MODEL} (fast)`,
      };
      const rest = DEFAULT_TRANSCRIPTION_CASCADE.filter(
        (c) => !(c.provider === fastHead.provider && c.modelId === fastHead.modelId)
      );
      return [fastHead, ...rest];
    }
    return DEFAULT_TRANSCRIPTION_CASCADE;
  }
  throw new UserKeyUnavailableError(
    'MISSING_API_KEY',
    `purpose ${purpose} 为 BYOK 调用点（keyOrigin=user），必须携带 userId（当前缺失）——按契约 fail-closed，不回落平台级联`
  );
}

interface LlmGatewaySuccess {
  ok: true;
  object?: unknown;
  text?: string;
  mode?: 'json_schema' | 'json_mode';
  finishReason?: unknown;
  usage?: unknown;
  briefState?: MetaBriefState;
  actualProvider?: string;
  actualModel?: string;
  fallbackFrom?: string;
}

interface LlmGatewayFailure {
  ok: false;
  code: LlmGatewayErrorCode;
  message: string;
  provider?: string;
  model?: string;
  upstreamStatus?: number;
  upstreamCode?: string;
}

type LlmGatewayResult = LlmGatewaySuccess | LlmGatewayFailure;

type GenerateFn = typeof generateStructured;
type CompleteFn = typeof generateCompletionText;
type StreamFn = (
  opts: GenerateCompletionTextOptions
) => Promise<{
  // fullStream exposes reasoning deltas so watchdogs do not misclassify thinking phases as stalled.
  fullStream: AsyncIterable<{ type?: string; [key: string]: unknown }> | AsyncIterable<unknown>;
  finishReason?: Promise<unknown> | unknown;
  usage?: Promise<unknown> | unknown;
  getStreamError?: () => unknown;
}>;

export interface LlmGatewayDeps {
  generateFn?: GenerateFn;
  completeFn?: CompleteFn;
  streamFn?: StreamFn;
  pingIntervalMs?: number;
  callId?: string;
  signal?: AbortSignal;
  coordinator?: ConcurrencyCoordinator;
  circuitBreaker?: CircuitBreaker;
  cascadeCandidates?: ModelCandidate[];
}

function stripReasoningBlocks(text: string): string {
  // Strip closed <think>...</think> blocks and any trailing unclosed <think>... so braces inside
  // reasoning prose never mask a truncated or real JSON container.
  return text.replace(/<think>[\s\S]*?<\/think>/gi, '').replace(/<think>[\s\S]*$/i, '');
}

function extractFirstJsonObject(text: string): unknown | undefined {
  const clean = stripReasoningBlocks(text);
  const objStart = clean.indexOf('{');
  const arrStart = clean.indexOf('[');
  if (objStart < 0 && arrStart < 0) return undefined;
  const start = arrStart >= 0 && (objStart < 0 || arrStart < objStart) ? arrStart : objStart;
  const openCh = clean[start];
  const closeCh = openCh === '[' ? ']' : '}';
  let depth = 0;
  let inString = false;
  let escaped = false;
  for (let i = start; i < clean.length; i++) {
    const ch = clean[i];
    if (escaped) {
      escaped = false;
      continue;
    }
    if (ch === '\\') {
      escaped = true;
      continue;
    }
    if (ch === '"') {
      inString = !inString;
      continue;
    }
    if (inString) continue;
    if (ch === openCh) depth++;
    else if (ch === closeCh) {
      depth--;
      if (depth === 0) {
        try {
          return JSON.parse(clean.slice(start, i + 1));
        } catch {
          return undefined;
        }
      }
    }
  }
  return undefined;
}

export function mergeUsage(u1: unknown, u2: unknown): unknown {
  if (!u1) return u2;
  if (!u2) return u1;
  if (typeof u1 !== 'object' || typeof u2 !== 'object') return u2;
  const a = u1 as Record<string, unknown>;
  const b = u2 as Record<string, unknown>;
  const merged: Record<string, unknown> = { ...a, ...b };
  for (const key of [
    'promptTokens',
    'completionTokens',
    'totalTokens',
    'tokens',
    'inputTokens',
    'outputTokens',
    'cachedTokens',
    'reasoningTokens',
  ]) {
    const valA = typeof a[key] === 'number' ? (a[key] as number) : 0;
    const valB = typeof b[key] === 'number' ? (b[key] as number) : 0;
    if (typeof a[key] === 'number' || typeof b[key] === 'number') {
      merged[key] = valA + valB;
    }
  }
  return merged;
}

interface MetaCompilationResult {
  variables: Record<string, unknown>;
  phase1Usage?: unknown;
  briefState?: MetaBriefState;
  thinkingAdvice?: ThinkingAdvice;
  fatalError?: LlmGatewayFailure;
  isCancelled?: boolean;
}

function logMetaBriefState(briefState: MetaBriefState | undefined, purpose: string, metaPurpose: string): void {
  if (!briefState) return;
  console.info(`[llm-gateway] Meta-compiler brief state=${briefState} purpose=${purpose} meta=${metaPurpose}`);
}

function toGatewayFailure(err: unknown, candidate?: ModelCandidate | null): LlmGatewayFailure {
  const info = extractUpstreamError(err, candidate ? { provider: candidate.provider, model: candidate.modelId } : undefined);
  return {
    ok: false,
    code: info.code,
    message: info.message,
    ...(info.provider ? { provider: info.provider } : {}),
    ...(info.model ? { model: info.model } : {}),
    ...(info.upstreamStatus !== undefined ? { upstreamStatus: info.upstreamStatus } : {}),
    ...(info.upstreamCode ? { upstreamCode: info.upstreamCode } : {}),
  };
}

function isPermanentUpstreamFailureCode(code: LlmGatewayErrorCode): boolean {
  return (
    code === 'MISSING_API_KEY' ||
    code === 'KEY_DECRYPT_FAILED' ||
    code === 'BUDGET_EXCEEDED' ||
    code === 'RATE_LIMITED' ||
    code === 'UPSTREAM_AUTH_ERROR' ||
    code === 'UPSTREAM_QUOTA_EXCEEDED' ||
    code === 'UPSTREAM_MODEL_NOT_FOUND'
  );
}

async function executeMetaCompilation(
  purpose: NonNullable<ReturnType<typeof lookupLlmPurpose>>,
  payload: LlmGenerateRequest,
  deps: LlmGatewayDeps,
): Promise<MetaCompilationResult> {
  const metaCompiler = purpose.metaCompiler;
  if (!metaCompiler) {
    return { variables: payload.variables };
  }

  if (metaCompiler.shouldCompile && !metaCompiler.shouldCompile(payload.variables)) {
    return { variables: payload.variables };
  }

  if (deps.signal?.aborted) {
    return { variables: payload.variables, isCancelled: true };
  }

  const timeoutMs = metaCompiler.timeoutMs ?? 8000;
  let phase1TimeoutTimer: ReturnType<typeof setTimeout> | null = null;
  const metaAbortController = new AbortController();

  const onParentAbort = () => {
    metaAbortController.abort(deps.signal?.reason);
  };

  if (deps.signal) {
    deps.signal.addEventListener('abort', onParentAbort, { once: true });
  }

  try {
    const metaVars = metaCompiler.prepareMetaVariables(payload.variables);

    const timeoutPromise = new Promise<never>((_, reject) => {
      phase1TimeoutTimer = setTimeout(() => {
        metaAbortController.abort();
        reject(new Error(`Meta-compiler timed out after ${timeoutMs}ms`));
      }, timeoutMs);
    });

    const phase1Promise = runLlmGatewayGenerate(
      {
        purpose: metaCompiler.metaPurpose,
        variables: metaVars,
        userId: payload.userId,
        preferredProvider: payload.preferredProvider,
        preferredModel: payload.preferredModel,
        ...(payload.strictPreferredModel ? { strictPreferredModel: true } : {}),
      },
      {
        ...deps,
        signal: metaAbortController.signal,
      },
      { isInternal: true },
    );
    // Prevent unhandled rejection if meta-compiler times out before completion.
    phase1Promise.catch(ignoreBestEffort);

    const phase1Result = await Promise.race([phase1Promise, timeoutPromise]);
    if (phase1TimeoutTimer) {
      clearTimeout(phase1TimeoutTimer);
      phase1TimeoutTimer = null;
    }

    if (deps.signal?.aborted) {
      return { variables: payload.variables, isCancelled: true };
    }

    if (phase1Result.ok) {
      const metaNormalize = lookupLlmPurpose(metaCompiler.metaPurpose)?.normalizeOutput;
      const normalizedObject = metaNormalize ? metaNormalize(phase1Result.object) : phase1Result.object;
      const parsedBrief = metaCompiler.briefSchema.safeParse(normalizedObject);
      if (parsedBrief.success) {
        const injected = metaCompiler.injectBrief(parsedBrief.data, payload.variables);
        return {
          variables: injected.variables,
          phase1Usage: phase1Result.usage,
          briefState: injected.briefState,
          thinkingAdvice: injected.thinkingAdvice,
        };
      }
      console.warn('[llm-gateway] Meta-compiler schema validation failed, falling back:', parsedBrief.error);
      return {
        variables: metaCompiler.injectBrief(null, payload.variables).variables,
        phase1Usage: phase1Result.usage,
      };
    }

    if (isPermanentUpstreamFailureCode(phase1Result.code)) {
      return {
        variables: payload.variables,
        fatalError: phase1Result,
      };
    }

    console.warn('[llm-gateway] Meta-compiler phase 1 failed, falling back to brief=null:', phase1Result.message);
    return {
      variables: metaCompiler.injectBrief(null, payload.variables).variables,
    };
  } catch (metaErr) {
    if (deps.signal?.aborted) {
      return { variables: payload.variables, isCancelled: true };
    }
    if (metaErr instanceof UserKeyUnavailableError) {
      return {
        variables: payload.variables,
        fatalError: { ok: false, code: metaErr.code, message: metaErr.message },
      };
    }
    if (metaErr instanceof MissingApiKeyError) {
      return {
        variables: payload.variables,
        fatalError: { ok: false, code: 'MISSING_API_KEY', message: metaErr.message },
      };
    }
    if (metaErr instanceof BudgetExceededError) {
      return {
        variables: payload.variables,
        fatalError: { ok: false, code: 'BUDGET_EXCEEDED', message: 'LLM budget exceeded — defer and retry later' },
      };
    }
    const metaInfo = extractUpstreamError(metaErr);
    if (isPermanentUpstreamFailureCode(metaInfo.code)) {
      return {
        variables: payload.variables,
        fatalError: toGatewayFailure(metaErr),
      };
    }
    console.warn('[llm-gateway] Meta-compiler exception/timeout, falling back to brief=null:', metaErr);
    return {
      variables: metaCompiler.injectBrief(null, payload.variables).variables,
    };
  } finally {
    if (phase1TimeoutTimer) {
      clearTimeout(phase1TimeoutTimer);
      phase1TimeoutTimer = null;
    }
    if (deps.signal) {
      deps.signal.removeEventListener('abort', onParentAbort);
    }
  }
}

export async function syncDefaultCoordinatorLimitsFromPolicy(): Promise<EffectiveRuntimeConcurrency> {
  const runtime = await getEffectiveRuntimeConcurrency();
  defaultCoordinator.applyLimits(
    runtime.effective.llmUserConcurrency,
    runtime.effective.llmInteractiveHeadroom,
  );
  return runtime;
}

function resolveCoordinatorForPurpose(
  purpose: { fastLaneConcurrency?: number },
  injected?: ConcurrencyCoordinator,
): ConcurrencyCoordinator {
  if (injected) return injected;
  if (purpose.fastLaneConcurrency && purpose.fastLaneConcurrency > 0) {
    translationFastCoordinator.applyLimits(purpose.fastLaneConcurrency, 0);
    return translationFastCoordinator;
  }
  return defaultCoordinator;
}

export async function runLlmGatewayGenerate(
  payload: LlmGenerateRequest,
  deps: LlmGatewayDeps = {},
  options?: { isInternal?: boolean },
): Promise<LlmGatewayResult> {
  const purpose = lookupLlmPurpose(payload.purpose);
  if (!purpose) {
    return { ok: false, code: 'UNKNOWN_PURPOSE', message: `purpose not registered: ${payload.purpose}` };
  }

  const coordinator = resolveCoordinatorForPurpose(purpose, deps.coordinator);
  let release: (() => void) | null = null;
  let deadlineMs: number | undefined;
  let deadlineController: AbortController | null = null;
  let deadlineTimer: ReturnType<typeof setTimeout> | null = null;
  let onParentAbort: () => void = () => {};
  try {
    if (!options?.isInternal) {
      if (!deps.coordinator && !deps.cascadeCandidates && !purpose.fastLaneConcurrency) {
        await syncDefaultCoordinatorLimitsFromPolicy();
      }
      release = await coordinator.acquire(payload.userId, purpose.priority, { signal: deps.signal });
    }

    let effectiveVariables = payload.variables;
    let phase1Usage: unknown = undefined;
    let briefState: MetaBriefState | undefined = undefined;
    let metaThinkingAdvice: ThinkingAdvice | undefined = undefined;

    if (purpose.metaCompiler && !options?.isInternal) {
      const metaRes = await executeMetaCompilation(purpose, payload, deps);
      if (metaRes.isCancelled || deps.signal?.aborted) {
        return { ok: false, code: 'GENERATION_FAILED', message: 'Request aborted' };
      }
      if (metaRes.fatalError) {
        return metaRes.fatalError;
      }
      effectiveVariables = metaRes.variables;
      phase1Usage = metaRes.phase1Usage;
      briefState = metaRes.briefState;
      metaThinkingAdvice = metaRes.thinkingAdvice;
      logMetaBriefState(briefState, payload.purpose, purpose.metaCompiler.metaPurpose);
    }

    const prompt = await purpose.compile(effectiveVariables);

    // Cascade purpose deadline and client AbortSignal into AI SDK fetch to cancel upstream token generation.
    deadlineMs = purpose.timeoutMs;
    deadlineController = deadlineMs ? new AbortController() : null;
    if (deadlineController) {
      onParentAbort = () => deadlineController?.abort(deps.signal?.reason);
      if (deps.signal) {
        if (deps.signal.aborted) {
          deadlineController.abort(deps.signal.reason);
        } else {
          deps.signal.addEventListener('abort', onParentAbort, { once: true });
        }
      }
      deadlineTimer = setTimeout(() => {
        deadlineController?.abort(new Error(`purpose deadline exceeded (${deadlineMs}ms)`));
      }, deadlineMs);
    }
    const deadlineExceeded = () =>
      Boolean(deadlineController?.signal.aborted) && !deps.signal?.aborted;
    const effectiveSignal = deadlineController?.signal ?? deps.signal;

    const common = {
      prompt,
      userId: payload.userId ?? undefined,
      keyOrigin: purpose.keyOrigin,
      source: purpose.source,
      ...(purpose.temperature !== undefined ? { temperature: purpose.temperature } : {}),
      ...(purpose.maxTokens !== undefined ? { maxTokens: purpose.maxTokens } : {}),
      ...(effectiveSignal ? { abortSignal: effectiveSignal } : {}),
    };

    const breaker = deps.circuitBreaker ?? defaultCircuitBreaker;
    let candidates = deps.cascadeCandidates;
    if (!candidates) {
      try {
        candidates = await resolveCascadeCandidates(payload.purpose, payload.userId, {
          provider: payload.preferredProvider,
          model: payload.preferredModel,
          strict: payload.strictPreferredModel,
        });
      } catch (err) {
        if (err instanceof UserKeyUnavailableError) {
          return { ok: false, code: err.code, message: err.message };
        }
        // Return static message to clients and log raw error server-side so DB details never leak.
        console.error('[llm-gateway] model cascade resolution failed:', err);
        return {
          ok: false,
          code: 'GENERATION_FAILED',
          message: 'model cascade resolution failed (internal resolver error)',
        };
      }
    }
    if (candidates.length === 0) {
      return {
        ok: false,
        code: 'MISSING_API_KEY',
        message: 'no model candidates resolved for this request',
      };
    }

    const logTokenUsage = async (usage: unknown, provider: string, model: string) => {
      if (!usage || !payload.userId) return;
      const { TokenUsageService } = await import('@/lib/analytics/token-usage');
      void TokenUsageService.logSDKResult(payload.userId, usage, {
        source: purpose.source,
        provider,
        model,
        keyOrigin: purpose.keyOrigin,
        purpose: payload.purpose,
        promptVersion: PromptRegistry.getCompiledVersion(payload.purpose),
      }).catch(ignoreBestEffort);
    };

    const cascadeRes = await executeWithCascade<LlmGatewaySuccess>({
      candidates,
      userId: payload.userId,
      breaker,
      isAborted: () => Boolean(deps.signal?.aborted),
      isDeadlineExceeded: deadlineExceeded,
      attempt: async ({ candidate, actualModelMeta }) => {
        const injectableModel = candidate.apiKey ? toInjectableStructuredModel(candidate) : undefined;
        const thinkingDecision = resolveThinkingSchedule({
          purposeName: payload.purpose,
          policy: purpose.thinkingPolicy,
          legacyDisableThinking: purpose.disableThinking,
          metaCompilerAdvice: metaThinkingAdvice,
          callerHint: payload.thinkingHint,
          variables: effectiveVariables,
          baseMaxTokens: purpose.maxTokens,
          timeoutMs: purpose.timeoutMs,
          candidate,
        });
        console.info(formatThinkingDecisionLog(payload.purpose, candidate, thinkingDecision));
        const commonWithCandidate = {
          ...common,
          provider: candidate.provider,
          modelId: candidate.modelId,
          ...(candidate.apiFormat ? { apiFormat: candidate.apiFormat } : {}),
          ...(candidate.baseURL ? { baseURL: candidate.baseURL } : {}),
          thinkingMode: thinkingDecision.effectiveMode,
          ...(thinkingDecision.thinkingBudgetTokens !== undefined
            ? { thinkingBudgetTokens: thinkingDecision.thinkingBudgetTokens }
            : {}),
          ...(thinkingDecision.effectiveMaxTokens !== undefined
            ? { maxTokens: thinkingDecision.effectiveMaxTokens }
            : {}),
          ...(injectableModel ? { model: injectableModel } : {}),
        };

        if (purpose.kind === 'text') {
          const result = await (deps.completeFn ?? generateCompletionText)(
            commonWithCandidate as GenerateCompletionTextOptions
          );
          const reasoningTokens = extractReasoningTokensFromUsage(result.usage);
          recordObservedReasoning(candidate, thinkingDecision.effectiveMode, reasoningTokens);
          console.info(
            formatThinkingOutcomeLog(payload.purpose, candidate, thinkingDecision, {
              reasoningTokens,
              completionTokens: extractCompletionTokensFromUsage(result.usage),
              contentChars: result.text.length,
            })
          );
          await logTokenUsage(result.usage, candidate.provider, candidate.modelId);
          return {
            ok: true,
            value: {
              ok: true,
              text: result.text,
              finishReason: result.finishReason,
              usage: mergeUsage(phase1Usage, result.usage),
              ...actualModelMeta,
              ...(briefState ? { briefState } : {}),
            },
          };
        }

        const result = await (deps.generateFn ?? generateStructured)({
          ...commonWithCandidate,
          schema: purpose.schema as z.ZodType<unknown>,
          ...(purpose.normalizeOutput ? { normalizeOutput: purpose.normalizeOutput } : {}),
        } as GenerateStructuredOptions<unknown>);
        const reasoningTokens = extractReasoningTokensFromUsage(result.usage);
        recordObservedReasoning(candidate, thinkingDecision.effectiveMode, reasoningTokens);
        console.info(
          formatThinkingOutcomeLog(payload.purpose, candidate, thinkingDecision, {
            reasoningTokens,
            completionTokens: extractCompletionTokensFromUsage(result.usage),
          })
        );
        await logTokenUsage(result.usage, candidate.provider, candidate.modelId);
        return {
          ok: true,
          value: {
            ok: true,
            object: result.object,
            mode: result.mode,
            finishReason: result.finishReason,
            usage: mergeUsage(phase1Usage, result.usage),
            ...actualModelMeta,
            ...(briefState ? { briefState } : {}),
          },
        };
      },
    });

    if (cascadeRes.status === 'succeeded') {
      return cascadeRes.value;
    }
    if (cascadeRes.status === 'aborted') {
      return { ok: false, code: 'GENERATION_FAILED', message: 'Request aborted' };
    }
    if (cascadeRes.status === 'deadline_exceeded') {
      return {
        ok: false,
        code: 'GENERATION_FAILED',
        message: `generation timed out after ${deadlineMs}ms (purpose deadline)`,
      };
    }
    if (cascadeRes.status === 'fatal_error') {
      if (cascadeRes.error instanceof MissingApiKeyError) {
        return {
          ok: false,
          code: 'MISSING_API_KEY',
          message: cascadeRes.error.message,
          provider: cascadeRes.candidate.provider,
          model: cascadeRes.candidate.modelId,
        };
      }
      return {
        ok: false,
        code: 'BUDGET_EXCEEDED',
        message: 'LLM budget exceeded — defer and retry later',
        provider: cascadeRes.candidate.provider,
        model: cascadeRes.candidate.modelId,
      };
    }
    if (cascadeRes.status === 'all_circuit_broken') {
      return {
        ok: false,
        code: 'GENERATION_FAILED',
        message: 'All candidate providers are currently circuit-broken (OPEN). Please retry later.',
      };
    }
    if (cascadeRes.lastError) {
      return toGatewayFailure(cascadeRes.lastError, cascadeRes.lastCandidate);
    }
    return {
      ok: false,
      code: 'GENERATION_FAILED',
      message: 'All candidate providers failed to generate',
    };
  } finally {
    if (deadlineTimer) {
      clearTimeout(deadlineTimer);
    }
    if (deadlineController && deps.signal) {
      deps.signal.removeEventListener('abort', onParentAbort);
    }
    if (release) {
      release();
    }
  }
}

export function runLlmGatewayStream(
  payload: LlmGenerateRequest,
  deps: LlmGatewayDeps = {},
  options?: { isInternal?: boolean },
): ReadableStream<Uint8Array> {
  const session = new StreamSession({
    purpose: payload.purpose,
    callId: deps.callId,
    pingIntervalMs: deps.pingIntervalMs,
    signal: deps.signal,
  });

  return new ReadableStream<Uint8Array>({
    async start(controller) {
      if (!session.attachController(controller)) {
        return;
      }

      const streamCandidateRef: { current: ModelCandidate | null } = { current: null };
      let streamDeadlineTimer: ReturnType<typeof setTimeout> | null = null;
      let streamDeadlineAbort: AbortController | null = null;
      let onSessionAbortForDeadline: (() => void) | null = null;
      let streamDeadlineMs: number | undefined;
      try {
        if (session.cancelled) {
          session.setOutcome('cancelled');
          return;
        }
        const purpose = lookupLlmPurpose(payload.purpose);
        if (!purpose) {
          session.setOutcome('error');
          session.send({
            type: 'error',
            ok: false,
            code: 'UNKNOWN_PURPOSE',
            message: `purpose not registered: ${payload.purpose}`,
          });
          return;
        }

        if (!options?.isInternal) {
          if (!deps.coordinator && !deps.cascadeCandidates && !purpose.fastLaneConcurrency) {
            await syncDefaultCoordinatorLimitsFromPolicy();
          }
          const coordinator = resolveCoordinatorForPurpose(purpose, deps.coordinator);
          const release = await coordinator.acquire(payload.userId, purpose.priority, { signal: deps.signal });
          session.setRelease(release);
        }
        if (session.cancelled) {
          session.setOutcome('cancelled');
          session.releaseSlot();
          return;
        }

        let effectiveVariables = payload.variables;
        let phase1Usage: unknown = undefined;
        let briefState: MetaBriefState | undefined = undefined;
        let metaThinkingAdvice: ThinkingAdvice | undefined = undefined;

        if (purpose.metaCompiler && !options?.isInternal) {
          const metaRes = await executeMetaCompilation(purpose, payload, deps);
          if (metaRes.isCancelled || session.cancelled) {
            session.setOutcome('cancelled');
            session.releaseSlot();
            return;
          }
          if (metaRes.fatalError) {
            session.setOutcome('error');
            session.send({
              type: 'error',
              ...metaRes.fatalError,
            });
            return;
          }
          effectiveVariables = metaRes.variables;
          phase1Usage = metaRes.phase1Usage;
          briefState = metaRes.briefState;
          metaThinkingAdvice = metaRes.thinkingAdvice;
          logMetaBriefState(briefState, payload.purpose, purpose.metaCompiler.metaPurpose);
        }

        if (session.cancelled) {
          session.setOutcome('cancelled');
          session.releaseSlot();
          return;
        }

        const prompt = await purpose.compile(effectiveVariables);
        // Mirror runLlmGatewayGenerate's purpose deadline so streaming purposes enforce timeoutMs too.
        streamDeadlineMs = purpose.timeoutMs;
        if (streamDeadlineMs) {
          streamDeadlineAbort = new AbortController();
          onSessionAbortForDeadline = () => streamDeadlineAbort?.abort(session.upstreamAbort.signal.reason);
          if (session.upstreamAbort.signal.aborted) {
            streamDeadlineAbort.abort(session.upstreamAbort.signal.reason);
          } else {
            session.upstreamAbort.signal.addEventListener('abort', onSessionAbortForDeadline, { once: true });
          }
          streamDeadlineTimer = setTimeout(() => {
            streamDeadlineAbort?.abort(new Error(`purpose deadline exceeded (${streamDeadlineMs}ms)`));
          }, streamDeadlineMs);
        }
        const streamDeadlineExceeded = () =>
          Boolean(streamDeadlineAbort?.signal.aborted) && !session.cancelled;
        const effectiveStreamSignal = streamDeadlineAbort?.signal ?? session.upstreamAbort.signal;

        const common = {
          prompt,
          userId: payload.userId ?? undefined,
          keyOrigin: purpose.keyOrigin,
          source: purpose.source,
          ...(purpose.temperature !== undefined ? { temperature: purpose.temperature } : {}),
          ...(purpose.maxTokens !== undefined ? { maxTokens: purpose.maxTokens } : {}),
        };

        const breaker = deps.circuitBreaker ?? defaultCircuitBreaker;
        let candidates = deps.cascadeCandidates;
        if (!candidates) {
          candidates = await resolveCascadeCandidates(payload.purpose, payload.userId, {
            provider: payload.preferredProvider,
            model: payload.preferredModel,
            strict: payload.strictPreferredModel,
          });
        }
        if (candidates.length === 0) {
          throw new UserKeyUnavailableError(
            'MISSING_API_KEY',
            'no model candidates resolved for this request'
          );
        }

        const cascadeRes = await executeWithCascade<void>({
          candidates,
          userId: payload.userId,
          breaker,
          isAborted: () => session.cancelled,
          isDeadlineExceeded: streamDeadlineExceeded,
          onAttemptStart: () => session.beginCascadeAttempt(),
          hasAttemptEmittedOutput: () => session.hasEmittedContentInAttempt(),
          onCascade: () => session.resetForCascade(),
          attempt: async ({ candidate, actualModelMeta }) => {
            streamCandidateRef.current = candidate;
            const injectableModel = candidate.apiKey ? toInjectableStructuredModel(candidate) : undefined;
            const thinkingDecision: ThinkingDecision = resolveThinkingSchedule({
              purposeName: payload.purpose,
              policy: purpose.thinkingPolicy,
              legacyDisableThinking: purpose.disableThinking,
              metaCompilerAdvice: metaThinkingAdvice,
              callerHint: payload.thinkingHint,
              variables: effectiveVariables,
              baseMaxTokens: purpose.maxTokens,
              timeoutMs: purpose.timeoutMs,
              candidate,
            });
            console.info(formatThinkingDecisionLog(payload.purpose, candidate, thinkingDecision));
            const candidateCommon = {
              ...common,
              provider: candidate.provider,
              modelId: candidate.modelId,
              ...(candidate.apiFormat ? { apiFormat: candidate.apiFormat } : {}),
              ...(candidate.baseURL ? { baseURL: candidate.baseURL } : {}),
              thinkingMode: thinkingDecision.effectiveMode,
              ...(thinkingDecision.thinkingBudgetTokens !== undefined
                ? { thinkingBudgetTokens: thinkingDecision.thinkingBudgetTokens }
                : {}),
              ...(thinkingDecision.effectiveMaxTokens !== undefined
                ? { maxTokens: thinkingDecision.effectiveMaxTokens }
                : {}),
              ...(injectableModel ? { model: injectableModel } : {}),
              abortSignal: effectiveStreamSignal,
            };

            const pumpWithThinkingSelfHeal = async (
              runStream: StreamFn,
              baseOpts: GenerateCompletionTextOptions
            ): Promise<{
              cancelled: boolean;
              fullText: string;
              finishReason?: unknown;
              rawFinishReason?: unknown;
              usage?: unknown;
              effectiveModeUsed: ThinkingMode;
            }> => {
              const runOnce = async (opts: GenerateCompletionTextOptions) => {
                const streamResult = await runStream(opts);
                const fullText = await session.pump(streamResult);
                if (session.cancelled) {
                  return { cancelled: true, fullText };
                }
                const meta = await session.resolveMetadata(streamResult);
                return { cancelled: false, fullText, ...meta };
              };

              try {
                const out = await runOnce(baseOpts);
                return { ...out, effectiveModeUsed: thinkingDecision.effectiveMode };
              } catch (err) {
                if (
                  !session.cancelled &&
                  !session.hasEmittedContentInAttempt() &&
                  thinkingDecision.effectiveMode !== 'default' &&
                  isThinkingParamCompat400(err, candidate.provider, candidate.modelId, candidate.apiFormat)
                ) {
                  const upstream = extractUpstreamError(err, {
                    provider: candidate.provider,
                    model: candidate.modelId,
                  });
                  recordThinkingParamRejected(
                    { provider: candidate.provider, baseURL: candidate.baseURL, modelId: candidate.modelId },
                    thinkingDecision.effectiveMode,
                    upstream.message
                  );
                  console.warn(
                    `[thinking-scheduler] stream 400 compat self-heal: purpose=${payload.purpose} model=${candidate.provider}/${candidate.modelId} mode=${thinkingDecision.effectiveMode} -> retrying with default`
                  );
                  session.beginCascadeAttempt();
                  const retryOpts: GenerateCompletionTextOptions = {
                    ...baseOpts,
                    thinkingMode: 'default',
                    thinkingBudgetTokens: undefined,
                    disableThinking: undefined,
                    enableThinking: undefined,
                  };
                  const out = await runOnce(retryOpts);
                  return { ...out, effectiveModeUsed: 'default' };
                }
                throw err;
              }
            };

            if (purpose.kind === 'text') {
              if (deps.completeFn) {
                const result = await deps.completeFn(candidateCommon as GenerateCompletionTextOptions);
                recordObservedReasoning(
                  candidate,
                  thinkingDecision.effectiveMode,
                  extractReasoningTokensFromUsage(result.usage)
                );
                session.recordTextPart();
                session.send({ type: 'chunk', kind: 'content', delta: result.text });
                session.send({
                  type: 'done',
                  ok: true,
                  text: result.text,
                  finishReason: result.finishReason,
                  usage: mergeUsage(phase1Usage, result.usage),
                  ...actualModelMeta,
                  ...(briefState ? { briefState } : {}),
                });
                return { ok: true, value: undefined };
              }
              const runStream = deps.streamFn ?? streamCompletionText;
              const pumped = await pumpWithThinkingSelfHeal(
                runStream,
                candidateCommon as GenerateCompletionTextOptions
              );
              if (pumped.cancelled) {
                return { ok: false, aborted: true };
              }
              const { fullText, finishReason, usage, effectiveModeUsed } = pumped;
              const reasoningTokens = extractReasoningTokensFromUsage(usage);
              const reasoningParts = session.getObservedReasoningParts();
              recordObservedReasoning(
                candidate,
                effectiveModeUsed,
                Math.max(reasoningParts, reasoningTokens)
              );
              console.info(
                formatThinkingOutcomeLog(payload.purpose, candidate, thinkingDecision, {
                  reasoningTokens,
                  completionTokens: extractCompletionTokensFromUsage(usage),
                  reasoningParts,
                  contentChars: fullText.length,
                })
              );
              const combinedUsage = mergeUsage(phase1Usage, usage);
              session.send({
                type: 'done',
                ok: true,
                text: fullText,
                finishReason,
                ...(combinedUsage ? { usage: combinedUsage } : {}),
                ...actualModelMeta,
                ...(briefState ? { briefState } : {}),
              });
              return { ok: true, value: undefined };
            }

            if (deps.generateFn) {
              session.recordOtherPart();
              const result = await deps.generateFn({
                ...candidateCommon,
                schema: purpose.schema as z.ZodType<unknown>,
              } as GenerateStructuredOptions<unknown>);
              recordObservedReasoning(
                candidate,
                thinkingDecision.effectiveMode,
                extractReasoningTokensFromUsage((result as { usage?: unknown }).usage)
              );
              session.send({
                type: 'done',
                ok: true,
                object: result.object,
                mode: result.mode,
                finishReason: result.finishReason,
                usage: mergeUsage(phase1Usage, (result as { usage?: unknown }).usage),
                ...actualModelMeta,
                ...(briefState ? { briefState } : {}),
              });
              return { ok: true, value: undefined };
            }

            // Structured stream cannot use json_schema or cascade after chunks emit; final Zod gate enforces schema at stream end.
            const runStructuredStream = deps.streamFn ?? streamCompletionText;
            const pumped = await pumpWithThinkingSelfHeal(
              runStructuredStream,
              candidateCommon as GenerateCompletionTextOptions
            );
            if (pumped.cancelled) {
              return { ok: false, aborted: true };
            }
            const { fullText, finishReason, rawFinishReason, usage, effectiveModeUsed } = pumped;
            const reasoningTokens = extractReasoningTokensFromUsage(usage);
            const reasoningParts = session.getObservedReasoningParts();
            recordObservedReasoning(
              candidate,
              effectiveModeUsed,
              Math.max(reasoningParts, reasoningTokens)
            );
            console.info(
              formatThinkingOutcomeLog(payload.purpose, candidate, thinkingDecision, {
                reasoningTokens,
                completionTokens: extractCompletionTokensFromUsage(usage),
                reasoningParts,
                contentChars: fullText.length,
              })
            );
            const strippedText = stripReasoningBlocks(fullText);
            let extracted = extractFirstJsonObject(strippedText);
            // A token-limit cut leaves containers open: the closer must not turn the missing tail into a shorter valid payload.
            const truncated =
              isTruncatedFinishReason(finishReason) || isTruncatedFinishReason(rawFinishReason);
            if (extracted === undefined) {
              extracted = fastExtractJsonObject(strippedText, { closeTruncated: !truncated });
            }
            if (extracted === undefined) {
              if (truncated) {
                throw new TruncatedOutputError(
                  `streamed output hit the token limit before its JSON closed (finishReason=${String(rawFinishReason ?? finishReason)}, len=${fullText.length})`
                );
              }
              throw new Error(`streamed output contains no complete JSON object (len=${fullText.length})`);
            }
            const normalized = purpose.normalizeOutput ? purpose.normalizeOutput(extracted) : extracted;
            const checked = (purpose.schema as z.ZodType<unknown> | undefined)?.safeParse(normalized);
            if (!checked || !checked.success) {
              const issues = checked && !checked.success ? JSON.stringify(checked.error.issues) : 'purpose has no schema';
              throw new Error(`streamed output failed schema validation: ${issues.slice(0, 300)}`);
            }
            // Usage is recorded by streamCompletionText onFinish; skip duplicate ledger write here.
            session.send({
              type: 'done',
              ok: true,
              text: JSON.stringify(checked.data),
              object: checked.data,
              finishReason,
              usage: mergeUsage(phase1Usage, usage),
              ...actualModelMeta,
              ...(briefState ? { briefState } : {}),
            });
            return { ok: true, value: undefined };
          },
        });

        if (cascadeRes.status === 'aborted') {
          session.setOutcome('cancelled');
          return;
        }
        if (cascadeRes.status === 'deadline_exceeded') {
          const cand = streamCandidateRef.current;
          session.setOutcome('error');
          session.send({
            type: 'error',
            ok: false,
            code: 'UPSTREAM_NETWORK_ERROR',
            message: `purpose deadline exceeded (${streamDeadlineMs}ms)`,
            ...(cand ? { provider: cand.provider, model: cand.modelId } : {}),
          });
          return;
        }
        if (cascadeRes.status === 'all_circuit_broken') {
          session.setOutcome('error');
          session.send({
            type: 'error',
            ok: false,
            code: 'GENERATION_FAILED',
            message: 'All candidate providers are currently circuit-broken (OPEN). Please retry later.',
          });
          return;
        }
        if (cascadeRes.status === 'fatal_error') {
          streamCandidateRef.current = cascadeRes.candidate;
          throw cascadeRes.error;
        }
        if (cascadeRes.status === 'exhausted' && cascadeRes.lastError) {
          streamCandidateRef.current = cascadeRes.lastCandidate;
          throw cascadeRes.lastError;
        }
      } catch (err) {
        if (session.cancelled) {
          session.setOutcome('cancelled');
        } else {
          const cand = streamCandidateRef.current;
          session.setOutcome('error');
          if (err instanceof UserKeyUnavailableError) {
            session.send({ type: 'error', ok: false, code: err.code, message: err.message });
          } else if (err instanceof MissingApiKeyError) {
            session.send({
              type: 'error',
              ok: false,
              code: 'MISSING_API_KEY',
              message: err.message,
              ...(cand ? { provider: cand.provider, model: cand.modelId } : {}),
            });
          } else if (err instanceof BudgetExceededError) {
            session.send({
              type: 'error',
              ok: false,
              code: 'BUDGET_EXCEEDED',
              message: 'LLM budget exceeded — defer and retry later',
              ...(cand ? { provider: cand.provider, model: cand.modelId } : {}),
            });
          } else {
            const failure = toGatewayFailure(err, cand);
            session.send({
              type: 'error',
              ...failure,
            });
          }
        }
      } finally {
        if (streamDeadlineTimer) clearTimeout(streamDeadlineTimer);
        if (onSessionAbortForDeadline) {
          session.upstreamAbort.signal.removeEventListener('abort', onSessionAbortForDeadline);
        }
        session.terminate(session.currentOutcome);
      }
    },
    cancel(reason) {
      session.terminate('cancelled', reason ?? 'stream cancelled by consumer');
    },
  });
}
