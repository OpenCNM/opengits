import { z } from 'zod';
import { ALL_PROMPT_PRESETS } from './prompt-presets';

export const ModelConfigSchema = z.object({
  temperature: z.number().optional(),
  maxTokens: z.number().optional(),
  responseFormat: z.string().optional(),
  modelName: z.string().optional(),
});

export const PromptSchemaObject = z.object({
  role: z.string(),
  taskDescription: z.string(),
  rules: z.array(z.string()).default([]),
  outputSchemaHint: z.record(z.string(), z.any()).optional(),
  language: z.string().default('zh-CN'),
});

export const SystemPromptPayloadSchema = z.object({
  key: z.string().min(1),
  name: z.string().min(1),
  module: z.string().min(1),
  modelConfig: ModelConfigSchema.optional(),
  promptSchema: PromptSchemaObject,
});

export type ModelConfig = z.infer<typeof ModelConfigSchema>;
export type PromptSchemaDefinition = z.infer<typeof PromptSchemaObject>;
export type SystemPromptPayload = z.infer<typeof SystemPromptPayloadSchema>;

export interface CompiledPromptResult {
  key: string;
  version: number;
  compiledPrompt: string;
  modelConfig?: ModelConfig;
  language: string;
}

const PRESET_BY_KEY = new Map(ALL_PROMPT_PRESETS.map((p) => [p.key, p]));

// Prevent unreplaced {{var}} tokens when callers omit optional variables.
const DEFAULT_KEY_VARS: Record<string, Record<string, string>> = {
  outline_prompt_expand: { categoryIntent: 'general' },
  outline_sampler_v1: { stylePresetRule: '' },
  chapter_pedagogy_compiler: {
    stylePresetSection: '',
    isOpeningChapter: 'false',
    chapterOutlineSection: '',
  },
  pedagogy_rewrite: { isOpeningChapter: 'false' },
  cheatsheet_chapter_author: { isOpeningChapter: 'false' },
  outline_curriculum_compiler: { stylePresetSection: '' },
  book_final_audit: { existingAtlas: '' },
};

// Code presets in prompt-presets.ts are the sole runtime SSOT (no DB override / drift).
export class PromptRegistry {
  static async getCompiledPrompt(
    key: string,
    variables: Record<string, any> = {},
    fallbackSchema?: PromptSchemaDefinition,
    fallbackConfig?: ModelConfig
  ): Promise<CompiledPromptResult> {
    const preset = PRESET_BY_KEY.get(key);
    const schema = fallbackSchema || (preset?.promptSchema ?? this.getDefaultFallbackSchema(key));
    const modelConfig = fallbackConfig || preset?.modelConfig;
    const compiledPrompt = this.renderPromptText(schema, this.mergeDefaultVars(schema, variables, key));

    return {
      key,
      version: 1,
      compiledPrompt,
      modelConfig,
      language: schema.language || 'zh-CN',
    };
  }

  public static compilePresetSync(key: string, variables: Record<string, any> = {}): string {
    const schema = this.getDefaultFallbackSchema(key);
    return this.renderPromptText(schema, this.mergeDefaultVars(schema, variables, key));
  }

  private static mergeDefaultVars(
    schema: PromptSchemaDefinition,
    variables: Record<string, any>,
    key?: string
  ): Record<string, any> {
    const targetLang = variables.targetLanguage || schema.language || 'zh-CN';
    const isZh = !targetLang || targetLang === 'zh-CN' || targetLang === 'zh' || targetLang === 'none';
    return {
      targetLanguage: targetLang,
      categoryNameSample: isZh ? '第一模块 · 核心原理与组件结构' : 'Module 1 · Core Concepts',
      shortTitleSample: isZh ? '架构引言' : 'Architecture Overview',
      navBlocksText: '(None)',
      ...(key ? (DEFAULT_KEY_VARS[key] ?? {}) : {}),
      ...variables,
    };
  }

  public static renderPromptText(schema: PromptSchemaDefinition, variables: Record<string, any>): string {
    let text = `${schema.role}\n\n${schema.taskDescription}`;

    if (schema.rules && schema.rules.length > 0) {
      text += `\n\nCORE RULES & CONSTRAINTS:\n` + schema.rules.map((r, i) => `${i + 1}. ${r}`).join('\n');
    }

    if (schema.outputSchemaHint) {
      text += `\n\nRespond strictly with a JSON object matching this schema:\n` + JSON.stringify(schema.outputSchemaHint, null, 2);
    }

    // Callback replacer prevents `$&` / `$1` sequences in variable values from corrupting substitutions.
    for (const [vKey, vVal] of Object.entries(variables)) {
      const placeholder = new RegExp(`{{\\s*${vKey}\\s*}}`, 'g');
      text = text.replace(placeholder, () => String(vVal ?? ''));
    }

    return text;
  }

  public static getCompiledVersion(key: string): number | undefined {
    return PRESET_BY_KEY.has(key) ? 1 : undefined;
  }

  public static getDefaultFallbackSchema(key: string): PromptSchemaDefinition {
    const preset = PRESET_BY_KEY.get(key);
    if (preset) {
      return preset.promptSchema;
    }
    return {
      role: 'You are an AI assistant specialized in documentation and code analysis.',
      taskDescription: `Process the task for key ${key} accurately.`,
      rules: ['Always prioritize clarity and precision.'],
      language: 'zh-CN',
      outputSchemaHint: {
        language: 'zh-CN',
        status: 'success',
      },
    };
  }
}
