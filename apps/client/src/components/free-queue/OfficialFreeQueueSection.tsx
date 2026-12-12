'use client';

import React, { useCallback, useEffect, useRef, useState } from 'react';
import Link from 'next/link';
import { useSearchParams } from 'next/navigation';
import {
  ArrowUpRight,
  BookOpen,
  Check,
  Clock,
  FolderTree,
  Loader2,
  Plus,
  RefreshCw,
  Share2,
  Star,
  ThumbsUp,
  Trash2,
} from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import { Tooltip, TooltipPopup, TooltipProvider, TooltipTrigger } from '@/components/ui/tooltip';
import { toastManager } from '@/components/ui/toast';
import { GithubIcon } from '@/components/repo/RepoGithubOriginPopover';
import { api } from '@/lib/api/client';
import { CUSTOM_EVENTS, SUPPORTED_LANGUAGES } from '@/lib/constants';
import { formatCompactNumber, formatEditionRelativeTime } from '@/lib/format';
import { useLocale } from '@/lib/i18n/LocaleContext';
import { requireAuth } from '@/lib/permissions/permission-gateway';
import { useModalStore } from '@/lib/stores/modal-store';
import { cn } from '@/lib/utils';
import {
  OFFICIAL_QUEUE_STATUS,
  type FreeQueueBoardDTO,
  type FreeQueueDirectionKey,
  type FreeQueueItemDTO,
  type ToggleFreeQueueVoteResponseDTO,
  type WithdrawFreeQueueResponseDTO,
} from '@/lib/schemas/free-queue';
import * as m from '@/paraglide/messages';

type QueueSubTab = 'waiting' | 'processing' | 'completed';

interface OfficialFreeQueueSectionProps {
  initialBoard?: FreeQueueBoardDTO | null;
  onWaitingCountChange?: (count: number) => void;
  onStartByokImport?: (repoUrl: string) => void;
}

const HAN_CHAR_RE = /\p{Script=Han}/u;
const INITIAL_BOARD_FRESH_MS = 5_000;
// Track per-snapshot arrival time across tab unmount/remount so returning after >5s
// or after a mutation triggers a silent refresh instead of reusing stale SSR state.
const initialBoardFirstSeenAt = new WeakMap<FreeQueueBoardDTO, number>();

export function recordInitialFreeQueueBoardSeen(board: FreeQueueBoardDTO | null | undefined): void {
  if (board && !initialBoardFirstSeenAt.has(board)) {
    initialBoardFirstSeenAt.set(board, Date.now());
  }
}

export function invalidateInitialFreeQueueBoard(board: FreeQueueBoardDTO | null | undefined): void {
  if (board) {
    initialBoardFirstSeenAt.set(board, 0);
  }
}

function resolveInitialSubTab(
  board: FreeQueueBoardDTO | null | undefined,
  highlightQueueId: string | null
): QueueSubTab {
  if (!board) return 'waiting';
  if (highlightQueueId) {
    if (board.processing.some((i) => i.id === highlightQueueId)) return 'processing';
    if (board.completed.some((i) => i.id === highlightQueueId)) return 'completed';
    if (board.waiting.some((i) => i.id === highlightQueueId)) return 'waiting';
  }
  if (!highlightQueueId && board.waitingCount === 0 && board.processingCount > 0) {
    return 'processing';
  }
  return 'waiting';
}

function deriveInitialNowMs(board: FreeQueueBoardDTO | null | undefined): number | null {
  if (!board?.schedule?.nextRunAt) return null;
  const targetMs = new Date(board.schedule.nextRunAt).getTime();
  if (Number.isNaN(targetMs)) return null;
  return targetMs - board.schedule.remainingMs;
}

function formatCountdown(targetIso: string | null, nowMs: number | null): string {
  if (!targetIso || nowMs === null) return '--:--:--';
  const targetMs = new Date(targetIso).getTime();
  if (Number.isNaN(targetMs)) return '--:--:--';
  const diffSec = Math.max(0, Math.floor((targetMs - nowMs) / 1000));
  const h = Math.floor(diffSec / 3600);
  const min = Math.floor((diffSec % 3600) / 60);
  const sec = diffSec % 60;
  return `${String(h).padStart(2, '0')}:${String(min).padStart(2, '0')}:${String(sec).padStart(2, '0')}`;
}

