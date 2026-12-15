import { SUPPORTED_LANGUAGES, TRANSLATION_LANGUAGES } from './constants';
import { normalizeLocale } from './languages';

export interface TranslatableLanguageOption {
  code: string;
  name: string;
  nativeName: string;
  shortLabel: string;
}

const PRIORITY_LANGUAGE_ORDER = ['zh-CN', 'en', 'zh-TW', 'ja', 'ko'];

const SHORT_LANG_LABELS: Record<string, string> = {
  'zh-CN': '简中',
  'zh-TW': '繁中',
  en: 'EN',
  ja: '日本語',
  ko: '한국어',
  fr: 'FR',
  de: 'DE',
  es: 'ES',
  it: 'IT',
  ru: 'RU',
  ar: 'AR',
  da: 'DA',
};

export function resolveShortLangBadge(langCode: string | null | undefined): string {
  if (!langCode) return '';
  const normalized = normalizeLocale(langCode) ?? langCode.trim();
  return SHORT_LANG_LABELS[normalized] ?? normalized.toUpperCase();
}

export const TRANSLATABLE_LANGUAGES: TranslatableLanguageOption[] = SUPPORTED_LANGUAGES
  .filter((lang) => lang.code !== TRANSLATION_LANGUAGES.NONE_CODE)
  .map((lang) => ({
    code: lang.code,
    name: lang.name,
    nativeName: lang.nativeName || lang.name,
    shortLabel: resolveShortLangBadge(lang.code),
  }))
  .sort((a, b) => {
    const idxA = PRIORITY_LANGUAGE_ORDER.indexOf(a.code);
    const idxB = PRIORITY_LANGUAGE_ORDER.indexOf(b.code);
    if (idxA !== -1 && idxB !== -1) return idxA - idxB;
    if (idxA !== -1) return -1;
    if (idxB !== -1) return 1;
    return 0;
  });

export const COMMON_TRANSLATION_LANGUAGE_CODES: ReadonlySet<string> = new Set(
  PRIORITY_LANGUAGE_ORDER,
);

export function getTranslationRootId(
  repoProfile?: Record<string, unknown> | null,
): string | null {
  if (!repoProfile || typeof repoProfile !== 'object') return null;
  const raw = repoProfile.translationOfRepositoryId;
  if (typeof raw !== 'string') return null;
  const trimmed = raw.trim();
  return trimmed.length > 0 ? trimmed : null;
}

export function isTranslatedEdition(
  repoProfile?: Record<string, unknown> | null,
): boolean {
  return getTranslationRootId(repoProfile) !== null;
}

export interface EditionLanguageLike {
  id: string;
  edition: string;
  label?: string | null;
  repoProfile?: Record<string, unknown> | null;
  chapterTitles?: string[];
  chapterCount?: number;
  processedDocsCount?: number;
  updatedAt?: Date | string;
}

export function inferEditionLanguage(item: {
  repoProfile?: Record<string, unknown> | null;
  chapterTitles?: string[];
  label?: string | null;
}): string {
  const profile = item.repoProfile;
  const rawLang =
    typeof profile?.targetLanguage === 'string' && profile.targetLanguage.trim()
      ? profile.targetLanguage.trim()
      : typeof profile?.outputLanguage === 'string' && profile.outputLanguage.trim()
        ? profile.outputLanguage.trim()
        : '';

  if (rawLang && rawLang.toLowerCase() !== TRANSLATION_LANGUAGES.NONE_CODE) {
    const normalized = normalizeLocale(rawLang);
    if (normalized) return normalized;
  }

  const samples: string[] = [];
  if (Array.isArray(item.chapterTitles)) {
    for (const title of item.chapterTitles.slice(0, 8)) {
      if (typeof title === 'string' && title.trim()) {
        samples.push(title.trim());
      }
    }
  }
  if (typeof profile?.focusSummary === 'string' && profile.focusSummary.trim()) {
    samples.push(profile.focusSummary.trim());
  }
  if (samples.length === 0 && typeof item.label === 'string' && item.label.trim()) {
    samples.push(item.label.trim());
  }

  const combined = samples.join(' ');
  if (/[\p{Script=Hiragana}\p{Script=Katakana}]/u.test(combined)) {
    return 'ja';
  }
  if (/\p{Script=Hangul}/u.test(combined)) {
    return 'ko';
  }
  if (/\p{Script=Han}/u.test(combined)) {
    return 'zh-CN';
  }
  return 'en';
}

export interface LanguageVariantEntry<T extends EditionLanguageLike = EditionLanguageLike> {
  langCode: string;
  shortLabel: string;
  nativeName: string;
  name: string;
  isOriginal: boolean;
  item: T;
}

export interface PedagogicalEditionGroup<T extends EditionLanguageLike = EditionLanguageLike> {
  rootId: string;
  canonical: T;
  variants: LanguageVariantEntry<T>[];
}

function buildLanguageVariantEntry<T extends EditionLanguageLike>(
  item: T,
  langCode: string,
  isOriginal: boolean,
): LanguageVariantEntry<T> {
  const matched = SUPPORTED_LANGUAGES.find(
    (l) => l.code.toLowerCase() === langCode.toLowerCase(),
  );
  return {
    langCode,
    shortLabel: resolveShortLangBadge(langCode),
    nativeName: matched?.nativeName || matched?.name || langCode,
    name: matched?.name || langCode,
    isOriginal,
    item,
  };
}

