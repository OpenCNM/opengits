import { z } from 'zod';
import {
  openingMoveSchema,
  arcMoveSchema,
  visualBudgetSchema,
  normalizeOpeningMove,
  normalizeArcMoves,
  normalizeVisualBudget,
} from '@/lib/style-pack/schema';

const teachingBriefStepSchema = z.object({
  goal: z.string(),
  layer: z.enum(['core', 'deep']),
  slotIds: z.array(z.number().int()),
});

// Isolate malformed steps via .catch(undefined) while keeping OpenAI strict json_schema compatibility (nullable, no default).
const resilientTeachingBriefStepSchema = teachingBriefStepSchema.catch(undefined as never);

const rawThinkingAdviceSchema = z.object({
  level: z.enum(['off', 'light', 'deep']),
  reason: z.string().max(120).optional(),
});

// Malformed or omitted thinkingAdvice degrades silently to undefined so it never invalidates a valid brief.
export const thinkingAdviceSchema = rawThinkingAdviceSchema
  .nullable()
  .optional()
  .catch(undefined);

export function normalizeThinkingAdvice(raw: unknown): { level: 'off' | 'light' | 'deep'; reason?: string } | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const obj = raw as Record<string, unknown>;
  const rawLevel = typeof obj.level === 'string' ? obj.level.trim().toLowerCase() : '';
  const level =
    rawLevel === 'off' || rawLevel === 'light' || rawLevel === 'deep'
      ? rawLevel
      : rawLevel === 'none' || rawLevel === 'fast'
        ? 'off'
        : rawLevel === 'medium' || rawLevel === 'standard'
          ? 'light'
          : rawLevel === 'high'
            ? 'deep'
            : null;
  if (!level) return undefined;
  const reason = typeof obj.reason === 'string' && obj.reason.trim() ? obj.reason.trim().slice(0, 120) : undefined;
  return reason ? { level, reason } : { level };
}

export const teachingBriefSchema = z.object({
  persona: z.string().max(80),
  mentalModel: z.string().max(200),
  pedagogicalArc: z.array(z.string().max(120)).min(2).max(5),
  mermaidStrategy: z.object({
    diagramType: z.enum(['flowchart', 'sequence', 'state', 'class']),
    focus: z.string().max(160),
  }),
  learnerTrap: z.string().max(200),
  narrativeGuidelines: z.string().max(300),
  thinkingAdvice: thinkingAdviceSchema,
  openingMove: openingMoveSchema.nullable().optional().catch(undefined),
  arcMoves: z.array(arcMoveSchema).max(5).nullable().optional().catch(undefined),
  visualBudget: visualBudgetSchema.nullable().optional().catch(undefined),
  steps: z
    .array(resilientTeachingBriefStepSchema)
    .nullable()
    .refine((v) => v !== null && v.some((item) => item !== undefined))
    .catch(undefined as never) as z.ZodType<Array<z.infer<typeof teachingBriefStepSchema> | undefined> | undefined>,
});

export type TeachingBriefStep = z.infer<typeof teachingBriefStepSchema>;
export type TeachingBrief = Omit<z.infer<typeof teachingBriefSchema>, 'steps'> & {
  steps?: Array<TeachingBriefStep | undefined>;
};

function truncateStrField(val: unknown, maxLen: number): unknown {
  if (typeof val !== 'string') return val;
  const trimmed = val.trim();
  return trimmed.length > maxLen ? trimmed.slice(0, maxLen) : trimmed;
}

export function normalizeTeachingBrief(raw: unknown): unknown {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return raw;
  const obj = { ...(raw as Record<string, unknown>) };
  obj.persona = truncateStrField(obj.persona, 80);
  obj.mentalModel = truncateStrField(obj.mentalModel, 200);
  obj.learnerTrap = truncateStrField(obj.learnerTrap, 200);
  obj.narrativeGuidelines = truncateStrField(obj.narrativeGuidelines, 300);

  if (Array.isArray(obj.pedagogicalArc)) {
    obj.pedagogicalArc = obj.pedagogicalArc.map((item) => truncateStrField(item, 120));
  }
  if (obj.mermaidStrategy && typeof obj.mermaidStrategy === 'object' && !Array.isArray(obj.mermaidStrategy)) {
    const ms = { ...(obj.mermaidStrategy as Record<string, unknown>) };
    ms.focus = truncateStrField(ms.focus, 160);
    obj.mermaidStrategy = ms;
  }
  if (Array.isArray(obj.steps)) {
    obj.steps = obj.steps.map((step) => {
      if (!step || typeof step !== 'object' || Array.isArray(step)) return step;
      const st = { ...(step as Record<string, unknown>) };
      if (typeof st.goal === 'string') {
        st.goal = st.goal.trim();
      }
      if (typeof st.layer === 'string') {
        const l = st.layer.trim().toLowerCase();
        if (l === 'mainline') st.layer = 'core';
        else if (l === 'deep-dive' || l === 'deep_dive') st.layer = 'deep';
        else st.layer = l;
      }
      if (Array.isArray(st.slotIds)) {
        st.slotIds = st.slotIds
          .map((id) => (typeof id === 'string' && /^\d+$/.test(id.trim()) ? Number(id.trim()) : id))
          .filter((id) => typeof id === 'number' && Number.isInteger(id));
      }
      return st;
    });
  }
  if (obj.thinkingAdvice !== undefined) {
    obj.thinkingAdvice = normalizeThinkingAdvice(obj.thinkingAdvice);
  }
  if (obj.openingMove !== undefined) {
    obj.openingMove = normalizeOpeningMove(obj.openingMove);
  }
  if (obj.arcMoves !== undefined) {
    obj.arcMoves = normalizeArcMoves(obj.arcMoves);
  }
  if (obj.visualBudget !== undefined) {
    obj.visualBudget = normalizeVisualBudget(obj.visualBudget);
  }
  return obj;
}