function formatDirectionLabel(key: FreeQueueDirectionKey): string {
  switch (key) {
    case 'overview':
      return m.free_queue_dir_overview();
    case 'deep':
      return m.free_queue_dir_deep();
    case 'cheatsheet':
      return m.free_queue_dir_cheatsheet();
    case 'custom':
      return m.free_queue_dir_custom();
    case 'standard':
    default:
      return m.free_queue_dir_standard();
  }
}

function formatLanguageLabel(code: string, isEn: boolean): string {
  const matched = SUPPORTED_LANGUAGES.find((l) => l.code === code);
  if (!matched) return code;
  return isEn ? matched.name || matched.nativeName || code : matched.nativeName || matched.name || code;
}

function formatProcessingStatus(status: string): string {
  switch (status) {
    case OFFICIAL_QUEUE_STATUS.OUTLINE_RUNNING:
      return m.free_queue_status_outline();
    case OFFICIAL_QUEUE_STATUS.INGEST_RUNNING:
      return m.free_queue_status_ingest();
    case OFFICIAL_QUEUE_STATUS.PARTIAL_HOLD:
      return m.free_queue_status_hold();
    case OFFICIAL_QUEUE_STATUS.TRANSCRIBING:
    default:
      return m.free_queue_status_transcribing();
  }
}

