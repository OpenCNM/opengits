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

const GENERIC_EDITION_LABELS = new Set([
  '标准教程',
  '默认',
  '教学解读',
  '教学解读版',
]);

function asRecord(raw: unknown): Record<string, unknown> {
  return raw && typeof raw === 'object' && !Array.isArray(raw)
    ? (raw as Record<string, unknown>)
    : {};
}

function readString(val: unknown): string {
  return typeof val === 'string' ? val.trim() : '';
}

function normalizeScopePath(raw: unknown): string {
  return readString(raw).replace(/^\/+|\/+$/g, '').trim();
}

function resolveCustomEditionLabel(rawLabel: unknown): string | null {
  const trimmed = readString(rawLabel);
  if (!trimmed) return null;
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

  const customEditionLabel = resolveCustomEditionLabel(profile.editionLabel);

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
