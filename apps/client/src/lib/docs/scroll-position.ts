export interface ChapterScrollSnapshot {
  version: 3;
  documentId: string;
  scrollTop: number;
  percent: number;
  anchorKind: 'block' | 'heading' | 'none';
  blockIndex: number | null;
  blockTag: string | null;
  blockOffset: number | null;
  headingId: string | null;
  headingOffset: number | null;
  updatedAt: number;
}

export interface DocsScrollContainer {
  el: Window | Element;
  scrollTop: number;
  scrollHeight: number;
  clientHeight: number;
}

export const CHAPTER_SCROLL_STORAGE_PREFIX = 'reading_pos_v3_';
const VIEWPORT_ANCHOR_TOP_PX = 88;
const TOP_SNAP_THRESHOLD_PX = 20;

export function buildChapterScrollStorageKey(owner: string, repo: string, documentId: string): string {
  const repoKey = `${owner}/${repo}`.toLowerCase();
  return `${CHAPTER_SCROLL_STORAGE_PREFIX}${repoKey}:${documentId}`;
}

/**
 * Single source of truth for the document's primary scroll container.
 * Never scans arbitrary descendant divs (sidebars, TOC, code blocks, chat drawers) so
 * read/write scroll metrics always reference the exact same physical viewport.
 */
export function resolveDocsScrollContainer(): DocsScrollContainer {
  if (typeof window === 'undefined' || typeof document === 'undefined') {
    return { el: undefined as unknown as Window, scrollTop: 0, scrollHeight: 0, clientHeight: 0 };
  }

  const contentArea = document.getElementById('doc-content-area');
  let cursor: Element | null = contentArea?.parentElement ?? document.querySelector('article') ?? document.querySelector('main');
  while (cursor && cursor !== document.body && cursor !== document.documentElement) {
    const tag = cursor.tagName;
    if (tag === 'MAIN' || tag === 'ARTICLE' || cursor.id === 'docs-workspace-container') {
      const style = window.getComputedStyle(cursor);
      const isScrollableY = style.overflowY === 'auto' || style.overflowY === 'scroll';
      if (isScrollableY && cursor.scrollHeight - cursor.clientHeight > 50) {
        return {
          el: cursor,
          scrollTop: cursor.scrollTop,
          scrollHeight: cursor.scrollHeight,
          clientHeight: cursor.clientHeight,
        };
      }
    }
    cursor = cursor.parentElement;
  }

  const docEl = document.documentElement || document.body;
  const clientHeight = window.innerHeight || docEl?.clientHeight || 1;
  const scrollHeight = Math.max(docEl?.scrollHeight || 0, document.body?.scrollHeight || 0);
  const scrollTop = window.scrollY || docEl?.scrollTop || document.body?.scrollTop || 0;

  return {
    el: window,
    scrollTop,
    scrollHeight,
    clientHeight,
  };
}

export function setContainerScrollTop(el: Window | Element, top: number, behavior: ScrollBehavior = 'instant'): void {
  const safeTop = Math.max(0, Math.round(top));
  if (el === window) {
    window.scrollTo({ top: safeTop, behavior });
  } else {
    (el as Element).scrollTo({ top: safeTop, behavior });
  }
}

const SEMANTIC_BLOCK_SELECTOR = 'h1, h2, h3, h4, p, pre, blockquote, table, figure';

/**
 * Collects deterministic, top-level prose blocks inside the content root regardless of
 * intermediate React / ErrorBoundary / renderer wrapper divs, while skipping nested tags
 * inside code blocks, tables, or blockquotes.
 */
export function collectSemanticBlocks(contentRoot: Element): Element[] {
  const candidates = Array.from(contentRoot.querySelectorAll(SEMANTIC_BLOCK_SELECTOR));
  return candidates.filter((el) => {
    const ancestor = el.parentElement?.closest('pre, table, blockquote, figure');
    return !ancestor || !contentRoot.contains(ancestor);
  });
}

export function getDocsContentRoot(): Element | null {
  if (typeof document === 'undefined') return null;
  return document.getElementById('doc-content-area') || document.querySelector('article') || document.querySelector('main');
}

export function getContainerViewportTop(el: Window | Element): number {
  if (el === window) return 0;
  return (el as Element).getBoundingClientRect().top;
}

/**
 * Captures the current document viewport state using deterministic semantic anchors
 * (top-level content block index + heading ID) so asynchronous Mermaid/image layout
 * expansion above the viewport cannot drift the restored reading position.
 */
