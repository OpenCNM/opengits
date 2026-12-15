'use client';

import React, { useState } from 'react';
import { Compass, RotateCw, History, ChevronDown } from 'lucide-react';
import { Popover, PopoverTrigger, PopoverPopup } from '@/components/ui/popover';
import type { CleanChapterItem, TutorialStyleSpectrum } from '@/lib/tutorial-focus';
import { cn } from '@/lib/utils';
import * as m from '@/paraglide/messages';
import {
  AXES_ORDER,
  getAxisConfig,
  type RadarAxis,
} from './utils/radarGeometry';
import {
  useRadarProfile,
  buildRadarAxes,
  getPedagogicalArchetype,
  type UseRadarProfileProps,
} from './hooks/useRadarProfile';

export {
  AXES_ORDER,
  getAxisConfig,
  buildRadarAxes,
  getPedagogicalArchetype,
  type RadarAxis,
};

export interface ReviewHistoryDisplayItem {
  id: string;
  timestamp: string;
  trigger: 'owner_manual' | 'platform_patrol' | 'initial_publish' | string;
  previousScore?: number;
  newScore: number;
  reason?: string;
  operatorRole?: string;
  model?: string;
}

export interface RepoScoreRadarScopeBadge {
  key: string;
  label: string;
  highlight?: boolean;
}

export interface RepoScoreRadarPanelProps extends UseRadarProfileProps {
  editionLabel?: string;
  customAngle?: string | null;
  focusSummary?: string | null;
  scopeBadges?: RepoScoreRadarScopeBadge[];
  spectrum?: TutorialStyleSpectrum | null;
  chapters?: CleanChapterItem[];
  className?: string;
  compact?: boolean;
  reReviewRemaining?: number;
  onReReview?: () => void;
  isReReviewing?: boolean;
  reviewHistory?: ReviewHistoryDisplayItem[];
  pendingReview?: boolean;
}

const DEFAULT_VISIBLE_CHAPTERS = 5;

function SpectrumRow({
  leftLabel,
  rightLabel,
  position,
}: {
  leftLabel: string;
  rightLabel: string;
  position: number;
}) {
  const clamped = Math.max(10, Math.min(90, Math.round(position)));
  const leansLeft = clamped <= 42;
  const leansRight = clamped >= 58;

  return (
    <div className="flex items-center gap-2 text-micro font-sans">
      <span
        className={cn(
          'w-14 text-right truncate shrink-0 transition-colors',
          leansLeft ? 'text-theme-foreground font-medium' : 'text-theme-muted'
        )}
        title={leftLabel}
      >
        {leftLabel}
      </span>

      <div className="relative flex-1 h-1.5 rounded-full bg-theme-border/60">
        <span
          aria-hidden="true"
          className="absolute top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 w-px h-2.5 bg-theme-border"
        />
        <span
          aria-hidden="true"
          className="absolute top-1/2 -translate-x-1/2 -translate-y-1/2 size-2.5 rounded-full bg-theme-primary ring-2 ring-theme-bg shadow-2xs transition-all duration-300"
          style={{ left: `${clamped}%` }}
        />
      </div>

      <span
        className={cn(
          'w-14 text-left truncate shrink-0 transition-colors',
          leansRight ? 'text-theme-foreground font-medium' : 'text-theme-muted'
        )}
        title={rightLabel}
      >
        {rightLabel}
      </span>
    </div>
  );
}

