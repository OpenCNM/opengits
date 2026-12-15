import {
  getEffectiveModelThinkingCapability,
  isBinaryToggleThinkingEndpoint,
  isThinkingWireRejected,
  type ModelThinkingType,
  type ThinkingMode,
} from './thinking-adapter';

export type ThinkingLevel = 'off' | 'light' | 'deep';

export type ThinkingPolicy =
  | { kind: 'fixed'; level: ThinkingLevel }
  | { kind: 'adaptive'; defaultLevel: ThinkingLevel; binaryLightFallback?: 'off' | 'on' };

export interface ThinkingAdvice {
  level: ThinkingLevel;
  reason?: string;
}

export interface ThinkingHint {
  level?: ThinkingLevel;
  escalation?: 'up' | 'down';
  reason?: string;
}

export type ThinkingDecisionSource =
  | 'policy_fixed'
  | 'feedback_escalation'
  | 'feedback_deescalation'
  | 'caller_hint'
  | 'meta_compiler'
  | 'policy_default';

export interface ThinkingScheduleInput {
  purposeName: string;
  policy?: ThinkingPolicy;
  legacyDisableThinking?: boolean;
  metaCompilerAdvice?: ThinkingAdvice | null;
  callerHint?: ThinkingHint | null;
  variables?: Record<string, unknown>;
  baseMaxTokens?: number;
  timeoutMs?: number;
  candidate: {
    provider?: string;
    baseURL?: string;
    modelId?: string;
    apiFormat?: 'openai' | 'anthropic';
  };
}

export interface ThinkingDecision {
  requestedLevel: ThinkingLevel;
  effectiveLevel: ThinkingLevel;
  effectiveMode: ThinkingMode;
  effectiveMaxTokens?: number;
  thinkingBudgetTokens?: number;
  source: ThinkingDecisionSource;
  reason: string;
  envelopeCapped: boolean;
  capabilityType: ModelThinkingType;
  supportsThinking: boolean;
  wireRejectedCached: boolean;
}

// Fast-timeout interactive calls (e.g. 3s diagram coloring, 8s topology scout, 12s sampler) cannot finish deep thinking in time.
const FAST_TIMEOUT_CAP_MS = 15_000;
const ADAPTIVE_HEADROOM_CEILING = 16_384;
const LIGHT_HEADROOM_TOKENS = 2_048;
const DEEP_HEADROOM_TOKENS = 6_144;

const LEVELS: readonly ThinkingLevel[] = ['off', 'light', 'deep'] as const;

function stepLevel(level: ThinkingLevel, delta: 1 | -1): ThinkingLevel {
  const idx = LEVELS.indexOf(level);
  const next = Math.max(0, Math.min(LEVELS.length - 1, idx + delta));
  return LEVELS[next];
}

function levelToMode(level: ThinkingLevel): ThinkingMode {
  if (level === 'off') return 'fast';
  if (level === 'light') return 'light';
  return 'deep';
}

function hasNonEmptyString(value: unknown): boolean {
  return typeof value === 'string' && value.trim().length > 0;
}

