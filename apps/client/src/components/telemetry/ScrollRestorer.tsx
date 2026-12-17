'use client';

import React, { useEffect, useState, useRef } from 'react';
import { ArrowUp, Bookmark } from 'lucide-react';
import * as m from '@/paraglide/messages';
import {
  applyChapterScrollSnapshot,
  captureChapterScrollSnapshot,
  getDocsContentRoot,
  readChapterScrollSnapshot,
  resolveDocsScrollContainer,
  setContainerScrollTop,
  writeChapterScrollSnapshot,
  type ChapterScrollSnapshot,
} from '@/lib/docs/scroll-position';

interface ScrollRestorerProps {
  documentId: string;
  docPath: string;
  owner: string;
  repo: string;
}

const RESTORE_QUIET_SETTLE_MS = 350;
const RESTORE_HARD_CAP_MS = 1_800;
const LOCAL_STORAGE_DEBOUNCE_MS = 250;
const NAV_KEYS = new Set(['ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End', ' ']);

/**
 * Single owner of per-chapter viewport scroll restoration and persistence (keyed by doc.id).
 * Runs a strict `RESTORING -> IDLE` state machine:
 * - While `RESTORING`, pins the saved semantic anchor across Next.js route scroll resets and
 *   asynchronous Mermaid/image layout expansion via ResizeObserver, and suppresses scroll writes.
 * - Immediately yields to `IDLE` on the first genuine user input (wheel/touch/pointer/nav key).
 * - While `IDLE`, records clean snapshots on scroll (including scrollTop=0) and flushes the
 *   last captured snapshot on teardown without re-reading mutating DOM during route transitions.
 */
