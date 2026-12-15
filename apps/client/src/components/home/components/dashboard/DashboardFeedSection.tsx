'use client';

import React, { useEffect, useRef, useState } from 'react';
import { motion, AnimatePresence } from 'framer-motion';
import { useRouter } from 'next/navigation';
import { Flame, Globe, Search, Star, X } from 'lucide-react';
import { cn } from '@/lib/utils';
import { api } from '@/lib/api/client';
import { CUSTOM_EVENTS } from '@/lib/constants';
import { ignoreBestEffort } from '@/lib/best-effort';
import { DisplayRepo, EditionChip } from '@/lib/home-data';
import type { EditionSaveTarget } from '@/lib/home/shelf-projection';
import type { FreeQueueBoardDTO } from '@/lib/schemas/free-queue';
import { DashboardCategoryChips } from './DashboardCategoryChips';
import { DashboardFeedCard } from './DashboardFeedCard';
import { DashboardFeedPagination } from './DashboardFeedPagination';
import { TutorialDetailDialog } from './TutorialDetailDialog';
import {
  invalidateInitialFreeQueueBoard,
  OfficialFreeQueueSection,
  recordInitialFreeQueueBoardSeen,
} from '@/components/free-queue/OfficialFreeQueueSection';
import { requireApiKey } from '@/lib/api-key-guard';
import { GithubIcon } from '@/components/repo/RepoGithubOriginPopover';
import * as m from '@/paraglide/messages';
import type { DashboardFeedTab } from '../../hooks/useDashboardQueryParams';
import type { DashboardSourceType } from '@/lib/search/smart-repo-search';

const FEED_TAB_ACTIVE_PILL_CLASS =
  'absolute inset-0 bg-theme-bg dark:bg-theme-surface dark:border dark:border-theme-border/80 rounded-md -z-10 shadow-sm';

interface DashboardFeedSectionProps {
  displayFeedRepos: DisplayRepo[];
  paginatedFeedRepos: DisplayRepo[];
  categories: string[];
  selectedCategory: string;
  setSelectedCategory: (cat: string) => void;
  currentSort: string;
  handleSortChange: (sort: string) => void;
  activeTab: DashboardFeedTab;
  setActiveTab: (tab: DashboardFeedTab) => void;
  totalItems: number;
  safeCurrentPage: number;
  totalPages: number;
  pageSize: number;
  setCurrentPage: React.Dispatch<React.SetStateAction<number>>;
  editionsOf: (repo: DisplayRepo) => EditionChip[] | undefined;
  followOverrides: Record<string, boolean>;
  handleToggleFollow: (repo: DisplayRepo, next: boolean) => Promise<void>;
  handleToggleSave: (
    repo: DisplayRepo,
    autoFollow?: boolean,
    targetEdition?: EditionSaveTarget
  ) => Promise<void> | void;
  handleToggleFavorite?: (repo: DisplayRepo) => void;
  favoritesCount?: number;
  setEditionDrawer: (drawer: { editions: EditionChip[]; owner: string; repo: string } | null) => void;
  setRelayTarget: (repo: DisplayRepo | null) => void;
  handleEditionSavedChange: (chip: EditionChip, isSaved: boolean) => void;
  openWizardForEdition: (owner: string, repo: string) => void;
  searchQuery?: string;
  onClearSearch?: () => void;
  sourceType?: DashboardSourceType;
  onClearSource?: () => void;
  highlightRepo?: string | null;
  onOpenDetail?: (repo: DisplayRepo) => void;
  onSearchTag?: (tag: string) => void;
  onStartByokImport?: (repoUrl: string) => void;
  initialFreeQueueBoard?: FreeQueueBoardDTO | null;
}

