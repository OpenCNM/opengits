import { z } from 'zod';

export type ExplorableWidgetLang = 'memory-layout' | 'state-stepper' | 'tradeoff-matrix';

export const EXPLORABLE_WIDGET_LANGS: ReadonlySet<string> = new Set<ExplorableWidgetLang>([
  'memory-layout',
  'state-stepper',
  'tradeoff-matrix',
]);

export function isExplorableWidgetLang(lang?: string | null): lang is ExplorableWidgetLang {
  if (!lang) return false;
  return EXPLORABLE_WIDGET_LANGS.has(lang.trim().toLowerCase());
}

export const widgetSourceRefSchema = z.object({
  file: z.string().min(1).max(240),
  symbol: z.string().max(120).optional(),
  startLine: z.number().int().positive().optional(),
  endLine: z.number().int().positive().optional(),
});

export type WidgetSourceRef = z.infer<typeof widgetSourceRefSchema>;

export const memoryFieldKindSchema = z.enum(['meta', 'tag', 'payload', 'padding', 'pointer']).catch('meta');

export const memoryFieldSchema = z.object({
  name: z.string().min(1).max(80),
  type: z.string().max(80).optional(),
  size: z.number().positive(),
  kind: memoryFieldKindSchema.optional(),
  pointer: z.string().max(80).optional(),
  note: z.string().min(1).max(320),
});

export type MemoryField = z.infer<typeof memoryFieldSchema>;

export const memoryVariantSchema = z.object({
  label: z.string().min(1).max(80),
  summary: z.string().max(240).optional(),
  fields: z.array(memoryFieldSchema).min(1).max(16),
});

export type MemoryVariant = z.infer<typeof memoryVariantSchema>;

const rawMemoryLayoutSchema = z.object({
  title: z.string().min(1).max(160),
  subtitle: z.string().max(240).optional(),
  unit: z.enum(['B', 'bit']).catch('B').optional(),
  alignment: z.number().int().min(1).max(64).optional(),
  variants: z.array(memoryVariantSchema).min(1).max(4).optional(),
  fields: z.array(memoryFieldSchema).min(1).max(16).optional(),
  sourceRef: widgetSourceRefSchema.optional(),
});

export interface MemoryLayoutSpec {
  title: string;
  subtitle?: string;
  unit: 'B' | 'bit';
  alignment?: number;
  variants: MemoryVariant[];
  sourceRef?: WidgetSourceRef;
}

export const stateItemStatusSchema = z.enum(['idle', 'active', 'mutated', 'done', 'warn']).catch('idle');

export const stateFrameItemSchema = z.object({
  name: z.string().min(1).max(80),
  value: z.string().min(1).max(180),
  status: stateItemStatusSchema.optional(),
});

export const stateFrameSchema = z.object({
  label: z.string().min(1).max(80),
  summary: z.string().min(1).max(320),
  highlight: z.string().max(200).optional(),
  states: z.array(stateFrameItemSchema).min(1).max(10),
  sourceRef: widgetSourceRefSchema.optional(),
});

export const stateStepperSpecSchema = z.object({
  title: z.string().min(1).max(160),
  subtitle: z.string().max(240).optional(),
  frames: z.array(stateFrameSchema).min(2).max(8),
});

export type StateStepperSpec = z.infer<typeof stateStepperSpecSchema>;

export const tradeoffRowSchema = z.object({
  decision: z.string().min(1).max(160),
  gain: z.string().min(1).max(320),
  cost: z.string().min(1).max(320),
  avoidWhen: z.string().max(320).optional(),
  sourceRef: widgetSourceRefSchema.optional(),
});

export const tradeoffMatrixSpecSchema = z.object({
  title: z.string().min(1).max(160),
  subtitle: z.string().max(240).optional(),
  rows: z.array(tradeoffRowSchema).min(2).max(8),
});

export type TradeoffMatrixSpec = z.infer<typeof tradeoffMatrixSpecSchema>;

function safeJsonParse(raw: string): { ok: true; value: unknown } | { ok: false; error: string } {
  const trimmed = raw.replace(/^\uFEFF/, '').trim();
  if (!trimmed) {
    return { ok: false, error: 'empty widget payload' };
  }
  try {
    return { ok: true, value: JSON.parse(trimmed) };
  } catch {
    // Tolerate trailing commas emitted occasionally by LLMs inside JSON arrays/objects.
    const cleaned = trimmed.replace(/,\s*([}\]])/g, '$1');
    try {
      return { ok: true, value: JSON.parse(cleaned) };
    } catch (err) {
      return { ok: false, error: err instanceof Error ? err.message : 'invalid JSON' };
    }
  }
}

export function parseMemoryLayoutSpec(
  raw: string
): { ok: true; data: MemoryLayoutSpec } | { ok: false; error: string } {
  const json = safeJsonParse(raw);
  if (!json.ok) return json;
  const parsed = rawMemoryLayoutSchema.safeParse(json.value);
  if (!parsed.success) {
    return { ok: false, error: parsed.error.issues[0]?.message || 'invalid memory-layout schema' };
  }
  const v = parsed.data;
  const variants: MemoryVariant[] =
    v.variants && v.variants.length > 0
      ? v.variants
      : v.fields && v.fields.length > 0
        ? [{ label: v.title, fields: v.fields }]
        : [];
  if (variants.length === 0) {
    return { ok: false, error: 'memory-layout requires variants or fields' };
  }
  return {
    ok: true,
    data: {
      title: v.title,
      subtitle: v.subtitle,
      unit: v.unit ?? 'B',
      alignment: v.alignment,
      variants,
      sourceRef: v.sourceRef,
    },
  };
}

export function parseStateStepperSpec(
  raw: string
): { ok: true; data: StateStepperSpec } | { ok: false; error: string } {
  const json = safeJsonParse(raw);
  if (!json.ok) return json;
  const parsed = stateStepperSpecSchema.safeParse(json.value);
  if (!parsed.success) {
    return { ok: false, error: parsed.error.issues[0]?.message || 'invalid state-stepper schema' };
  }
  return { ok: true, data: parsed.data };
}

export function parseTradeoffMatrixSpec(
  raw: string
): { ok: true; data: TradeoffMatrixSpec } | { ok: false; error: string } {
  const json = safeJsonParse(raw);
  if (!json.ok) return json;
  const parsed = tradeoffMatrixSpecSchema.safeParse(json.value);
  if (!parsed.success) {
    return { ok: false, error: parsed.error.issues[0]?.message || 'invalid tradeoff-matrix schema' };
  }
  return { ok: true, data: parsed.data };
}

export interface ComputedMemorySegment {
  field: MemoryField;
  offsetStart: number;
  offsetEnd: number;
  widthPercent: number;
}

export function computeMemorySegments(fields: MemoryField[]): {
  totalSize: number;
  segments: ComputedMemorySegment[];
} {
  const totalSize = fields.reduce((acc, f) => acc + f.size, 0);
  if (totalSize <= 0) return { totalSize: 0, segments: [] };
  let cursor = 0;
  const segments: ComputedMemorySegment[] = fields.map((field) => {
    const start = cursor;
    const end = cursor + field.size;
    cursor = end;
    return {
      field,
      offsetStart: start,
      offsetEnd: end,
      widthPercent: Math.max(10, Math.round((field.size / totalSize) * 1000) / 10),
    };
  });
  return { totalSize, segments };
}