export function captureChapterScrollSnapshot(documentId: string): ChapterScrollSnapshot | null {
  if (typeof window === 'undefined' || !documentId) return null;

  const container = resolveDocsScrollContainer();
  const scrollableDist = Math.max(0, container.scrollHeight - container.clientHeight);
  const scrollTop = Math.max(0, Math.round(container.scrollTop));
  const percent = scrollableDist > 50 ? Math.min(100, Math.max(0, Math.round((scrollTop / scrollableDist) * 100))) : 0;

  if (scrollTop <= TOP_SNAP_THRESHOLD_PX) {
    return {
      version: 3,
      documentId,
      scrollTop: 0,
      percent: 0,
      anchorKind: 'none',
      blockIndex: null,
      blockTag: null,
      blockOffset: null,
      headingId: null,
      headingOffset: null,
      updatedAt: Date.now(),
    };
  }

  const contentRoot = getDocsContentRoot();
  const containerTop = getContainerViewportTop(container.el);
  const anchorLine = containerTop + VIEWPORT_ANCHOR_TOP_PX;

  let blockIndex: number | null = null;
  let blockTag: string | null = null;
  let blockOffset: number | null = null;
  let headingId: string | null = null;
  let headingOffset: number | null = null;

  if (contentRoot) {
    const blocks = collectSemanticBlocks(contentRoot);
    for (let i = 0; i < blocks.length; i++) {
      const rect = blocks[i].getBoundingClientRect();
      if (rect.height <= 0) continue;
      if (rect.bottom > anchorLine) {
        blockIndex = i;
        blockTag = blocks[i].tagName;
        blockOffset = Math.round(rect.top - containerTop);
        break;
      }
    }

    const headings = Array.from(contentRoot.querySelectorAll('h1[id], h2[id], h3[id], h4[id]'));
    let bestHeadingDiff = Infinity;
    for (const h of headings) {
      if (!h.id) continue;
      const rect = h.getBoundingClientRect();
      const relTop = rect.top - containerTop;
      if (relTop <= 240 && relTop >= -800) {
        const diff = Math.abs(relTop - VIEWPORT_ANCHOR_TOP_PX);
        if (diff < bestHeadingDiff) {
          bestHeadingDiff = diff;
          headingId = h.id;
          headingOffset = Math.round(relTop);
        }
      }
    }
  }

  const anchorKind: ChapterScrollSnapshot['anchorKind'] =
    blockIndex !== null ? 'block' : headingId !== null ? 'heading' : 'none';

  return {
    version: 3,
    documentId,
    scrollTop,
    percent,
    anchorKind,
    blockIndex,
    blockTag,
    blockOffset,
    headingId,
    headingOffset,
    updatedAt: Date.now(),
  };
}

export function computeTargetScrollTopFromAnchor(opts: {
  currentScrollTop: number;
  scrollableDist: number;
  containerTop: number;
  snapshot: ChapterScrollSnapshot;
  blockRectTop?: number | null;
  headingRectTop?: number | null;
}): number {
  const { currentScrollTop, scrollableDist, containerTop, snapshot, blockRectTop, headingRectTop } = opts;
  const maxTop = Math.max(0, scrollableDist);

  if (snapshot.scrollTop <= TOP_SNAP_THRESHOLD_PX) {
    return 0;
  }

  if (typeof blockRectTop === 'number' && Number.isFinite(blockRectTop) && snapshot.blockOffset !== null) {
    const delta = blockRectTop - containerTop - snapshot.blockOffset;
    return Math.min(maxTop, Math.max(0, Math.round(currentScrollTop + delta)));
  }

  if (typeof headingRectTop === 'number' && Number.isFinite(headingRectTop) && snapshot.headingOffset !== null) {
    const delta = headingRectTop - containerTop - snapshot.headingOffset;
    return Math.min(maxTop, Math.max(0, Math.round(currentScrollTop + delta)));
  }

  if (snapshot.scrollTop > 0) {
    return Math.min(maxTop, Math.max(0, Math.round(snapshot.scrollTop)));
  }

  return 0;
}

/**
 * Aligns the scroll container to the saved semantic anchor (block -> heading -> scrollTop).
 * Returns the applied target scrollTop, or null if the layout is not yet scrollable enough.
 */
