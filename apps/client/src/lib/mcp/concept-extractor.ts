import { normalizeHeadingKey } from './heading-key';

export { normalizeHeadingKey } from './heading-key';

export interface ExtractedConcept {
  conceptName: string;
  slug: string;
  category: 'architecture' | 'workflow' | 'principle' | 'reflection';
  principlesText: string;
  authorReflections?: string;
  sopSteps: string[];
  summary: string;
  subTopics: string[];
  tags: string[];
  sourceHeading?: string;
  anchorText?: string;
}

export function matchChunkAnchor(
  chunks: { id: string; heading: string | null; headingPath: string | null }[],
  sourceHeading: string
): { id: string; headingPath: string | null } | null {
  const srcKey = normalizeHeadingKey(sourceHeading);
  if (!srcKey) return null;
  const exact = chunks.find((c) => normalizeHeadingKey(c.heading || '') === srcKey);
  if (exact) return { id: exact.id, headingPath: exact.headingPath };

  const suffix = `> ${srcKey}`;
  const suff = chunks.find((c) => {
    if (!c.heading) return false;
    const cleanHeading = c.heading.replace(/\s*\(part\s*\d+\)$/i, '').trim();
    const norm = normalizeHeadingKey(cleanHeading);
    if (norm === srcKey || norm.endsWith(suffix)) return true;

    if (cleanHeading.includes('>')) {
      const leaf = cleanHeading.split('>').pop() || '';
      if (normalizeHeadingKey(leaf) === srcKey) return true;
    }
    return false;
  });
  if (suff) return { id: suff.id, headingPath: suff.headingPath };
  return null;
}

export function resolveConceptChunkAnchor(
  item: ExtractedConcept,
  chunks: Array<{ id: string; heading?: string | null; headingPath?: string | null; content: string }>
): { chunkId: string | null; headingPath: string | null; principlesText: string } {
  const normalizedChunks: Array<{ id: string; heading: string | null; headingPath: string | null; content: string }> = chunks.map((c) => ({
    id: c.id,
    heading: c.heading ?? null,
    headingPath: c.headingPath ?? null,
    content: c.content,
  }));
  const generalChunks = normalizedChunks.filter((c) => normalizeHeadingKey(c.heading || '') === 'general');
  let chunkId: string | null = null;
  let headingPath: string | null = null;

  if (item.sourceHeading) {
    const hit = matchChunkAnchor(normalizedChunks, item.sourceHeading);
    if (hit) {
      chunkId = hit.id;
      headingPath = hit.headingPath;
    }
  }
  if (!chunkId && item.conceptName) {
    const hit = matchChunkAnchor(normalizedChunks, item.conceptName);
    if (hit) {
      chunkId = hit.id;
      headingPath = hit.headingPath;
    }
  }
  if (!chunkId && item.anchorText) {
    const anchor = item.anchorText.slice(0, 60);
    const hit =
      generalChunks.find((c) => c.content.includes(anchor)) ||
      normalizedChunks.find((c) => c.content.includes(anchor)) ||
      null;
    if (hit) {
      chunkId = hit.id;
      headingPath = hit.headingPath;
    }
  }
  if (!chunkId && item.conceptName && item.conceptName.length >= 2) {
    const hit = normalizedChunks.find((c) => c.content.includes(item.conceptName)) || null;
    if (hit) {
      chunkId = hit.id;
      headingPath = hit.headingPath;
    }
  }

  let principlesText = item.principlesText;
  if (chunkId && (!principlesText || principlesText === item.summary)) {
    const matchedChunk = normalizedChunks.find((c) => c.id === chunkId);
    if (matchedChunk && matchedChunk.content) {
      principlesText = matchedChunk.content.slice(0, 2000);
    }
  }
  if (!principlesText) {
    principlesText = item.summary || item.conceptName;
  }

  return { chunkId, headingPath, principlesText };
}
