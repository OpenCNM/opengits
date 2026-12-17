export interface ParsedChapterTitle {
  index: string | null;
  cleanTitle: string;
}

export interface SplitChapterHeading {
  mainTitle: string;
  subtitle: string | null;
}

const EDITORIAL_COLON_SPLIT = /^(.+?)(?:：\s*|:\s+)(.+)$/;

/**
 * Splits a clean chapter title into an editorial main title and subtitle when separated by
 * a full-width colon (`：`) or ASCII colon followed by whitespace (`: `), preserving code
 * identifiers such as `std::vector` or `key:value`.
 */
export function splitChapterHeading(cleanTitle: string): SplitChapterHeading {
  const trimmed = cleanTitle.trim();
  if (!trimmed) return { mainTitle: '', subtitle: null };

  const match = trimmed.match(EDITORIAL_COLON_SPLIT);
  if (!match) return { mainTitle: trimmed, subtitle: null };

  const mainTitle = match[1].trim();
  const subtitle = match[2].trim();
  if (mainTitle.length < 2 || !subtitle) {
    return { mainTitle: trimmed, subtitle: null };
  }

  // Drop mangled truncated stumps like "sds..." or "sds…" produced by upstream fixed-length clipping.
  const isTruncatedStump = /(?:…|\.{3})$/.test(subtitle) && subtitle.replace(/(?:…|\.{3})+$/, '').trim().length <= 6;
  if (isTruncatedStump) {
    return { mainTitle, subtitle: null };
  }

  return { mainTitle, subtitle };
}

const ZH_CHAPTER_PREFIX = /^第\s*(\d{1,3})\s*(?:单元|模块|部分|[章节课讲])?\s*[-—–:：.、·\s]+\s*(.+)$/;
const EN_CHAPTER_PREFIX = /^(?:chapter|ch|lesson|part|unit|module|section|chapitre|cap[ií]tulo|kapitel|глава)\.?\s*(\d{1,3})\s*[-—–:：.、·\s]+\s*(.+)$/iu;
const KO_CHAPTER_PREFIX = /^제\s*(\d{1,3})\s*(?:장|부|편|절|강)\s*[-—–:：.、·\s]+\s*(.+)$/u;
const NUMERIC_PREFIX = /^(\d{1,3})\s*(?:、|[-—–:：.·]\s+)\s*(.+)$/;

function toBadge(num: string): string {
  const n = parseInt(num, 10);
  return Number.isNaN(n) ? num : String(n).padStart(2, '0');
}

export function parseChapterTitle(rawTitle: string): ParsedChapterTitle {
  if (!rawTitle) return { index: null, cleanTitle: '' };

  const trimmed = rawTitle.trim();

  const zhMatch = trimmed.match(ZH_CHAPTER_PREFIX);
  if (zhMatch) {
    return { index: toBadge(zhMatch[1]), cleanTitle: zhMatch[2].trim() };
  }

  const enMatch = trimmed.match(EN_CHAPTER_PREFIX);
  if (enMatch) {
    return { index: toBadge(enMatch[1]), cleanTitle: enMatch[2].trim() };
  }

  const koMatch = trimmed.match(KO_CHAPTER_PREFIX);
  if (koMatch) {
    return { index: toBadge(koMatch[1]), cleanTitle: koMatch[2].trim() };
  }

  const numMatch = trimmed.match(NUMERIC_PREFIX);
  if (numMatch) {
    return { index: toBadge(numMatch[1]), cleanTitle: numMatch[2].trim() };
  }

  return { index: null, cleanTitle: trimmed };
}
