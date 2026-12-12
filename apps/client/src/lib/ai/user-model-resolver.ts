import { prisma } from '@/lib/db';
import { tryDecryptApiKey } from '@/lib/crypto/api-key-cipher';
import { getModel, MissingApiKeyError } from '@/lib/ai';
import { ENGINE_CONFIG } from '@/lib/config';
import { TtlCache } from '@/lib/cache/ttl-cache';
import {
  USER_MODEL_CACHE_TTL_MS,
  USER_MODEL_NEGATIVE_CACHE_TTL_MS,
  USER_MODEL_CACHE_MAX_ENTRIES,
  AI_PROVIDER_PRESETS,
  PLATFORM_CASCADE_PRESETS,
} from '@/lib/constants';

export type KeyOrigin = 'user' | 'platform';

export interface ModelCandidate {
  provider: string;
  modelId: string;
  label?: string;
  apiKey?: string;
  baseURL?: string;
  apiFormat?: 'openai' | 'anthropic';
  keyOrigin?: KeyOrigin;
}

export const DEFAULT_TRANSCRIPTION_CASCADE: ModelCandidate[] = PLATFORM_CASCADE_PRESETS.map((p) => ({
  provider: p.provider,
  modelId: p.modelId,
  label: p.label,
  apiFormat: p.apiFormat,
  keyOrigin: 'platform',
}));

// Explicit compile-time origin product types prevent BYOK vs platform token attribution drift.
export interface UserResolvedModelHandle {
  keyOrigin: 'user';
  provider: string;
  modelId: string;
  apiKey: string;
  baseURL: string;
  apiFormat: 'openai' | 'anthropic';
  models?: string[];
}

export interface PlatformResolvedModelHandle {
  keyOrigin: 'platform';
  provider: string;
  modelId: string;
  apiKey: string;
  baseURL?: string;
  apiFormat?: 'openai' | 'anthropic';
}

export type ResolvedModelHandle = UserResolvedModelHandle | PlatformResolvedModelHandle;
export type ResolvedUserModel = UserResolvedModelHandle;

export function createPlatformModelHandle(
  params: Omit<PlatformResolvedModelHandle, 'keyOrigin'>
): PlatformResolvedModelHandle {
  return { ...params, keyOrigin: 'platform' };
}

const userModelCache = new TtlCache<ResolvedUserModel | null>(
  USER_MODEL_CACHE_TTL_MS,
  USER_MODEL_CACHE_MAX_ENTRIES
);

const userModelCascadeCache = new TtlCache<ResolvedUserModel[]>(
  USER_MODEL_CACHE_TTL_MS,
  USER_MODEL_CACHE_MAX_ENTRIES
);

export function invalidateUserModelCache(userId: string): void {
  if (userId) {
    userModelCache.delete(userId);
    userModelCascadeCache.delete(userId);
  }
}

export function clearUserModelCache(): void {
  userModelCache.clear();
  userModelCascadeCache.clear();
}

export async function resolveActiveUserModel(
  userId?: string | null
): Promise<ResolvedUserModel | null> {
  if (!userId) return null;

  return userModelCache.getOrLoad(
    userId,
    async () => {
      const active = await prisma.userModelProvider.findFirst({
        where: { userId, isActive: true },
        select: {
          providerKey: true,
          baseUrl: true,
          apiKey: true,
          apiFormat: true,
          selectedModel: true,
        },
      });
      if (!active || !active.apiKey) return null;

      const apiKey = tryDecryptApiKey(active.apiKey);
      if (!apiKey) return null;

      return {
        keyOrigin: 'user' as const,
        provider: active.providerKey,
        modelId: active.selectedModel,
        apiKey,
        baseURL: active.baseUrl,
        apiFormat: active.apiFormat as 'openai' | 'anthropic',
      };
    },
    (val) => (val === null ? USER_MODEL_NEGATIVE_CACHE_TTL_MS : USER_MODEL_CACHE_TTL_MS)
  );
}

export async function resolveUserModelCascade(
  userId?: string | null
): Promise<ResolvedUserModel[]> {
  if (!userId) return [];

  return userModelCascadeCache.getOrLoad(
    userId,
    async () => {
      const providers = await prisma.userModelProvider.findMany({
        where: { userId },
        orderBy: [{ isActive: 'desc' }, { updatedAt: 'desc' }],
        select: {
          providerKey: true,
          baseUrl: true,
          apiKey: true,
          apiFormat: true,
          models: true,
          selectedModel: true,
          isActive: true,
        },
      });

      const list: ResolvedUserModel[] = [];
      for (const p of providers) {
        if (!p.apiKey) continue;
        const apiKey = tryDecryptApiKey(p.apiKey);
        if (!apiKey) continue;
        const selectedModel = p.selectedModel || AI_PROVIDER_PRESETS[p.providerKey]?.defaultModel || 'default';
        const rawModels = Array.isArray((p as { models?: unknown }).models)
          ? ((p as { models?: unknown[] }).models ?? [])
          : [];
        const normalizedModels = Array.from(
          new Set(
            [selectedModel, ...rawModels]
              .map((m) => (typeof m === 'string' ? m.trim() : ''))
              .filter(Boolean)
          )
        );
        list.push({
          keyOrigin: 'user',
          provider: p.providerKey,
          modelId: selectedModel,
          apiKey,
          baseURL: p.baseUrl || AI_PROVIDER_PRESETS[p.providerKey]?.baseUrl || '',
          apiFormat: (p.apiFormat as 'openai' | 'anthropic') || 'openai',
          models: normalizedModels,
        });
      }
      return list;
    },
    (val) => (val.length === 0 ? USER_MODEL_NEGATIVE_CACHE_TTL_MS : USER_MODEL_CACHE_TTL_MS)
  );
}