export const TEACHING_BRIEF_HEADER = '[AI TEACHING BRIEF & PEDAGOGICAL STRATEGY — SPECIFIC TO THIS CHAPTER]';
// Fallback guard injected if DB-hosted pedagogy_rewrite lacks the deep-dive contract.
export const STALE_REWRITE_CONTRACT_GUARD = [
  'MAINLINE NARRATIVE CONTRACT (MANDATORY): Write like a teacher, not like an auditor. Explain each core mechanism in plain language FIRST and then prove it with a fenced code slot (` ```lang // [File N#anchor:core] `). Chapters with source files keep at least 2 anchored code slots on the mainline. Name at most ONE representative identifier per concept family per paragraph, never pack 3 or more identifiers into one sentence, and do NOT sprinkle inline `[File N]` handles in prose when code slots already prove the file.',
  'DEEP-DIVE BLOCK CONTRACT (MANDATORY): Secondary implementation detail (sibling helper inventories, internal state types/constants, defensive branches) goes into at most 3 collapsed blocks wrapped in <details data-layer="deep"><summary>…</summary>…</details> right after the mainline section they extend. Keep data-layer="deep" strictly literal (NEVER translate "deep"), write <summary> as a concise topic title ONLY without generic prefixes like "深入：" / "深挖：" / "进阶：" / "Deep Dive:" (the UI renders the badge), and use NO markdown headings and NO Mermaid diagrams inside.',
].join('\n');
export const CHEATSHEET_PEDAGOGY_COMPILER_DIRECTIVE = [
  '[STYLE PRESET: CHEATSHEET (OUTSIDE-IN CONSUMER REFERENCE)]',
  '- Audience is an engineer adopting this library/tool in their own project (install, config, runnable examples, public API/CLI/DSL lookup tables, integration pitfalls), NOT a student reading internal source mechanics.',
  '- Set persona to a practical developer reference author; plan pedagogicalArc strictly around usage tasks (use-case/setup -> minimal runnable example -> public API/CLI/config lookup table -> integration pitfalls).',
  '- Assign layer: "core" to runnable examples, configs, and public API slots; avoid internal engine derivations and deep-dive blocks.',
].join('\n');
export const CHEATSHEET_CURRICULUM_DIRECTIVE = [
  '[STYLE PRESET: CHEATSHEET (OUTSIDE-IN CONSUMER REFERENCE)]',
  '- Organize curriculumThesis and cognitivePhases strictly around Outside-In user adoption tasks: installation & quickstart -> minimal runnable examples -> CLI/config & public API reference -> integration recipes & troubleshooting.',
  '- In pruningDirectives: put README, manifests (Cargo.toml/package.json/pyproject.toml/go.mod), examples/demo directories, and public CLI/API facades in spotlightModules; place internal solvers/engines/tests in prunedModules.',
].join('\n');

export function isCheatsheetStyle(raw: unknown): boolean {
  return typeof raw === 'string' && raw.trim().toLowerCase() === 'cheatsheet';
}

export function isFaithfulStyle(raw: unknown): boolean {
  return typeof raw === 'string' && raw.trim().toLowerCase() === 'faithful';
}

export const SLOT_MENU_HEADER = '[PRE-VALIDATED SLOT MENU — every id below is a real, already-verified code slot]';
const LESSON_PLAN_SLOTS_PER_STEP = 6;
const LESSON_PLAN_MAX_STEPS = 5;
const SLOT_MENU_MAX_FILE_INDEX = 64;
const SLOT_MENU_ANCHOR_MAX_LEN = 120;
const SLOT_MENU_VALID_ASPECTS = new Set(['core', 'contract', 'full', 'auto']);
const SLOT_MENU_LINE_RANGE_RE = /^L?(\d+)(?:-L?(\d+))?$/i;
const SLOT_MENU_SYMBOL_RE = /^[a-zA-Z_$][a-zA-Z0-9_$]*$/;