export function resolveThinkingSchedule(input: ThinkingScheduleInput): ThinkingDecision {
  const { policy, legacyDisableThinking, metaCompilerAdvice, callerHint, variables, baseMaxTokens, timeoutMs, candidate } = input;

  let requestedLevel: ThinkingLevel = 'off';
  let source: ThinkingDecisionSource = 'policy_default';
  let reason = 'default_off';

  if (policy?.kind === 'fixed') {
    requestedLevel = policy.level;
    source = 'policy_fixed';
    reason = 'purpose_fixed_policy';
  } else if (!policy && legacyDisableThinking === true) {
    requestedLevel = 'off';
    source = 'policy_fixed';
    reason = 'legacy_disable_thinking';
  } else {
    if (metaCompilerAdvice?.level) {
      requestedLevel = metaCompilerAdvice.level;
      source = 'meta_compiler';
      reason = metaCompilerAdvice.reason?.trim() || 'meta_compiler_advice';
    } else {
      requestedLevel = policy?.defaultLevel ?? 'off';
      source = 'policy_default';
      reason = 'purpose_adaptive_default';
    }

    if (callerHint?.escalation === 'down') {
      requestedLevel = stepLevel(requestedLevel, -1);
      source = 'feedback_deescalation';
      reason = callerHint.reason?.trim() || 'caller_deescalation';
    } else if (callerHint?.escalation === 'up') {
      requestedLevel = stepLevel(requestedLevel, 1);
      source = 'feedback_escalation';
      reason = callerHint.reason?.trim() || 'caller_escalation';
    } else if (callerHint?.level) {
      requestedLevel = callerHint.level;
      source = 'caller_hint';
      reason = callerHint.reason?.trim() || 'caller_hint';
    } else if (hasNonEmptyString(variables?.planFeedback)) {
      requestedLevel = stepLevel(requestedLevel, 1);
      source = 'feedback_escalation';
      reason = 'plan_feedback_retry';
    } else if (hasNonEmptyString(variables?.groundingFeedback)) {
      requestedLevel = stepLevel(requestedLevel, 1);
      source = 'feedback_escalation';
      reason = 'grounding_feedback_retry';
    }
  }

  let effectiveLevel: ThinkingLevel = requestedLevel;
  let envelopeCapped = false;
  if (timeoutMs !== undefined && timeoutMs <= FAST_TIMEOUT_CAP_MS && effectiveLevel !== 'off') {
    effectiveLevel = 'off';
    envelopeCapped = true;
    reason = `${reason};capped_by_timeout(${timeoutMs}ms)`;
  }

  // On binary-toggle hybrid endpoints (e.g. Zhipu/SiliconFlow where light === deep on the wire),
  // heavy prose writers with binaryLightFallback='off' only enable full thinking on explicit 'deep' or retry escalation.
  if (
    effectiveLevel === 'light' &&
    policy?.kind === 'adaptive' &&
    policy.binaryLightFallback === 'off' &&
    source !== 'feedback_escalation' &&
    isBinaryToggleThinkingEndpoint(candidate)
  ) {
    effectiveLevel = 'off';
    reason = `${reason};binary_toggle_light_as_off`;
  }

  const capability = getEffectiveModelThinkingCapability(candidate);
  const mappedMode = levelToMode(effectiveLevel);
  const wireRejectedCached = isThinkingWireRejected(candidate, mappedMode);

  const effectiveMode: ThinkingMode =
    capability.type === 'non-thinking' || wireRejectedCached ? 'default' : mappedMode;

  let effectiveMaxTokens = baseMaxTokens;
  let thinkingBudgetTokens: number | undefined;
  if (baseMaxTokens !== undefined && effectiveLevel !== 'off' && capability.supportsThinking) {
    const headroom = effectiveLevel === 'deep' ? DEEP_HEADROOM_TOKENS : LIGHT_HEADROOM_TOKENS;
    if (baseMaxTokens < ADAPTIVE_HEADROOM_CEILING) {
      effectiveMaxTokens = Math.min(ADAPTIVE_HEADROOM_CEILING, baseMaxTokens + headroom);
    }
    const availableHeadroom = Math.max(0, (effectiveMaxTokens ?? baseMaxTokens) - baseMaxTokens);
    const defaultBudget = effectiveLevel === 'deep' ? 4000 : 2048;
    thinkingBudgetTokens =
      availableHeadroom >= 1024 ? Math.min(defaultBudget, availableHeadroom) : defaultBudget;
  }

  return {
    requestedLevel,
    effectiveLevel,
    effectiveMode,
    effectiveMaxTokens,
    thinkingBudgetTokens,
    source,
    reason,
    envelopeCapped,
    capabilityType: capability.type,
    supportsThinking: capability.supportsThinking,
    wireRejectedCached,
  };
}

export function extractReasoningTokensFromUsage(usage: unknown): number {
  if (!usage || typeof usage !== 'object') return 0;
  const u = usage as Record<string, unknown>;
  const directKeys = ['reasoningTokens', 'reasoning_tokens'];
  for (const k of directKeys) {
    const v = u[k];
    if (typeof v === 'number' && Number.isFinite(v) && v > 0) return v;
  }
  const nestedContainers = ['outputTokenDetails', 'completion_tokens_details', 'completionTokensDetails'];
  for (const c of nestedContainers) {
    const obj = u[c];
    if (!obj || typeof obj !== 'object') continue;
    const rec = obj as Record<string, unknown>;
    for (const k of directKeys) {
      const v = rec[k];
      if (typeof v === 'number' && Number.isFinite(v) && v > 0) return v;
    }
  }
  return 0;
}

export function extractCompletionTokensFromUsage(usage: unknown): number {
  if (!usage || typeof usage !== 'object') return 0;
  const u = usage as Record<string, unknown>;
  for (const k of ['completionTokens', 'outputTokens', 'completion_tokens', 'output_tokens']) {
    const v = u[k];
    if (typeof v === 'number' && Number.isFinite(v) && v > 0) return v;
  }
  return 0;
}

export function formatThinkingDecisionLog(
  purposeName: string,
  candidate: { provider?: string; modelId?: string },
  decision: ThinkingDecision
): string {
  const modelLabel = [candidate.provider, candidate.modelId].filter(Boolean).join('/') || 'unknown';
  return `[thinking-scheduler] purpose=${purposeName} requested=${decision.requestedLevel}(${decision.source}) effective=${decision.effectiveLevel} mode=${decision.effectiveMode} cap=${decision.capabilityType} model=${modelLabel} maxTokens=${decision.effectiveMaxTokens ?? 'default'}${decision.wireRejectedCached ? ' wire_cached_skip=true' : ''}${decision.envelopeCapped ? ' envelope_capped=true' : ''} reason=${JSON.stringify(decision.reason)}`;
}

export function formatThinkingOutcomeLog(
  purposeName: string,
  candidate: { provider?: string; modelId?: string },
  decision: ThinkingDecision,
  metrics: { reasoningTokens: number; completionTokens: number; reasoningParts?: number; contentChars?: number }
): string {
  const modelLabel = [candidate.provider, candidate.modelId].filter(Boolean).join('/') || 'unknown';
  return `[thinking-outcome] purpose=${purposeName} model=${modelLabel} effective=${decision.effectiveLevel}(${decision.source}) reasoning_tokens=${metrics.reasoningTokens} completion_tokens=${metrics.completionTokens}${metrics.reasoningParts !== undefined ? ` reasoning_parts=${metrics.reasoningParts}` : ''}${metrics.contentChars !== undefined ? ` content_chars=${metrics.contentChars}` : ''}`;
}
