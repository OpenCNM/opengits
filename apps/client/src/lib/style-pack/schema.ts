import { z } from 'zod';

export const OPENING_MOVES = [
  'invariant_first',
  'data_layout_first',
  'trace_first',
  'counterexample_first',
  'problem_first',
] as const;

export type OpeningMove = (typeof OPENING_MOVES)[number];

export const ARC_MOVES = [
  'opening_hook',
  'data_layout',
  'trace_walkthrough',
  'mechanism_proof',
  'tradeoff_boundary',
  'pitfall_case',
  'closing_receipt',
] as const;

export type ArcMove = (typeof ARC_MOVES)[number];

export const openingMoveSchema = z.enum(OPENING_MOVES);
export const arcMoveSchema = z.enum(ARC_MOVES);

export const visualBudgetSchema = z.object({
  mermaidCount: z.number().int().min(0).max(2),
  widgetCount: z.number().int().min(0).max(2),
  calloutCount: z.number().int().min(0).max(2),
});

export type VisualBudget = z.infer<typeof visualBudgetSchema>;

export const visualQuotaSchema = z.object({
  maxMermaid: z.number().int().min(0).max(2),
  maxWidgets: z.number().int().min(0).max(2),
  maxCallouts: z.number().int().min(0).max(2),
  allowEmptyVisualOnUtilityChapter: z.boolean().default(true),
});

export type VisualQuota = z.infer<typeof visualQuotaSchema>;

export const contrastiveAtomSchema = z.object({
  move: arcMoveSchema,
  aiSlop: z.string().trim().min(8).max(240),
  humanTarget: z.string().trim().min(8).max(240),
});

export type ContrastiveAtom = z.infer<typeof contrastiveAtomSchema>;

export const moveGrammarSchema = z.object({
  openingMoves: z.array(openingMoveSchema).min(1).max(5),
  sectionTransitions: z.array(z.string().trim().min(4).max(120)).min(1).max(4),
  closingRule: z.string().trim().min(4).max(160),
});

export type MoveGrammar = z.infer<typeof moveGrammarSchema>;

export const codeCadenceSchema = z.object({
  introBeforeCode: z.enum(['one_sentence_conclusion', 'scenario_then_code', 'contract_first']),
  maxConsecutiveCodeBlocks: z.number().int().min(1).max(2),
  preferInlineOriginCitation: z.boolean().default(true),
});

export type CodeCadence = z.infer<typeof codeCadenceSchema>;

export const stylePackIRSchema = z.object({
  version: z.literal(1),
  id: z.string().trim().min(1).max(80),
  name: z.string().trim().min(1).max(40),
  description: z.string().trim().max(160).default(''),
  compatiblePresets: z.array(z.string().trim().min(1).max(32)).min(1).max(8),
  moveGrammar: moveGrammarSchema,
  codeCadence: codeCadenceSchema,
  contrastiveAtoms: z.array(contrastiveAtomSchema).min(2).max(24),
  visualQuota: visualQuotaSchema,
  proseRules: z.array(z.string().trim().min(4).max(160)).max(6).default([]),
});

export type StylePackIR = z.infer<typeof stylePackIRSchema>;

const OPENING_MOVE_SET = new Set<string>(OPENING_MOVES);
const ARC_MOVE_SET = new Set<string>(ARC_MOVES);

export function normalizeOpeningMove(raw: unknown): OpeningMove | undefined {
  if (typeof raw !== 'string') return undefined;
  const norm = raw.trim().toLowerCase().replace(/-/g, '_');
  return OPENING_MOVE_SET.has(norm) ? (norm as OpeningMove) : undefined;
}

export function normalizeArcMoves(raw: unknown): ArcMove[] | undefined {
  if (!Array.isArray(raw)) return undefined;
  const out: ArcMove[] = [];
  for (const item of raw) {
    if (typeof item !== 'string') continue;
    const norm = item.trim().toLowerCase().replace(/-/g, '_');
    if (ARC_MOVE_SET.has(norm)) {
      out.push(norm as ArcMove);
      if (out.length >= 5) break;
    }
  }
  return out.length > 0 ? out : undefined;
}

function clampBudgetInt(raw: unknown, max: number): number | undefined {
  const n = typeof raw === 'string' && /^\d+$/.test(raw.trim()) ? Number(raw.trim()) : raw;
  if (typeof n !== 'number' || !Number.isInteger(n)) return undefined;
  return Math.max(0, Math.min(max, n));
}

export function normalizeVisualBudget(raw: unknown): VisualBudget | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const obj = raw as Record<string, unknown>;
  const mermaidCount = clampBudgetInt(obj.mermaidCount, 2);
  const widgetCount = clampBudgetInt(obj.widgetCount, 2);
  const calloutCount = clampBudgetInt(obj.calloutCount, 2);
  if (mermaidCount === undefined && widgetCount === undefined && calloutCount === undefined) {
    return undefined;
  }
  return {
    mermaidCount: mermaidCount ?? 1,
    widgetCount: widgetCount ?? 0,
    calloutCount: calloutCount ?? 1,
  };
}

export function clampVisualBudgetToQuota(
  budget: VisualBudget | undefined,
  quota: VisualQuota,
): VisualBudget {
  if (!budget) {
    return {
      mermaidCount: quota.maxMermaid,
      widgetCount: quota.maxWidgets,
      calloutCount: quota.maxCallouts,
    };
  }
  return {
    mermaidCount: Math.min(budget.mermaidCount, quota.maxMermaid),
    widgetCount: Math.min(budget.widgetCount, quota.maxWidgets),
    calloutCount: Math.min(budget.calloutCount, quota.maxCallouts),
  };
}

export function parseStylePackSnapshot(raw: unknown): StylePackIR | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const parsed = stylePackIRSchema.safeParse(raw);
  return parsed.success ? parsed.data : null;
}