interface SlotMenuItem {
  id: number;
  fileIndex: number;
  anchor: string;
  aspect?: string;
}

function isValidSlotAnchor(anchor: string): boolean {
  if (!anchor || anchor.length > SLOT_MENU_ANCHOR_MAX_LEN) return false;
  const lineMatch = SLOT_MENU_LINE_RANGE_RE.exec(anchor);
  if (lineMatch) {
    const start = Number(lineMatch[1]);
    const end = lineMatch[2] !== undefined ? Number(lineMatch[2]) : undefined;
    if (!Number.isInteger(start) || start < 1) return false;
    if (end !== undefined && (!Number.isInteger(end) || end < start)) return false;
    return true;
  }
  return SLOT_MENU_SYMBOL_RE.test(anchor);
}

function inferMaxFileIndex(variables: Record<string, any>): number | undefined {
  if (typeof variables.fileCount === 'number' && Number.isInteger(variables.fileCount) && variables.fileCount >= 0) {
    return variables.fileCount;
  }
  if (Array.isArray(variables.files)) {
    return variables.files.length;
  }
  if (typeof variables.filesSummary === 'string' && variables.filesSummary.trim()) {
    let maxIdx = 0;
    const fileHeaderRe = /^\[File[ \t]+(\d+)\]/gm;
    let m: RegExpExecArray | null;
    while ((m = fileHeaderRe.exec(variables.filesSummary)) !== null) {
      const n = Number(m[1]);
      if (Number.isInteger(n) && n > maxIdx) maxIdx = n;
    }
    if (maxIdx > 0) return maxIdx;
  }
  return undefined;
}

export function parseSlotMenu(raw: unknown, maxFileIndex?: number): SlotMenuItem[] {
  if (!Array.isArray(raw)) return [];
  const fileUpperBound =
    maxFileIndex !== undefined && Number.isInteger(maxFileIndex) && maxFileIndex >= 0
      ? Math.min(maxFileIndex, SLOT_MENU_MAX_FILE_INDEX)
      : SLOT_MENU_MAX_FILE_INDEX;
  const menu: SlotMenuItem[] = [];
  for (const item of raw) {
    if (!item || typeof item !== 'object') continue;
    const it = item as Record<string, unknown>;
    if (typeof it.id !== 'number' || !Number.isInteger(it.id) || it.id < 1) continue;
    if (
      typeof it.fileIndex !== 'number' ||
      !Number.isInteger(it.fileIndex) ||
      it.fileIndex < 1 ||
      it.fileIndex > fileUpperBound
    ) {
      continue;
    }
    if (typeof it.anchor !== 'string') continue;
    const anchor = it.anchor.trim();
    if (!isValidSlotAnchor(anchor)) continue;

    let aspect: string | undefined;
    if (it.aspect !== undefined && it.aspect !== null) {
      if (typeof it.aspect !== 'string') continue;
      const trimmedAspect = it.aspect.trim().toLowerCase();
      if (trimmedAspect) {
        if (!SLOT_MENU_VALID_ASPECTS.has(trimmedAspect)) continue;
        aspect = trimmedAspect;
      }
    }
    menu.push({ id: it.id, fileIndex: it.fileIndex, anchor, aspect });
  }
  return menu;
}

export function renderLessonPlan(
  brief: TeachingBrief,
  variables: Record<string, any>,
): { lines: string[]; slotCount: number } | null {
  const rawSteps = Array.isArray(brief.steps) ? brief.steps : [];
  const steps = rawSteps
    .filter((s): s is TeachingBriefStep => Boolean(s && typeof s.goal === 'string' && s.goal.trim().length > 0))
    .slice(0, LESSON_PLAN_MAX_STEPS);
  if (steps.length === 0) return null;
  const maxFileIndex = inferMaxFileIndex(variables);
  const byId = new Map<number, SlotMenuItem>();
  for (const item of parseSlotMenu(variables.slotMenu, maxFileIndex)) byId.set(item.id, item);

  const forceMainline = isCheatsheetStyle(variables.stylePreset);
  const lines: string[] = ['- Lesson Plan (pre-validated evidence slots — copy these handles verbatim):'];
  let slotCount = 0;
  steps.forEach((step, idx) => {
    const handles: string[] = [];
    const seen = new Set<number>();
    for (const id of step.slotIds) {
      if (handles.length >= LESSON_PLAN_SLOTS_PER_STEP) break;
      const item = byId.get(id);
      if (!item || seen.has(id)) continue;
      seen.add(id);
      handles.push(`[File ${item.fileIndex}#${item.anchor}${item.aspect ? `:${item.aspect}` : ''}]`);
    }
    const layer = !forceMainline && step.layer === 'deep' ? 'deep-dive' : 'mainline';
    const goalText = step.goal.trim().slice(0, 160);
    lines.push(`  ${idx + 1}. [${layer}] ${goalText}${handles.length > 0 ? ` — evidence: ${handles.join(', ')}` : ''}`);
    slotCount += handles.length;
  });
  return { lines, slotCount };
}

