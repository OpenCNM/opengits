import { extractCodeFenceAnchor } from '@/lib/mdx/code-fence-meta';

export interface ChapterSpineStep {
  index: number;
  filePath: string;
  fileName: string;
  symbol: string | null;
  startLine: number | null;
  endLine: number | null;
  sectionHeading: string;
  anchorKey: string;
}

const MAX_SPINE_STEPS = 8;
const FENCE_OPEN_RE = /^[ \t]{0,3}(`{3,}|~{3,})([^\n]*)$/;
const HEADING_RE = /^#{2,3}\s+(.+)$/;

// Pure read-side projection over existing chapter MDX: extracts ordered mainline code anchors
// into an interactive execution spine without extra DB storage or LLM generation.
export function extractChapterSpineSteps(rawMdx: string): ChapterSpineStep[] {
  if (!rawMdx) return [];

  const lines = rawMdx.split('\n');
  let inFence = false;
  let fenceChar = '';
  let fenceLen = 0;
  let deepDepth = 0;
  let currentHeading = '';

  const seenKeys = new Set<string>();
  const steps: ChapterSpineStep[] = [];

  for (const rawLine of lines) {
    const line = rawLine.trimEnd();
    const fenceMatch = FENCE_OPEN_RE.exec(line);

    if (!inFence) {
      if (/<details\b[^>]*data-layer=["']deep["'][^>]*>/i.test(line)) {
        deepDepth++;
        continue;
      }
      if (deepDepth > 0 && /<\/details>/i.test(line)) {
        deepDepth = Math.max(0, deepDepth - 1);
        continue;
      }

      const headingMatch = HEADING_RE.exec(line.trim());
      if (headingMatch && deepDepth === 0) {
        currentHeading = headingMatch[1].replace(/[`*_~]/g, '').trim();
        continue;
      }

      if (fenceMatch) {
        inFence = true;
        fenceChar = fenceMatch[1][0];
        fenceLen = fenceMatch[1].length;

        if (deepDepth > 0 || steps.length >= MAX_SPINE_STEPS) {
          continue;
        }

        const rest = fenceMatch[2].trim();
        const wsIdx = rest.search(/\s/);
        const lang = (wsIdx >= 0 ? rest.slice(0, wsIdx) : rest).toLowerCase();
        if (lang === 'mermaid' || wsIdx < 0) {
          continue;
        }
        const meta = rest.slice(wsIdx + 1).trim();
        const anchor = extractCodeFenceAnchor(meta);
        if (!anchor.filePath) {
          continue;
        }
        const cleanFile = anchor.filePath.replace(/^\.?\//, '');
        const anchorKey = `${cleanFile}#${anchor.symbol || anchor.startLine || 'head'}`;
        if (seenKeys.has(anchorKey)) {
          continue;
        }
        seenKeys.add(anchorKey);

        const parts = cleanFile.split('/');
        steps.push({
          index: steps.length + 1,
          filePath: cleanFile,
          fileName: parts[parts.length - 1] || cleanFile,
          symbol: anchor.symbol,
          startLine: anchor.startLine,
          endLine: anchor.endLine,
          sectionHeading: currentHeading,
          anchorKey,
        });
      }
    } else if (
      fenceMatch &&
      fenceMatch[1][0] === fenceChar &&
      fenceMatch[1].length >= fenceLen &&
      fenceMatch[2].trim() === ''
    ) {
      inFence = false;
      fenceChar = '';
      fenceLen = 0;
    }
  }

  return steps;
}