export function applyChapterScrollSnapshot(snapshot: ChapterScrollSnapshot): number | null {
  if (typeof window === 'undefined') return null;

  const container = resolveDocsScrollContainer();
  const scrollableDist = Math.max(0, container.scrollHeight - container.clientHeight);

  if (snapshot.scrollTop <= TOP_SNAP_THRESHOLD_PX) {
    if (container.scrollTop > 2) {
      setContainerScrollTop(container.el, 0, 'instant');
    }
    return 0;
  }

  const contentRoot = getDocsContentRoot();
  const containerTop = getContainerViewportTop(container.el);

  let blockRectTop: number | null = null;
  if (contentRoot && snapshot.blockIndex !== null && snapshot.blockIndex >= 0) {
    const blocks = collectSemanticBlocks(contentRoot);
    const candidate = blocks[snapshot.blockIndex];
    if (candidate && (!snapshot.blockTag || candidate.tagName === snapshot.blockTag)) {
      const rect = candidate.getBoundingClientRect();
      if (rect.height > 0) {
        blockRectTop = rect.top;
      }
    }
  }

  let headingRectTop: number | null = null;
  if (blockRectTop === null && snapshot.headingId) {
    const headingEl = document.getElementById(snapshot.headingId);
    if (headingEl && (!contentRoot || contentRoot.contains(headingEl))) {
      headingRectTop = headingEl.getBoundingClientRect().top;
    }
  }

  if (scrollableDist <= 30 && blockRectTop === null && headingRectTop === null) {
    return null;
  }

  const targetTop = computeTargetScrollTopFromAnchor({
    currentScrollTop: container.scrollTop,
    scrollableDist,
    containerTop,
    snapshot,
    blockRectTop,
    headingRectTop,
  });

  if (Math.abs(container.scrollTop - targetTop) > 2) {
    setContainerScrollTop(container.el, targetTop, 'instant');
  }
  return targetTop;
}

export function parseChapterScrollSnapshot(raw: string | null, expectedDocumentId: string): ChapterScrollSnapshot | null {
  if (!raw) return null;
  try {
    const parsed = JSON.parse(raw) as Partial<ChapterScrollSnapshot>;
    if (!parsed || parsed.version !== 3 || parsed.documentId !== expectedDocumentId) return null;
    if (typeof parsed.scrollTop !== 'number' || !Number.isFinite(parsed.scrollTop)) return null;
    return {
      version: 3,
      documentId: parsed.documentId,
      scrollTop: Math.max(0, Math.round(parsed.scrollTop)),
      percent: typeof parsed.percent === 'number' && Number.isFinite(parsed.percent) ? Math.min(100, Math.max(0, Math.round(parsed.percent))) : 0,
      anchorKind: parsed.anchorKind === 'block' || parsed.anchorKind === 'heading' ? parsed.anchorKind : 'none',
      blockIndex: typeof parsed.blockIndex === 'number' && parsed.blockIndex >= 0 ? parsed.blockIndex : null,
      blockTag: typeof parsed.blockTag === 'string' && parsed.blockTag ? parsed.blockTag : null,
      blockOffset: typeof parsed.blockOffset === 'number' && Number.isFinite(parsed.blockOffset) ? parsed.blockOffset : null,
      headingId: typeof parsed.headingId === 'string' && parsed.headingId ? parsed.headingId : null,
      headingOffset: typeof parsed.headingOffset === 'number' && Number.isFinite(parsed.headingOffset) ? parsed.headingOffset : null,
      updatedAt: typeof parsed.updatedAt === 'number' && Number.isFinite(parsed.updatedAt) ? parsed.updatedAt : 0,
    };
  } catch {
    return null;
  }
}

export function readChapterScrollSnapshot(owner: string, repo: string, documentId: string): ChapterScrollSnapshot | null {
  if (typeof window === 'undefined' || !documentId) return null;
  const key = buildChapterScrollStorageKey(owner, repo, documentId);
  try {
    const fromSession = parseChapterScrollSnapshot(sessionStorage.getItem(key), documentId);
    if (fromSession) return fromSession;
    return parseChapterScrollSnapshot(localStorage.getItem(key), documentId);
  } catch {
    return null;
  }
}

export function writeChapterScrollSnapshot(
  owner: string,
  repo: string,
  snapshot: ChapterScrollSnapshot,
  opts?: { persistLocal?: boolean }
): void {
  if (typeof window === 'undefined' || !snapshot.documentId) return;
  const key = buildChapterScrollStorageKey(owner, repo, snapshot.documentId);
  const serialized = JSON.stringify(snapshot);
  try {
    sessionStorage.setItem(key, serialized);
    if (opts?.persistLocal !== false) {
      localStorage.setItem(key, serialized);
    }
  } catch {
    // Ignore storage quota / private-browsing errors.
  }
}