export const curriculumBlueprintSchema = z.object({
  curriculumThesis: z.string().max(160),

  repoArchetype: z.enum([
    'micro_kernel',
    'i18n_tutorial_mirror',
    'embedded_challenge',
    'doc_driven_book',
    'monorepo_matrix',
    'standard_system',
  ]),

  contentScopeDirective: z.object({
    canonicalScope: z.string().max(100),
    ignoredScopes: z.array(z.string().max(60)),
  }),

  pedagogicalPattern: z.enum([
    'single_masterclass',
    'dual_kernel_app',
    'author_curated_mirror',
    'progressive_system',
    'matrix_course_tree',
  ]),

  learnerProfile: z.object({
    archetype: z.enum([
      'architecture_overview',
      'deep_dive_internals',
      'cross_language_migrant',
      'pedagogical_beginner',
    ]),
    targetOutcome: z.string().max(140),
  }),

  cognitivePhases: z.array(
    z.object({
      phaseName: z.string().max(40),
      coreFocus: z.string().max(120),
      targetChaptersEstimate: z.number().int().min(1).max(5),
    }),
  ).min(1).max(5),

  pruningDirectives: z.object({
    spotlightModules: z.array(z.string().max(80)).min(1).max(5),
    prunedModules: z.array(z.string().max(80)).max(5),
  }),

  anchorDirectives: z.array(
    z.object({
      symbolPath: z.string().max(100),
      pedagogicalRole: z.string().max(120),
    }),
  ).max(8).optional(),

  compilerInstruction: z.string().max(300),
  thinkingAdvice: thinkingAdviceSchema,
});

export function normalizeCurriculumBlueprint(raw: unknown): unknown {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return raw;
  const obj = { ...(raw as Record<string, unknown>) };
  if (obj.thinkingAdvice !== undefined) {
    obj.thinkingAdvice = normalizeThinkingAdvice(obj.thinkingAdvice);
  }
  return obj;
}

export type CurriculumBlueprint = z.infer<typeof curriculumBlueprintSchema>;

export function formatCurriculumBlueprint(brief: CurriculumBlueprint): string {
  const phasesLines = brief.cognitivePhases
    .map((p, idx) => `  ${idx + 1}. [${p.phaseName}] (预估 ${p.targetChaptersEstimate} 章): ${p.coreFocus}`)
    .join('\n');
  const spotlightLines = brief.pruningDirectives.spotlightModules
    .map((m) => `  - 重点精读/聚焦: ${m}`)
    .join('\n');
  const prunedLines = brief.pruningDirectives.prunedModules.length > 0
    ? brief.pruningDirectives.prunedModules.map((m) => `  - 坚决剪枝/过滤: ${m}`).join('\n')
    : '  - 无特定剪枝目录';
  const ignoredScopesLine = brief.contentScopeDirective.ignoredScopes.length > 0
    ? `  - 忽略/剪枝范围: ${brief.contentScopeDirective.ignoredScopes.join(', ')}`
    : '  - 忽略/剪枝范围: (无)';
  const anchorLines =
    brief.anchorDirectives && brief.anchorDirectives.length > 0
      ? brief.anchorDirectives.map((a) => `  - 关键符号锚点: \`${a.symbolPath}\` (${a.pedagogicalRole})`).join('\n')
      : '';

  return [
    '[AI CURRICULUM ARCHITECTURE BLUEPRINT & PEDAGOGICAL DESIGN]',
    `- Curriculum Thesis: ${brief.curriculumThesis}`,
    `- Repository Archetype: ${brief.repoArchetype}`,
    `- Pedagogical Pattern: ${brief.pedagogicalPattern}`,
    `- Learner Archetype: ${brief.learnerProfile.archetype} (Target Outcome: ${brief.learnerProfile.targetOutcome})`,
    `- Content Scope Directive:`,
    `  - 标准主干范围: ${brief.contentScopeDirective.canonicalScope}`,
    ignoredScopesLine,
    `- Cognitive Progression Phases:`,
    phasesLines,
    `- Module Spotlight & Pruning Directives:`,
    spotlightLines,
    prunedLines,
    ...(anchorLines ? ['- Micro-Repo / Fine-Grained Anchors:', anchorLines] : []),
    `- Compiler Instruction: ${brief.compilerInstruction}`,
  ].join('\n');
}
