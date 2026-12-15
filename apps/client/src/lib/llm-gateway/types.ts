import type { z } from 'zod';
import type { ThinkingAdvice, ThinkingPolicy } from './thinking-scheduler';

export type MetaBriefState = 'plan' | 'arc';

export interface MetaBriefInjection {
  variables: Record<string, any>;
  briefState?: MetaBriefState;
  thinkingAdvice?: ThinkingAdvice;
}

export interface MetaCompilerSpec<TBrief = unknown> {
  metaPurpose: string;
  briefSchema: z.ZodType<TBrief>;
  timeoutMs?: number;
  prepareMetaVariables: (variables: Record<string, any>) => Record<string, any>;
  injectBrief: (brief: TBrief | null, variables: Record<string, any>) => MetaBriefInjection;
  shouldCompile?: (variables: Record<string, any>) => boolean;
}

export interface LlmGatewayPurpose<P extends z.ZodTypeAny = z.ZodTypeAny> {
  kind: 'structured' | 'text';
  schema?: P;
  // Idempotently unwrap, align aliases, and clamp model output before strict Zod validation.
  normalizeOutput?: (raw: unknown) => unknown;
  compile: (variables: Record<string, unknown>) => Promise<string>;
  source: string;
  keyOrigin: 'user' | 'platform';
  priority: 'interactive' | 'batch';
  temperature?: number;
  maxTokens?: number;
  thinkingPolicy?: ThinkingPolicy;
  disableThinking?: boolean;
  fastLaneConcurrency?: number;
  // Hard purpose-level deadline aborts upstream AI SDK fetch so cancelled requests stop burning tokens.
  timeoutMs?: number;
  preferFastFallback?: boolean;
  metaCompiler?: MetaCompilerSpec<any>;
}

export type TeachingDepth = 'overview' | 'standard' | 'deep';

export function normalizeTeachingDepth(raw: unknown): TeachingDepth {
  const v = typeof raw === 'string' ? raw.trim().toLowerCase() : '';
  return v === 'overview' || v === 'deep' ? v : 'standard';
}

// Unknown/missing archetypes return empty string so callers inject zero spurious constraints.
const LEARNER_ARCHETYPE_FOCUS: Record<string, string> = {
  architecture_overview: '侧重模块边界、数据流向与架构设计权衡',
  deep_dive_internals: '侧重核心数据结构、生命周期钩子、底层状态机与边界防护',
  cross_language_migrant: '侧重范式映射、运行时/内存/异步模型差异',
  pedagogical_beginner: '强化前置概念铺垫、从最小可用示例切入再展开原理',
};

export function learnerArchetypeFocus(raw: unknown): string {
  const v = typeof raw === 'string' ? raw.trim() : '';
  return LEARNER_ARCHETYPE_FOCUS[v] ?? '';
}
