'use client';

import React, { useState } from 'react';
import { ChevronLeft, ChevronRight, GitBranch, PanelRightOpen } from 'lucide-react';
import type { ChapterSpineStep } from '@/lib/docs/chapter-spine';
import { useCodeDrawerStore } from '@/lib/stores/code-drawer-store';

export interface ExecutionSpineStepperProps {
  owner: string;
  repo: string;
  gitSha?: string | null;
  steps: ChapterSpineStep[];
}

export function ExecutionSpineStepper({
  owner,
  repo,
  gitSha,
  steps,
}: ExecutionSpineStepperProps) {
  const [activeIdx, setActiveIdx] = useState(0);
  const [expanded, setExpanded] = useState(false);

  if (steps.length < 2) {
    return null;
  }

  const current = steps[activeIdx] ?? steps[0];

  const scrollToAnchor = (step: ChapterSpineStep) => {
    if (typeof document === 'undefined') return;
    const escapedKey = CSS.escape(step.anchorKey);
    const el =
      document.querySelector<HTMLElement>(`[data-anchor-key="${escapedKey}"]`) ||
      document.querySelector<HTMLElement>(`[data-filename="${CSS.escape(step.filePath)}"]`);
    if (el) {
      el.scrollIntoView({ behavior: 'smooth', block: 'center' });
    }
  };

  const openInDrawer = (step: ChapterSpineStep) => {
    useCodeDrawerStore.getState().openDrawer({
      owner,
      repo,
      sha: gitSha || undefined,
      filePath: step.filePath,
      startLine: step.startLine ?? undefined,
      endLine: step.endLine ?? undefined,
      symbol: step.symbol ?? undefined,
    });
  };

  const selectStep = (idx: number, shouldScroll: boolean) => {
    const bounded = Math.max(0, Math.min(steps.length - 1, idx));
    setActiveIdx(bounded);
    if (shouldScroll) {
      scrollToAnchor(steps[bounded]);
    }
  };

  const lineBadge = current.startLine
    ? `L${current.startLine}${current.endLine && current.endLine !== current.startLine ? `-L${current.endLine}` : ''}`
    : '';

  return (
    <div className="mb-5 rounded-xl border border-theme-border/70 bg-theme-surface/60 px-3.5 py-2.5 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <button
          type="button"
          onClick={() => setExpanded((v) => !v)}
          className="inline-flex items-center gap-2 min-w-0 text-left text-theme-foreground hover:text-theme-primary transition-colors cursor-pointer"
        >
          <GitBranch className="w-3.5 h-3.5 text-theme-primary shrink-0" />
          <span className="font-mono font-semibold text-caption shrink-0">
            {activeIdx + 1}/{steps.length}
          </span>
          <span className="font-mono text-caption truncate">
            {current.fileName}
            {current.symbol ? `#${current.symbol}` : ''}
          </span>
          {lineBadge && (
            <span className="font-mono text-micro px-1.5 py-0.5 rounded bg-theme-primary/10 text-theme-primary shrink-0">
              {lineBadge}
            </span>
          )}
        </button>

        <div className="flex items-center gap-1 shrink-0">
          <button
            type="button"
            disabled={activeIdx <= 0}
            onClick={() => selectStep(activeIdx - 1, true)}
            aria-label="Previous spine step"
            className="p-1 rounded-md border border-theme-border/70 bg-theme-bg text-theme-muted hover:text-theme-foreground disabled:opacity-40 transition-colors cursor-pointer disabled:cursor-not-allowed"
          >
            <ChevronLeft className="w-3.5 h-3.5" />
          </button>
          <button
            type="button"
            disabled={activeIdx >= steps.length - 1}
            onClick={() => selectStep(activeIdx + 1, true)}
            aria-label="Next spine step"
            className="p-1 rounded-md border border-theme-border/70 bg-theme-bg text-theme-muted hover:text-theme-foreground disabled:opacity-40 transition-colors cursor-pointer disabled:cursor-not-allowed"
          >
            <ChevronRight className="w-3.5 h-3.5" />
          </button>
          <button
            type="button"
            onClick={() => openInDrawer(current)}
            title={current.filePath}
            className="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-theme-border/70 bg-theme-bg hover:border-theme-primary/50 text-theme-foreground hover:text-theme-primary font-mono text-caption transition-colors cursor-pointer"
          >
            <PanelRightOpen className="w-3.5 h-3.5" />
            <span>{current.fileName}</span>
          </button>
        </div>
      </div>

      {expanded && (
        <div className="mt-2.5 pt-2.5 border-t border-theme-border/50 flex flex-wrap gap-1.5">
          {steps.map((step, idx) => {
            const isActive = idx === activeIdx;
            const range = step.startLine
              ? `L${step.startLine}${step.endLine && step.endLine !== step.startLine ? `-${step.endLine}` : ''}`
              : '';
            return (
              <button
                key={step.anchorKey}
                type="button"
                onClick={() => selectStep(idx, true)}
                title={step.sectionHeading ? `${step.sectionHeading} — ${step.filePath}` : step.filePath}
                className={`inline-flex items-center gap-1.5 px-2 py-1 rounded-lg border font-mono text-micro transition-colors cursor-pointer ${
                  isActive
                    ? 'border-theme-primary/60 bg-theme-primary/10 text-theme-primary font-semibold'
                    : 'border-theme-border/60 bg-theme-bg/60 text-theme-muted hover:text-theme-foreground hover:border-theme-border'
                }`}
              >
                <span>{idx + 1}.</span>
                <span>
                  {step.fileName}
                  {step.symbol ? `#${step.symbol}` : ''}
                </span>
                {range && <span className="opacity-75">{range}</span>}
              </button>
            );
          })}
        </div>
      )}
    </div>
  );
}
