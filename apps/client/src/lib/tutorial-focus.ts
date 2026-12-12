import { parseChapterTitle } from '@/lib/chapter-title';

export type TutorialScopeKind = 'full_repo' | 'subdir' | 'thematic' | 'web_doc';
export type TutorialDepthKey = 'overview' | 'standard' | 'deep';
export type TutorialPresetKey = 'analogy' | 'cheatsheet' | 'faithful' | null;

export interface CleanChapterItem {
  index: string;
  title: string;
}

export interface TutorialFocusProjection {
  scopeKind: TutorialScopeKind;
  scopePath: string | null;
  depthKey: TutorialDepthKey;
  presetKey: TutorialPresetKey;
  customEditionLabel: string | null;
  focusSummary: string | null;
  focusSource: 'llm' | 'backbone' | null;
  backbonePreview: { titles: string[]; totalCount: number } | null;
  cleanChapters: CleanChapterItem[];
}

const GENERIC_THEMATIC_EDITION_LABEL = '自定义专题';

const GENERIC_EDITION_LABELS = new Set([
  '标准教程',
  '默认',
  '教学解读',
  '教学解读版',
  GENERIC_THEMATIC_EDITION_LABEL,
]);

const THEMATIC_PROMPT_MAX_CHARS = 160;

const PEDAGOGICAL_ARCHETYPE_LABELS: Record<string, string> = {
  CODE_DIVER: '深度源码',
  SYSTEM_ARCHITECT: '宏观架构',
  ARCHITECTURE: '宏观架构',
  HOLISTIC_PRIMER: '通俗入门',
  COMPREHENSIVE: '通俗入门',
  TUTORIAL: '通俗入门',
  FOCUSED_CORE: '直击核心',
  PRACTICAL: '直击核心',
  PRODUCTION: '直击核心',
  BALANCED: '全能综合',
};

function asRecord(raw: unknown): Record<string, unknown> {
  return raw && typeof raw === 'object' && !Array.isArray(raw)
    ? (raw as Record<string, unknown>)
    : {};
}

function readString(val: unknown): string {
  return typeof val === 'string' ? val.trim() : '';
}

function normalizeInlineText(raw: string): string {
  return raw.replace(/\s+/g, ' ').trim();
}

function truncateText(raw: string, maxChars: number): string {
  const norm = normalizeInlineText(raw);
  if (!norm || maxChars <= 0) return norm;
  const chars = Array.from(norm);
  if (chars.length <= maxChars) return norm;
  return `${chars.slice(0, maxChars).join('').trim()}...`;
}

function extractConciseClause(raw: string, maxChars = 20): string {
  const norm = normalizeInlineText(raw);
  if (!norm) return '';
  for (const sep of ['。', '；', '，', '.', ';', ',']) {
    const idx = norm.indexOf(sep);
    if (idx > 0) {
      const clause = norm.slice(0, idx).trim();
      if (Array.from(clause).length >= 4) {
        return truncateText(clause, maxChars);
      }
    }
  }
  return truncateText(norm, maxChars);
}

function normalizeScopePath(raw: unknown): string {
  return readString(raw).replace(/^\/+|\/+$/g, '').trim();
}

function resolveArchetypeLabel(review: Record<string, unknown>): string {
  if (review.unavailable) return '';
  const key = readString(review.archetype).toUpperCase();
  return PEDAGOGICAL_ARCHETYPE_LABELS[key] ?? '';
}

function resolveCustomEditionLabel(
  rawLabel: unknown,
  context?: {
    focusSummary?: string;
    customPrompt?: string;
    scopePath?: string | null;
    firstChapterTitle?: string;
    archetypeLabel?: string;
  },
): string | null {
  const trimmed = readString(rawLabel);
  if (!trimmed) return null;

  if (trimmed === GENERIC_THEMATIC_EDITION_LABEL) {
    const arch = context?.archetypeLabel || '';
    const focusCandidate = context?.focusSummary || context?.customPrompt || '';
    const shortFocus = focusCandidate ? extractConciseClause(focusCandidate, 20) : '';
    if (shortFocus) {
      return arch && !shortFocus.includes(arch) ? `${shortFocus} · ${arch}` : shortFocus;
    }
    if (context?.scopePath) {
      return arch
        ? `${GENERIC_THEMATIC_EDITION_LABEL} · ${context.scopePath} · ${arch}`
        : `${GENERIC_THEMATIC_EDITION_LABEL} · ${context.scopePath}`;
    }
    if (context?.firstChapterTitle) {
      const shortChap = truncateText(context.firstChapterTitle, 20);
      return arch && !shortChap.includes(arch) ? `${shortChap} · ${arch}` : shortChap;
    }
    if (arch) {
      return `${GENERIC_THEMATIC_EDITION_LABEL} · ${arch}`;
    }
    return null;
  }

  if (
    GENERIC_EDITION_LABELS.has(trimmed) ||
    /^讲法\s+/i.test(trimmed) ||
    /^ed_[a-z0-9_]+$/i.test(trimmed)
  ) {
    return null;
  }
  return trimmed;
}

