import {
  clampVisualBudgetToQuota,
  type ContrastiveAtom,
  type OpeningMove,
  type StylePackIR,
  type VisualBudget,
} from './schema';

export const STYLE_PACK_COMPILER_HEADER = '[CRAFT STYLE GRAMMAR — PHASE 1 PLANNING]';
export const STYLE_PACK_WRITER_HEADER = '[CRAFT STYLE CONTRACT — PHASE 2 PROSE]';
export const STYLE_PACK_DOC_ENHANCE_HEADER = '[CRAFT STYLE VOICE — PROSE REFINEMENT ONLY]';
export const STYLE_PACK_POLISH_HEADER = '[EDITORIAL VOICE PROFILE — PASS 2 PROSE POLISH]';

const DEFAULT_MAX_CONTRASTIVE_ATOMS = 4;
const DEFAULT_MAX_ATOMS_CHARS = 1200;
const DOC_ENHANCE_MAX_CONTRASTIVE_ATOMS = 3;
const DOC_ENHANCE_MAX_ATOMS_CHARS = 900;
const POLISH_MAX_CONTRASTIVE_ATOMS = 5;
const POLISH_MAX_ATOMS_CHARS = 1400;
const DOC_ENHANCE_PREFERRED_MOVES = ['opening_hook', 'mechanism_proof', 'tradeoff_boundary'] as const;
const POLISH_PREFERRED_MOVES = [
  'opening_hook',
  'mechanism_proof',
  'tradeoff_boundary',
  'pitfall_case',
  'closing_receipt',
] as const;

const OPENING_MOVE_LABELS: Record<OpeningMove, string> = {
  invariant_first: 'invariant_first（直接以关键不变量、单测断言或源码 NOTE/HACK 约束开篇，反推为何必须如此实现）',
  data_layout_first: 'data_layout_first（直接展示核心结构体/数据契约与内存布局，再追踪操作它的热路径）',
  trace_first: 'trace_first（拿一条具体输入/请求从入口一路穿到状态落盘，零背景寒暄）',
  counterexample_first: 'counterexample_first（直接指出朴素写法会在什么边界崩溃，再引出本仓解法）',
  problem_first: 'problem_first（用一句具体工程痛点直入主题，不铺垫宏大背景）',
};

const CODE_INTRO_LABELS: Record<StylePackIR['codeCadence']['introBeforeCode'], string> = {
  one_sentence_conclusion: '先用 1 句直给结论点出机制意图，再紧跟源码槽位印证',
  scenario_then_code: '先给具体触发场景或边界输入，再翻出源码槽位拆解',
  contract_first: '先给数据契约/签名与不变量，再贴最小必要实现槽位',
};

// Deterministically selects 3-4 contrastive atoms matched to Phase 1 arcMoves within a hard
// character ceiling (~600-800 tokens) so prose craft guidance never crowds out code-slot attention.
export function selectContrastiveAtoms(
  pack: StylePackIR,
  arcMoves?: readonly string[],
  opts?: { maxAtoms?: number; maxChars?: number },
): ContrastiveAtom[] {
  const maxAtoms = Math.max(1, opts?.maxAtoms ?? DEFAULT_MAX_CONTRASTIVE_ATOMS);
  const maxChars = Math.max(200, opts?.maxChars ?? DEFAULT_MAX_ATOMS_CHARS);

  const wantedMoves: string[] = [];
  const wantedSet = new Set<string>();
  for (const raw of arcMoves ?? []) {
    const m = raw.trim().toLowerCase();
    if (m && !wantedSet.has(m)) {
      wantedSet.add(m);
      wantedMoves.push(m);
    }
  }

  const ordered: ContrastiveAtom[] = [];
  const usedIdx = new Set<number>();

  // 1. Pick first matching atom for each distinct arcMove in order.
  for (const move of wantedMoves) {
    const idx = pack.contrastiveAtoms.findIndex((a, i) => !usedIdx.has(i) && a.move === move);
    if (idx >= 0) {
      usedIdx.add(idx);
      ordered.push(pack.contrastiveAtoms[idx]);
    }
  }
  // 2. Fill remaining slots with diverse remaining atoms from the pack.
  for (let i = 0; i < pack.contrastiveAtoms.length; i++) {
    if (usedIdx.has(i)) continue;
    usedIdx.add(i);
    ordered.push(pack.contrastiveAtoms[i]);
  }

  const selected: ContrastiveAtom[] = [];
  let usedChars = 0;
  for (const atom of ordered) {
    if (selected.length >= maxAtoms) break;
    const cost = atom.aiSlop.length + atom.humanTarget.length + atom.move.length + 24;
    if (selected.length > 0 && usedChars + cost > maxChars) {
      continue;
    }
    selected.push(atom);
    usedChars += cost;
  }
  return selected;
}

