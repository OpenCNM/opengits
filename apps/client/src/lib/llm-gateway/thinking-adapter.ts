import { TtlCache } from '@/lib/cache/ttl-cache';

export type ModelThinkingType = 'thinking-only' | 'thinking-optional' | 'non-thinking';

export type ThinkingMode = 'fast' | 'light' | 'deep' | 'default';

export interface ModelThinkingCapability {
  type: ModelThinkingType;
  supportsDisable: boolean;
  supportsThinking: boolean;
  description: string;
  observedRuntime?: boolean;
}

export interface ThinkingEndpointKey {
  provider?: string;
  baseURL?: string;
  modelId?: string;
}

interface RuntimeThinkingObservation {
  rejectedModes: Set<ThinkingMode | 'all'>;
  observedThinkingOnly: boolean;
  observedThinkingCapable: boolean;
}

const THINKING_CAPABILITY_CACHE_TTL_MS = 6 * 60 * 60 * 1000;
const THINKING_CAPABILITY_CACHE_MAX_ENTRIES = 512;

const runtimeCapabilityCache = new TtlCache<RuntimeThinkingObservation>(
  THINKING_CAPABILITY_CACHE_TTL_MS,
  THINKING_CAPABILITY_CACHE_MAX_ENTRIES
);

const CANNOT_DISABLE_ERROR_PATTERN = /始终思考|不支持关闭思考|cannot.*disable.*thinking|thinking.*required/i;
const UNIVERSAL_PARAM_REJECT_PATTERN =
  /unknown\s+(?:parameter|field)|unrecognized\s+(?:request\s+)?argument|extra_forbidden|not\s+(?:permitted|allowed)|unexpected\s+keyword/i;

export function normalizeModelId(modelId?: string): string {
  if (!modelId) return '';
  const trimmed = modelId.trim().toLowerCase();
  const lastSlash = trimmed.lastIndexOf('/');
  const baseName = lastSlash >= 0 ? trimmed.slice(lastSlash + 1) : trimmed;
  const colonIdx = baseName.indexOf(':');
  return colonIdx >= 0 ? baseName.slice(0, colonIdx) : baseName;
}

function makeEndpointCacheKey(endpoint: ThinkingEndpointKey): string | null {
  const normModel = normalizeModelId(endpoint.modelId);
  if (!normModel) return null;
  const normProvider = (endpoint.provider || '').trim().toLowerCase();
  const normBaseUrl = (endpoint.baseURL || '').trim().toLowerCase().replace(/\/+$/, '');
  return `${normProvider}|${normBaseUrl}|${normModel}`;
}

function getOrCreateObservation(endpoint: ThinkingEndpointKey): RuntimeThinkingObservation | null {
  const key = makeEndpointCacheKey(endpoint);
  if (!key) return null;
  let obs = runtimeCapabilityCache.get(key);
  if (!obs) {
    obs = {
      rejectedModes: new Set<ThinkingMode | 'all'>(),
      observedThinkingOnly: false,
      observedThinkingCapable: false,
    };
    runtimeCapabilityCache.set(key, obs);
  }
  return obs;
}

// Records a 400 thinking-parameter rejection so subsequent calls to the same (provider, baseURL, modelId) skip it on attempt 1.
export function recordThinkingParamRejected(
  endpoint: ThinkingEndpointKey,
  mode: ThinkingMode,
  errorMessage?: string
): void {
  const obs = getOrCreateObservation(endpoint);
  if (!obs) return;
  const msg = errorMessage || '';
  if (CANNOT_DISABLE_ERROR_PATTERN.test(msg)) {
    obs.rejectedModes.add('fast');
    obs.observedThinkingOnly = true;
    obs.observedThinkingCapable = true;
    return;
  }
  if (UNIVERSAL_PARAM_REJECT_PATTERN.test(msg)) {
    obs.rejectedModes.add('all');
    return;
  }
  if (mode !== 'default') {
    obs.rejectedModes.add(mode);
  } else {
    obs.rejectedModes.add('all');
  }
}

