'use client';

import { useEffect, useRef } from 'react';
import { trackEvent, flushQueue, TELEMETRY_EVENTS } from '@/lib/telemetry/beacon';
import { usePathname } from 'next/navigation';
import { useReadingProgressStore } from '@/lib/stores/reading-progress-store';
import { getDocsContentRoot, resolveDocsScrollContainer } from '@/lib/docs/scroll-position';

function findMatchingDocPath(pathname: string, scores: Record<string, number>): string {
  const parts = pathname.split('/').filter(Boolean);
  if (parts.length < 3) return '';
  const slug = parts.slice(3).join('/').toLowerCase();

  const keys = Object.keys(scores);
  if (keys.length === 0) return slug ? `${slug}.md` : 'README.md';

  for (const key of keys) {
    const rawPath = key.includes(':') ? key.substring(key.lastIndexOf(':') + 1) : key;
    const normKey = rawPath.replace(/\.mdx?$/, '').toLowerCase();
    if (normKey === slug || (slug === '' && (normKey === 'readme' || normKey === 'index'))) {
      return rawPath;
    }
  }

  return slug ? `${slug}.md` : 'README.md';
}

function resolveTelemetryRepoKey(pathname: string): string | undefined {
  const parts = pathname.split('/').filter(Boolean);
  if (parts.length < 3) return undefined;
  const base = `${parts[1]}/${parts[2]}`;
  if (typeof window !== 'undefined' && window.location.search) {
    const edition = new URLSearchParams(window.location.search).get('edition')?.trim();
    if (edition) {
      return `${base}:${edition}`;
    }
  }
  return base;
}

/**
 * Tracks monotonic chapter reading completion (%) and page telemetry beacons.
 * Viewport scroll-position persistence & restoration are owned exclusively by ScrollRestorer (keyed by doc.id).
 */
export function useAITelemetry() {
  const pathname = usePathname();
  const maxScrollPercentRef = useRef<number>(0);
  const lastFlushedPercentRef = useRef<number>(0);
  const startTimeRef = useRef<number>(Date.now());
  const isNavigatingRef = useRef<boolean>(true);

  useEffect(() => {
    startTimeRef.current = Date.now();
    maxScrollPercentRef.current = 0;
    lastFlushedPercentRef.current = 0;
    isNavigatingRef.current = true;

    const navSettleTimer = setTimeout(() => {
      isNavigatingRef.current = false;
    }, 400);

    const checkScrollDepth = () => {
      if (typeof window === 'undefined' || isNavigatingRef.current) return;

      const container = resolveDocsScrollContainer();
      const dist = container.scrollHeight - container.clientHeight;
      if (dist <= 50) return;

      const finalPercent = Math.min(100, Math.max(0, Math.round((container.scrollTop / dist) * 100)));
      maxScrollPercentRef.current = Math.max(maxScrollPercentRef.current, finalPercent);

      const liveScore = maxScrollPercentRef.current;
      if (liveScore > 0) {
        const store = useReadingProgressStore.getState();
        const docPath = findMatchingDocPath(pathname, store.chapterScores);
        if (docPath) {
          const repoKey = resolveTelemetryRepoKey(pathname);
          store.setChapterScore(docPath, liveScore, repoKey);
        }
      }

      const currentMax = maxScrollPercentRef.current;
      const progressDelta = currentMax - lastFlushedPercentRef.current;
      const reachedCompletionThreshold = currentMax >= 90 && lastFlushedPercentRef.current < 90;
      if (progressDelta >= 10 || reachedCompletionThreshold) {
        lastFlushedPercentRef.current = currentMax;
        const dwellMs = Math.min(Date.now() - startTimeRef.current, 15 * 60 * 1000);
        trackEvent({
          eventType: 'SCROLL_PROGRESS',
          pageUrl: pathname,
          targetId: pathname,
          duration: dwellMs,
          metadata: { scrollPercent: currentMax },
        });
      }
    };

    const initTimer = setTimeout(() => {
      checkScrollDepth();
    }, 800);

    trackEvent({
      eventType: TELEMETRY_EVENTS.PAGE_VIEW,
      pageUrl: pathname,
      targetId: pathname,
      metadata: { scrollPercent: maxScrollPercentRef.current },
    });

    let scrollTimer: ReturnType<typeof setTimeout> | null = null;

    const handleScroll = (event: Event) => {
      const container = resolveDocsScrollContainer();
      const target = event.target;
      const isDocumentScroll =
        container.el === window
          ? target === document || target === document.documentElement || target === document.body || target === window
          : target === container.el;
      if (!isDocumentScroll) return;

      if (scrollTimer) clearTimeout(scrollTimer);
      scrollTimer = setTimeout(() => {
        checkScrollDepth();
      }, 100);
    };

    window.addEventListener('scroll', handleScroll, { passive: true, capture: true });

    let resizeObserver: ResizeObserver | null = null;
    if (typeof ResizeObserver !== 'undefined') {
      resizeObserver = new ResizeObserver(() => {
        checkScrollDepth();
      });
      const targetContainer = getDocsContentRoot() || document.body;
      if (targetContainer) {
        resizeObserver.observe(targetContainer);
      }
    }

    const flushAccumulatedProgress = () => {
      if (maxScrollPercentRef.current > lastFlushedPercentRef.current) {
        lastFlushedPercentRef.current = maxScrollPercentRef.current;
        const dwellMs = Math.min(Date.now() - startTimeRef.current, 15 * 60 * 1000);
        trackEvent({
          eventType: 'SCROLL_PROGRESS',
          pageUrl: pathname,
          targetId: pathname,
          duration: dwellMs,
          metadata: { scrollPercent: maxScrollPercentRef.current },
          immediate: true,
        });
      }
    };

    const handleVisibilityChange = () => {
      if (document.visibilityState === 'hidden') {
        checkScrollDepth();
        flushAccumulatedProgress();
        flushQueue();
      }
    };

    const handleBeforeUnload = () => {
      checkScrollDepth();
      flushAccumulatedProgress();
    };

    document.addEventListener('visibilitychange', handleVisibilityChange);
    window.addEventListener('beforeunload', handleBeforeUnload);

    return () => {
      // Do not re-read DOM during route teardown (Next.js may already have swapped/reset scroll).
      flushAccumulatedProgress();
      flushQueue();
      window.removeEventListener('scroll', handleScroll, { capture: true });
      document.removeEventListener('visibilitychange', handleVisibilityChange);
      window.removeEventListener('beforeunload', handleBeforeUnload);
      if (resizeObserver) resizeObserver.disconnect();
      if (scrollTimer) clearTimeout(scrollTimer);
      clearTimeout(initTimer);
      clearTimeout(navSettleTimer);
    };
  }, [pathname]);
}