export function ScrollRestorer({ documentId, owner, repo }: ScrollRestorerProps) {
  const [restoredScore, setRestoredScore] = useState<number | null>(null);
  const [showToast, setShowToast] = useState(false);

  const phaseRef = useRef<'RESTORING' | 'IDLE'>('RESTORING');
  const lastCleanSnapshotRef = useRef<ChapterScrollSnapshot | null>(null);
  const localFlushDirtyRef = useRef(false);

  useEffect(() => {
    if (typeof window === 'undefined' || !documentId) return;

    if ('scrollRestoration' in window.history) {
      window.history.scrollRestoration = 'manual';
    }

    phaseRef.current = 'RESTORING';
    lastCleanSnapshotRef.current = null;
    localFlushDirtyRef.current = false;
    setShowToast(false);
    setRestoredScore(null);

    let rafSaveId: number | null = null;
    let rafRestoreId: number | null = null;
    let localFlushTimer: ReturnType<typeof setTimeout> | null = null;
    let settleTimer: ReturnType<typeof setTimeout> | null = null;
    let hardCapTimer: ReturnType<typeof setTimeout> | null = null;
    let resizeObserver: ResizeObserver | null = null;
    let lastAppliedTop: number | null = null;
    let hasShownRestoreToast = false;
    let disposed = false;

    const flushDirtyToLocalStorage = () => {
      if (localFlushTimer) {
        clearTimeout(localFlushTimer);
        localFlushTimer = null;
      }
      if (localFlushDirtyRef.current && lastCleanSnapshotRef.current) {
        writeChapterScrollSnapshot(owner, repo, lastCleanSnapshotRef.current, { persistLocal: true });
        localFlushDirtyRef.current = false;
      }
    };

    const exitRestoring = () => {
      if (phaseRef.current === 'IDLE') return;
      phaseRef.current = 'IDLE';
      if (settleTimer) {
        clearTimeout(settleTimer);
        settleTimer = null;
      }
      if (hardCapTimer) {
        clearTimeout(hardCapTimer);
        hardCapTimer = null;
      }
      if (rafRestoreId !== null) {
        cancelAnimationFrame(rafRestoreId);
        rafRestoreId = null;
      }
      if (resizeObserver) {
        resizeObserver.disconnect();
        resizeObserver = null;
      }
    };

    const scheduleSettle = () => {
      if (settleTimer) clearTimeout(settleTimer);
      settleTimer = setTimeout(() => {
        if (!disposed) exitRestoring();
      }, RESTORE_QUIET_SETTLE_MS);
    };

    const onUserIntent = () => {
      exitRestoring();
    };

    const onKeyDown = (e: KeyboardEvent) => {
      if (NAV_KEYS.has(e.key)) {
        exitRestoring();
      }
    };

    const rawHash = window.location.hash.slice(1);
    const savedSnapshot = rawHash ? null : readChapterScrollSnapshot(owner, repo, documentId);

    const alignHashTarget = () => {
      if (!rawHash || disposed || phaseRef.current !== 'RESTORING') return;
      let hashId = rawHash;
      try {
        hashId = decodeURIComponent(rawHash);
      } catch {
        // Keep raw hash if malformed percent encoding.
      }
      const target = document.getElementById(hashId);
      if (target) {
        target.scrollIntoView({ behavior: 'instant', block: 'start' });
        const container = resolveDocsScrollContainer();
        lastAppliedTop = container.scrollTop;
      }
    };

    const alignSavedSnapshot = () => {
      if (!savedSnapshot || disposed || phaseRef.current !== 'RESTORING') return;
      const applied = applyChapterScrollSnapshot(savedSnapshot);
      if (applied !== null) {
        lastAppliedTop = applied;
        if (!hasShownRestoreToast && savedSnapshot.scrollTop > 30 && applied > 30) {
          hasShownRestoreToast = true;
          const displayPercent = savedSnapshot.percent > 0 ? savedSnapshot.percent : 1;
          setRestoredScore(displayPercent);
          setShowToast(true);
        }
      }
    };

    if (rawHash) {
      alignHashTarget();
      rafRestoreId = requestAnimationFrame(() => {
        alignHashTarget();
        scheduleSettle();
      });
      hardCapTimer = setTimeout(exitRestoring, RESTORE_HARD_CAP_MS);
    } else if (savedSnapshot && savedSnapshot.scrollTop > 20) {
      alignSavedSnapshot();
      rafRestoreId = requestAnimationFrame(() => {
        alignSavedSnapshot();
        scheduleSettle();
      });
      hardCapTimer = setTimeout(exitRestoring, RESTORE_HARD_CAP_MS);
    } else {
      // Unvisited chapter or explicitly left at top: ensure clean top alignment once, then go IDLE.
      const container = resolveDocsScrollContainer();
      if (container.scrollTop > 2) {
        setContainerScrollTop(container.el, 0, 'instant');
      }
      rafRestoreId = requestAnimationFrame(() => {
        if (disposed || phaseRef.current !== 'RESTORING') return;
        const c = resolveDocsScrollContainer();
        if (c.scrollTop > 2) {
          setContainerScrollTop(c.el, 0, 'instant');
        }
        exitRestoring();
      });
    }

    const contentRoot = getDocsContentRoot();
    if (phaseRef.current === 'RESTORING' && (rawHash || (savedSnapshot && savedSnapshot.scrollTop > 20))) {
      if (typeof ResizeObserver !== 'undefined' && contentRoot) {
        resizeObserver = new ResizeObserver(() => {
          if (disposed || phaseRef.current !== 'RESTORING') return;
          if (rawHash) {
            alignHashTarget();
          } else {
            alignSavedSnapshot();
          }
          scheduleSettle();
        });
        resizeObserver.observe(contentRoot);
      }
    }

    const handleScroll = (event: Event) => {
      if (disposed) return;
      const container = resolveDocsScrollContainer();
      // Ignore scroll events originating from unrelated inner scrollboxes (sidebar, TOC, code blocks).
      const target = event.target;
      const isDocumentScroll =
        container.el === window
          ? target === document || target === document.documentElement || target === document.body || target === window
          : target === container.el;
      if (!isDocumentScroll) return;

      if (phaseRef.current === 'RESTORING') {
        // Re-pin if Next.js App Router asynchronously resets scroll to 0 during initial restoration.
        if (lastAppliedTop !== null && lastAppliedTop > 30 && Math.abs(container.scrollTop - lastAppliedTop) > 24) {
          if (rawHash) {
            alignHashTarget();
          } else {
            alignSavedSnapshot();
          }
          scheduleSettle();
        }
        return;
      }

      if (rafSaveId !== null) return;
      rafSaveId = requestAnimationFrame(() => {
        rafSaveId = null;
        if (disposed || phaseRef.current !== 'IDLE') return;
        const snap = captureChapterScrollSnapshot(documentId);
        if (!snap) return;
        lastCleanSnapshotRef.current = snap;
        // Persist synchronously to sessionStorage so immediate chapter clicks never lose the latest frame.
        writeChapterScrollSnapshot(owner, repo, snap, { persistLocal: false });
        localFlushDirtyRef.current = true;
        if (localFlushTimer) clearTimeout(localFlushTimer);
        localFlushTimer = setTimeout(flushDirtyToLocalStorage, LOCAL_STORAGE_DEBOUNCE_MS);
      });
    };

    const handleVisibilityChange = () => {
      if (document.visibilityState === 'hidden') {
        flushDirtyToLocalStorage();
      }
    };

    window.addEventListener('wheel', onUserIntent, { passive: true });
    window.addEventListener('touchstart', onUserIntent, { passive: true });
    window.addEventListener('pointerdown', onUserIntent, { passive: true });
    window.addEventListener('keydown', onKeyDown, { passive: true });
    window.addEventListener('scroll', handleScroll, { passive: true, capture: true });
    document.addEventListener('visibilitychange', handleVisibilityChange);
    window.addEventListener('pagehide', flushDirtyToLocalStorage);

    return () => {
      disposed = true;
      // Flush only the last clean IDLE snapshot without re-reading the mutating route-transition DOM.
      flushDirtyToLocalStorage();
      if (rafSaveId !== null) cancelAnimationFrame(rafSaveId);
      if (rafRestoreId !== null) cancelAnimationFrame(rafRestoreId);
      if (localFlushTimer) clearTimeout(localFlushTimer);
      if (settleTimer) clearTimeout(settleTimer);
      if (hardCapTimer) clearTimeout(hardCapTimer);
      if (resizeObserver) resizeObserver.disconnect();
      window.removeEventListener('wheel', onUserIntent);
      window.removeEventListener('touchstart', onUserIntent);
      window.removeEventListener('pointerdown', onUserIntent);
      window.removeEventListener('keydown', onKeyDown);
      window.removeEventListener('scroll', handleScroll, { capture: true });
      document.removeEventListener('visibilitychange', handleVisibilityChange);
      window.removeEventListener('pagehide', flushDirtyToLocalStorage);
    };
  }, [documentId, owner, repo]);

  useEffect(() => {
    if (!showToast) return;
    const timer = setTimeout(() => {
      setShowToast(false);
    }, 4000);
    return () => clearTimeout(timer);
  }, [showToast]);

  if (!showToast || restoredScore === null) {
    return null;
  }

  const handleScrollToTop = () => {
    phaseRef.current = 'IDLE';
    const { el } = resolveDocsScrollContainer();
    setContainerScrollTop(el, 0, 'smooth');
    const topSnap: ChapterScrollSnapshot = {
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
    lastCleanSnapshotRef.current = topSnap;
    localFlushDirtyRef.current = false;
    writeChapterScrollSnapshot(owner, repo, topSnap, { persistLocal: true });
    setShowToast(false);
  };

  return (
    <div
      role="status"
      aria-live="polite"
      className="fixed bottom-6 right-6 z-50 flex items-center gap-3 px-4 py-2.5 rounded-xl border border-theme-border bg-theme-surface/95 text-theme-foreground backdrop-blur-md shadow-lg text-xs font-mono select-none transition-all duration-300 animate-in fade-in slide-in-from-bottom-3"
    >
      <div className="flex items-center gap-2">
        <Bookmark className="w-3.5 h-3.5 text-theme-primary shrink-0" />
        <span>{m.telemetry_scroll_restored({ score: restoredScore })}</span>
      </div>
      <button
        onClick={handleScrollToTop}
        className="ml-1 px-2.5 py-1 rounded-lg bg-theme-bg hover:bg-theme-border/40 text-theme-foreground hover:text-theme-primary font-serif font-bold text-xs transition-colors cursor-pointer border border-theme-border flex items-center gap-1 shrink-0"
      >
        <ArrowUp className="w-3 h-3" />
        <span>{m.common_back_to_top()}</span>
      </button>
      <button
        onClick={() => setShowToast(false)}
        className="text-theme-muted hover:text-theme-foreground transition-colors ml-1 p-0.5"
        title={m.common_close()}
      >
        ✕
      </button>
    </div>
  );
}