// Records observed reasoning frames or tokens to discover undocumented thinking-capable / thinking-only models at runtime.
export function recordObservedReasoning(
  endpoint: ThinkingEndpointKey,
  requestedMode: ThinkingMode,
  reasoningSignal: number
): void {
  if (!Number.isFinite(reasoningSignal) || reasoningSignal <= 0) return;
  const obs = getOrCreateObservation(endpoint);
  if (!obs) return;
  obs.observedThinkingCapable = true;
  if (requestedMode === 'fast') {
    obs.observedThinkingOnly = true;
  }
}

export function isThinkingWireRejected(endpoint: ThinkingEndpointKey, mode: ThinkingMode): boolean {
  if (mode === 'default') return false;
  const key = makeEndpointCacheKey(endpoint);
  if (!key) return false;
  const obs = runtimeCapabilityCache.get(key);
  if (!obs) return false;
  return obs.rejectedModes.has('all') || obs.rejectedModes.has(mode);
}

export function clearThinkingCapabilityCache(): void {
  runtimeCapabilityCache.clear();
}

export function getModelThinkingCapability(
  modelId?: string,
  providerKey?: string
): ModelThinkingCapability {
  const normId = normalizeModelId(modelId);
  void providerKey;

  const isThinkingOnly =
    normId.includes('deepseek-r1') ||
    normId === 'deepseek-reasoner' ||
    normId.includes('deepseek-reasoner') ||
    normId === 'glm-5.3-flash' ||
    normId.includes('glm-zero') ||
    /^o[134](-|$|mini|preview)/.test(normId) ||
    normId.startsWith('qwq') ||
    /\bthinking-\d{4}\b/.test(normId) ||
    /^qwen3-(?:\d+b|next)[\w.-]*-thinking(?:-|$)/.test(normId) ||
    normId.includes('thinking-only') ||
    normId.includes('reasoning-only');

  if (isThinkingOnly) {
    return {
      type: 'thinking-only',
      supportsDisable: false,
      supportsThinking: true,
      description: '原生深度思考模型（强制长链推理，无法完全关闭）',
    };
  }

  const isQwenHybrid =
    normId.includes('qwen') &&
    (normId.includes('thinking') ||
      normId.includes('reasoning') ||
      ((normId === 'qwen-plus' ||
        normId === 'qwen-plus-latest' ||
        normId === 'qwen-max-latest' ||
        /^qwen[34](?:\.\d+)?(?:-[a-z0-9._-]+)?$/.test(normId)) &&
        !normId.includes('instruct') &&
        !normId.includes('coder')));

  const isGlmHybrid = /^glm-(?:4\.[5-9]|5(?:\.\d+)?)(?:-[a-z0-9._-]+)?$/.test(normId);

  const isClaudeHybrid =
    normId.includes('claude-3-7') ||
    normId.includes('claude-3.7') ||
    /claude-(?:opus|sonnet|haiku)-4(?:[.-]|$)/.test(normId) ||
    /claude-4(?:[.-]|$)/.test(normId);

  const isGeminiHybrid =
    normId.includes('gemini') &&
    (normId.includes('thinking') ||
      (/^gemini-(?:2\.5|3(?:\.\d+)?)-(?:pro|flash)/.test(normId) &&
        !/(?:lite|image|tts|audio|embedding)/.test(normId)));

  const isGpt5Hybrid = /^gpt-5(?:$|-)/.test(normId);
  const isOtherHybrid =
    normId.includes('deepseek-v3.2') ||
    normId.includes('kimi-k2.5') ||
    normId.includes('kimi-k2-thinking');

  const isThinkingOptional =
    isClaudeHybrid ||
    isGeminiHybrid ||
    isGpt5Hybrid ||
    isOtherHybrid ||
    isQwenHybrid ||
    isGlmHybrid ||
    (normId.includes('thinking') && !normId.includes('only'));

  if (isThinkingOptional) {
    return {
      type: 'thinking-optional',
      supportsDisable: true,
      supportsThinking: true,
      description: '混合思考模型（支持自由开启或关闭深度思考）',
    };
  }

  // Never inject thinking options for non-thinking/unknown models; strict endpoints reject unknown fields with 400.
  return {
    type: 'non-thinking',
    supportsDisable: false,
    supportsThinking: false,
    description: '标准直出模型（无深度思考模式）',
  };
}

