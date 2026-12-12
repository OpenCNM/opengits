'use client';

import React from 'react';
import Link from 'next/link';
import {
  Globe,
  ExternalLink,
  ArrowRight,
  BookOpen,
  GitBranch,
  RotateCw,
  ArrowUpCircle,
  CheckCircle2,
  Layers,
  Check,
  Plus,
  FileText,
  Users,
  Zap,
  Sparkles,
  X,
  Eye,
  Star,
  ChevronDown,
} from 'lucide-react';
import type { EditionChip } from '@/lib/home-data';
import { formatCompactNumber, formatCompactTokens, formatProgressPercent } from '@/lib/format';
import { isNativeWebDocMirror } from '@/lib/repository-origin';
import { GithubIcon } from '@/components/repo/RepoGithubOriginPopover';
import { RelayAvatarStack } from '@/components/update/RelayAvatarStack';
import {
  Dialog,
  DialogPopup,
  DialogHeader,
  DialogTitle,
  DialogPanel,
  DialogFooter,
} from '@/components/ui/dialog';
import { resolveEditionChipDisplayLabel } from '@/lib/edition';
import { editionVisual } from '@/components/repo/EditionChips';
import { RepoScoreRadarPanel } from '@/components/repo/RepoScoreRadar';
import { buildRadarAxes, getPedagogicalArchetype } from '@/components/repo/hooks/useRadarProfile';
import { resolveTutorialFocus } from '@/lib/tutorial-focus';
import { AutoSyncSwitch } from '@/components/publish/AutoSyncSwitch';
import { cn } from '@/lib/utils';
import { ConfirmDialog } from '@/components/ui/confirm-dialog';
import {
  countPedagogicalEditions,
  groupEditionsByPedagogy,
  isTranslatedEdition,
} from '@/lib/edition-languages';
import { EditionLanguageSwitcher } from './EditionLanguageSwitcher';
import * as m from '@/paraglide/messages';
import {
  formatDate,
  formatFocusText,
  resolveScopeBadge,
  type TutorialDetailDialogProps,
} from './tutorial-detail-helpers';
import { useTutorialDetailState } from './useTutorialDetailState';

export type { TutorialDetailDialogProps };

