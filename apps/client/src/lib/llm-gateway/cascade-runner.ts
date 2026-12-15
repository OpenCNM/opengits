import { MissingApiKeyError } from '@/lib/ai';
import { BudgetExceededError } from '@/lib/llm-budget';
import type { ModelCandidate } from '@/lib/ai/user-model-resolver';
import { buildBreakerKey, type CircuitBreaker } from './circuit-breaker';
import { extractUpstreamError, TruncatedOutputError } from './upstream-error';

export interface CascadeAttemptContext {
  candidate: ModelCandidate;
  index: number;
  breakerKey: string;
  fallbackFrom?: string;
  actualModelMeta: {
    actualProvider: string;
    actualModel: string;
    fallbackFrom?: string;
  };
}

export type CascadeExecutionResult<T> =
  | { status: 'succeeded'; value: T }
  | { status: 'aborted' }
  | { status: 'deadline_exceeded' }
  | { status: 'all_circuit_broken' }
  | { status: 'fatal_error'; error: MissingApiKeyError | BudgetExceededError; candidate: ModelCandidate }
  | { status: 'exhausted'; lastError: unknown; lastCandidate: ModelCandidate | null };

export interface ExecuteWithCascadeParams<T> {
  candidates: ModelCandidate[];
  userId?: string | null;
  breaker: CircuitBreaker;
  isAborted: () => boolean;
  isDeadlineExceeded?: () => boolean;
  hasAttemptEmittedOutput?: () => boolean;
  onAttemptStart?: () => void;
  onCascade?: (failed: ModelCandidate, next: ModelCandidate, err: unknown) => void;
  attempt: (ctx: CascadeAttemptContext) => Promise<{ ok: true; value: T } | { ok: false; aborted: true }>;
}

/**
 * Shared candidate-cascade loop for both generate and stream LLM gateway paths.
 * Centralizes circuit-breaker gating, probe release on non-provider faults (abort/deadline/key/budget),
 * and structured fallback logging so generate & stream never drift.
 */
export async function executeWithCascade<T>(
  params: ExecuteWithCascadeParams<T>
): Promise<CascadeExecutionResult<T>> {
  const {
    candidates,
    userId,
    breaker,
    isAborted,
    isDeadlineExceeded,
    hasAttemptEmittedOutput,
    onAttemptStart,
    onCascade,
    attempt,
  } = params;

  let lastError: unknown = null;
  let lastCandidate: ModelCandidate | null = null;
  let preservedTruncated: { error: unknown; candidate: ModelCandidate } | null = null;
  let attempts = 0;
  let skippedByBreaker = 0;

  for (let i = 0; i < candidates.length; i++) {
    const candidate = candidates[i];
    const breakerKey = buildBreakerKey(candidate.provider, candidate.modelId, userId);

    if (isDeadlineExceeded?.()) {
      return { status: 'deadline_exceeded' };
    }

    if (!breaker.canExecute(breakerKey)) {
      skippedByBreaker++;
      console.warn(
        `[LLM-Gateway] Provider ${candidate.provider}/${candidate.modelId} circuit breaker is OPEN (fast-fail, 0 network overhead)`
      );
      continue;
    }

    attempts++;
    onAttemptStart?.();
    const fallbackFrom =
      i > 0 && candidates[0] ? `${candidates[0].provider}/${candidates[0].modelId}` : undefined;
    const actualModelMeta = {
      actualProvider: candidate.provider,
      actualModel: candidate.modelId,
      ...(fallbackFrom ? { fallbackFrom } : {}),
    };

    try {
      const res = await attempt({
        candidate,
        index: i,
        breakerKey,
        fallbackFrom,
        actualModelMeta,
      });
      if (!res.ok) {
        breaker.releaseProbe(breakerKey);
        return { status: 'aborted' };
      }
      breaker.recordSuccess(breakerKey);
      return { status: 'succeeded', value: res.value };
    } catch (err) {
      const emittedInThisAttempt = hasAttemptEmittedOutput?.() ?? false;
      if (err instanceof TruncatedOutputError && emittedInThisAttempt) {
        preservedTruncated = { error: err, candidate };
      } else if (emittedInThisAttempt) {
        // Backup candidate emitted chunks and flushed reset, superseding any earlier partial stream.
        preservedTruncated = null;
      }
      lastError = err;
      lastCandidate = candidate;

      if (isAborted()) {
        breaker.releaseProbe(breakerKey);
        return { status: 'aborted' };
      }
      if (err instanceof MissingApiKeyError || err instanceof BudgetExceededError) {
        breaker.releaseProbe(breakerKey);
        return { status: 'fatal_error', error: err, candidate };
      }
      if (isDeadlineExceeded?.()) {
        breaker.releaseProbe(breakerKey);
        return { status: 'deadline_exceeded' };
      }

      breaker.recordFailure(breakerKey, err);

      if (i < candidates.length - 1) {
        const nextCandidate = candidates[i + 1];
        onCascade?.(candidate, nextCandidate, err);
        const info = extractUpstreamError(err, {
          provider: candidate.provider,
          model: candidate.modelId,
        });
        const statusOrMsg = info.upstreamStatus || info.code || info.message;
        console.warn(
          `[LLM-Gateway] Provider ${candidate.provider}/${candidate.modelId} failed (${statusOrMsg}), cascading to backup ${nextCandidate.provider}/${nextCandidate.modelId}`
        );
        continue;
      }
      if (preservedTruncated && !emittedInThisAttempt) {
        return {
          status: 'exhausted',
          lastError: preservedTruncated.error,
          lastCandidate: preservedTruncated.candidate,
        };
      }
      return { status: 'exhausted', lastError: err, lastCandidate: candidate };
    }
  }

  if (skippedByBreaker > 0 && attempts === 0) {
    return { status: 'all_circuit_broken' };
  }
  if (preservedTruncated) {
    return {
      status: 'exhausted',
      lastError: preservedTruncated.error,
      lastCandidate: preservedTruncated.candidate,
    };
  }
  return { status: 'exhausted', lastError, lastCandidate };
}
