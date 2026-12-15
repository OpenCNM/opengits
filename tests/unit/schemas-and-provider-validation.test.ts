import { describe, it, expect, test } from 'vitest';
import { CreateModelProviderSchema, UpdateModelProviderSchema, TestConnectionSchema } from '@/lib/schemas/model-provider';
import { AI_PROVIDER_PRESETS } from '@/lib/constants';
import { mergeCloudProviders, runtimeApiKeyToWrite } from '@/lib/model-providers-sync';
import { type UserModelProviderDTO } from '@/types/user-model-provider';
import { promotionCreateSchema, promotionUpdateSchema } from '@/lib/promotions';
import { parseMacroTopologyInput } from '@/lib/schemas/import-job';

describe('model-provider-schema & admin-providers-validation', () => {
  it('AI_PROVIDER_PRESETS 2026-12 最新预设完备性（Gemini 4 / DeepSeek V4 / GLM-5.4 / Qwen 4 / GPT-6 / Claude 5.5）', () => {
    for (const key of ['google', 'deepseek', 'zhipu', 'dashscope', 'openai', 'anthropic', 'custom']) {
      expect(Object.keys(AI_PROVIDER_PRESETS)).toContain(key);
    }
    for (const preset of Object.values(AI_PROVIDER_PRESETS)) {
      expect(preset.baseUrl).toMatch(/^https?:\/\//);
      expect(['openai', 'anthropic']).toContain(preset.apiFormat);
      expect(preset.models).toContain(preset.defaultModel);
    }
    expect(AI_PROVIDER_PRESETS.google.models).toEqual([
      'gemini-4-carbon',
      'gemini-4-neon',
      'gemini-4-hydrogen',
    ]);
    expect(AI_PROVIDER_PRESETS.google.defaultModel).toBe('gemini-4-neon');
    expect(AI_PROVIDER_PRESETS.deepseek.models).toContain('deepseek-v4-pro');
    expect(AI_PROVIDER_PRESETS.deepseek.models).toContain('deepseek-flash');
    expect(AI_PROVIDER_PRESETS.deepseek.models).not.toContain('deepseek-chat');
    expect(AI_PROVIDER_PRESETS.zhipu.models).toContain('glm-5.4');
    expect(AI_PROVIDER_PRESETS.dashscope.models).toContain('qwen4-max');
    expect(AI_PROVIDER_PRESETS.openai.models).toContain('gpt-6.3-astra');
    expect(AI_PROVIDER_PRESETS.openai.models).toContain('gpt-6.2-sol');
    expect(AI_PROVIDER_PRESETS.anthropic.models).toContain('claude-sonnet-5-5');
    expect(AI_PROVIDER_PRESETS.anthropic.models).toContain('claude-opus-5-5');
  });

  it('CreateModelProviderSchema / UpdateModelProviderSchema / TestConnectionSchema 合法与边界拒绝', () => {
    const valid = {
      providerKey: 'google_cloud_custom',
      name: 'Google Custom',
      label: 'Google Custom (Vertex)',
      badgeLabel: '🔴 Google Custom',
      baseUrl: 'https://generativelanguage.googleapis.com/v1beta/openai',
      apiFormat: 'openai',
      defaultModel: 'gemini-3.7-flash',
      models: ['gemini-3.7-flash', 'gemini-3.1-pro'],
      isEnabled: true,
    };
    expect(CreateModelProviderSchema.safeParse(valid).success).toBe(true);
    expect(CreateModelProviderSchema.safeParse({ ...valid, baseUrl: 'not-a-valid-url' }).success).toBe(false);
    expect(CreateModelProviderSchema.safeParse({ ...valid, models: [] }).success).toBe(false);
    expect(CreateModelProviderSchema.safeParse({ ...valid, defaultModel: 'gpt 4o', models: ['gpt 4o'] }).success).toBe(false);
    expect(CreateModelProviderSchema.safeParse({ ...valid, models: ['a'.repeat(121)] }).success).toBe(false);

    for (const ssrfUrl of [
      'http://localhost:8000',
      'http://127.0.0.1:11434',
      'http://192.168.1.100:8000',
      'http://10.0.0.1/v1',
      'http://169.254.169.254/latest/meta-data',
    ]) {
      expect(CreateModelProviderSchema.safeParse({ ...valid, baseUrl: ssrfUrl }).success, ssrfUrl).toBe(false);
    }

    expect(UpdateModelProviderSchema.safeParse({ baseUrl: 'http://127.0.0.1:8000' }).success).toBe(false);
    expect(UpdateModelProviderSchema.safeParse({ defaultModel: 'model with spaces' }).success).toBe(false);

    expect(TestConnectionSchema.safeParse({ baseUrl: valid.baseUrl, apiKey: 'AIzaKey', apiFormat: 'openai', model: 'gemini-3.7-flash' }).success).toBe(true);
    expect(TestConnectionSchema.safeParse({ baseUrl: valid.baseUrl, apiKey: '', model: 'gemini-3.7-flash' }).success).toBe(false);
  });
});

describe('model-providers-sync & promotions schemas', () => {
  const base = { apiFormat: 'openai' as const, models: ['m1'], selectedModel: 'm1', isActive: true, healthStatus: 'healthy' as const };
  const cloud = (over: Partial<UserModelProviderDTO> = {}): UserModelProviderDTO => ({
    id: 'c1',
    providerKey: 'deepseek',
    name: 'DeepSeek',
    baseUrl: 'https://x',
    maskedApiKey: 'sk-12••••••••••••wxyz',
    hasApiKey: true,
    ...base,
    ...over,
  });
  const local = (over: Partial<UserModelProviderDTO> = {}): UserModelProviderDTO => ({
    id: 'l1',
    providerKey: 'deepseek',
    name: 'DeepSeek',
    baseUrl: 'https://x',
    apiKey: 'sk-plaintext-123',
    ...base,
    ...over,
  });

  it('mergeCloudProviders & runtimeApiKeyToWrite 合并守卫与运行时写入', () => {
    const merged = mergeCloudProviders([cloud({ name: '云端名', selectedModel: 'm2' })], [local()]);
    expect(merged[0]).toMatchObject({ apiKey: 'sk-plaintext-123', name: '云端名', selectedModel: 'm2' });

    expect(mergeCloudProviders([cloud()], [local({ apiKey: undefined })])[0].apiKey).toBeUndefined();
    expect(
      mergeCloudProviders([cloud({ providerKey: 'deepseek' })], [local({ providerKey: 'zhipu', apiKey: 'sk-z', isActive: false })]).map(
        (p) => p.providerKey
      )
    ).toEqual(['deepseek', 'zhipu']);

    const localOnly = [local()];
    expect(mergeCloudProviders([], localOnly)).toBe(localOnly);

    const multi = mergeCloudProviders(
      [cloud({ providerKey: 'a' }), cloud({ providerKey: 'b' })],
      [local({ providerKey: 'a', apiKey: 'sk-a' }), local({ providerKey: 'b', apiKey: 'sk-b' })]
    );
    expect(multi.find((p) => p.providerKey === 'a')?.apiKey).toBe('sk-a');
    expect(multi.find((p) => p.providerKey === 'b')?.apiKey).toBe('sk-b');

    expect(runtimeApiKeyToWrite(local())).toBe('sk-plaintext-123');
    expect(runtimeApiKeyToWrite(cloud())).toBeNull();
    expect(runtimeApiKeyToWrite(undefined)).toBe('CLEAR');
  });

  test('promotionCreateSchema & promotionUpdateSchema 校验与日期顺序精炼', () => {
    const ok = promotionCreateSchema.safeParse({ title: '  秋季推荐  ' });
    expect(ok.success && ok.data.title).toBe('秋季推荐');
    expect(promotionCreateSchema.safeParse({ title: '' }).success).toBe(false);
    expect(promotionCreateSchema.safeParse({ title: 'x', kind: 'banner' }).success).toBe(false);
    expect(promotionCreateSchema.safeParse({ title: 'x', startsAt: '2026-09-01T00:00:00.000Z', endsAt: '2026-08-01T00:00:00.000Z' }).success).toBe(false);
    expect(promotionCreateSchema.safeParse({ title: 'x', startsAt: '2026-08-01T00:00:00.000Z', endsAt: '2026-09-01T00:00:00.000Z' }).success).toBe(true);
    expect(promotionCreateSchema.safeParse({ title: 'x', startsAt: 'not-a-date' }).success).toBe(false);
    expect(promotionUpdateSchema.safeParse({ isPinned: false }).success).toBe(true);
    expect(promotionUpdateSchema.safeParse({ subtitle: null }).success).toBe(true);
  });

  test('parseMacroTopologyInput & MacroTopologySchema 校验与 Go null 切片规范化', () => {
    expect(parseMacroTopologyInput(undefined)).toEqual({ ok: true, data: undefined });
    expect(parseMacroTopologyInput(null)).toEqual({ ok: true, data: undefined });

    const validFull = parseMacroTopologyInput({
      scope: '',
      scale: 1,
      strategy: 'directory',
      nodes: [{ id: 'n1', path: 'packages/core', name: 'Core', fileCount: 8, loc: 600, hotness: 50, topExports: ['run'] }],
      edges: [{ from: 'n1', to: 'n2', weight: 3, symbols: ['run'], label: 'calls' }],
      rawMermaid: 'flowchart TD\n  n1 --> n2',
      mermaid: 'flowchart TD\n  n1 --> n2',
      summary: '核心模块拓扑',
    });
    expect(validFull.ok).toBe(true);

    const goNullSlices = parseMacroTopologyInput({
      scope: '',
      scale: 1,
      strategy: '',
      nodes: null,
      edges: null,
      rawMermaid: 'flowchart TD\n  empty["Empty"]',
      mermaid: 'flowchart TD\n  empty["Empty"]',
    });
    expect(goNullSlices).toEqual({
      ok: true,
      data: {
        scope: '',
        scale: 1,
        strategy: '',
        nodes: [],
        edges: [],
        rawMermaid: 'flowchart TD\n  empty["Empty"]',
        mermaid: 'flowchart TD\n  empty["Empty"]',
      },
    });

    expect(parseMacroTopologyInput({}).ok).toBe(false);
    expect(parseMacroTopologyInput('bad').ok).toBe(false);
    expect(parseMacroTopologyInput({ nodes: 'not-array' }).ok).toBe(false);
    expect(parseMacroTopologyInput({ nodes: [{ id: 123 }] }).ok).toBe(false);
  });
});