export function resolveTutorialFocus(input: {
  repoProfile?: unknown;
  reviewLlm?: unknown;
  chapterTitles?: Array<string | null | undefined> | null;
  isWebDoc?: boolean;
}): TutorialFocusProjection {
  const profile = asRecord(input.repoProfile);
  const review = asRecord(input.reviewLlm);

  const cleanPrefix = normalizeScopePath(profile.ingestPrefix);
  const customPrompt =
    readString(profile.transcriptionPrompt) || readString(profile.customPrompt);
  const intentMode = readString(profile.intentMode);
  const sourceType = readString(profile.sourceType);
  const isWeb = Boolean(input.isWebDoc || sourceType === 'web');

  let scopeKind: TutorialScopeKind;
  let scopePath: string | null = null;

  if (isWeb) {
    scopeKind = 'web_doc';
  } else if (customPrompt.length > 0 || intentMode === 'thematic_slice') {
    scopeKind = 'thematic';
    scopePath = cleanPrefix || null;
  } else if (cleanPrefix.length > 0) {
    scopeKind = 'subdir';
    scopePath = cleanPrefix;
  } else {
    scopeKind = 'full_repo';
  }

  const presetRaw =
    readString(profile.transcriptionPreset) || readString(profile.editionPreset);
  const presetKey: TutorialPresetKey =
    presetRaw === 'analogy' || presetRaw === 'cheatsheet' || presetRaw === 'faithful'
      ? presetRaw
      : null;

  const teachingDepthRaw = readString(profile.teachingDepth);
  const depthKey: TutorialDepthKey =
    teachingDepthRaw === 'overview'
      ? 'overview'
      : teachingDepthRaw === 'deep' || teachingDepthRaw === 'deep_code' || presetRaw === 'deep'
        ? 'deep'
        : 'standard';

  const cleanChapters: CleanChapterItem[] = [];
  for (const rawTitle of input.chapterTitles ?? []) {
    const trimmed = readString(rawTitle);
    if (!trimmed) continue;
    const parsed = parseChapterTitle(trimmed);
    const title = parsed.cleanTitle.trim() || trimmed;
    const index = parsed.index ?? String(cleanChapters.length + 1).padStart(2, '0');
    cleanChapters.push({ index, title });
  }

  const reviewUnavailable = Boolean(review.unavailable);
  const reviewFocusSummary = !reviewUnavailable ? readString(review.focusSummary) : '';
  const profileFocusSummary = readString(profile.focusSummary);
  const effectiveFocus = reviewFocusSummary || profileFocusSummary;
  const archetypeLabel = resolveArchetypeLabel(review);

  const customEditionLabel = resolveCustomEditionLabel(profile.editionLabel, {
    focusSummary: effectiveFocus,
    customPrompt,
    scopePath,
    firstChapterTitle: cleanChapters[0]?.title,
    archetypeLabel,
  });

  if (reviewFocusSummary) {
    return {
      scopeKind,
      scopePath,
      depthKey,
      presetKey,
      customEditionLabel,
      focusSummary: reviewFocusSummary,
      focusSource: 'llm',
      backbonePreview: null,
      cleanChapters,
    };
  }

  if (profileFocusSummary) {
    return {
      scopeKind,
      scopePath,
      depthKey,
      presetKey,
      customEditionLabel,
      focusSummary: profileFocusSummary,
      focusSource: 'llm',
      backbonePreview: null,
      cleanChapters,
    };
  }

  if (scopeKind === 'thematic' && customPrompt) {
    return {
      scopeKind,
      scopePath,
      depthKey,
      presetKey,
      customEditionLabel,
      focusSummary: truncateText(customPrompt, THEMATIC_PROMPT_MAX_CHARS),
      focusSource: 'llm',
      backbonePreview: null,
      cleanChapters,
    };
  }

  if (cleanChapters.length > 0) {
    return {
      scopeKind,
      scopePath,
      depthKey,
      presetKey,
      customEditionLabel,
      focusSummary: null,
      focusSource: 'backbone',
      backbonePreview: {
        titles: cleanChapters.slice(0, 4).map((c) => c.title),
        totalCount: cleanChapters.length,
      },
      cleanChapters,
    };
  }

  return {
    scopeKind,
    scopePath,
    depthKey,
    presetKey,
    customEditionLabel,
    focusSummary: null,
    focusSource: null,
    backbonePreview: null,
    cleanChapters,
  };
}