export function TutorialDetailDialog(props: TutorialDetailDialogProps) {
  const {
    open,
    onOpenChange,
    onCreateEdition,
    canManage,
    onCheckUpdate,
    checkingRepoId,
    onOpenUpdateDialog,
    onOpenRelayWorkbench,
    onToggleSave,
    onToggleFavorite,
    onStartImport,
    onSelectTab,
    onSearchTag,
  } = props;

  const state = useTutorialDetailState(props);
  if (!state) return null;

  const {
    repo,
    locale,
    activeKey,
    activeFocus,
    liveTitlesByEdition,
    setLiveEditions,
    setLiveTitlesByEdition,
    syncLiveEditionsFromServer,
    saveLockRef,
    setSelectedEditionKey,
    trendingRecommendations,
    showInsufficientGuidance,
    setShowInsufficientGuidance,
    showConfirmJoin,
    setShowConfirmJoin,
    autoFollow,
    setAutoFollow,
    isSaving,
    isReReviewing,
    showOutlinePreview,
    setShowOutlinePreview,
    effectiveEditions,
    isWebDoc,
    cleanTitle,
    localizedDescription,
    originUrl,
    docUrl,
    categoryLabel,
    showCategoryTag,
    selectedChip,
    isNativeMirror,
    repoBranch,
    repoCommitSha,
    repoHasUpdate,
    isCheckingRepo,
    effectiveBranch,
    effectiveCommitSha,
    effectiveHasUpdate,
    effectiveDate,
    isCheckingCurrent,
    effectiveChapterCount,
    effectiveProgress,
    effectiveModels,
    effectiveTokens,
    effectiveDocUrl,
    effectiveEditionLabel,
    isSelectedFullyTranscribed,
    effectiveProcessedDocsCount,
    effectiveChapterTotal,
    effectiveTranscriptionPercent,
    effectiveRelay,
    effectiveRelayEnabled,
    isRelayInProgress,
    effectiveRelayRepo,
    rawStars,
    activeReviewPipeline,
    activeReviewLlm,
    activeReReviewRemaining,
    activeReviewHistory,
    activeChapterTitles,
    formattedFocusSummary,
    scopeBadges,
    isMaintainer,
    activeEditionScore,
    highlight,
    audience,
    activeTargetIsSaved,
    activeTargetLabel,
    fee,
    userBalance,
    hasEnoughBalance,
    gap,
    remainingChapters,
    handleReReviewClick,
    handleToggleSaveClick,
  } = state;

  return (
    <>
      <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogPopup
        finalFocus={(closeType) => closeType === 'keyboard'}
        className="max-w-2xl sm:max-w-3xl lg:max-w-4xl w-full bg-theme-surface border border-theme-border rounded-2xl sm:rounded-3xl shadow-2xl p-0 overflow-hidden font-sans"
      >
        <DialogHeader className="shrink-0 px-5 py-3 sm:px-6 sm:py-3.5 border-b border-theme-border/60 bg-theme-bg/40 relative pr-14">
          <div className="space-y-1.5">
            <div className="flex items-center gap-2.5 flex-wrap">
              <div className="flex items-center gap-2 min-w-0">
                {isWebDoc ? (
                  <Globe className="w-5 h-5 text-sky-500 shrink-0" />
                ) : (
                  <GithubIcon className="w-5 h-5 text-theme-primary shrink-0" />
                )}
                <DialogTitle className="text-lg sm:text-xl font-bold font-heading text-theme-foreground truncate">
                  {isWebDoc ? (
                    cleanTitle
                  ) : (
                    <span className="font-mono">{repo.owner}/<strong className="font-bold">{repo.repo}</strong></span>
                  )}
                </DialogTitle>
              </div>

              {repoHasUpdate ? (
                <span className="inline-flex items-center gap-1 h-5 px-2 rounded-md bg-amber-500/10 text-amber-500 border border-amber-500/20 text-micro leading-none font-sans font-medium shrink-0">
                  <span className="w-1.5 h-1.5 rounded-full bg-amber-500 animate-pulse" />
                  {m.dashboard_upstream_has_update()}
                </span>
              ) : (
                <span className="inline-flex items-center gap-1 h-5 px-2 rounded-md bg-emerald-500/10 text-emerald-500 border border-emerald-500/20 text-micro leading-none font-sans font-medium shrink-0">
                  <CheckCircle2 className="w-3 h-3" />
                  {m.toast_already_latest()}
                </span>
              )}

              {onCheckUpdate && (
                <button
                  type="button"
                  disabled={isCheckingRepo}
                  onClick={() => onCheckUpdate(repo)}
                  className="inline-flex items-center gap-1 h-5 px-2 rounded-md bg-theme-surface border border-theme-border/80 hover:border-theme-foreground/50 text-micro leading-none font-sans font-medium text-theme-foreground hover:bg-theme-border/20 transition-all cursor-pointer disabled:opacity-50 shadow-2xs active:scale-[0.98] shrink-0"
                  title={m.tutorial_check_upstream_title()}
                >
                  <RotateCw className={cn('w-3 h-3', isCheckingRepo && 'animate-spin text-theme-primary')} />
                  <span>{isCheckingRepo ? m.dashboard_checking() : m.update_check()}</span>
                </button>
              )}

              {repoHasUpdate && onOpenUpdateDialog && (
                <button
                  type="button"
                  onClick={() => {
                    onOpenChange(false);
                    onOpenUpdateDialog({
                      owner: repo.owner,
                      repo: repo.repo,
                      branch: repoBranch,
                    });
                  }}
                  className="inline-flex items-center gap-1 h-5 px-2 rounded-md bg-theme-primary text-theme-primary-fg text-micro leading-none font-sans font-bold hover:brightness-110 active:scale-95 transition-all shadow-2xs cursor-pointer shrink-0"
                >
                  <ArrowUpCircle className="w-3 h-3" />
                  <span>{m.update_confirm_affected_chapters()}</span>
                </button>
              )}

              {Boolean(canManage ?? repo.canManage) && (
                <AutoSyncSwitch
                  owner={repo.owner}
                  repo={repo.repo}
                  enabled={Boolean(repo.autoSyncEnabled)}
                  onChange={(next) => {
                    repo.autoSyncEnabled = next;
                  }}
                />
              )}
            </div>

            <div className="flex items-center gap-2 flex-wrap">
              <a
                href={originUrl}
                target="_blank"
                rel="noopener noreferrer"
                className="text-sky-600 dark:text-sky-400 hover:text-sky-500 dark:hover:text-sky-300 font-mono text-xs inline-flex items-center gap-1 transition-colors cursor-pointer group/link hover:underline decoration-sky-400/50 truncate max-w-full"
                title={isWebDoc ? m.github_origin_open_original_site() : m.github_origin_open_github_repo()}
              >
                <span className="truncate">{originUrl}</span>
                <ExternalLink className="w-3 h-3 group-hover/link:translate-x-0.5 transition-transform shrink-0" />
              </a>

              <div className="inline-flex items-center gap-1 h-5 px-2 rounded-md bg-theme-surface border border-theme-border/80 text-micro leading-none text-theme-foreground/90 font-mono shadow-2xs shrink-0">
                {isWebDoc ? (
                  <Globe className="w-3 h-3 text-sky-500 shrink-0" />
                ) : (
                  <GitBranch className="w-3 h-3 text-theme-primary/80 shrink-0" />
                )}
                <span className="font-semibold">
                  {isWebDoc ? m.web_doc_snapshot() : repoBranch}
                </span>
                {repoCommitSha && (
                  <span className="text-theme-muted font-normal">@{repoCommitSha.slice(0, 7)}</span>
                )}
              </div>

              {showCategoryTag && (
                <span className="inline-flex items-center h-5 px-2 rounded-md bg-theme-bg border border-theme-border/80 text-micro leading-none text-theme-muted font-mono shrink-0">
                  {categoryLabel}
                </span>
              )}
              {repo.tags && repo.tags.length > 0 && (
                repo.tags.map((tag) => (
                  <button
                    key={tag}
                    type="button"
                    onClick={() => {
                      onSearchTag?.(tag);
                      onOpenChange(false);
                    }}
                    className="inline-flex items-center h-5 px-2 rounded-md bg-theme-surface border border-theme-border/80 text-micro leading-none font-mono text-theme-muted hover:text-theme-primary hover:border-theme-primary/40 hover:bg-theme-primary/5 transition-colors cursor-pointer shrink-0"
                    title={m.tutorial_search_tag_title({ tag })}
                  >
                    #{tag}
                  </button>
                ))
              )}
              {effectiveRelay && effectiveRelay.done < effectiveRelay.total && (
                <span
                  className="inline-flex items-center gap-1 h-5 px-2 rounded-md bg-theme-surface border border-theme-border/80 text-micro leading-none font-mono text-theme-foreground shrink-0 shadow-2xs"
                  title={m.dashboard_relay_progress_title({ done: effectiveRelay.done, total: effectiveRelay.total })}
                >
                  <Users className="w-3 h-3 text-theme-foreground/70 shrink-0" />
                  <span className="font-semibold">{m.dashboard_relay_tag({ done: effectiveRelay.done, total: effectiveRelay.total })}</span>
                  {effectiveRelay.inProgress > 0 && (
                    <span className="relative flex h-1.5 w-1.5 ml-0.5" title={m.relay_chapters_in_progress({ count: effectiveRelay.inProgress })}>
                      <span className="animate-ping absolute inline-flex h-full w-full rounded-full bg-emerald-400 opacity-75" />
                      <span className="relative inline-flex rounded-full h-1.5 w-1.5 bg-emerald-500" />
                    </span>
                  )}
                </span>
              )}
            </div>
          </div>
        </DialogHeader>

        <DialogPanel scrollFade={false} className="p-4 sm:p-5 pb-5 sm:pb-6 space-y-3">
          {!isSelectedFullyTranscribed ? (
            <div className="p-4 sm:p-5 rounded-xl bg-theme-bg/60 border border-theme-border/50 space-y-3 font-sans">
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <div className="flex items-center gap-2">
                  <span className="p-1.5 rounded-lg bg-amber-500/10 text-amber-500 border border-amber-500/20 shrink-0">
                    <RotateCw className="w-4 h-4 animate-spin" />
                  </span>
                  <div className="flex items-center gap-2 flex-wrap">
                    <span className="font-semibold text-sm text-theme-foreground">
                      {m.tutorial_transcribing_waiting_title()}
                    </span>
                    {effectiveEditionLabel && (
                      <span className="inline-flex items-center font-mono text-micro leading-none h-5 px-2 rounded-md bg-theme-primary/10 text-theme-primary border border-theme-primary/20 font-bold shrink-0">
                        {effectiveEditionLabel}
                      </span>
                    )}
                    {scopeBadges.map((badge) => (
                      <span
                        key={badge.key}
                        className={cn(
                          'inline-flex items-center font-sans text-micro leading-none h-5 px-2 rounded-md border font-medium shrink-0',
                          badge.highlight
                            ? 'bg-theme-primary/10 text-theme-primary border-theme-primary/20'
                            : 'bg-theme-surface text-theme-muted border-theme-border/70'
                        )}
                      >
                        {badge.label}
                      </span>
                    ))}
                  </div>
                </div>

                <div className="flex items-center gap-1.5 font-mono text-xs shrink-0">
                  <span className="text-theme-muted font-medium">
                    {m.tutorial_transcribed_progress({
                      done: effectiveProcessedDocsCount,
                      total: effectiveChapterTotal,
                    })}
                  </span>
                  {effectiveChapterTotal > 0 && (
                    <span className="font-bold text-amber-500">
                      ({effectiveTranscriptionPercent}%)
                    </span>
                  )}
                </div>
              </div>

              <div className="h-2 w-full rounded-full bg-theme-surface border border-theme-border/40 overflow-hidden">
                {effectiveChapterTotal > 0 ? (
                  <div
                    className="h-full rounded-full bg-amber-500 transition-all duration-500"
                    style={{ width: `${Math.min(Math.max(effectiveTranscriptionPercent, 4), 100)}%` }}
                  />
                ) : (
                  <div className="h-full w-1/3 rounded-full bg-amber-500/70 animate-pulse" />
                )}
              </div>

              {formattedFocusSummary && (
                <div className="px-2.5 py-1.5 rounded-lg bg-theme-surface/80 border border-theme-border/50 text-xs leading-relaxed">
                  <span className="inline-flex items-center h-5 px-1.5 mr-1.5 rounded text-micro leading-none font-bold bg-theme-primary/10 text-theme-primary select-none align-middle">
                    {m.radar_focus_badge()}
                  </span>
                  <span className="font-medium text-theme-foreground/90">{formattedFocusSummary}</span>
                </div>
              )}

              <p className="text-xs text-theme-muted leading-relaxed font-sans">
                {m.tutorial_transcribing_waiting_desc()}
              </p>
            </div>
          ) : !isWebDoc ? (
            <RepoScoreRadarPanel
              reviewPipeline={activeReviewPipeline}
              reviewLlm={activeReviewLlm}
              recScore={activeEditionScore}
              editionLabel={selectedChip && countPedagogicalEditions(effectiveEditions) > 1 ? resolveEditionChipDisplayLabel(selectedChip) : undefined}
              focusSummary={formattedFocusSummary}
              scopeBadges={scopeBadges}
              compact
              pendingReview={true}
              reReviewRemaining={activeReReviewRemaining}
              onReReview={isMaintainer ? handleReReviewClick : undefined}
              isReReviewing={isReReviewing}
              reviewHistory={activeReviewHistory}
            />
          ) : (formattedFocusSummary || highlight || audience) ? (
            <div className="p-3 rounded-xl bg-theme-bg/60 border border-theme-border/40 text-xs space-y-2 font-sans">
              {formattedFocusSummary && (
                <div className="leading-relaxed">
                  <span className="inline-flex items-center h-5 px-1.5 mr-1.5 rounded text-micro leading-none font-bold bg-theme-primary/10 text-theme-primary select-none align-middle">
                    {m.radar_focus_badge()}
                  </span>
                  <span className="font-medium text-theme-foreground/90">{formattedFocusSummary}</span>
                </div>
              )}
              {highlight && (
                <div className="leading-relaxed">
                  <span className="inline-flex items-center h-5 px-1.5 mr-1.5 rounded text-micro leading-none font-bold bg-theme-primary/10 text-theme-primary select-none align-middle">
                    {m.radar_highlight_badge()}
                  </span>
                  <span className="font-medium text-theme-foreground/90">{highlight}</span>
                </div>
              )}
              {audience && (
                <div className="leading-relaxed">
                  <span className="inline-flex items-center h-5 px-1.5 mr-1.5 rounded text-micro leading-none font-bold bg-theme-bg border border-theme-border text-theme-muted select-none align-middle">
                    {m.radar_audience_badge()}
                  </span>
                  <span className="font-medium text-theme-foreground/80">{audience}</span>
                </div>
              )}
            </div>
          ) : (
            <div className="p-3 sm:p-3.5 rounded-xl bg-theme-bg/60 border border-theme-border/50 text-xs flex items-center justify-between gap-2 font-sans">
              <div className="flex items-center gap-2">
                <RotateCw className="w-3.5 h-3.5 animate-spin text-amber-500 shrink-0" />
                <span className="font-semibold text-theme-foreground">{m.radar_status_evaluating()}</span>
              </div>
            </div>
          )}

          <div className="px-3 py-1.5 sm:px-3.5 sm:py-2 rounded-xl bg-theme-bg/60 border border-theme-border/50 flex items-center justify-between gap-2 overflow-x-auto custom-scrollbar text-xs font-mono">
            <div className="flex items-center gap-2.5 sm:gap-3.5 flex-nowrap shrink-0">
              {activeFocus.cleanChapters.length > 0 ? (
                <button
                  type="button"
                  onClick={() => setShowOutlinePreview((prev) => !prev)}
                  aria-expanded={showOutlinePreview}
                  title={m.tutorial_outline_preview_toggle()}
                  className="flex items-center gap-1 text-theme-foreground hover:text-theme-primary transition-colors rounded px-1 py-0.5 -mx-1 hover:bg-theme-surface cursor-pointer"
                >
                  <FileText className="w-3.5 h-3.5 text-theme-muted shrink-0" />
                  <span className="font-bold">
                    {typeof effectiveChapterCount === 'number'
                      ? m.github_origin_docs_count({ count: effectiveChapterCount })
                      : effectiveChapterCount}
                  </span>
                  <ChevronDown
                    className={cn(
                      'w-3 h-3 text-theme-muted transition-transform',
                      showOutlinePreview && 'rotate-180'
                    )}
                  />
                </button>
              ) : (
                <div className="flex items-center gap-1 text-theme-foreground" title={m.github_origin_docs_label()}>
                  <FileText className="w-3.5 h-3.5 text-theme-muted shrink-0" />
                  <span className="font-bold">
                    {typeof effectiveChapterCount === 'number'
                      ? m.github_origin_docs_count({ count: effectiveChapterCount })
                      : effectiveChapterCount}
                  </span>
                </div>
              )}

              {!isNativeMirror && (
                <>
                  <span className="text-theme-border/60 select-none">·</span>

                  <div className="flex items-center gap-1 text-theme-foreground" title={m.nav_reading_progress()}>
                    <BookOpen className="w-3.5 h-3.5 text-theme-muted shrink-0" />
                    <span className="font-bold">{effectiveProgress > 0 ? m.tutorial_reading_progress({ progress: effectiveProgress }) : m.tutorial_unread()}</span>
                  </div>
                </>
              )}

              <span className="text-theme-border/60 select-none">·</span>

              <div className="flex items-center gap-1 text-theme-foreground" title={m.tutorial_detail_views()}>
                <Eye className="w-3.5 h-3.5 text-theme-muted shrink-0" />
                <span className="font-bold">{m.tutorial_views_count({ count: formatCompactNumber(repo.views || 0) })}</span>
              </div>

              <span className="text-theme-border/60 select-none">·</span>

              {!isWebDoc ? (
                <div className="flex items-center gap-1 text-theme-foreground" title="GitHub Stars">
                  <Star className="w-3.5 h-3.5 text-theme-muted/70 shrink-0" />
                  <span className="font-bold">
                    {typeof rawStars === 'number' ? formatCompactNumber(rawStars) : '0'}
                  </span>
                </div>
              ) : (
                <div className="flex items-center gap-1 text-theme-foreground" title={m.tutorial_detail_mcp_calls()}>
                  <Zap className="w-3.5 h-3.5 text-sky-500 shrink-0" />
                  <span className="font-bold">
                    {formatCompactNumber(repo.mcpCallCount || 0)} MCP
                  </span>
                </div>
              )}

              <span className="text-theme-border/60 select-none">·</span>

              <button
                type="button"
                onClick={() => onToggleFavorite?.(repo)}
                disabled={!onToggleFavorite}
                title={
                  repo.isFavorited ? m.dashboard_unfavorite_action() : m.dashboard_favorite_action()
                }
                className={`group/fav flex items-center gap-1 transition-colors rounded px-1 py-0.5 -mx-1 ${
                  onToggleFavorite
                    ? 'cursor-pointer hover:bg-theme-surface text-theme-foreground'
                    : 'cursor-default text-theme-foreground'
                }`}
              >
                <Star
                  className={`w-3.5 h-3.5 shrink-0 transition-colors ${
                    repo.isFavorited
                      ? 'text-amber-500 fill-amber-500/20'
                      : 'text-theme-muted/60 group-hover/fav:text-amber-500/80'
                  }`}
                />
                <span className="font-bold">
                  {formatCompactNumber(repo.favoriteCount || 0)}
                </span>
              </button>

              <span className="text-theme-border/60 select-none">·</span>

              <div className="flex items-center gap-1 text-theme-foreground" title={m.tutorial_detail_shelf_add()}>
                <Users className="w-3.5 h-3.5 text-theme-muted shrink-0" />
                <span className="font-bold">
                  {m.tutorial_studying_count({ count: formatCompactNumber(repo.savedCount || 0) })}
                </span>
                {fee > 0 ? (
                  <span className="inline-flex items-center h-5 px-1.5 rounded text-micro leading-none font-mono text-theme-muted bg-theme-surface border border-theme-border/60 shrink-0">
                    {m.shelf_fee_card_badge({ count: fee })}
                  </span>
                ) : (
                  <span className="inline-flex items-center h-5 px-1.5 rounded text-micro leading-none font-mono text-emerald-600 dark:text-emerald-400 bg-emerald-500/10 border border-emerald-500/20 shrink-0">
                    {m.shelf_fee_free_badge()}
                  </span>
                )}
              </div>

              {Boolean(effectiveTokens && effectiveTokens > 0) && (
                <>
                  <span className="text-theme-border/60 select-none">·</span>
                  <div className="flex items-center gap-1 text-theme-muted" title={m.tutorial_transcription_tokens_label()}>
                    <Zap className="w-3 h-3 text-theme-primary shrink-0" />
                    <span className="font-bold text-theme-foreground">
                      {formatCompactTokens(effectiveTokens)}
                    </span>
                    <span>Token</span>
                  </div>
                </>
              )}
            </div>
          </div>

          {showOutlinePreview && activeFocus.cleanChapters.length > 0 && (
            <div className="p-3 rounded-xl bg-theme-bg/60 border border-theme-border/50 space-y-2 animate-in fade-in duration-150">
              <div className="flex items-center justify-between text-micro font-mono text-theme-muted">
                <span className="uppercase tracking-wider">{m.tutorial_outline_preview_title()}</span>
                <span>{m.common_count_chapters({ count: activeFocus.cleanChapters.length })}</span>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-1.5 max-h-44 overflow-y-auto custom-scrollbar pr-1">
                {activeFocus.cleanChapters.map((ch, idx) => (
                  <div
                    key={`${ch.index}-${idx}`}
                    className="flex items-baseline gap-2 px-2 py-1 rounded-lg bg-theme-surface/60 border border-theme-border/40 text-xs font-sans min-w-0"
                    title={ch.title}
                  >
                    <span className="font-mono text-micro font-bold text-theme-primary shrink-0">
                      {ch.index}
                    </span>
                    <span className="text-theme-foreground/90 truncate">{ch.title}</span>
                  </div>
                ))}
              </div>
            </div>
          )}

          {(() => {
            const repoProfileObj =
              repo.repoProfile && typeof repo.repoProfile === 'object'
                ? (repo.repoProfile as Record<string, unknown>)
                : null;
            const synthesizedSingleEdition: EditionChip | null =
              !isWebDoc && (!effectiveEditions || effectiveEditions.length === 0)
                ? {
                    id: repo.id,
                    edition: typeof repo.edition === 'string' ? repo.edition : '',
                    label:
                      activeFocus.customEditionLabel ||
                      (typeof repoProfileObj?.editionLabel === 'string'
                        ? repoProfileObj.editionLabel
                        : '') ||
                      m.edition_label_standard(),
                    presetId:
                      typeof repoProfileObj?.transcriptionPreset === 'string'
                        ? repoProfileObj.transcriptionPreset
                        : typeof repo.presetId === 'string'
                          ? repo.presetId
                          : null,
                    isDefault: true,
                    isSaved: Boolean(repo.isSaved),
                    progress: repo.progress ?? 0,
                    chapterCount:
                      typeof effectiveChapterCount === 'number'
                        ? effectiveChapterCount
                        : repo.chapterCount || 0,
                    processedDocsCount: repo.processedDocsCount ?? 0,
                    shelfFeeEstimate: repo.shelfFeeEstimate,
                    docUrl,
                    createdAt: repo.createdAt,
                    updatedAt: repo.updatedAt,
                    transcriptionModels: repo.transcriptionModels,
                    transcriptionTokens: repo.transcriptionTokens,
                    branch: effectiveBranch,
                    gitSha: repo.gitSha,
                    importedSha: repo.importedSha,
                    hasUpdate: repoHasUpdate,
                    canManage: Boolean(canManage ?? repo.canManage),
                    relayEnabled: Boolean(repo.relayEnabled),
                    isFullyTranscribed: isSelectedFullyTranscribed,
                    relay: repo.relay ?? null,
                    reviewPipeline: repo.reviewPipeline ?? null,
                    reviewLlm: activeReviewLlm ?? repo.reviewLlm ?? null,
                    repoProfile: repoProfileObj,
                    chapterTitles: activeChapterTitles,
                  }
                : null;

            const displayEditions: EditionChip[] =
              effectiveEditions && effectiveEditions.length > 0
                ? effectiveEditions
                : synthesizedSingleEdition
                  ? [synthesizedSingleEdition]
                  : [];

            if (displayEditions.length > 0) {
              const pedagogicalGroups = groupEditionsByPedagogy(displayEditions);

              return (
                <div className="pt-2 pb-0.5 space-y-3">
                  <div className="flex items-center gap-2">
                    <p className="text-xs font-mono text-theme-muted uppercase tracking-wider flex items-center gap-1.5">
                      <Layers className="w-3.5 h-3.5 text-theme-primary" />
                      <span>{m.edition_section_title()}</span>
                    </p>
                    <span className="text-micro font-mono text-theme-muted">
                      ({pedagogicalGroups.length})
                    </span>
                  </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                {pedagogicalGroups.map((group) => {
                  const matchedActive = group.variants.find((v) => v.item.edition === activeKey);
                  const activeVariant =
                    matchedActive ??
                    group.variants.find(
                      (v) =>
                        v.langCode.toLowerCase() === locale.toLowerCase() &&
                        (v.item.chapterCount ?? 0) > 0 &&
                        (v.item.processedDocsCount ?? 0) >= (v.item.chapterCount ?? 0),
                    ) ??
                    group.variants[0];
                  const chip = activeVariant.item;

                  const { Icon, toneClass } = editionVisual(chip.presetId);
                  const chipProfile =
                    chip.repoProfile !== undefined
                      ? chip.repoProfile
                      : chip.isDefault || chip.id === repo.id
                        ? repo.repoProfile
                        : undefined;
                  const isTranslatedChip = isTranslatedEdition(chipProfile);
                  const isFullyTranscribed =
                    chip.chapterCount > 0 && chip.processedDocsCount >= chip.chapterCount;
                  const isTranscribing =
                    chip.chapterCount > 0 &&
                    chip.processedDocsCount < chip.chapterCount &&
                    (chip.processedDocsCount > 0 || (isTranslatedChip && !chip.relayEnabled));
                  const transcriptionPercent =
                    chip.chapterCount > 0
                      ? Math.round((chip.processedDocsCount / chip.chapterCount) * 100)
                      : 0;

                  const readingProgress = chip.progress ?? 0;
                  const isChipNativeWebMirror = isNativeWebDocMirror({
                    ...repo,
                    edition: chip.edition,
                  });
                  const isSelected = pedagogicalGroups.length === 1 || Boolean(matchedActive);
                  const chipFee = chip.shelfFeeEstimate ?? 0;

                  const displayLabel = resolveEditionChipDisplayLabel(chip);

                  const chipHasScores =
                    isFullyTranscribed &&
                    Boolean(
                      chip.reviewLlm &&
                      !(chip.reviewLlm as any).unavailable &&
                      (
                        (Array.isArray((chip.reviewLlm as any).dimensions) && (chip.reviewLlm as any).dimensions.length > 0) ||
                        (typeof (chip.reviewLlm as any).overallScore === 'number' && (chip.reviewLlm as any).overallScore > 0)
                      )
                    );
                  const chipAxes = chipHasScores
                    ? buildRadarAxes(chip.reviewPipeline as any, chip.reviewLlm as any)
                    : [];
                  const chipArchetype = chipAxes.length > 0
                    ? getPedagogicalArchetype(chipAxes, (chip.reviewLlm as any)?.archetype)
                    : null;

                  const chipTitles =
                    (chip.chapterTitles && chip.chapterTitles.length > 0
                      ? chip.chapterTitles
                      : liveTitlesByEdition[chip.edition]) ?? [];
                  const chipFocus = resolveTutorialFocus({
                    repoProfile: chipProfile,
                    reviewLlm: chip.reviewLlm,
                    chapterTitles: chipTitles,
                    isWebDoc,
                  });
                  const chipFocusText = formatFocusText(chipFocus);

                  const showLanguageSwitcher =
                    !isChipNativeWebMirror &&
                    (group.variants.length > 1 ||
                      group.variants.some((v) => (v.item.processedDocsCount ?? 0) > 0));

                  return (
                    <div
                      key={group.rootId}
                      onClick={() => setSelectedEditionKey(chip.edition)}
                      className={cn(
                        'group rounded-xl border p-3 sm:p-3.5 flex flex-col justify-between gap-2.5 transition-all cursor-pointer relative',
                        isSelected
                          ? 'border-theme-primary/80 bg-theme-primary/[0.04] shadow-xs ring-1 ring-theme-primary/25'
                          : 'border-theme-border/60 bg-theme-bg/60 hover:bg-theme-surface/70 hover:border-theme-primary/30'
                      )}
                    >
                      <div className="space-y-1.5">
                        <div className="flex items-center justify-between gap-2">
                          <div className="flex items-center gap-2 min-w-0 flex-1">
                            <span className={cn('p-1 rounded-md shrink-0 border', toneClass)}>
                              <Icon className="w-3.5 h-3.5" />
                            </span>
                            <span
                              className="font-sans font-semibold text-xs sm:text-sm text-theme-foreground truncate"
                              title={displayLabel}
                            >
                              {displayLabel}
                            </span>
                            {chipArchetype && (
                              <span
                                className="inline-flex items-center h-5 px-1.5 rounded text-micro leading-none font-sans font-medium bg-theme-surface/80 text-theme-muted border border-theme-border/50 shrink-0"
                                title={chipArchetype.desc}
                              >
                                {chipArchetype.label}
                              </span>
                            )}
                          </div>

                          <div className="flex items-center gap-1.5 shrink-0">
                            {chip.isSaved && (
                              <span className="inline-flex items-center gap-0.5 text-micro font-sans font-medium text-emerald-600 dark:text-emerald-400 shrink-0">
                                <Check className="w-3 h-3 stroke-[2.5]" />
                                <span>{m.shelf_in_personal_project()}</span>
                              </span>
                            )}
                            {isSelected && (
                              <span className="inline-flex items-center gap-0.5 h-5 px-1.5 rounded text-micro leading-none font-sans font-semibold bg-theme-primary text-theme-primary-fg shadow-2xs shrink-0">
                                <Check className="w-2.5 h-2.5 stroke-[3]" />
                                <span>{m.edition_state_selected()}</span>
                              </span>
                            )}
                          </div>
                        </div>

                        {chipFocusText && (
                          <p
                            className="text-xs text-theme-muted font-sans line-clamp-2 leading-relaxed"
                            title={chipFocusText}
                          >
                            {chipFocusText}
                          </p>
                        )}
                      </div>

                      <div className="flex items-center justify-between gap-2 text-caption text-theme-muted font-mono pt-2 border-t border-theme-border/35">
                        <div className="flex items-center gap-1.5 min-w-0 flex-wrap">
                          {chip.chapterCount > 0 && (
                            <span className="shrink-0">
                              {m.common_count_chapters({ count: chip.chapterCount })}
                            </span>
                          )}
                          {isFullyTranscribed ? (
                            !isChipNativeWebMirror && (
                              <>
                                {chip.chapterCount > 0 && (
                                  <span className="text-theme-border/60">·</span>
                                )}
                                <span className="shrink-0">
                                  {readingProgress > 0
                                    ? m.tutorial_reading_progress({ progress: readingProgress })
                                    : m.tutorial_unread()}
                                </span>
                                {readingProgress > 0 && (
                                  <div className="w-10 h-1 bg-theme-surface rounded-full overflow-hidden border border-theme-border/40 inline-block align-middle shrink-0">
                                    <div
                                      className="h-full bg-theme-primary rounded-full transition-all"
                                      style={{ width: `${Math.min(Math.max(readingProgress, 0), 100)}%` }}
                                    />
                                  </div>
                                )}
                              </>
                            )
                          ) : isTranscribing ? (
                            <>
                              <span className="text-theme-border/60">·</span>
                              <span className="text-amber-500 font-sans font-medium text-micro inline-flex items-center gap-1 shrink-0">
                                <RotateCw className="w-3 h-3 animate-spin" />
                                {m.tutorial_transcribed_progress({
                                  done: chip.processedDocsCount,
                                  total: chip.chapterCount,
                                })}
                              </span>
                            </>
                          ) : (
                            <>
                              <span className="text-theme-border/60">·</span>
                              <span className="text-sky-500 font-sans font-medium text-micro inline-flex items-center gap-1 shrink-0">
                                <FileText className="w-3 h-3" />
                                {m.tutorial_untranscribed_badge()}
                              </span>
                            </>
                          )}

                          {!chip.isSaved && (
                            <>
                              <span className="text-theme-border/60">·</span>
                              <span
                                className={cn(
                                  'font-sans text-micro font-medium shrink-0',
                                  chipFee > 0 ? 'text-amber-500' : 'text-emerald-600 dark:text-emerald-400'
                                )}
                              >
                                {chipFee > 0
                                  ? m.shelf_fee_card_badge({ count: chipFee })
                                  : m.shelf_fee_free_badge()}
                              </span>
                            </>
                          )}
                        </div>

                        <div
                          className="flex items-center gap-1.5 shrink-0"
                          onClick={(e) => e.stopPropagation()}
                        >
                          {chip.hasUpdate && (
                            <span
                              className="w-2 h-2 rounded-full bg-amber-500 animate-pulse shrink-0"
                              title={m.dashboard_upstream_has_update()}
                            />
                          )}
                          {showLanguageSwitcher && (
                            <EditionLanguageSwitcher
                              owner={repo.owner}
                              repo={repo.repo}
                              repoDisplayTitle={cleanTitle}
                              variants={group.variants}
                              activeVariant={activeVariant}
                              onSelectEdition={(editionKey) => setSelectedEditionKey(editionKey)}
                              onVariantCreated={(newChip) => {
                                setLiveEditions((prev) => {
                                  const seed =
                                    prev && prev.length > 0 ? prev : displayEditions;
                                  return [
                                    ...seed.filter(
                                      (c) => c.id !== newChip.id && c.edition !== newChip.edition,
                                    ),
                                    newChip,
                                  ];
                                });
                                if (newChip.chapterTitles && newChip.chapterTitles.length > 0) {
                                  setLiveTitlesByEdition((prev) => ({
                                    ...prev,
                                    [newChip.edition]: newChip.chapterTitles!,
                                  }));
                                }
                                setSelectedEditionKey(newChip.edition);
                                syncLiveEditionsFromServer();
                              }}
                            />
                          )}
                        </div>
                      </div>
                    </div>
                  );
                })}

                {onCreateEdition && !isWebDoc && (
                  <button
                    type="button"
                    onClick={() => {
                      onOpenChange(false);
                      onCreateEdition(repo.owner, repo.repo);
                    }}
                    title={`${m.edition_banner_title()} · ${m.edition_banner_subtitle()}`}
                    className="flex flex-col items-center justify-center text-center gap-1.5 rounded-xl border border-dashed border-theme-border/80 hover:border-theme-primary/50 bg-theme-surface/25 hover:bg-theme-primary/[0.06] p-3 min-h-[104px] transition-all cursor-pointer group"
                  >
                    <span className="inline-flex items-center gap-1.5 text-xs font-sans font-semibold text-theme-foreground group-hover:text-theme-primary transition-colors">
                      <span className="inline-flex items-center justify-center w-5 h-5 rounded-md bg-theme-primary/12 dark:bg-theme-primary/15 text-theme-primary border border-theme-primary/25 group-hover:bg-theme-primary group-hover:text-theme-primary-fg transition-colors">
                        <Plus className="w-3.5 h-3.5" />
                      </span>
                      <span>{m.edition_chips_custom_create()}</span>
                      <ArrowRight className="w-3 h-3 opacity-60 group-hover:opacity-100 group-hover:translate-x-0.5 transition-all" />
                    </span>
                    <span className="text-micro font-sans text-theme-muted max-w-[260px] leading-relaxed">
                      {m.edition_banner_title()}
                    </span>
                  </button>
                )}
              </div>
            </div>
              );
            }

            return (
              <div className="px-3 py-2 rounded-xl bg-theme-bg/60 border border-theme-border/50 flex items-center justify-between gap-2 flex-wrap text-xs">
                <div className="flex items-center gap-2 flex-wrap">
                  <span className="font-mono text-micro font-semibold text-theme-foreground flex items-center gap-1.5">
                    <Layers className="w-3.5 h-3.5 text-theme-primary" />
                    <span>{activeFocus.customEditionLabel || effectiveEditionLabel || m.version_trial_current_badge()}</span>
                  </span>
                  {(activeFocus.scopeKind === 'thematic' || (activeFocus.scopeKind === 'subdir' && activeFocus.scopePath)) && (
                    <span className="inline-flex items-center h-5 px-2 rounded-md text-micro leading-none font-sans font-medium bg-theme-primary/10 text-theme-primary border border-theme-primary/20 shrink-0">
                      {resolveScopeBadge(activeFocus)?.label}
                    </span>
                  )}
                  <div className="inline-flex items-center gap-1.5 h-5 px-2 rounded-md bg-theme-surface border border-theme-border/70 text-micro leading-none text-theme-foreground/90 font-mono shadow-2xs shrink-0">
                    {isWebDoc ? (
                      <Globe className="w-3 h-3 text-sky-500 shrink-0" />
                    ) : (
                      <GitBranch className="w-3 h-3 text-theme-primary/80 shrink-0" />
                    )}
                    <span className="font-semibold">
                      {isWebDoc ? m.web_doc_snapshot() : effectiveBranch}
                    </span>
                    {effectiveCommitSha && (
                      <span className="text-theme-primary font-medium">@{effectiveCommitSha.slice(0, 7)}</span>
                    )}
                    {effectiveDate && (
                      <>
                        <span className="text-theme-border/70 select-none">·</span>
                        <span className="text-theme-muted font-normal">{formatDate(effectiveDate)}</span>
                      </>
                    )}
                  </div>
                </div>
              </div>
            );
          })()}

          {effectiveRelay && effectiveRelay.done < effectiveRelay.total && (
            <div className="p-4 rounded-xl bg-theme-bg/60 border border-theme-border/50 space-y-3">
              <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3">
                <div className="space-y-1 min-w-0">
                  <div className="flex items-center gap-2 flex-wrap">
                    <Users className="w-4 h-4 text-theme-primary shrink-0" />
                    <span className="font-mono text-xs font-semibold text-theme-foreground">
                      {m.notification_type_relay_open()}
                    </span>
                    <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md bg-theme-primary/[0.08] text-theme-primary border border-theme-primary/30 text-micro font-mono font-bold">
                      {m.dashboard_relay_tag({ done: effectiveRelay.done, total: effectiveRelay.total })}
                    </span>
                    {effectiveRelay.inProgress > 0 && (
                      <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md bg-amber-500/10 text-amber-500 border border-amber-500/20 text-micro font-sans font-medium">
                        <span className="w-1.5 h-1.5 rounded-full bg-amber-500 animate-pulse" />
                        {m.relay_chapters_in_progress({ count: effectiveRelay.inProgress })}
                      </span>
                    )}
                  </div>
                  <p className="text-micro text-theme-muted font-sans">
                    {m.relay_claim_desc()}
                  </p>
                </div>

                {effectiveRelay.done < effectiveRelay.total && onOpenRelayWorkbench && (
                  <button
                    type="button"
                    onClick={() => {
                      onOpenChange(false);
                      onOpenRelayWorkbench(effectiveRelayRepo);
                    }}
                    className="inline-flex items-center justify-center gap-1.5 px-3.5 py-1.5 rounded-lg bg-theme-primary text-theme-primary-fg text-xs font-sans font-bold hover:brightness-110 active:scale-95 transition-all shadow-2xs cursor-pointer shrink-0"
                  >
                    <span>{m.dashboard_join_relay()}</span>
                    <ArrowRight className="w-3.5 h-3.5" />
                  </button>
                )}
              </div>

              <div className="space-y-2 pt-2 border-t border-theme-border/40">
                <div className="flex items-center justify-between text-micro font-mono text-theme-muted">
                  <span>
                    {m.relay_book_progress({ done: effectiveRelay.done, total: effectiveRelay.total })}
                    {effectiveRelay.total > 0 && ` (${formatProgressPercent(effectiveRelay.done, effectiveRelay.total)}%)`}
                  </span>
                  {effectiveRelay.participants && effectiveRelay.participants.length > 0 && (
                    <div className="flex items-center gap-1.5">
                      <span>{m.relay_participants_count({ count: effectiveRelay.participants.length })}</span>
                      <RelayAvatarStack participants={effectiveRelay.participants} size="xs" />
                    </div>
                  )}
                </div>

                <div className="h-2 w-full rounded-full bg-theme-surface border border-theme-border/40 overflow-hidden">
                  <div
                    className="h-full rounded-full bg-theme-primary/80 transition-all"
                    style={{
                      width: `${formatProgressPercent(effectiveRelay.done, effectiveRelay.total)}%`,
                    }}
                  />
                </div>
              </div>
            </div>
          )}

          {localizedDescription ? (
            <div className="space-y-1.5">
              <p className="text-xs font-mono text-theme-muted uppercase tracking-wider">{m.tutorial_detail_intro()}</p>
              <p className="text-sm sm:text-base text-theme-foreground/90 leading-relaxed font-sans">
                {localizedDescription}
              </p>
            </div>
          ) : null}
        </DialogPanel>

        {showInsufficientGuidance && (
          <div className="shrink-0 px-6 py-3 border-t border-theme-border/50 bg-theme-bg/30">
            {isRelayInProgress ? (
              <div className="p-4 rounded-2xl bg-theme-primary/[0.04] border border-theme-primary/30 space-y-3">
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span className="p-1 rounded-md bg-theme-primary/10 text-theme-primary border border-theme-primary/20">
                      <Sparkles className="w-3.5 h-3.5" />
                    </span>
                    <span className="font-semibold text-xs text-theme-foreground">{m.shelf_relay_exemption_title()}</span>
                    {gap > 0 && (
                      <span className="text-micro font-mono text-amber-500 font-medium">
                        {m.shelf_balance_gap({ count: gap })}
                      </span>
                    )}
                  </div>
                  <button
                    type="button"
                    onClick={() => setShowInsufficientGuidance(false)}
                    className="p-1 rounded-md text-theme-muted hover:text-theme-foreground hover:bg-theme-surface transition-colors cursor-pointer"
                  >
                    <X className="w-3.5 h-3.5" />
                  </button>
                </div>
                <p className="text-xs text-theme-muted leading-relaxed">
                  {m.shelf_relay_exemption_desc()}
                </p>
                <div className="pt-2 border-t border-theme-border/40 flex items-center justify-between gap-3 flex-wrap">
                  <p className="text-micro text-theme-muted font-mono">
                    {m.shelf_confirm_relay_progress({
                      done: effectiveRelay?.done ?? selectedChip?.processedDocsCount ?? repo.processedDocsCount ?? 0,
                      total: effectiveRelay?.total ?? selectedChip?.chapterCount ?? repo.chapterCount ?? 0,
                      percent: Math.round(
                        ((effectiveRelay?.done ?? selectedChip?.processedDocsCount ?? 0) /
                          Math.max(1, effectiveRelay?.total ?? selectedChip?.chapterCount ?? 1)) *
                          100
                      ),
                    })}
                  </p>
                  {onOpenRelayWorkbench && (
                    <button
                      type="button"
                      onClick={() => {
                        onOpenChange(false);
                        onOpenRelayWorkbench(effectiveRelayRepo);
                      }}
                      className="px-3.5 py-1.5 rounded-lg bg-theme-primary hover:bg-theme-primary/90 text-theme-primary-fg font-sans font-bold text-xs transition-all cursor-pointer shadow-2xs flex items-center gap-1.5"
                    >
                      <Users className="w-3.5 h-3.5" />
                      <span>{m.shelf_relay_action_btn()}</span>
                    </button>
                  )}
                </div>
              </div>
            ) : (
              <div className="p-4 rounded-2xl bg-amber-500/[0.04] border border-amber-500/30 space-y-3">
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span className="p-1 rounded-md bg-amber-500/10 text-amber-500 border border-amber-500/20">
                      <Zap className="w-3.5 h-3.5" />
                    </span>
                    <span className="font-semibold text-xs text-theme-foreground">{m.shelf_complete_earn_title()}</span>
                    {gap > 0 && (
                      <span className="text-micro font-mono text-amber-500 font-medium">
                        {m.shelf_balance_gap({ count: gap })}
                      </span>
                    )}
                  </div>
                  <button
                    type="button"
                    onClick={() => setShowInsufficientGuidance(false)}
                    className="p-1 rounded-md text-theme-muted hover:text-theme-foreground hover:bg-theme-surface transition-colors cursor-pointer"
                  >
                    <X className="w-3.5 h-3.5" />
                  </button>
                </div>
                <p className="text-xs text-theme-muted leading-relaxed">
                  {m.shelf_complete_earn_desc()}
                </p>

                {trendingRecommendations.length > 0 && (
                  <div className="space-y-1.5 pt-1">
                    <p className="text-micro font-mono text-theme-muted flex items-center gap-1">
                      <Sparkles className="w-3 h-3 text-amber-500" />
                      <span>{m.shelf_trending_recommendations_title()}</span>
                    </p>
                    <div className="flex flex-wrap gap-2">
                      {trendingRecommendations.slice(0, 3).map((t) => (
                        <button
                          key={`${t.owner}/${t.repo}`}
                          type="button"
                          onClick={() => {
                            onOpenChange(false);
                            onStartImport?.(`https://github.com/${t.owner}/${t.repo}`);
                          }}
                          className="px-2.5 py-1.5 rounded-lg bg-theme-surface hover:bg-theme-bg border border-theme-border/70 hover:border-amber-500/50 text-xs font-mono text-theme-foreground flex items-center gap-1.5 transition-all cursor-pointer group"
                        >
                          <Sparkles className="w-3 h-3 text-amber-500 shrink-0" />
                          <span className="font-semibold truncate max-w-[140px]">{t.owner}/{t.repo}</span>
                          <span className="text-micro text-theme-muted font-normal">★ {formatCompactNumber(t.stars)}</span>
                        </button>
                      ))}
                    </div>
                  </div>
                )}

                <div className="pt-2 border-t border-theme-border/40 flex items-center justify-between gap-3 flex-wrap">
                  {onSelectTab && (
                    <button
                      type="button"
                      onClick={() => {
                        onOpenChange(false);
                        onSelectTab('review');
                      }}
                      className="text-micro font-medium text-theme-primary hover:underline cursor-pointer"
                    >
                      {m.shelf_action_relay_square()} →
                    </button>
                  )}
                  {onStartImport && (
                    <button
                      type="button"
                      onClick={() => {
                        onOpenChange(false);
                        onStartImport();
                      }}
                      className="ml-auto px-3.5 py-1.5 rounded-lg bg-amber-500 hover:bg-amber-600 text-white font-sans font-bold text-xs transition-all cursor-pointer shadow-2xs flex items-center gap-1.5"
                    >
                      <Plus className="w-3.5 h-3.5" />
                      <span>{m.shelf_action_import_new()}</span>
                    </button>
                  )}
                </div>
              </div>
            )}
          </div>
        )}

        <DialogFooter className="shrink-0 p-4 sm:px-7 border-t border-theme-border/60 bg-theme-bg/40 flex items-center justify-between sm:justify-between gap-3">
          <button
            type="button"
            onClick={() => onOpenChange(false)}
            className="px-4 py-2 sm:px-5 sm:py-2.5 rounded-xl border border-theme-border text-xs sm:text-sm font-sans text-theme-muted hover:text-theme-foreground hover:bg-theme-surface transition-colors cursor-pointer"
          >
            {m.common_close()}
          </button>

          <div className="flex items-center gap-2 sm:gap-2.5 flex-wrap">
            {onToggleFavorite && (
              <button
                type="button"
                onClick={() => onToggleFavorite(repo)}
                title={
                  repo.isFavorited ? m.dashboard_unfavorite_action() : m.dashboard_favorite_action()
                }
                className={`px-3.5 sm:px-4 py-2 sm:py-2.5 rounded-xl border font-sans font-medium text-xs sm:text-sm transition-all cursor-pointer flex items-center gap-1.5 ${
                  repo.isFavorited
                    ? 'border-amber-500/30 bg-amber-500/10 text-amber-500 hover:bg-amber-500/15'
                    : 'border-theme-border text-theme-muted hover:text-theme-foreground hover:bg-theme-surface'
                }`}
              >
                <Star
                  className={`w-3.5 h-3.5 shrink-0 ${
                    repo.isFavorited ? 'text-amber-500 fill-amber-500/20' : 'text-theme-muted/60'
                  }`}
                />
                <span>{repo.isFavorited ? m.dashboard_favorited() : m.dashboard_favorite()}</span>
              </button>
            )}

            {!activeTargetIsSaved && onToggleSave && (
              <span className="hidden sm:inline-block text-micro font-mono text-theme-muted mr-1 select-none">
                {fee > 0 ? m.shelf_fee_hint_consume({ count: fee }) : m.shelf_fee_free_badge()}
              </span>
            )}

            {activeTargetIsSaved ? (
              <button
                type="button"
                disabled
                aria-disabled="true"
                className="px-4 sm:px-5 py-2 sm:py-2.5 rounded-xl border border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 font-sans font-bold text-xs sm:text-sm flex items-center gap-1.5 cursor-not-allowed opacity-90 select-none"
              >
                <Check className="w-3.5 h-3.5 stroke-[2.5]" />
                <span>{m.shelf_in_personal_project()}</span>
              </button>
            ) : onToggleSave ? (
              <button
                type="button"
                disabled={isSaving}
                title={fee > 0 ? m.shelf_confirm_fee_required({ count: fee }) : undefined}
                onClick={async () => {
                  if (isSaving || saveLockRef.current) return;
                  if (fee > 0) {
                    if (!hasEnoughBalance) {
                      setShowInsufficientGuidance((prev) => !prev);
                      return;
                    }
                    setShowConfirmJoin(true);
                    return;
                  }
                  await handleToggleSaveClick();
                }}
                className="px-4 sm:px-5 py-2 sm:py-2.5 rounded-xl border border-theme-primary/40 bg-theme-primary/10 hover:bg-theme-primary/20 text-theme-primary font-sans font-bold text-xs sm:text-sm transition-all cursor-pointer flex items-center gap-1.5 disabled:opacity-60 disabled:cursor-not-allowed"
              >
                {isSaving ? <RotateCw className="w-3.5 h-3.5 animate-spin" /> : <Plus className="w-3.5 h-3.5 stroke-[2.5]" />}
                <span>{m.shelf_join_free()}</span>
              </button>
            ) : null}

            <Link
              href={effectiveDocUrl}
              onClick={() => onOpenChange(false)}
              className="px-6 py-2 sm:py-2.5 rounded-xl bg-theme-primary hover:bg-theme-primary/90 text-theme-primary-fg font-sans font-bold text-xs sm:text-sm transition-all cursor-pointer shadow-md flex items-center gap-2 group"
            >
              <BookOpen className="w-4 h-4" />
              <span>
                {effectiveProgress > 0 ? m.dashboard_continue() : m.dashboard_read_doc()}
                {(() => {
                  const groups = effectiveEditions ? groupEditionsByPedagogy(effectiveEditions) : [];
                  const activeGroup = selectedChip
                    ? groups.find((g) => g.variants.some((v) => v.item.id === selectedChip.id))
                    : undefined;
                  const activeVariant = selectedChip
                    ? activeGroup?.variants.find((v) => v.item.id === selectedChip.id)
                    : undefined;
                  const hasMultiLangs = Boolean(activeGroup && activeGroup.variants.length > 1);
                  const hasMultiGroups = groups.length > 1;
                  if (hasMultiGroups && effectiveEditionLabel) {
                    return hasMultiLangs && activeVariant
                      ? ` (${effectiveEditionLabel} · ${activeVariant.shortLabel})`
                      : ` (${effectiveEditionLabel})`;
                  }
                  if (hasMultiLangs && activeVariant) {
                    return ` (${activeVariant.shortLabel})`;
                  }
                  return '';
                })()}
              </span>
              <ArrowRight className="w-4 h-4 group-hover:translate-x-0.5 transition-transform" />
            </Link>
          </div>
        </DialogFooter>
      </DialogPopup>
    </Dialog>

    <ConfirmDialog
      open={showConfirmJoin}
      onOpenChange={setShowConfirmJoin}
      title={m.shelf_confirm_dialog_title()}
      description={`${
        effectiveEditions && effectiveEditions.length > 1 && activeTargetLabel
          ? `「${activeTargetLabel}」· `
          : ''
      }${m.shelf_confirm_fee_required({ count: fee })}。${m.shelf_confirm_free_read_hint()}`}
      confirmText={m.shelf_confirm_btn_confirm()}
      cancelText={m.shelf_confirm_btn_cancel()}
      variant="primary"
      onConfirm={async () => {
        await handleToggleSaveClick();
      }}
    />
  </>
  );
}