export function formatStylePackForCompiler(
  pack: StylePackIR,
  suggestedOpeningMove?: OpeningMove | string,
): string {
  const moves = pack.moveGrammar.openingMoves.join(' | ');
  const transitions = pack.moveGrammar.sectionTransitions.join(' ; ');
  const q = pack.visualQuota;
  const normalizedSuggested =
    typeof suggestedOpeningMove === 'string' && suggestedOpeningMove.trim()
      ? (suggestedOpeningMove.trim().toLowerCase().replace(/-/g, '_') as OpeningMove)
      : undefined;
  // Clamp out-of-pack recommendations (e.g. when Go sidecar only had a packId without snapshot)
  // so Phase 1 never receives a recommended move outside Allowed Opening Moves.
  const effectiveSuggested = normalizedSuggested
    ? pack.moveGrammar.openingMoves.includes(normalizedSuggested)
      ? normalizedSuggested
      : pack.moveGrammar.openingMoves[0]
    : undefined;
  const lines = [
    STYLE_PACK_COMPILER_HEADER,
    `- Active StylePack: ${pack.name} (${pack.id})`,
    `- Allowed Opening Moves: ${moves}`,
    ...(effectiveSuggested
      ? [`- Recommended Opening Move For This Chapter (chosen deterministically to vary pacing across parallel chapters): ${effectiveSuggested}`]
      : []),
    `- Preferred Section Transitions: ${transitions}`,
    `- Code Cadence: ${CODE_INTRO_LABELS[pack.codeCadence.introBeforeCode]}`,
    `- Section Closing Rule: ${pack.moveGrammar.closingRule}`,
    `- Visual Quota Caps: maxMermaid=${q.maxMermaid}, maxWidgets=${q.maxWidgets}, maxCallouts=${q.maxCallouts}${q.allowEmptyVisualOnUtilityChapter ? ' (set 0 on straightforward utility chapters)' : ''}`,
    '- Return matching "openingMove", "arcMoves" (2-5 tags aligned with pedagogicalArc), and "visualBudget" within the quota caps above.',
  ];
  return lines.join('\n');
}

export function formatStylePackForWriter(
  pack: StylePackIR,
  opts?: {
    openingMove?: OpeningMove;
    arcMoves?: readonly string[];
    visualBudget?: VisualBudget;
  },
): string {
  const activeOpening: OpeningMove =
    opts?.openingMove && pack.moveGrammar.openingMoves.includes(opts.openingMove)
      ? opts.openingMove
      : pack.moveGrammar.openingMoves[0];
  const budget = clampVisualBudgetToQuota(opts?.visualBudget, pack.visualQuota);
  const atoms = selectContrastiveAtoms(pack, opts?.arcMoves);

  const lines: string[] = [
    STYLE_PACK_WRITER_HEADER,
    `- Active Craft Style: ${pack.name} (${pack.id})`,
    `- Opening Move: ${OPENING_MOVE_LABELS[activeOpening]}`,
    `- Code-Prose Cadence: ${CODE_INTRO_LABELS[pack.codeCadence.introBeforeCode]}（连续代码块不超过 ${pack.codeCadence.maxConsecutiveCodeBlocks} 个）`,
    `- Section Closing Rule: ${pack.moveGrammar.closingRule}`,
    `- Chapter Visual Budget (HARD CEILING): Mermaid <= ${budget.mermaidCount}, Explorable Widgets <= ${budget.widgetCount}, Callout Alerts <= ${budget.calloutCount}${budget.mermaidCount === 0 ? '（本章无需画 Mermaid 图）' : ''}`,
  ];

  if (pack.proseRules.length > 0) {
    lines.push('- Craft Rules:');
    for (const r of pack.proseRules) {
      lines.push(`  * ${r}`);
    }
  }

  if (atoms.length > 0) {
    lines.push(
      '',
      '[CONTRASTIVE CRAFT ANCHORS — 仅迁移从左到右的句法压缩、过渡手感与克制度，严禁照搬示例中的任何技术名词或业务概念]',
    );
    atoms.forEach((atom, idx) => {
      lines.push(`${idx + 1}. (${atom.move})`);
      lines.push(`   ✗ AI 腔：${atom.aiSlop}`);
      lines.push(`   ✓ 目标写法：${atom.humanTarget}`);
    });
  }

  return lines.join('\n');
}