export function getEffectiveModelThinkingCapability(
  endpoint: ThinkingEndpointKey
): ModelThinkingCapability {
  const prior = getModelThinkingCapability(endpoint.modelId, endpoint.provider);
  const key = makeEndpointCacheKey(endpoint);
  if (!key) return prior;
  const obs = runtimeCapabilityCache.get(key);
  if (!obs) return prior;

  if (obs.observedThinkingOnly) {
    return {
      type: 'thinking-only',
      supportsDisable: false,
      supportsThinking: true,
      description: '运行时识别为原生思考模型（关闭请求仍产出推理流）',
      observedRuntime: true,
    };
  }
  if (obs.observedThinkingCapable && prior.type === 'non-thinking') {
    // Keep type='non-thinking' so unknown wire keys are not guessed blindly, while exposing supportsThinking for token headroom.
    return {
      ...prior,
      supportsThinking: true,
      observedRuntime: true,
    };
  }
  return prior;
}

export function isBinaryToggleThinkingEndpoint(params: {
  modelId?: string;
  provider?: string;
  baseURL?: string;
  apiFormat?: 'openai' | 'anthropic';
}): boolean {
  const cap = getEffectiveModelThinkingCapability(params);
  if (cap.type !== 'thinking-optional') return false;
  const normProvider = (params.provider || '').trim().toLowerCase();
  const normId = normalizeModelId(params.modelId);
  if (params.apiFormat === 'anthropic' || normProvider === 'anthropic') {
    return false;
  }
  return normProvider === 'siliconflow' || normProvider === 'zhipu' || normId.startsWith('glm-');
}

export interface ResolveThinkingOptionsParams {
  modelId?: string;
  provider?: string;
  baseURL?: string;
  apiFormat?: 'openai' | 'anthropic';
  mode?: ThinkingMode;
  disableThinking?: boolean;
  enableThinking?: boolean;
  budgetTokens?: number;
}

export function resolveEffectiveThinkingMode(params: {
  mode?: ThinkingMode;
  disableThinking?: boolean;
  enableThinking?: boolean;
}): ThinkingMode {
  if (params.mode) return params.mode;
  if (params.disableThinking === true) return 'fast';
  if (params.enableThinking === true) return 'deep';
  return 'default';
}