function variantPreferenceScore(item: EditionLanguageLike): number {
  const total = item.chapterCount ?? 0;
  const done = item.processedDocsCount ?? 0;
  const ratio = total > 0 ? done / total : 0;
  return ratio;
}

export function groupEditionsByPedagogy<T extends EditionLanguageLike>(
  editions: readonly T[],
): PedagogicalEditionGroup<T>[] {
  if (!editions || editions.length === 0) return [];

  const byId = new Map<string, T>();
  for (const item of editions) {
    byId.set(item.id, item);
  }

  const bucketOrder: string[] = [];
  const buckets = new Map<string, T[]>();

  for (const item of editions) {
    const rawRootId = getTranslationRootId(item.repoProfile);
    const rootId = rawRootId && byId.has(rawRootId) ? rawRootId : item.id;
    let bucket = buckets.get(rootId);
    if (!bucket) {
      bucket = [];
      buckets.set(rootId, bucket);
      bucketOrder.push(rootId);
    }
    bucket.push(item);
  }

  const langMetaMap = new Map(
    TRANSLATABLE_LANGUAGES.map((l, index) => [l.code.toLowerCase(), index]),
  );

  return bucketOrder.map((rootId) => {
    const bucket = buckets.get(rootId)!;
    const canonical =
      bucket.find((item) => item.id === rootId && !isTranslatedEdition(item.repoProfile)) ??
      bucket.find((item) => !isTranslatedEdition(item.repoProfile)) ??
      bucket[0];

    const byLang = new Map<string, LanguageVariantEntry<T>>();
    for (const item of bucket) {
      const langCode = inferEditionLanguage(item);
      const isOrig = item.id === canonical.id && !isTranslatedEdition(item.repoProfile);
      const entry = buildLanguageVariantEntry(item, langCode, isOrig);
      const existing = byLang.get(langCode);
      if (!existing) {
        byLang.set(langCode, entry);
        continue;
      }
      if (isOrig && !existing.isOriginal) {
        byLang.set(langCode, entry);
        continue;
      }
      if (!existing.isOriginal) {
        const diff = variantPreferenceScore(item) - variantPreferenceScore(existing.item);
        if (diff > 0) {
          byLang.set(langCode, entry);
        } else if (diff === 0) {
          const tsNew = item.updatedAt ? new Date(item.updatedAt).getTime() : 0;
          const tsOld = existing.item.updatedAt ? new Date(existing.item.updatedAt).getTime() : 0;
          if (tsNew > tsOld) {
            byLang.set(langCode, entry);
          }
        }
      }
    }

    const canonicalLang = inferEditionLanguage(canonical);
    const variants = Array.from(byLang.values()).sort((a, b) => {
      if (a.item.id === canonical.id && b.item.id !== canonical.id) return -1;
      if (b.item.id === canonical.id && a.item.id !== canonical.id) return 1;
      if (a.langCode === canonicalLang && b.langCode !== canonicalLang) return -1;
      if (b.langCode === canonicalLang && a.langCode !== canonicalLang) return 1;
      const rankA = langMetaMap.get(a.langCode.toLowerCase()) ?? Number.MAX_SAFE_INTEGER;
      const rankB = langMetaMap.get(b.langCode.toLowerCase()) ?? Number.MAX_SAFE_INTEGER;
      if (rankA !== rankB) return rankA - rankB;
      return a.langCode.localeCompare(b.langCode);
    });

    return {
      rootId,
      canonical,
      variants,
    };
  });
}

export function countPedagogicalEditions(
  editions?: ReadonlyArray<{
    id: string;
    edition: string;
    repoProfile?: Record<string, unknown> | null;
  }> | null,
): number {
  if (!editions || editions.length === 0) return 0;
  const byId = new Set(editions.map((e) => e.id));
  const roots = new Set<string>();
  for (const e of editions) {
    const rawRootId = getTranslationRootId(e.repoProfile);
    roots.add(rawRootId && byId.has(rawRootId) ? rawRootId : e.id);
  }
  return roots.size;
}

/**
 * Count distinct translated edition records (excluding canonical/mother editions)
 * so UI badges can show translation counts independently from pedagogical editions.
 */
export function countTranslatedEditions(
  editions?: ReadonlyArray<{
    id: string;
    repoProfile?: Record<string, unknown> | null;
  }> | null,
): number {
  if (!editions || editions.length === 0) return 0;
  const translatedIds = new Set<string>();
  for (const e of editions) {
    if (isTranslatedEdition(e.repoProfile)) {
      translatedIds.add(e.id);
    }
  }
  return translatedIds.size;
}

export function findOutdatedTranslatedPaths(
  motherHashesByPath: Record<string, string>,
  translatedRepoProfile?: Record<string, unknown> | null,
): string[] {
  const recordedRaw =
    translatedRepoProfile &&
    typeof translatedRepoProfile === 'object' &&
    translatedRepoProfile.sourceContentHashes &&
    typeof translatedRepoProfile.sourceContentHashes === 'object' &&
    !Array.isArray(translatedRepoProfile.sourceContentHashes)
      ? (translatedRepoProfile.sourceContentHashes as Record<string, unknown>)
      : null;
  if (!recordedRaw) return [];

  const outdated: string[] = [];
  for (const [docPath, motherHash] of Object.entries(motherHashesByPath)) {
    if (!motherHash) continue;
    const recorded = recordedRaw[docPath];
    if (typeof recorded === 'string' && recorded.length > 0 && recorded !== motherHash) {
      outdated.push(docPath);
    }
  }
  return outdated;
}