// Lightweight prose-only projection for existing Markdown enhancement (doc_transcribe_enhance_localize / doc_enhance):
// omits opening-move reordering and chapter visual budgets so original document structure and code blocks stay intact.
export function formatStylePackForDocEnhance(pack: StylePackIR): string {
  const atoms = selectContrastiveAtoms(pack, DOC_ENHANCE_PREFERRED_MOVES, {
    maxAtoms: DOC_ENHANCE_MAX_CONTRASTIVE_ATOMS,
    maxChars: DOC_ENHANCE_MAX_ATOMS_CHARS,
  });
  const lines: string[] = [
    STYLE_PACK_DOC_ENHANCE_HEADER,
    `- Active Craft Voice: ${pack.name} (${pack.id})`,
    `- Section Closing Rule: ${pack.moveGrammar.closingRule}`,
    '- Structural Invariant: 仅优化正文句式压缩与过渡手感，严禁重排原有标题结构、增删代码块或篡改技术事实。',
  ];
  if (pack.proseRules.length > 0) {
    lines.push('- Craft Rules:');
    for (const r of pack.proseRules) {
      lines.push(`  * ${r}`);
    }
  }
  if (atoms.length > 0) {
    lines.push(
      '',
      '[CONTRASTIVE CRAFT ANCHORS — 仅迁移从左到右的句法压缩与去套话手感，严禁照搬示例中的任何技术名词]',
    );
    atoms.forEach((atom, idx) => {
      lines.push(`${idx + 1}. (${atom.move})`);
      lines.push(`   ✗ AI 腔：${atom.aiSlop}`);
      lines.push(`   ✓ 目标写法：${atom.humanTarget}`);
    });
  }
  return lines.join('\n');
}

// Pass 2 editorial voice profile: strictly targets surface prose cadence, anti-slop erasure, and author voice
// while all fenced code blocks, Mermaid diagrams, explorable widgets, and YAML frontmatter stay physically locked.
export function formatStylePackForProsePolish(pack: StylePackIR): string {
  const atoms = selectContrastiveAtoms(pack, POLISH_PREFERRED_MOVES, {
    maxAtoms: POLISH_MAX_CONTRASTIVE_ATOMS,
    maxChars: POLISH_MAX_ATOMS_CHARS,
  });
  const lines: string[] = [
    STYLE_PACK_POLISH_HEADER,
    `- Target Author Voice: ${pack.name} (${pack.id}) — ${pack.description}`,
    '- Editorial Scope: Rewrite prose sentences across main paragraphs, list items, and callout bodies to match this voice while preserving all headings, lists, causal continuity, and technical facts.',
  ];
  if (pack.proseRules.length > 0) {
    lines.push('- Voice Stance Directives:');
    for (const r of pack.proseRules) {
      lines.push(`  * ${r}`);
    }
  }
  if (atoms.length > 0) {
    lines.push(
      '',
      '[CONTRASTIVE REWRITE EXAMPLES — Transfer only the information compression, peer stance, and rhythmic contrast from left to right; never copy unrelated technical nouns from these examples]',
    );
    atoms.forEach((atom, idx) => {
      lines.push(`${idx + 1}. (${atom.move})`);
      lines.push(`   ✗ Before (inflated / narrator): ${atom.aiSlop}`);
      lines.push(`   ✓ After (target voice): ${atom.humanTarget}`);
    });
  }
  return lines.join('\n');
}