export function OfficialFreeQueueSection({
  initialBoard,
  onWaitingCountChange,
  onStartByokImport,
}: OfficialFreeQueueSectionProps) {
  void onStartByokImport;
  const { locale } = useLocale();
  const isEn = locale.toLowerCase().startsWith('en');
  const activeLocale: 'en' | 'zh-CN' = isEn ? 'en' : 'zh-CN';
  const searchParams = useSearchParams();
  const highlightQueueId = searchParams.get('queueId');

  const [board, setBoard] = useState<FreeQueueBoardDTO | null>(() => initialBoard ?? null);
  const [loading, setLoading] = useState<boolean>(() => !initialBoard);
  const [error, setError] = useState<string | null>(null);
  const [subTab, setSubTab] = useState<QueueSubTab>(() =>
    resolveInitialSubTab(initialBoard, highlightQueueId)
  );
  // Derive initial clock from SSR snapshot so SSR HTML and initial client hydration match.
  const [nowMs, setNowMs] = useState<number | null>(() => deriveInitialNowMs(initialBoard));
  const [votingIds, setVotingIds] = useState<Set<string>>(() => new Set());
  const [withdrawingIds, setWithdrawingIds] = useState<Set<string>>(() => new Set());
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [copyAnnouncement, setCopyAnnouncement] = useState('');

  const highlightedCardRef = useRef<HTMLElement | null>(null);
  const hasScrolledHighlightRef = useRef<string | null>(null);
  const hasAutoSelectedTabRef = useRef(Boolean(initialBoard));
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const lastAnnouncementRef = useRef('');
  const initialBoardAtRef = useRef<number>(0);
  const initialBoardRef = useRef<FreeQueueBoardDTO | null | undefined>(initialBoard);
  const prevInitialBoardRef = useRef<FreeQueueBoardDTO | null | undefined>(initialBoard);
  initialBoardRef.current = initialBoard;

  useEffect(() => {
    return () => {
      if (copyTimerRef.current) clearTimeout(copyTimerRef.current);
    };
  }, []);

  const loadBoard = useCallback(async (silent = false) => {
    if (!silent) setLoading(true);
    setError(null);
    try {
      const data = await api.get<FreeQueueBoardDTO>('/api/free-queue');
      setBoard(data);
      onWaitingCountChange?.(data.waitingCount);
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : m.free_queue_load_failed();
      setError(msg);
      console.warn('[OfficialFreeQueueSection] loadBoard failed:', err);
    } finally {
      setLoading(false);
    }
  }, [onWaitingCountChange]);

  useEffect(() => {
    const seed = initialBoardRef.current;
    if (!seed) {
      void loadBoard();
      return;
    }
    const now = Date.now();
    let seenAt = initialBoardFirstSeenAt.get(seed);
    if (seenAt === undefined) {
      seenAt = now;
      initialBoardFirstSeenAt.set(seed, seenAt);
    }
    initialBoardAtRef.current = seenAt;
    onWaitingCountChange?.(seed.waitingCount);
    if (now - initialBoardAtRef.current >= INITIAL_BOARD_FRESH_MS) {
      void loadBoard(true);
    }
  }, [loadBoard, onWaitingCountChange]);

  useEffect(() => {
    if (!initialBoard || initialBoard === prevInitialBoardRef.current) return;
    prevInitialBoardRef.current = initialBoard;
    const now = Date.now();
    initialBoardFirstSeenAt.set(initialBoard, now);
    initialBoardAtRef.current = now;
    setBoard(initialBoard);
    setLoading(false);
    onWaitingCountChange?.(initialBoard.waitingCount);
  }, [initialBoard, onWaitingCountChange]);

  useEffect(() => {
    const onUpdated = () => {
      invalidateInitialFreeQueueBoard(initialBoardRef.current);
      void loadBoard(true);
    };
    window.addEventListener(CUSTOM_EVENTS.FREE_QUEUE_UPDATED, onUpdated);
    return () => window.removeEventListener(CUSTOM_EVENTS.FREE_QUEUE_UPDATED, onUpdated);
  }, [loadBoard]);

  useEffect(() => {
    setNowMs(Date.now());
    const timer = setInterval(() => {
      setNowMs(Date.now());
    }, 1000);
    return () => clearInterval(timer);
  }, []);

  const hasProcessing = (board?.processingCount ?? 0) > 0;
  useEffect(() => {
    if (!hasProcessing) return;
    const poll = setInterval(() => {
      if (document.visibilityState === 'visible') {
        void loadBoard(true);
      }
    }, 20_000);
    return () => clearInterval(poll);
  }, [hasProcessing, loadBoard]);

  useEffect(() => {
    if (!highlightQueueId || !board) return;
    if (board.processing.some((i) => i.id === highlightQueueId)) {
      setSubTab('processing');
    } else if (board.completed.some((i) => i.id === highlightQueueId)) {
      setSubTab('completed');
    } else if (board.waiting.some((i) => i.id === highlightQueueId)) {
      setSubTab('waiting');
    }
  }, [highlightQueueId, board]);

  useEffect(() => {
    if (!board || hasAutoSelectedTabRef.current) return;
    hasAutoSelectedTabRef.current = true;
    if (!highlightQueueId && board.waitingCount === 0 && board.processingCount > 0) {
      setSubTab('processing');
    }
  }, [board, highlightQueueId]);

  useEffect(() => {
    if (
      highlightQueueId &&
      highlightedCardRef.current &&
      hasScrolledHighlightRef.current !== highlightQueueId
    ) {
      hasScrolledHighlightRef.current = highlightQueueId;
      highlightedCardRef.current.scrollIntoView({ behavior: 'smooth', block: 'center' });
    }
  }, [highlightQueueId, board, subTab]);

  const handleOpenJoinModal = () => {
    requireAuth(() => {
      useModalStore.getState().openFreeQueueJoinModal({
        onSubmitted: () => {
          invalidateInitialFreeQueueBoard(initialBoardRef.current);
          void loadBoard(true);
        },
      });
    }, m.free_queue_join_btn());
  };

  const handleToggleVote = (item: FreeQueueItemDTO) => {
    if (votingIds.has(item.id)) return;
    requireAuth(async () => {
      setVotingIds((prev) => new Set(prev).add(item.id));
      const optimisticHasVoted = !item.hasVoted;
      const optimisticCount = Math.max(0, item.voteCount + (optimisticHasVoted ? 1 : -1));

      setBoard((prev) => {
        if (!prev) return prev;
        const nextWaiting = prev.waiting
          .map((w) =>
            w.id === item.id
              ? { ...w, hasVoted: optimisticHasVoted, voteCount: optimisticCount }
              : w
          )
          .sort((a, b) => b.voteCount - a.voteCount || a.createdAt.localeCompare(b.createdAt))
          .map((w, idx) => ({ ...w, rank: idx + 1, isTopCandidate: idx + 1 <= 3 }));
        return { ...prev, waiting: nextWaiting };
      });

      try {
        const res = await api.post<ToggleFreeQueueVoteResponseDTO>(
          `/api/free-queue/${encodeURIComponent(item.id)}/vote`,
          {},
          { onUnauthorized: 'throw' }
        );
        invalidateInitialFreeQueueBoard(initialBoardRef.current);
        setBoard((prev) => {
          if (!prev) return prev;
          const nextWaiting = prev.waiting
            .map((w) =>
              w.id === item.id
                ? { ...w, hasVoted: res.hasVoted, voteCount: res.voteCount }
                : w
            )
            .sort((a, b) => b.voteCount - a.voteCount || a.createdAt.localeCompare(b.createdAt))
            .map((w, idx) => ({ ...w, rank: idx + 1, isTopCandidate: idx + 1 <= 3 }));
          return { ...prev, waiting: nextWaiting };
        });
      } catch (err: unknown) {
        void loadBoard(true);
        toastManager.add({
          type: 'error',
          title: m.toast_action_failed(),
          description: err instanceof Error ? err.message : m.common_retry_later(),
        });
      } finally {
        setVotingIds((prev) => {
          const next = new Set(prev);
          next.delete(item.id);
          return next;
        });
      }
    }, m.free_queue_vote_btn());
  };

  const handleWithdraw = (item: FreeQueueItemDTO) => {
    if (withdrawingIds.has(item.id)) return;
    requireAuth(async () => {
      setWithdrawingIds((prev) => new Set(prev).add(item.id));
      try {
        const res = await api.post<WithdrawFreeQueueResponseDTO>(
          `/api/free-queue/${encodeURIComponent(item.id)}/withdraw`,
          {},
          { onUnauthorized: 'throw' }
        );
        invalidateInitialFreeQueueBoard(initialBoardRef.current);
        toastManager.add({
          type: 'success',
          title: m.free_queue_withdraw_success(),
        });
        setBoard((prev) => {
          if (!prev) return prev;
          const remaining = prev.waiting
            .filter((w) => w.id !== item.id)
            .map((w, idx) => ({ ...w, rank: idx + 1, isTopCandidate: idx + 1 <= 3 }));
          onWaitingCountChange?.(remaining.length);
          return {
            ...prev,
            waiting: remaining,
            waitingCount: remaining.length,
            quota: res.quota,
          };
        });
      } catch (err: unknown) {
        toastManager.add({
          type: 'error',
          title: m.toast_action_failed(),
          description: err instanceof Error ? err.message : m.common_retry_later(),
        });
      } finally {
        setWithdrawingIds((prev) => {
          const next = new Set(prev);
          next.delete(item.id);
          return next;
        });
      }
    }, m.free_queue_withdraw_btn());
  };

  const handleCopyShareLink = async (item: FreeQueueItemDTO) => {
    const shareUrl = `${window.location.origin}/?tab=free-queue&queueId=${encodeURIComponent(item.id)}`;
    if (copyTimerRef.current) {
      clearTimeout(copyTimerRef.current);
      copyTimerRef.current = null;
    }
    try {
      await navigator.clipboard.writeText(shareUrl);
      setCopiedId(item.id);
      let msg: string = m.free_queue_copied_short();
      if (msg === lastAnnouncementRef.current) msg += '\u00A0';
      lastAnnouncementRef.current = msg;
      setCopyAnnouncement(msg);
      toastManager.add({
        type: 'success',
        title: m.free_queue_share_copied(),
      });
      copyTimerRef.current = setTimeout(() => {
        setCopiedId((cur) => (cur === item.id ? null : cur));
        setCopyAnnouncement('');
      }, 2000);
    } catch (err) {
      console.warn('[OfficialFreeQueueSection] clipboard copy failed:', err);
      toastManager.add({
        type: 'info',
        title: m.free_queue_share_btn(),
        description: shareUrl,
      });
    }
  };

  const activeList =
    subTab === 'waiting'
      ? board?.waiting ?? []
      : subTab === 'processing'
      ? board?.processing ?? []
      : board?.completed ?? [];

  const countdown = formatCountdown(board?.schedule?.nextRunAt ?? null, nowMs);
  const quota = board?.quota;
  const remainingToday = quota ? Math.max(0, quota.limitPerDay - quota.usedToday) : 1;
  const showEmptySubmitCta = Boolean(board && subTab === 'waiting' && activeList.length === 0);

  return (
    <TooltipProvider>
      <div className="space-y-4 min-h-[640px]">
        <span role="status" className="sr-only">
          {copyAnnouncement}
        </span>

        <div className="flex flex-wrap items-center justify-between gap-2.5">
          <div className="inline-flex items-center gap-0.5 p-0.5 rounded-lg bg-theme-surface/70 border border-theme-border/70 text-xs">
            {(
              [
                { id: 'waiting', label: m.free_queue_subtab_waiting(), count: board?.waitingCount ?? 0 },
                { id: 'processing', label: m.free_queue_subtab_processing(), count: board?.processingCount ?? 0 },
                { id: 'completed', label: m.free_queue_subtab_completed(), count: board?.completedCount ?? 0 },
              ] as Array<{ id: QueueSubTab; label: string; count: number }>
            ).map((tab) => {
              const active = subTab === tab.id;
              return (
                <button
                  key={tab.id}
                  type="button"
                  onClick={() => setSubTab(tab.id)}
                  className={cn(
                    'px-3 py-1 rounded-md font-sans transition-colors cursor-pointer inline-flex items-center gap-1.5 focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-theme-primary',
                    active
                      ? 'bg-theme-bg text-theme-foreground font-medium shadow-2xs border border-theme-border/70'
                      : 'text-theme-muted hover:text-theme-foreground border border-transparent'
                  )}
                >
                  <span>{tab.label}</span>
                  <span className="font-mono text-micro tabular-nums opacity-75">({tab.count})</span>
                </button>
              );
            })}
          </div>

          <div className="flex flex-wrap items-center gap-2 shrink-0">
            <span className="inline-flex items-center gap-1 min-h-7 px-2 py-0.5 rounded-md bg-theme-surface/50 border border-theme-border/70 text-micro font-mono tabular-nums text-theme-muted">
              <Clock className="w-3 h-3 text-theme-muted/80" aria-hidden="true" />
              <span>{m.free_queue_next_batch({ countdown })}</span>
            </span>
            {quota && (
              <span className="inline-flex items-center min-h-7 px-2 py-0.5 rounded-md bg-theme-surface/50 border border-theme-border/70 text-micro font-mono tabular-nums text-theme-muted">
                {quota.canSubmitToday
                  ? m.free_queue_quota_available({ remaining: remainingToday, limit: quota.limitPerDay })
                  : m.free_queue_quota_used({ used: quota.usedToday, limit: quota.limitPerDay })}
              </span>
            )}
            <button
              type="button"
              onClick={() => void loadBoard(false)}
              disabled={loading}
              aria-label={m.common_retry()}
              className="inline-flex items-center justify-center min-h-7 min-w-7 px-2 rounded-lg border border-theme-border/80 bg-theme-bg hover:bg-theme-surface text-xs text-theme-muted hover:text-theme-foreground transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-theme-primary"
            >
              <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} aria-hidden="true" />
            </button>
            {!showEmptySubmitCta && (
              <button
                type="button"
                onClick={handleOpenJoinModal}
                className="inline-flex items-center gap-1.5 min-h-7 px-3 py-1 rounded-lg bg-theme-primary text-theme-primary-fg hover:opacity-90 text-xs font-semibold transition-opacity cursor-pointer active:scale-[0.98] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-theme-primary"
              >
                <Plus className="w-3.5 h-3.5" aria-hidden="true" />
                <span>{m.free_queue_add_mine()}</span>
              </button>
            )}
          </div>
        </div>

        {loading && !board ? (
          <div className="flex items-center justify-center py-20 text-xs text-theme-muted gap-2">
            <Loader2 className="w-4 h-4 animate-spin text-theme-foreground/60" aria-hidden="true" />
            <span>{m.common_loading()}</span>
          </div>
        ) : error && !board ? (
          <div className="rounded-xl border border-rose-500/30 bg-rose-500/5 p-6 text-center space-y-2">
            <p className="text-xs text-rose-600 dark:text-rose-400">{error}</p>
            <button
              type="button"
              onClick={() => void loadBoard(false)}
              className="px-3 py-1.5 rounded-lg border border-theme-border bg-theme-bg text-xs text-theme-foreground cursor-pointer"
            >
              {m.common_retry()}
            </button>
          </div>
        ) : activeList.length === 0 ? (
          <div className="rounded-xl border border-dashed border-theme-border/70 bg-theme-bg p-10 text-center space-y-3">
            <p className="text-xs text-theme-muted font-sans">
              {subTab === 'waiting'
                ? m.free_queue_empty_waiting()
                : subTab === 'processing'
                ? m.free_queue_empty_processing()
                : m.free_queue_empty_completed()}
            </p>
            {subTab === 'waiting' && (
              <button
                type="button"
                onClick={handleOpenJoinModal}
                className="inline-flex items-center gap-1.5 px-3.5 py-1.5 rounded-lg bg-theme-primary text-theme-primary-fg text-xs font-semibold cursor-pointer hover:opacity-90"
              >
                <Plus className="w-3.5 h-3.5" aria-hidden="true" />
                <span>{m.free_queue_add_mine()}</span>
              </button>
            )}
          </div>
        ) : (
          <div className="grid grid-cols-1 md:grid-cols-2 gap-4 content-start">
            {activeList.map((item) => {
              const isHighlighted = highlightQueueId === item.id;
              const isVoting = votingIds.has(item.id);
              const isWithdrawing = withdrawingIds.has(item.id);
              const isCopied = copiedId === item.id;
              const repoGithubUrl = `https://github.com/${item.owner}/${item.repo}`;
              const progressPct =
                item.totalChapters > 0
                  ? Math.min(100, Math.round((item.processedChapters / item.totalChapters) * 100))
                  : 0;
              const displayDesc = isEn
                ? item.descriptionEn || item.description || item.descriptionZh
                : item.descriptionZh || item.description || item.descriptionEn;
              const descLang =
                displayDesc && !isEn && !HAN_CHAR_RE.test(displayDesc)
                  ? 'en'
                  : displayDesc && isEn && HAN_CHAR_RE.test(displayDesc)
                  ? 'zh-CN'
                  : undefined;
              const requesterName = item.requester.name || m.free_queue_anonymous_user();
              const requesterInitial = requesterName.trim().slice(0, 1).toUpperCase();
              const relativeCreated = formatEditionRelativeTime(item.createdAt, activeLocale);

              return (
                <article
                  key={item.id}
                  ref={isHighlighted ? highlightedCardRef : undefined}
                  className={cn(
                    'group relative rounded-xl border p-4 sm:p-5 bg-theme-surface/35 hover:bg-theme-surface/65 hover:border-theme-foreground/25 flex flex-col justify-between gap-3 transition-colors min-h-[144px]',
                    isHighlighted
                      ? 'border-theme-foreground/40 ring-1 ring-theme-foreground/15 bg-theme-surface/65'
                      : 'border-theme-border/80'
                  )}
                >
                  <header className="space-y-2 min-w-0">
                    <div className="flex items-center justify-between gap-3">
                      <div className="flex items-center gap-2 min-w-0 flex-1">
                        {item.rank !== null && (
                          item.isTopCandidate ? (
                            <Tooltip>
                              <TooltipTrigger
                                type="button"
                                className="inline-flex items-center justify-center px-1.5 py-0.5 rounded-md bg-amber-500/10 text-amber-600 dark:text-amber-400 border border-amber-500/25 text-micro font-mono font-semibold tabular-nums shrink-0 cursor-default outline-none"
                              >
                                #{item.rank}
                              </TooltipTrigger>
                              <TooltipPopup
                                side="top"
                                className="bg-theme-surface text-theme-foreground border border-theme-border font-sans text-xs px-2.5 py-1 rounded-lg shadow-sm z-50"
                              >
                                {m.free_queue_top3_tooltip()}
                              </TooltipPopup>
                            </Tooltip>
                          ) : (
                            <span className="inline-flex items-center justify-center px-1.5 py-0.5 rounded-md bg-theme-surface text-theme-muted border border-theme-border/70 text-micro font-mono tabular-nums shrink-0">
                              #{item.rank}
                            </span>
                          )
                        )}
                        <GithubIcon className="w-4 h-4 text-theme-foreground/80 shrink-0" />
                        <a
                          href={repoGithubUrl}
                          target="_blank"
                          rel="noopener noreferrer"
                          className="text-sm font-sans text-theme-foreground hover:opacity-80 truncate inline-flex items-center gap-1 transition-opacity rounded-sm focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-theme-primary"
                        >
                          <span className="truncate">
                            {item.owner}/<strong className="font-semibold">{item.repo}</strong>
                          </span>
                          <ArrowUpRight
                            className="w-3.5 h-3.5 text-theme-muted opacity-0 group-hover:opacity-75 transition-opacity shrink-0"
                            aria-hidden="true"
                          />
                        </a>
                      </div>

                      {subTab === 'waiting' ? (
                        <Tooltip>
                          <TooltipTrigger
                            type="button"
                            disabled={isVoting}
                            aria-pressed={item.hasVoted}
                            aria-label={`${item.hasVoted ? m.free_queue_voted_btn() : m.free_queue_vote_btn()} ${item.owner}/${item.repo} (${item.voteCount})`}
                            onClick={() => handleToggleVote(item)}
                            className={cn(
                              'inline-flex items-center gap-1.5 min-h-7 px-2.5 py-1 rounded-full border text-xs transition-all cursor-pointer select-none shrink-0 active:scale-[0.97] focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-theme-primary disabled:opacity-60',
                              item.hasVoted
                                ? 'bg-emerald-500/10 border-emerald-500/30 text-emerald-600 dark:text-emerald-400 hover:bg-emerald-500/15'
                                : 'bg-theme-bg/80 border-theme-border/80 text-theme-muted hover:text-theme-foreground hover:border-theme-foreground/30 hover:bg-theme-surface'
                            )}
                          >
                            <ThumbsUp
                              className={cn('w-3.5 h-3.5 transition-transform', item.hasVoted && 'fill-current')}
                              aria-hidden="true"
                            />
                            <span className="font-mono font-semibold tabular-nums">{item.voteCount}</span>
                          </TooltipTrigger>
                          <TooltipPopup
                            side="top"
                            className="bg-theme-surface text-theme-foreground border border-theme-border font-sans text-xs px-2.5 py-1 rounded-lg shadow-sm z-50"
                          >
                            {item.hasVoted ? m.free_queue_voted_tooltip() : m.free_queue_vote_tooltip()}
                          </TooltipPopup>
                        </Tooltip>
                      ) : item.voteCount > 0 ? (
                        <span className="inline-flex items-center gap-1 text-micro font-mono tabular-nums text-theme-muted shrink-0">
                          <ThumbsUp className="w-3 h-3" aria-hidden="true" />
                          <span>{item.voteCount}</span>
                        </span>
                      ) : null}
                    </div>

                    <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-micro font-mono text-theme-muted/80">
                      <span className="font-sans text-theme-foreground/85 font-medium">
                        {formatDirectionLabel(item.directionKey)}
                      </span>
                      <span aria-hidden="true">·</span>
                      <span className="font-sans">{formatLanguageLabel(item.targetLanguage, isEn)}</span>
                      {item.starCount > 0 && (
                        <>
                          <span aria-hidden="true">·</span>
                          <span className="inline-flex items-center gap-0.5">
                            <Star className="w-3 h-3 text-amber-500/90" aria-hidden="true" />
                            <span>{formatCompactNumber(item.starCount)}</span>
                          </span>
                        </>
                      )}
                      {item.prefixFilter && (
                        <>
                          <span aria-hidden="true">·</span>
                          <span className="inline-flex items-center gap-0.5 truncate max-w-[180px]">
                            <FolderTree className="w-3 h-3 shrink-0" aria-hidden="true" />
                            <span className="truncate">{item.prefixFilter}</span>
                          </span>
                        </>
                      )}
                      {item.isTopCandidate && subTab === 'waiting' && (
                        <>
                          <span aria-hidden="true">·</span>
                          <span className="font-sans text-amber-600 dark:text-amber-400 font-medium">
                            {m.free_queue_top3_badge()}
                          </span>
                        </>
                      )}
                    </div>
                  </header>

                  {item.customPrompt ? (
                    <p className="border-l-2 border-theme-border pl-2.5 text-xs text-theme-foreground/85 line-clamp-2 leading-relaxed font-sans min-h-[2.25rem]">
                      {item.customPrompt}
                    </p>
                  ) : displayDesc ? (
                    <p
                      lang={descLang}
                      className="text-xs text-theme-muted line-clamp-2 leading-relaxed font-sans min-h-[2.25rem]"
                    >
                      {displayDesc}
                    </p>
                  ) : (
                    <p className="text-xs text-theme-muted/60 leading-relaxed font-sans min-h-[2.25rem]">
                      {m.free_queue_no_description()}
                    </p>
                  )}

                  {subTab === 'processing' && (
                    <div className="space-y-1.5 rounded-lg bg-theme-bg/70 border border-theme-border/60 p-2.5">
                      <div className="flex items-center justify-between gap-2 text-xs">
                        <Badge
                          variant={item.status === OFFICIAL_QUEUE_STATUS.PARTIAL_HOLD ? 'warning' : 'info'}
                          size="sm"
                        >
                          {formatProcessingStatus(item.status)}
                        </Badge>
                        {item.totalChapters > 0 && (
                          <span className="font-mono text-caption text-theme-muted tabular-nums">
                            {m.free_queue_chapters_progress({
                              done: item.processedChapters,
                              total: item.totalChapters,
                            })}
                          </span>
                        )}
                      </div>
                      {item.progressStep && (
                        <p className="text-caption text-theme-muted truncate">{item.progressStep}</p>
                      )}
                      {item.totalChapters > 0 && (
                        <div className="h-1.5 w-full rounded-full bg-theme-surface overflow-hidden">
                          <div
                            className="h-full bg-theme-primary transition-all duration-300"
                            style={{ width: `${progressPct}%` }}
                          />
                        </div>
                      )}
                    </div>
                  )}

                  <footer className="flex items-center justify-between gap-2 pt-2.5 border-t border-theme-border/50 text-micro text-theme-muted">
                    <div className="flex items-center gap-1.5 min-w-0 font-sans">
                      {item.isOfficial ? (
                        <span className="truncate font-medium text-theme-foreground/85">
                          {m.free_queue_official_requester()}
                        </span>
                      ) : (
                        <>
                          {item.requester.image ? (
                            <img
                              src={item.requester.image}
                              alt=""
                              className="w-4 h-4 rounded-full object-cover shrink-0 border border-theme-border/60"
                            />
                          ) : (
                            <span
                              aria-hidden="true"
                              className="w-4 h-4 rounded-full bg-theme-surface border border-theme-border/70 text-micro font-mono inline-flex items-center justify-center shrink-0 text-theme-muted"
                            >
                              {requesterInitial}
                            </span>
                          )}
                          <span className="truncate text-theme-foreground/80">{requesterName}</span>
                        </>
                      )}
                      {relativeCreated && (
                        <>
                          <span aria-hidden="true">·</span>
                          <span suppressHydrationWarning className="font-mono text-theme-muted/80 shrink-0">
                            {relativeCreated}
                          </span>
                        </>
                      )}
                    </div>

                    <div className="flex items-center gap-1 shrink-0 font-sans">
                      {subTab === 'waiting' && (
                        <>
                          <button
                            type="button"
                            onClick={() => void handleCopyShareLink(item)}
                            aria-label={`${isCopied ? m.free_queue_copied_short() : m.free_queue_share_btn()} ${item.owner}/${item.repo}`}
                            className={cn(
                              'inline-flex items-center gap-1 min-h-6 px-2 py-0.5 rounded-md transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-theme-primary',
                              isCopied
                                ? 'text-emerald-600 dark:text-emerald-400 bg-emerald-500/10'
                                : 'text-theme-muted hover:text-theme-foreground hover:bg-theme-surface'
                            )}
                          >
                            {isCopied ? (
                              <Check className="w-3 h-3" aria-hidden="true" />
                            ) : (
                              <Share2 className="w-3 h-3" aria-hidden="true" />
                            )}
                            <span>{isCopied ? m.free_queue_copied_short() : m.free_queue_share_btn()}</span>
                          </button>
                          {item.canWithdraw && (
                            <button
                              type="button"
                              disabled={isWithdrawing}
                              onClick={() => handleWithdraw(item)}
                              aria-label={`${m.free_queue_withdraw_btn()} ${item.owner}/${item.repo}`}
                              className="inline-flex items-center gap-1 min-h-6 px-2 py-0.5 rounded-md text-theme-muted hover:text-rose-600 dark:hover:text-rose-400 hover:bg-rose-500/10 transition-colors cursor-pointer disabled:opacity-50 focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-theme-primary"
                            >
                              {isWithdrawing ? (
                                <Loader2 className="w-3 h-3 animate-spin" aria-hidden="true" />
                              ) : (
                                <Trash2 className="w-3 h-3" aria-hidden="true" />
                              )}
                              <span>{m.free_queue_withdraw_btn()}</span>
                            </button>
                          )}
                        </>
                      )}

                      {subTab === 'completed' && item.docUrl && (
                        <Link
                          href={item.docUrl}
                          className="inline-flex items-center gap-1 min-h-6 px-2.5 py-0.5 rounded-md border border-theme-border/80 bg-theme-bg/70 text-theme-foreground/80 text-xs font-medium hover:bg-theme-surface hover:text-theme-foreground hover:border-theme-foreground/30 transition-colors focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-theme-primary"
                        >
                          <BookOpen className="w-3 h-3" aria-hidden="true" />
                          <span>{m.free_queue_read_now()}</span>
                        </Link>
                      )}
                    </div>
                  </footer>
                </article>
              );
            })}
          </div>
        )}
      </div>
    </TooltipProvider>
  );
}