export function DashboardFeedSection({
  displayFeedRepos,
  paginatedFeedRepos,
  categories,
  selectedCategory,
  setSelectedCategory,
  currentSort,
  handleSortChange,
  activeTab,
  setActiveTab,
  totalItems,
  safeCurrentPage,
  totalPages,
  pageSize,
  setCurrentPage,
  editionsOf,
  followOverrides,
  handleToggleFollow,
  handleToggleSave,
  handleToggleFavorite,
  favoritesCount = 0,
  setEditionDrawer,
  setRelayTarget,
  handleEditionSavedChange,
  openWizardForEdition,
  searchQuery = '',
  onClearSearch,
  onSearchTag,
  sourceType = 'all',
  onClearSource,
  highlightRepo = null,
  onOpenDetail: externalOpenDetail,
  onStartByokImport,
  initialFreeQueueBoard,
}: DashboardFeedSectionProps) {
  const router = useRouter();
  const [internalDetailRepo, setInternalDetailRepo] = useState<DisplayRepo | null>(null);
  const [freeQueueWaitingCount, setFreeQueueWaitingCount] = useState<number>(
    () => initialFreeQueueBoard?.waitingCount ?? 0
  );
  const activeTabRef = useRef<DashboardFeedTab>(activeTab);
  activeTabRef.current = activeTab;
  const initialBoardRef = useRef<FreeQueueBoardDTO | null | undefined>(initialFreeQueueBoard);
  initialBoardRef.current = initialFreeQueueBoard;

  useEffect(() => {
    if (initialFreeQueueBoard) {
      recordInitialFreeQueueBoardSeen(initialFreeQueueBoard);
      setFreeQueueWaitingCount(initialFreeQueueBoard.waitingCount);
    }
  }, [initialFreeQueueBoard]);

  useEffect(() => {
    let active = true;
    const fetchQueueCount = async () => {
      try {
        const res = await api.get<Pick<FreeQueueBoardDTO, 'waitingCount'>>('/api/free-queue');
        if (active && typeof res?.waitingCount === 'number') {
          setFreeQueueWaitingCount(res.waitingCount);
        }
      } catch {
        ignoreBestEffort();
      }
    };
    if (!initialBoardRef.current && activeTabRef.current !== 'free-queue') {
      void fetchQueueCount();
    }
    const onQueueUpdated = () => {
      invalidateInitialFreeQueueBoard(initialBoardRef.current);
      if (activeTabRef.current === 'free-queue') return;
      void fetchQueueCount();
    };
    window.addEventListener(CUSTOM_EVENTS.FREE_QUEUE_UPDATED, onQueueUpdated);
    return () => {
      active = false;
      window.removeEventListener(CUSTOM_EVENTS.FREE_QUEUE_UPDATED, onQueueUpdated);
    };
  }, []);
  const activeInternalDetailRepo = React.useMemo(() => {
    if (!internalDetailRepo) return null;
    const matched = displayFeedRepos.find((r) => r.id === internalDetailRepo.id);
    return matched ? { ...internalDetailRepo, ...matched } : internalDetailRepo;
  }, [internalDetailRepo, displayFeedRepos]);
  const handleOpenDetail = externalOpenDetail ?? setInternalDetailRepo;

  const handledHighlightRef = React.useRef<string | null>(null);

  React.useEffect(() => {
    if (!highlightRepo || displayFeedRepos.length === 0) return;
    if (handledHighlightRef.current === highlightRepo) return;
    handledHighlightRef.current = highlightRepo;

    const target = highlightRepo.toLowerCase();
    const idx = displayFeedRepos.findIndex(
      (r) =>
        `${r.owner}/${r.repo}`.toLowerCase() === target ||
        r.repo.toLowerCase() === target ||
        r.id === highlightRepo
    );
    if (idx !== -1) {
      const targetPage = Math.floor(idx / pageSize) + 1;
      setCurrentPage(targetPage);
    }
  }, [highlightRepo, displayFeedRepos, pageSize, setCurrentPage]);

  void currentSort;
  void handleSortChange;

  return (
    <div className="space-y-4" id="feed-section">
      <div className="flex flex-col xl:flex-row xl:items-center justify-between gap-2.5 pb-1">
        {activeTab === 'free-queue' ? (
          <div className="flex items-center gap-2.5 min-w-0 flex-1 overflow-hidden">
            <div className="flex items-center gap-1.5 shrink-0">
              <Flame className="w-4 h-4 text-amber-500 shrink-0" aria-hidden="true" />
              <span className="font-bold text-base font-sans text-theme-foreground shrink-0">
                {m.free_queue_modal_title()}
              </span>
            </div>

            <div className="h-3.5 w-px bg-theme-border/70 hidden sm:block shrink-0" />

            <span
              className="text-xs text-theme-muted font-sans truncate"
              title={m.free_queue_board_rule()}
            >
              {m.free_queue_board_rule()}
            </span>
          </div>
        ) : (
          <div className="flex items-center gap-3 min-w-0 flex-1 overflow-hidden">
            <div className="flex items-center gap-1.5 shrink-0">
              <span className="font-bold text-base font-sans text-theme-foreground">
                {m.dashboard_public_tutorials()}
              </span>
              <span className="text-xs font-mono text-theme-muted">
                ({displayFeedRepos.length})
              </span>
            </div>

            <div className="h-3.5 w-px bg-theme-border/70 hidden sm:block shrink-0" />

            <DashboardCategoryChips
              categories={categories}
              selectedCategory={selectedCategory}
              onSelectCategory={setSelectedCategory}
            />

            {searchQuery && (
              <div className="flex items-center gap-1.5 px-2.5 py-1 rounded-xl bg-theme-primary/10 border border-theme-primary/20 text-xs font-sans text-theme-primary shrink-0">
                <Search className="w-3 h-3 shrink-0" />
                <span className="font-medium truncate max-w-[120px] sm:max-w-[180px]">
                  {m.dashboard_search_filter({ query: searchQuery })}
                </span>
                {onClearSearch && (
                  <button
                    type="button"
                    onClick={onClearSearch}
                    className="p-0.5 hover:bg-theme-primary/20 rounded cursor-pointer transition-colors"
                    title={m.common_close()}
                  >
                    <X className="w-3 h-3" />
                  </button>
                )}
              </div>
            )}

            {sourceType && sourceType !== 'all' && (
              <div className="flex items-center gap-1.5 px-2.5 py-1 rounded-xl bg-theme-surface border border-theme-border/80 text-xs font-sans text-theme-foreground shrink-0">
                {sourceType === 'webdoc' ? (
                  <Globe className="w-3.5 h-3.5 text-theme-foreground/80 shrink-0" />
                ) : (
                  <GithubIcon className="w-3.5 h-3.5 text-theme-foreground/80 shrink-0" />
                )}
                <span>
                  {sourceType === 'webdoc'
                    ? m.dashboard_source_webdoc()
                    : m.dashboard_source_github()}
                </span>
                {onClearSource && (
                  <button
                    type="button"
                    onClick={onClearSource}
                    className="p-0.5 hover:bg-theme-muted/20 rounded cursor-pointer transition-colors"
                    title={m.common_close()}
                  >
                    <X className="w-3 h-3" />
                  </button>
                )}
              </div>
            )}
          </div>
        )}

        <div className="flex items-center gap-2 shrink-0 self-start sm:self-auto flex-wrap">
          <button
            type="button"
            onClick={() => {
              setActiveTab('free-queue');
              const params = new URLSearchParams(window.location.search);
              params.set('tab', 'free-queue');
              router.replace(`/?${params.toString()}`, { scroll: false });
            }}
            className={cn(
              'h-7 inline-flex items-center gap-1.5 rounded-lg px-2.5 text-xs font-sans transition-all cursor-pointer select-none border',
              activeTab === 'free-queue'
                ? 'bg-theme-primary/15 border-theme-primary/50 text-theme-primary font-semibold shadow-2xs'
                : 'bg-theme-surface/70 border-theme-border/70 text-theme-muted hover:text-theme-foreground hover:border-theme-primary/40'
            )}
          >
            <Flame className={cn('w-3.5 h-3.5 shrink-0', activeTab === 'free-queue' ? 'text-theme-primary' : 'text-amber-500')} />
            <span>{m.free_queue_tab_label()}</span>
            {freeQueueWaitingCount > 0 && (
              <span className="text-micro font-mono px-1 rounded bg-theme-bg/80 text-theme-foreground/80">
                {freeQueueWaitingCount}
              </span>
            )}
          </button>

          <div className="flex items-center gap-0.5 bg-theme-surface/70 dark:bg-theme-bg/70 dark:border dark:border-theme-border/70 p-0.5 rounded-lg text-xs shrink-0 relative">
            <button
              type="button"
              onClick={() => {
                setActiveTab('all');
                const params = new URLSearchParams(window.location.search);
                params.delete('tab');
                params.delete('queueId');
                const qs = params.toString();
                router.replace(qs ? `/?${qs}` : '/', { scroll: false });
              }}
              className={`relative px-2.5 py-1 rounded-md transition-colors cursor-pointer font-sans text-xs select-none z-10 ${
                activeTab === 'all'
                  ? 'text-theme-foreground font-medium'
                  : 'text-theme-muted hover:text-theme-foreground'
              }`}
            >
              {activeTab === 'all' && (
                <motion.div
                  layoutId="dashboard-feed-tab-active"
                  className={FEED_TAB_ACTIVE_PILL_CLASS}
                  transition={{ type: 'spring', stiffness: 500, damping: 35 }}
                />
              )}
              {m.dashboard_latest_tutorials()}
            </button>

            <button
              type="button"
              onClick={() => {
                setActiveTab('trending');
                const params = new URLSearchParams(window.location.search);
                params.set('tab', 'trending');
                params.delete('queueId');
                router.replace(`/?${params.toString()}`, { scroll: false });
              }}
              className={`relative px-2.5 py-1 rounded-md transition-colors cursor-pointer font-sans text-xs select-none z-10 ${
                activeTab === 'trending'
                  ? 'text-theme-foreground font-medium'
                  : 'text-theme-muted hover:text-theme-foreground'
              }`}
            >
              {activeTab === 'trending' && (
                <motion.div
                  layoutId="dashboard-feed-tab-active"
                  className={FEED_TAB_ACTIVE_PILL_CLASS}
                  transition={{ type: 'spring', stiffness: 500, damping: 35 }}
                />
              )}
              {m.filter_recommend()}
            </button>

            <button
              type="button"
              onClick={() => {
                setActiveTab('review');
                const params = new URLSearchParams(window.location.search);
                params.set('tab', 'review');
                params.delete('queueId');
                router.replace(`/?${params.toString()}`, { scroll: false });
              }}
              className={`relative px-2.5 py-1 rounded-md transition-colors cursor-pointer font-sans text-xs select-none z-10 ${
                activeTab === 'review'
                  ? 'text-theme-foreground font-medium'
                  : 'text-theme-muted hover:text-theme-foreground'
              }`}
            >
              {activeTab === 'review' && (
                <motion.div
                  layoutId="dashboard-feed-tab-active"
                  className={FEED_TAB_ACTIVE_PILL_CLASS}
                  transition={{ type: 'spring', stiffness: 500, damping: 35 }}
                />
              )}
              {m.dashboard_join_relay()}
            </button>

            <button
              type="button"
              onClick={() => {
                setActiveTab('favorites');
                const params = new URLSearchParams(window.location.search);
                params.set('tab', 'favorites');
                params.delete('queueId');
                router.replace(`/?${params.toString()}`, { scroll: false });
              }}
              className={`relative px-2.5 py-1 rounded-md transition-colors cursor-pointer font-sans text-xs select-none z-10 inline-flex items-center gap-1 ${
                activeTab === 'favorites'
                  ? 'text-theme-foreground font-medium'
                  : 'text-theme-muted hover:text-theme-foreground'
              }`}
            >
              {activeTab === 'favorites' && (
                <motion.div
                  layoutId="dashboard-feed-tab-active"
                  className={FEED_TAB_ACTIVE_PILL_CLASS}
                  transition={{ type: 'spring', stiffness: 500, damping: 35 }}
                />
              )}
              <Star
                className={`w-3 h-3 shrink-0 ${
                  activeTab === 'favorites'
                    ? 'text-amber-500 fill-amber-500/20'
                    : 'text-theme-muted/70'
                }`}
              />
              <span>{m.dashboard_tab_favorites()}</span>
              {favoritesCount > 0 && (
                <span className="text-micro font-mono text-theme-muted">({favoritesCount})</span>
              )}
            </button>
          </div>
        </div>
      </div>

      {activeTab === 'free-queue' ? (
        <OfficialFreeQueueSection
          initialBoard={initialFreeQueueBoard}
          onWaitingCountChange={setFreeQueueWaitingCount}
          onStartByokImport={onStartByokImport}
        />
      ) : (
        <>
      <div className="grid grid-cols-1 md:grid-cols-2 gap-4 min-h-[640px] content-start">
        <AnimatePresence mode="popLayout">
          {paginatedFeedRepos.length === 0 ? (
            <div className="col-span-full p-8 rounded-xl border border-dashed border-theme-border/70 bg-theme-bg text-center space-y-2">
              <p className="text-xs text-theme-muted font-mono">
                {activeTab === 'favorites' ? m.dashboard_favorites_empty() : m.empty_no_matches()}
              </p>
            </div>
          ) : (
            paginatedFeedRepos.map((repo) => {
              const isHighlighted = Boolean(
                highlightRepo &&
                  (`${repo.owner}/${repo.repo}`.toLowerCase() === highlightRepo.toLowerCase() ||
                    repo.repo.toLowerCase() === highlightRepo.toLowerCase() ||
                    repo.id === highlightRepo)
              );
              return (
                <motion.div
                  initial={{ opacity: 0 }}
                  animate={{ opacity: 1 }}
                  exit={{ opacity: 0 }}
                  transition={{ duration: 0.15, ease: 'easeOut' }}
                  key={repo.id}
                  onClick={() => handleOpenDetail(repo)}
                  className={cn(
                    'group p-4 sm:p-5 rounded-xl border bg-theme-surface/35 hover:bg-theme-surface/65 hover:border-theme-foreground/30 transition-colors flex flex-col justify-between space-y-3 cursor-pointer shadow-none min-h-[148px]',
                    isHighlighted
                      ? 'border-theme-primary ring-1 ring-theme-primary/30 bg-theme-primary/[0.03]'
                      : 'border-theme-border/80'
                  )}
                >
                  <DashboardFeedCard
                    repo={repo}
                    editions={editionsOf(repo)}
                    followOn={followOverrides[repo.id] ?? (repo.autoFollow ?? true)}
                    onToggleFollow={handleToggleFollow}
                    onToggleSave={handleToggleSave}
                    onToggleFavorite={handleToggleFavorite}
                    onOpenEditionDrawer={setEditionDrawer}
                    onOpenRelayWorkbench={setRelayTarget}
                    onEditionSavedChange={handleEditionSavedChange}
                    onCreateEdition={() =>
                      requireApiKey(
                        () => openWizardForEdition(repo.owner, repo.repo),
                        undefined,
                        { enableFreeQueue: true, repoUrl: `https://github.com/${repo.owner}/${repo.repo}` }
                      )
                    }
                    onOpenDetail={handleOpenDetail}
                    onSearchTag={onSearchTag}
                    isHighlighted={isHighlighted}
                  />
                </motion.div>
              );
            })
          )}
        </AnimatePresence>
      </div>

      {totalItems > 0 && (
        <DashboardFeedPagination
          totalItems={totalItems}
          currentPage={safeCurrentPage}
          totalPages={totalPages}
          pageSize={pageSize}
          onPageChange={setCurrentPage}
        />
      )}
        </>
      )}

      {!externalOpenDetail && (
        <TutorialDetailDialog
          repo={activeInternalDetailRepo}
          open={Boolean(activeInternalDetailRepo)}
          onOpenChange={(open) => !open && setInternalDetailRepo(null)}
          editions={activeInternalDetailRepo ? editionsOf(activeInternalDetailRepo) : undefined}
          canManage={activeInternalDetailRepo ? Boolean(activeInternalDetailRepo.canManage || activeInternalDetailRepo.isMaintainer) : false}
          onEditionSavedChange={handleEditionSavedChange}
          onCreateEdition={(owner, repo) =>
            requireApiKey(
              () => openWizardForEdition(owner, repo),
              undefined,
              { enableFreeQueue: true, repoUrl: `https://github.com/${owner}/${repo}` }
            )
          }
          onToggleSave={handleToggleSave}
          onToggleFavorite={handleToggleFavorite}
          onSelectTab={setActiveTab}
          onSearchTag={onSearchTag}
          onOpenRelayWorkbench={(targetRepo) => {
            setInternalDetailRepo(null);
            setRelayTarget?.(targetRepo);
          }}
        />
      )}
    </div>
  );
}