export function RepoScoreRadarPanel({
  reviewPipeline,
  reviewLlm,
  recScore,
  editionLabel,
  customAngle,
  focusSummary,
  scopeBadges,
  spectrum,
  chapters,
  className,
  compact = true,
  reReviewRemaining,
  onReReview,
  isReReviewing = false,
  reviewHistory,
  pendingReview = false,
}: RepoScoreRadarPanelProps) {
  const [showHistory, setShowHistory] = useState(false);
  const [angleExpanded, setAngleExpanded] = useState(false);
  const [chaptersExpanded, setChaptersExpanded] = useState(false);

  const historyList = Array.isArray(reviewHistory) ? reviewHistory : [];
  const chapterList = Array.isArray(chapters) ? chapters : [];
  const trimmedAngle = customAngle?.trim() || null;
  const isExpandableAngle = Boolean(trimmedAngle && trimmedAngle.length > 90);

  const {
    hasScores,
    archetype,
    intentAlignment,
    breakdownItems,
    boundaryNote,
    takeaways,
  } = useRadarProfile({
    reviewPipeline,
    reviewLlm,
  });

  if (!hasScores && !pendingReview && !spectrum && chapterList.length === 0 && !trimmedAngle && !focusSummary) {
    return null;
  }

  const highlight = hasScores ? (reviewLlm?.coreHighlight || reviewLlm?.summary) : undefined;
  const audience = hasScores ? reviewLlm?.targetAudience : undefined;
  const visibleChapters = chaptersExpanded
    ? chapterList
    : chapterList.slice(0, DEFAULT_VISIBLE_CHAPTERS);
  const hasHiddenChapters = chapterList.length > DEFAULT_VISIBLE_CHAPTERS;
  const hasLeftColumn = Boolean(spectrum || chapterList.length > 0);
  const displayScore = typeof recScore === 'number' && recScore > 0 ? Math.round(recScore) : null;

  return (
    <div
      className={cn(
        compact
          ? 'p-3 sm:p-3.5 rounded-xl bg-theme-bg/60 border border-theme-border/50 space-y-3 font-sans'
          : 'p-4 sm:p-5 rounded-2xl bg-theme-bg/60 border border-theme-border/50 space-y-4 font-sans',
        className
      )}
    >
      <div
        className={cn(
          'flex items-center justify-between gap-2 flex-wrap',
          compact ? 'pb-2 border-b border-theme-border/30' : 'pb-3 border-b border-theme-border/40'
        )}
      >
        <div className="flex items-center gap-2 flex-wrap">
          <p className="text-xs font-mono text-theme-muted uppercase tracking-wider flex items-center gap-1.5">
            <Compass className="w-3.5 h-3.5 text-theme-primary" />
            <span>{m.radar_profile_title()}</span>
          </p>
          {editionLabel && (
            <span className="inline-flex items-center font-mono text-micro leading-none h-5 px-2 rounded-md bg-theme-surface text-theme-foreground/85 border border-theme-border/70 font-medium shrink-0">
              {editionLabel}
            </span>
          )}
          {scopeBadges?.map((badge) => (
            <span
              key={badge.key}
              className={cn(
                'inline-flex items-center font-sans text-micro leading-none h-5 px-2 rounded-md border shrink-0',
                badge.highlight
                  ? 'bg-theme-surface text-theme-foreground/80 border-theme-border/60 font-medium'
                  : 'bg-theme-surface text-theme-muted border-theme-border/60 font-normal'
              )}
            >
              {badge.label}
            </span>
          ))}
        </div>

        <div className="flex items-center gap-1.5 shrink-0 flex-wrap">
          {hasScores ? (
            <>
              {displayScore != null && breakdownItems.length > 0 ? (
                <Popover>
                  <PopoverTrigger
                    type="button"
                    className="inline-flex items-center gap-1 h-5 px-2 rounded-md text-micro leading-none font-mono border border-theme-border bg-theme-surface hover:bg-theme-border/20 text-theme-foreground/85 shadow-2xs transition-colors cursor-pointer shrink-0"
                    title={m.radar_score_breakdown_title()}
                  >
                    <span>{displayScore}</span>
                    <ChevronDown className="w-2.5 h-2.5 text-theme-muted" />
                  </PopoverTrigger>
                  <PopoverPopup
                    side="bottom"
                    align="end"
                    sideOffset={6}
                    className="w-72 max-w-[calc(100vw-2rem)] rounded-xl bg-theme-bg border border-theme-border/80 shadow-xl p-3 space-y-2 z-[120]"
                  >
                    <div className="flex items-center justify-between pb-1.5 border-b border-theme-border/40 text-micro font-mono text-theme-muted">
                      <span>{m.radar_score_breakdown_title()}</span>
                      <span className="font-bold text-theme-foreground">{displayScore}</span>
                    </div>
                    <div className="space-y-2">
                      {breakdownItems.map((item) => (
                        <div key={item.key} className="space-y-0.5">
                          <div className="flex items-center justify-between text-xs font-sans">
                            <span className="text-theme-foreground/90 font-medium">{item.label}</span>
                            <span className="font-mono font-bold text-theme-foreground">{item.score}</span>
                          </div>
                          <div className="h-1 w-full rounded-full bg-theme-border/50 overflow-hidden">
                            <div
                              className="h-full rounded-full bg-theme-primary/80"
                              style={{ width: `${item.score}%` }}
                            />
                          </div>
                          {item.comment && (
                            <p className="text-micro text-theme-muted leading-snug">{item.comment}</p>
                          )}
                        </div>
                      ))}
                    </div>
                  </PopoverPopup>
                </Popover>
              ) : displayScore != null ? (
                <span className="inline-flex items-center h-5 px-2 rounded-md text-micro leading-none font-mono border border-theme-border bg-theme-surface text-theme-foreground/80 shadow-2xs shrink-0">
                  {displayScore}
                </span>
              ) : null}
            </>
          ) : pendingReview ? (
            <span className="h-5 px-2 rounded-md text-micro leading-none font-sans font-medium bg-amber-500/10 text-amber-500 border border-amber-500/20 shadow-2xs inline-flex items-center gap-1 shrink-0">
              <RotateCw className="w-2.5 h-2.5 animate-spin" />
              <span>{m.radar_status_evaluating()}</span>
            </span>
          ) : null}
        </div>
      </div>

      <div
        className={cn(
          'grid grid-cols-1 items-stretch',
          hasLeftColumn && 'md:grid-cols-12',
          compact ? 'gap-3 sm:gap-4' : 'gap-5'
        )}
      >
        {hasLeftColumn && (
          <div className={cn('md:col-span-5 flex flex-col', compact ? 'gap-2.5' : 'gap-3.5')}>
            {spectrum && (
              <div className="rounded-lg bg-theme-surface/65 border border-theme-border/45 px-2.5 py-2 space-y-2 shrink-0">
                <div className="text-micro font-mono text-theme-muted uppercase tracking-wider">
                  {m.radar_spectrum_title()}
                </div>
                <div className="space-y-1.5">
                  <SpectrumRow
                    leftLabel={m.radar_spectrum_scope_left()}
                    rightLabel={m.radar_spectrum_scope_right()}
                    position={spectrum.scope}
                  />
                  <SpectrumRow
                    leftLabel={m.radar_spectrum_lens_left()}
                    rightLabel={m.radar_spectrum_lens_right()}
                    position={spectrum.lens}
                  />
                  <SpectrumRow
                    leftLabel={m.radar_spectrum_pacing_left()}
                    rightLabel={m.radar_spectrum_pacing_right()}
                    position={spectrum.pacing}
                  />
                </div>
              </div>
            )}

            {chapterList.length > 0 && (
              <div className="flex-1 flex flex-col justify-between rounded-lg bg-theme-surface/55 border border-theme-border/45 px-2.5 py-2 space-y-1.5">
                <div className="space-y-1.5">
                  <div className="flex items-center justify-between text-micro font-mono text-theme-muted">
                    <span className="uppercase tracking-wider">{m.radar_chapters_title()}</span>
                    <span>{m.common_count_chapters({ count: chapterList.length })}</span>
                  </div>
                  <ol
                    className={cn(
                      'space-y-1',
                      chaptersExpanded && 'max-h-40 overflow-y-auto custom-scrollbar pr-1'
                    )}
                  >
                    {visibleChapters.map((ch, idx) => (
                      <li
                        key={`${ch.index}-${idx}`}
                        className="flex items-baseline gap-1.5 text-xs font-sans leading-snug min-w-0"
                        title={ch.title}
                      >
                        <span className="font-mono text-micro font-semibold text-theme-primary/90 shrink-0">
                          {ch.index}
                        </span>
                        <span className="text-theme-foreground/85 truncate">{ch.title}</span>
                      </li>
                    ))}
                  </ol>
                </div>
                {hasHiddenChapters && (
                  <button
                    type="button"
                    onClick={() => setChaptersExpanded((prev) => !prev)}
                    className="self-start text-micro font-sans text-theme-muted hover:text-theme-primary transition-colors cursor-pointer pt-0.5"
                  >
                    {chaptersExpanded
                      ? m.radar_chapters_collapse()
                      : m.radar_chapters_expand({ count: chapterList.length })}
                  </button>
                )}
              </div>
            )}
          </div>
        )}

        <div className={cn(hasLeftColumn ? 'md:col-span-7' : 'col-span-1', compact ? 'space-y-2' : 'space-y-2.5')}>
          {!hasScores && pendingReview && (
            <p className="text-xs text-theme-muted leading-relaxed font-sans flex items-center gap-1.5">
              <RotateCw className="w-3 h-3 animate-spin text-amber-500 shrink-0" />
              <span>{m.radar_evaluating_desc()}</span>
            </p>
          )}

          {hasScores && !trimmedAngle && !focusSummary && !highlight && !audience && !boundaryNote && archetype.desc && (
            <p className="text-xs text-theme-muted leading-relaxed font-sans line-clamp-2">
              {archetype.desc}
            </p>
          )}

          {(trimmedAngle || focusSummary || takeaways.length > 0 || highlight || audience || boundaryNote) && (
            <div className={cn(compact ? 'space-y-1.5' : 'space-y-2')}>
              {trimmedAngle && (
                <div
                  role={isExpandableAngle ? 'button' : undefined}
                  tabIndex={isExpandableAngle ? 0 : undefined}
                  onClick={isExpandableAngle ? () => setAngleExpanded((v) => !v) : undefined}
                  onKeyDown={
                    isExpandableAngle
                      ? (e) => {
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault();
                            setAngleExpanded((v) => !v);
                          }
                        }
                      : undefined
                  }
                  title={trimmedAngle}
                  className={cn(
                    'rounded-lg bg-theme-surface/80 border border-theme-primary/25 text-xs leading-relaxed',
                    compact ? 'px-2.5 py-1.5' : 'p-2.5 rounded-xl',
                    isExpandableAngle && 'cursor-pointer hover:border-theme-primary/45 transition-colors'
                  )}
                >
                  <div className={cn(!angleExpanded && 'line-clamp-3')}>
                    <span className="inline-flex items-center h-5 px-1.5 mr-1.5 rounded text-micro leading-none font-bold bg-theme-primary/15 text-theme-primary select-none align-middle">
                      {m.radar_angle_badge()}
                    </span>
                    {intentAlignment && (
                      <span
                        className="inline-flex items-center h-5 px-1.5 mr-1.5 rounded text-micro leading-none font-mono font-semibold bg-theme-bg border border-theme-border/70 text-theme-foreground/85 select-none align-middle"
                        title={intentAlignment.comment}
                      >
                        {m.radar_intent_alignment_badge({ score: intentAlignment.score })}
                      </span>
                    )}
                    <span className="font-medium text-theme-foreground/95">{trimmedAngle}</span>
                  </div>
                </div>
              )}

              {focusSummary && (
                <div
                  className={cn(
                    'rounded-lg bg-theme-surface/80 border border-theme-border/50 text-xs leading-relaxed',
                    compact ? 'px-2.5 py-1.5' : 'p-2.5 rounded-xl'
                  )}
                >
                  <span className="inline-flex items-center h-5 px-1.5 mr-1.5 rounded text-micro leading-none font-bold bg-theme-primary/10 text-theme-primary select-none align-middle">
                    {m.radar_focus_badge()}
                  </span>
                  <span className="font-medium text-theme-foreground/90">{focusSummary}</span>
                </div>
              )}

              {takeaways.length > 0 && (
                <div
                  className={cn(
                    'rounded-lg bg-theme-surface/80 border border-theme-border/50 text-xs leading-relaxed',
                    compact ? 'px-2.5 py-1.5' : 'p-2.5 rounded-xl'
                  )}
                >
                  <span className="inline-flex items-center h-5 px-1.5 mr-1.5 rounded text-micro leading-none font-bold bg-theme-primary/10 text-theme-primary select-none align-middle">
                    {m.radar_takeaways_badge()}
                  </span>
                  <span className="font-medium text-theme-foreground/90">
                    {takeaways.join(' · ')}
                  </span>
                </div>
              )}

              {highlight && (
                <div
                  className={cn(
                    'rounded-lg bg-theme-surface/80 border border-theme-border/50 text-xs leading-relaxed',
                    compact ? 'px-2.5 py-1.5' : 'p-2.5 rounded-xl'
                  )}
                >
                  <span className="inline-flex items-center h-5 px-1.5 mr-1.5 rounded text-micro leading-none font-bold bg-theme-primary/10 text-theme-primary select-none align-middle">
                    {m.radar_highlight_badge()}
                  </span>
                  <span className="font-medium text-theme-foreground/90">{highlight}</span>
                </div>
              )}

              {audience && (
                <div
                  className={cn(
                    'rounded-lg bg-theme-surface/80 border border-theme-border/50 text-xs leading-relaxed',
                    compact ? 'px-2.5 py-1.5' : 'p-2.5 rounded-xl'
                  )}
                >
                  <span className="inline-flex items-center h-5 px-1.5 mr-1.5 rounded text-micro leading-none font-bold bg-theme-bg border border-theme-border text-theme-muted select-none align-middle">
                    {m.radar_audience_badge()}
                  </span>
                  <span className="font-medium text-theme-foreground/80">{audience}</span>
                </div>
              )}

              {boundaryNote && (
                <div
                  className={cn(
                    'rounded-lg bg-theme-bg/70 border border-theme-border/50 text-xs leading-relaxed',
                    compact ? 'px-2.5 py-1.5' : 'p-2.5 rounded-xl'
                  )}
                  title={boundaryNote}
                >
                  <div className="line-clamp-2">
                    <span className="inline-flex items-center h-5 px-1.5 mr-1.5 rounded text-micro leading-none font-bold bg-theme-surface border border-theme-border/70 text-theme-muted select-none align-middle">
                      {m.radar_boundary_badge()}
                    </span>
                    <span className="text-theme-muted">{boundaryNote}</span>
                  </div>
                </div>
              )}
            </div>
          )}

          {(onReReview || historyList.length > 0) && (
            <div className="pt-2 border-t border-theme-border/40 text-xs space-y-2">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <span className="text-micro text-theme-muted font-sans">
                    {m.radar_re_review_hint()}
                  </span>
                  {historyList.length > 0 && (
                    <button
                      type="button"
                      onClick={() => setShowHistory((prev) => !prev)}
                      className="inline-flex items-center gap-1 text-micro font-sans text-theme-muted hover:text-theme-foreground bg-theme-surface px-1.5 py-0.5 rounded border border-theme-border/50 hover:border-theme-border transition-colors cursor-pointer"
                      title={m.radar_history_tooltip()}
                    >
                      <History className="w-2.5 h-2.5" />
                      <span>{m.radar_history_count({ count: historyList.length })}</span>
                      <ChevronDown className={cn('w-2.5 h-2.5 transition-transform', showHistory && 'rotate-180')} />
                    </button>
                  )}
                </div>

                {onReReview && (
                  <button
                    type="button"
                    onClick={onReReview}
                    disabled={isReReviewing || (typeof reReviewRemaining === 'number' && reReviewRemaining <= 0)}
                    title={
                      typeof reReviewRemaining === 'number' && reReviewRemaining <= 0
                        ? m.radar_re_review_depleted()
                        : m.radar_re_review_prompt_tooltip({ remaining: reReviewRemaining ?? 3 })
                    }
                    className="px-2.5 py-1 rounded-lg text-micro font-sans font-medium transition-colors border border-theme-border/60 bg-theme-surface hover:bg-theme-primary/10 hover:border-theme-primary/30 text-theme-muted hover:text-theme-primary disabled:opacity-40 disabled:cursor-not-allowed inline-flex items-center gap-1.5 shadow-2xs cursor-pointer shrink-0"
                  >
                    {isReReviewing ? (
                      <>
                        <RotateCw className="w-3 h-3 animate-spin text-theme-primary" />
                        <span>{m.radar_re_reviewing()}</span>
                      </>
                    ) : (
                      <>
                        <RotateCw className="w-3 h-3" />
                        <span>{m.radar_re_review_btn({ remaining: reReviewRemaining ?? 3 })}</span>
                      </>
                    )}
                  </button>
                )}
              </div>

              {showHistory && historyList.length > 0 && (
                <div className="p-2 rounded-lg bg-theme-bg/80 border border-theme-border/60 text-micro font-sans space-y-1.5 max-h-40 overflow-y-auto custom-scrollbar animate-in fade-in duration-200">
                  <div className="text-theme-muted font-medium text-micro pb-1 border-b border-theme-border/30 flex justify-between items-center">
                    <span>{m.radar_history_title()}</span>
                    <span>{m.radar_history_total({ count: historyList.length })}</span>
                  </div>
                  {historyList.map((item) => {
                    const isOwner = item.trigger === 'owner_manual';
                    const dateStr = item.timestamp
                      ? new Date(item.timestamp).toLocaleString(undefined, {
                          month: 'numeric',
                          day: 'numeric',
                          hour: '2-digit',
                          minute: '2-digit',
                        })
                      : '';
                    return (
                      <div key={item.id} className="flex flex-col gap-0.5 py-1 border-b border-theme-border/20 last:border-b-0">
                        <div className="flex items-center justify-between text-micro">
                          <span className="flex items-center gap-1.5">
                            <span
                              className={cn(
                                'px-1 py-0.5 rounded font-bold text-micro',
                                isOwner
                                  ? 'bg-theme-primary/15 text-theme-primary'
                                  : 'bg-theme-surface border border-theme-border text-theme-muted'
                              )}
                            >
                              {isOwner ? m.radar_history_owner() : m.radar_history_system()}
                            </span>
                            <span className="font-semibold text-theme-foreground">
                              {typeof item.previousScore === 'number' ? `${m.radar_score_points({ score: item.previousScore })} → ` : ''}
                              {m.radar_score_points({ score: item.newScore })}
                            </span>
                          </span>
                          <span className="text-theme-muted text-micro">{dateStr}</span>
                        </div>
                        {item.reason && (
                          <div className="text-theme-muted text-micro pl-1 leading-tight line-clamp-1">
                            {m.radar_reason_prefix()}{item.reason}
                          </div>
                        )}
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