export function buildThinkingProviderOptions(
  params: ResolveThinkingOptionsParams
): Record<string, unknown> | undefined {
  const effectiveMode = resolveEffectiveThinkingMode(params);

  if (effectiveMode === 'default') {
    return undefined;
  }

  if (isThinkingWireRejected(params, effectiveMode)) {
    return undefined;
  }

  const normProvider = (params.provider || '').trim().toLowerCase();
  const normId = normalizeModelId(params.modelId);
  const capability = getEffectiveModelThinkingCapability(params);

  if (capability.type === 'non-thinking') {
    return undefined;
  }

  const isClaudeModel =
    normId.includes('claude-3-7') ||
    normId.includes('claude-3.7') ||
    /claude-(?:opus|sonnet|haiku)-4(?:[.-]|$)/.test(normId) ||
    /claude-4(?:[.-]|$)/.test(normId);

  if (effectiveMode === 'fast') {
    if (capability.type === 'thinking-only') {
      return {
        openai: { reasoningEffort: 'low' },
        openaiCompatible: { reasoningEffort: 'low' },
        compatible: { reasoningEffort: 'low', reasoning_effort: 'low' },
      };
    }

    if (capability.type === 'thinking-optional') {
      if (params.apiFormat === 'anthropic' || normProvider === 'anthropic') {
        return {
          anthropic: { thinking: { type: 'disabled' } },
        };
      }
      if (normProvider === 'siliconflow') {
        return {
          compatible: { enable_thinking: false },
        };
      }
      if (normProvider === 'zhipu' || normId.startsWith('glm-')) {
        return {
          anthropic: { thinking: { type: 'disabled' } },
          compatible: { thinking: { type: 'disabled' } },
        };
      }
      if (isClaudeModel) {
        return {
          anthropic: { thinking: { type: 'disabled' } },
          openai: { reasoningEffort: 'low' },
          openaiCompatible: { reasoningEffort: 'low' },
          compatible: { reasoningEffort: 'low', reasoning_effort: 'low' },
        };
      }
      return {
        anthropic: { thinking: { type: 'disabled' } },
        openai: { reasoningEffort: 'low' },
        openaiCompatible: { reasoningEffort: 'none' },
        compatible: { reasoningEffort: 'none', enable_thinking: false, reasoning_effort: 'none' },
      };
    }
  }

  if (effectiveMode === 'light') {
    const lightBudget = params.budgetTokens && params.budgetTokens > 0 ? params.budgetTokens : 2048;
    if (capability.type === 'thinking-only') {
      return {
        openai: { reasoningEffort: 'low' },
        openaiCompatible: { reasoningEffort: 'low' },
        compatible: { reasoningEffort: 'low', reasoning_effort: 'low' },
      };
    }
    if (capability.type === 'thinking-optional') {
      if (params.apiFormat === 'anthropic' || normProvider === 'anthropic') {
        return {
          anthropic: { thinking: { type: 'enabled', budgetTokens: lightBudget } },
        };
      }
      if (normProvider === 'siliconflow') {
        return {
          compatible: { enable_thinking: true },
        };
      }
      if (normProvider === 'zhipu' || normId.startsWith('glm-')) {
        return {
          anthropic: { thinking: { type: 'enabled', budgetTokens: lightBudget } },
          compatible: { thinking: { type: 'enabled' } },
        };
      }
      return {
        anthropic: { thinking: { type: 'enabled', budgetTokens: lightBudget } },
        openai: { reasoningEffort: 'low' },
        openaiCompatible: { reasoningEffort: 'low' },
        compatible: { reasoningEffort: 'low', enable_thinking: true, reasoning_effort: 'low' },
      };
    }
  }

  if (effectiveMode === 'deep') {
    const deepBudget = params.budgetTokens && params.budgetTokens > 0 ? params.budgetTokens : 4000;
    if (capability.type === 'thinking-only') {
      // GLM-5.3 rejects 'medium'; 'high' is the common high-effort value across thinking-only families.
      return {
        openai: { reasoningEffort: 'high' },
        openaiCompatible: { reasoningEffort: 'high' },
        compatible: { reasoningEffort: 'high', reasoning_effort: 'high' },
      };
    }

    if (capability.type === 'thinking-optional') {
      if (params.apiFormat === 'anthropic' || normProvider === 'anthropic') {
        return {
          anthropic: { thinking: { type: 'enabled', budgetTokens: deepBudget } },
        };
      }
      if (normProvider === 'siliconflow') {
        return {
          compatible: { enable_thinking: true },
        };
      }
      if (normProvider === 'zhipu' || normId.startsWith('glm-')) {
        return {
          anthropic: { thinking: { type: 'enabled', budgetTokens: deepBudget } },
          compatible: { thinking: { type: 'enabled' } },
        };
      }
      return {
        anthropic: { thinking: { type: 'enabled', budgetTokens: deepBudget } },
        openai: { reasoningEffort: 'medium' },
        openaiCompatible: { reasoningEffort: 'medium' },
        compatible: { reasoningEffort: 'medium', enable_thinking: true, reasoning_effort: 'medium' },
      };
    }
  }

  return undefined;
}