export interface PreferredUserModelOverride {
  provider?: string | null;
  model?: string | null;
  strict?: boolean | null;
}

// Promotes a per-request (provider, model) pair from the user's shared pool without mutating UserModelProvider.isActive.
export function prioritizeUserModelCandidates(
  userModels: Array<Omit<ResolvedUserModel, 'keyOrigin'> & { keyOrigin?: 'user' }>,
  preferred?: PreferredUserModelOverride | null
): ModelCandidate[] {
  const base: ModelCandidate[] = userModels.map((m) => ({
    provider: m.provider,
    modelId: m.modelId,
    apiKey: m.apiKey,
    baseURL: m.baseURL,
    apiFormat: m.apiFormat,
    keyOrigin: 'user',
    label: `${m.provider}/${m.modelId}`,
  }));

  const prefProvider = (preferred?.provider ?? '').trim();
  const prefModel = (preferred?.model ?? '').trim();
  if (!prefProvider && !prefModel) {
    return base;
  }

  let matched: (Omit<ResolvedUserModel, 'keyOrigin'> & { keyOrigin?: 'user' }) | undefined;
  if (prefProvider) {
    matched = userModels.find((m) => m.provider === prefProvider);
  } else if (prefModel) {
    matched =
      userModels.find((m) => m.modelId === prefModel) ??
      userModels.find((m) => m.models?.includes(prefModel));
  }

  if (!matched) {
    return preferred?.strict ? [] : base;
  }

  const chosenModelId = prefModel || matched.modelId;
  const head: ModelCandidate = {
    provider: matched.provider,
    modelId: chosenModelId,
    apiKey: matched.apiKey,
    baseURL: matched.baseURL,
    apiFormat: matched.apiFormat,
    keyOrigin: 'user',
    label: `${matched.provider}/${chosenModelId}`,
  };
  if (preferred?.strict) {
    return [head];
  }
  const headKey = `${head.provider}::${head.modelId}`;
  const rest = base.filter((c) => `${c.provider}::${c.modelId}` !== headKey);
  return [head, ...rest];
}

export async function inspectUserModelKeyStatus(
  userId?: string | null
): Promise<{ status: 'ok' | 'missing' | 'decrypt_failed'; provider?: string; modelId?: string }> {
  if (!userId) return { status: 'missing' };

  const selectFields = {
    providerKey: true,
    apiKey: true,
    selectedModel: true,
  } as const;

  let rows: Array<{ providerKey: string; apiKey: string; selectedModel: string }> = [];
  if (typeof prisma.userModelProvider.findMany === 'function') {
    rows = await prisma.userModelProvider.findMany({
      where: { userId },
      orderBy: [{ isActive: 'desc' }, { updatedAt: 'desc' }],
      select: selectFields,
    });
  } else {
    const first = await prisma.userModelProvider.findFirst({
      where: { userId },
      orderBy: [{ isActive: 'desc' }, { updatedAt: 'desc' }],
      select: selectFields,
    });
    if (first) rows = [first];
  }

  let firstDecryptFailed: { provider: string; modelId: string } | null = null;
  for (const row of rows) {
    if (!row.apiKey || !row.apiKey.trim()) continue;
    const decrypted = tryDecryptApiKey(row.apiKey);
    if (decrypted) {
      return { status: 'ok', provider: row.providerKey, modelId: row.selectedModel };
    }
    if (!firstDecryptFailed) {
      firstDecryptFailed = { provider: row.providerKey, modelId: row.selectedModel };
    }
  }

  if (firstDecryptFailed) {
    console.warn(
      `[user-model-resolver] stored API key failed to decrypt for userId=${userId} provider=${firstDecryptFailed.provider} model=${firstDecryptFailed.modelId}`
    );
    return {
      status: 'decrypt_failed',
      provider: firstDecryptFailed.provider,
      modelId: firstDecryptFailed.modelId,
    };
  }

  return { status: 'missing' };
}

// Emergency kill-switch ('1') disables BYOK during scout.
export function isScoutByokEnabled(): boolean {
  return process.env.SCOUT_BYOK_DISABLED !== '1';
}

export function toInjectableStructuredModel(
  userModel: ResolvedModelHandle | ModelCandidate | null
): ReturnType<typeof getModel> | undefined {
  if (!userModel) return undefined;
  if (userModel.keyOrigin !== 'platform' && !isScoutByokEnabled()) return undefined;
  if (userModel.apiFormat && userModel.apiFormat !== 'openai') return undefined;
  if (!userModel.apiKey) return undefined;
  return getModel(userModel.provider, userModel.modelId, {
    apiKey: userModel.apiKey,
    baseURL: userModel.baseURL,
    apiFormat: userModel.apiFormat,
  });
}

export type UserKeyResolution =
  | { ok: true; model: ResolvedUserModel }
  | {
      ok: false;
      code: 'MISSING_API_KEY' | 'KEY_DECRYPT_FAILED';
      provider?: string;
      modelId?: string;
    };

// Propagate DB/infra errors rather than misdiagnosing outages as MISSING_API_KEY.
export async function resolveUserModelWithKeyStatus(
  userId?: string | null
): Promise<UserKeyResolution> {
  const model = await resolveActiveUserModel(userId);
  if (model) return { ok: true, model };
  const status = await inspectUserModelKeyStatus(userId);
  if (status.status === 'decrypt_failed') {
    return {
      ok: false,
      code: 'KEY_DECRYPT_FAILED',
      provider: status.provider,
      modelId: status.modelId,
    };
  }
  return { ok: false, code: 'MISSING_API_KEY' };
}
