'use client';

import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import type React from 'react';
import { Loader2, RotateCcw, Sparkles } from 'lucide-react';
import { api } from '@/lib/api/client';
import { useImportWizardStore, wizardSetters } from '@/lib/stores/import-wizard-store';
import { useModalStore } from '@/lib/stores/modal-store';
import { UpstreamErrorNotice } from '@/components/common/UpstreamErrorNotice';
import { resolveUpstreamErrorPresentation } from '@/lib/llm-gateway/upstream-error-ui';
import type { ReorganizePacing } from '@/lib/constants';
import { stripPhaseSuffix } from '@/engine/tree-batch-utils';
import * as m from '@/paraglide/messages';
import type { WorkbenchOutlineCategory } from './editor/OutlineCategoryBlock';
import { shouldShowAiExpand } from './ai-expand-eligibility';
import {
  buildChapterSubOptions,
  type LearnerArchetype,
  type ReorganizeOptions,
} from './workbench-reorganize-config';

const TEXTAREA_MIN_HEIGHT_PX = 60;
const TEXTAREA_MAX_HEIGHT_PX = 128;

export interface ReorganizeCustomComposerProps {
  disabled?: boolean;
  canUndoReorganize?: boolean;
  onUndoReorganize?: () => void;
  onReorganize?: (options: ReorganizeOptions) => void;
  onPendingPromptChange?: (draft: string | null) => void;
}

interface PendingPresetMeta {
  prompt: string;
  pacing?: ReorganizePacing;
  learnerArchetype?: LearnerArchetype;
}

function stripChapterPrefix(title: string): string {
  const trimmed = title.trim();
  const colonIdx = trimmed.indexOf('：');
  const asciiColonIdx = trimmed.indexOf(':');
  const idx =
    colonIdx >= 0 && asciiColonIdx >= 0
      ? Math.min(colonIdx, asciiColonIdx)
      : Math.max(colonIdx, asciiColonIdx);
  if (idx > 0 && idx < 16 && idx < trimmed.length - 1) {
    return trimmed.slice(idx + 1).trim();
  }
  return trimmed;
}

export function ReorganizeCustomComposer({
  disabled = false,
  canUndoReorganize = false,
  onUndoReorganize,
  onReorganize,
  onPendingPromptChange,
}: ReorganizeCustomComposerProps): React.JSX.Element {
  const storePrompt = useImportWizardStore((s) => s.customPrompt);
  const customOutline = useImportWizardStore((s) => s.customOutline);
  const scoutData = useImportWizardStore((s) => s.scoutData);
  const category = useImportWizardStore((s) => s.category);
  const selectedTags = useImportWizardStore((s) => s.selectedTags);
  const selectedPrefix = useImportWizardStore((s) => s.selectedPrefix);
  const targetLanguage = useImportWizardStore((s) => s.targetLanguage);

  const [customInput, setCustomInput] = useState(() => storePrompt);
  const [expandedDraft, setExpandedDraft] = useState<string | null>(null);
  const [expandedLabel, setExpandedLabel] = useState('');
  const [lastExpandedPrompt, setLastExpandedPrompt] = useState('');
  const [draftBeforeAdopt, setDraftBeforeAdopt] = useState<string | null>(null);
  const [isExpanding, setIsExpanding] = useState(false);
  const [expandError, setExpandError] = useState<unknown>(null);
  const [isFocused, setIsFocused] = useState(false);
  const [isComposing, setIsComposing] = useState(false);
  const [selectionLength, setSelectionLength] = useState(0);
  const [pendingPresetMeta, setPendingPresetMeta] = useState<PendingPresetMeta | null>(null);

  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const expandAbortRef = useRef<AbortController | null>(null);
  const prevStorePromptRef = useRef(storePrompt);
  const onPendingPromptChangeRef = useRef(onPendingPromptChange);
  onPendingPromptChangeRef.current = onPendingPromptChange;

  useEffect(() => {
    if (prevStorePromptRef.current !== storePrompt) {
      prevStorePromptRef.current = storePrompt;
      setCustomInput(storePrompt);
      setPendingPresetMeta(null);
      setExpandedDraft(null);
      setDraftBeforeAdopt(null);
      setExpandError(null);
      setExpandedLabel('');
      if (!storePrompt.trim()) {
        setLastExpandedPrompt('');
      }
    }
  }, [storePrompt]);

  useEffect(() => {
    onPendingPromptChangeRef.current?.(expandedDraft ?? customInput);
  }, [customInput, expandedDraft]);

  useEffect(() => {
    return () => {
      expandAbortRef.current?.abort();
      onPendingPromptChangeRef.current?.(null);
    };
  }, []);

  useLayoutEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    el.style.height = 'auto';
    el.style.height = `${Math.min(Math.max(el.scrollHeight, TEXTAREA_MIN_HEIGHT_PX), TEXTAREA_MAX_HEIGHT_PX)}px`;
  }, [customInput]);

  const chapterOptions = useMemo(
    () => buildChapterSubOptions(customOutline as WorkbenchOutlineCategory[]),
    [customOutline],
  );

  const recommendedDirections = useMemo(() => {
    const items: Array<{
      id: string;
      label: string;
      prompt: string;
      meta?: { pacing?: ReorganizePacing; learnerArchetype?: LearnerArchetype };
      selectToken?: string;
      truncate?: boolean;
    }> = [
      {
        id: 'core',
        label: m.workbench_custom_chip_core_label(),
        prompt: m.workbench_custom_chip_core_prompt(),
        meta: { pacing: 'compact', learnerArchetype: 'architecture_overview' },
      },
      {
        id: 'deep',
        label: m.workbench_custom_chip_deep_label(),
        prompt: m.workbench_custom_chip_deep_prompt(),
        meta: { pacing: 'detailed', learnerArchetype: 'deep_dive_internals' },
      },
      {
        id: 'analogy',
        label: m.workbench_custom_chip_analogy_label(),
        prompt: m.workbench_custom_chip_analogy_prompt(),
        selectToken: m.workbench_custom_chip_analogy_token(),
      },
    ];

    const topChapter = chapterOptions[0];
    if (topChapter) {
      const cleanTitle = stripChapterPrefix(stripPhaseSuffix(topChapter.label));
      items.push({
        id: 'chapter',
        label: m.workbench_custom_chip_chapter_label({ title: cleanTitle }),
        prompt: topChapter.payload.customPrompt,
        meta: {
          pacing: topChapter.payload.pacing,
          learnerArchetype: topChapter.payload.learnerArchetype,
        },
        truncate: true,
      });
    }

    return items;
  }, [chapterOptions]);

  const syncSelectionLength = (el?: HTMLTextAreaElement | null) => {
    const target = el ?? textareaRef.current;
    if (!target) {
      setSelectionLength(0);
      return;
    }
    setSelectionLength(Math.max(0, (target.selectionEnd ?? 0) - (target.selectionStart ?? 0)));
  };

  const canAiExpand =
    !disabled &&
    shouldShowAiExpand({
      text: customInput,
      selectionLength,
      isComposing,
      isExpanding,
      hasExpandedDraft: expandedDraft !== null,
      lastExpandedPrompt,
      hasOutline: customOutline.length > 0,
    });

  const resetExpansionUi = () => {
    setExpandedDraft(null);
    setDraftBeforeAdopt(null);
    setExpandError(null);
    setExpandedLabel('');
  };

  const handleAiExpand = async () => {
    if (!canAiExpand) return;

    expandAbortRef.current?.abort();
    const controller = new AbortController();
    expandAbortRef.current = controller;

    setIsExpanding(true);
    setExpandedDraft(null);
    setExpandError(null);

    try {
      const outlinePayload = (customOutline as WorkbenchOutlineCategory[])
        .slice(0, 60)
        .map((cat) => ({
          partTitle: cat.partTitle ? cat.partTitle.slice(0, 150) : undefined,
          title: (cat.title || cat.name || '').slice(0, 200),
          files: Array.isArray(cat.files)
            ? cat.files
                .map((file) => (file.path || file.shortTitle || '').slice(0, 300))
                .filter(Boolean)
                .slice(0, 8)
            : [],
        }))
        .filter((cat) => cat.title.length > 0);

      const repoSlug =
        scoutData?.owner && scoutData?.repo ? `${scoutData.owner}/${scoutData.repo}` : '';

      const data = await api.post<{
        ok: boolean;
        shortLabel?: string;
        expandedPrompt: string;
      }>(
        '/api/ai/expand-outline-prompt',
        {
          userInput: customInput.slice(0, 1000),
          repoSlug: repoSlug.slice(0, 200),
          domain: (category || '').slice(0, 100),
          tags: selectedTags.slice(0, 20).map((t) => t.slice(0, 60)),
          scopePrefix: (selectedPrefix || '').slice(0, 300),
          targetLanguage,
          outline: outlinePayload,
          categoryIntent: 'general',
        },
        {
          signal: controller.signal,
          toastOnError: false,
        },
      );

      if (!data?.expandedPrompt) {
        setExpandError(new Error(m.workbench_reorganize_expand_failed()));
        return;
      }

      const expanded = data.expandedPrompt.trim();
      setExpandedDraft(expanded);
      setExpandedLabel(data.shortLabel?.trim() || '');
      setLastExpandedPrompt(expanded);
    } catch (err: unknown) {
      if (err instanceof Error && err.name === 'AbortError') return;
      console.warn('[ReorganizeCustomComposer] AI expand failed:', err);
      setExpandError(err ?? new Error(m.workbench_reorganize_expand_failed()));
    } finally {
      if (expandAbortRef.current === controller) {
        setIsExpanding(false);
      }
    }
  };

  const handleAdoptExpanded = () => {
    if (!expandedDraft) return;
    setDraftBeforeAdopt(customInput);
    setCustomInput(expandedDraft);
    setPendingPresetMeta(null);
    setExpandedDraft(null);
    setExpandError(null);
    requestAnimationFrame(() => {
      textareaRef.current?.focus();
    });
  };

  const handleDiscardExpanded = () => {
    setExpandedDraft(null);
    setExpandError(null);
  };

  const handleRestoreDraft = () => {
    if (draftBeforeAdopt === null) return;
    setCustomInput(draftBeforeAdopt);
    setDraftBeforeAdopt(null);
    setExpandError(null);
    requestAnimationFrame(() => {
      textareaRef.current?.focus();
    });
  };

  const handleSubmit = (overridePrompt?: string) => {
    if (disabled || isExpanding) return;
    const finalPrompt = (overridePrompt ?? expandedDraft ?? customInput).trim();
    if (!finalPrompt) return;

    const matchedMeta =
      pendingPresetMeta && pendingPresetMeta.prompt === finalPrompt
        ? {
            pacing: pendingPresetMeta.pacing,
            learnerArchetype: pendingPresetMeta.learnerArchetype,
          }
        : undefined;

    resetExpansionUi();
    setPendingPresetMeta(null);
    wizardSetters.setCustomPrompt(finalPrompt);
    onReorganize?.({
      customPrompt: finalPrompt,
      ...matchedMeta,
    });
  };

  const handleClear = () => {
    if (disabled || isExpanding) return;
    expandAbortRef.current?.abort();
    setCustomInput('');
    setPendingPresetMeta(null);
    setLastExpandedPrompt('');
    resetExpansionUi();
    setSelectionLength(0);
    if (storePrompt) {
      wizardSetters.setCustomPrompt('');
    }
    requestAnimationFrame(() => {
      textareaRef.current?.focus();
    });
  };

  const handleDirectionClick = (item: (typeof recommendedDirections)[number]) => {
    if (disabled || isExpanding) return;
    setExpandedDraft(null);
    setExpandError(null);
    setDraftBeforeAdopt(null);
    setCustomInput(item.prompt);
    setPendingPresetMeta(item.meta ? { prompt: item.prompt, ...item.meta } : null);
    requestAnimationFrame(() => {
      const el = textareaRef.current;
      if (!el) return;
      el.focus();
      if (item.selectToken) {
        const idx = item.prompt.indexOf(item.selectToken);
        if (idx >= 0) {
          el.setSelectionRange(idx, idx + item.selectToken.length);
          setSelectionLength(item.selectToken.length);
          return;
        }
      }
      const end = item.prompt.length;
      el.setSelectionRange(end, end);
      setSelectionLength(0);
    });
  };

  const trimmedInput = customInput.trim();
  const trimmedStore = storePrompt.trim();
  const isApplied = Boolean(trimmedStore) && trimmedInput === trimmedStore;
  const isDirty = trimmedInput !== trimmedStore;
  const canSubmit = Boolean(trimmedInput) && !disabled && !isExpanding;

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between gap-2 select-none">
        <div className="flex items-center gap-2 min-w-0">
          <Sparkles size={13} className="text-theme-muted shrink-0" />
          <span className="text-xs font-sans font-medium text-theme-foreground truncate">
            {m.workbench_custom_section_title()}
          </span>
          {isApplied && !isDirty && (
            <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded-full border border-emerald-500/30 bg-emerald-500/10 text-micro font-sans text-emerald-600 dark:text-emerald-400 leading-none shrink-0">
              <span className="w-1.5 h-1.5 rounded-full bg-emerald-500 shrink-0" />
              <span>{m.workbench_custom_bar_active_badge()}</span>
            </span>
          )}
        </div>

        {canUndoReorganize && onUndoReorganize && (
          <button
            type="button"
            disabled={disabled || isExpanding}
            onClick={onUndoReorganize}
            className="inline-flex items-center gap-1 text-caption font-sans text-theme-muted hover:text-theme-foreground transition-colors cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed shrink-0"
          >
            <RotateCcw size={11} className="shrink-0" />
            <span>{m.workbench_reorganize_undo()}</span>
          </button>
        )}
      </div>

      <div
        className={`rounded-xl border p-3 bg-theme-bg transition-all shadow-2xs ${
          isFocused
            ? 'border-theme-foreground/35'
            : isApplied && !isDirty
              ? 'border-theme-border'
              : 'border-theme-border/80 hover:border-theme-border'
        }`}
      >
        <textarea
          ref={textareaRef}
          rows={3}
          disabled={disabled || isExpanding}
          value={customInput}
          onFocus={() => {
            setIsFocused(true);
            syncSelectionLength();
          }}
          onBlur={() => setIsFocused(false)}
          onCompositionStart={() => setIsComposing(true)}
          onCompositionEnd={(e) => {
            setIsComposing(false);
            syncSelectionLength(e.currentTarget);
          }}
          onSelect={(e) => syncSelectionLength(e.currentTarget)}
          onChange={(e) => {
            const nextVal = e.currentTarget.value;
            setCustomInput(nextVal);
            if (pendingPresetMeta && nextVal.trim() !== pendingPresetMeta.prompt) {
              setPendingPresetMeta(null);
            }
            syncSelectionLength(e.currentTarget);
          }}
          onKeyUp={(e) => {
            if (e.key === 'Escape' || e.key === 'Enter') return;
            syncSelectionLength(e.currentTarget);
          }}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing && !isComposing) {
              e.preventDefault();
              handleSubmit();
            }
          }}
          placeholder={m.workbench_custom_bar_placeholder()}
          className="w-full bg-transparent text-xs font-sans leading-relaxed text-theme-foreground placeholder:text-theme-muted/55 resize-none outline-none custom-scrollbar disabled:opacity-50"
        />

        <div className="flex items-center justify-between gap-2 pt-2 mt-1.5 border-t border-theme-border/40">
          <div className="flex items-center gap-2 min-w-0">
            {(canAiExpand || isExpanding) && expandedDraft === null ? (
              <button
                type="button"
                disabled={isExpanding}
                onClick={() => {
                  void handleAiExpand();
                }}
                className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md border border-theme-border bg-theme-surface/70 text-micro font-sans font-medium text-theme-foreground hover:bg-theme-surface transition-colors cursor-pointer disabled:cursor-wait shrink-0"
              >
                {isExpanding ? (
                  <>
                    <Loader2 size={11} className="animate-spin shrink-0" />
                    <span>{m.workbench_reorganize_ai_expanding()}</span>
                  </>
                ) : (
                  <>
                    <Sparkles size={11} className="shrink-0 text-theme-muted" />
                    <span>{m.workbench_reorganize_ai_expand()}</span>
                  </>
                )}
              </button>
            ) : draftBeforeAdopt !== null && expandedDraft === null ? (
              <button
                type="button"
                disabled={disabled || isExpanding}
                onClick={handleRestoreDraft}
                className="text-micro font-sans text-theme-muted hover:text-theme-foreground transition-colors cursor-pointer disabled:opacity-40"
              >
                {m.workbench_reorganize_expand_restore()}
              </button>
            ) : (
              <span className="text-micro font-sans text-theme-muted/65 truncate select-none">
                {m.workbench_custom_bar_short_hint()}
              </span>
            )}
          </div>

          <div className="flex items-center gap-2 shrink-0">
            {(customInput.length > 0 || storePrompt.length > 0) && (
              <button
                type="button"
                disabled={disabled || isExpanding}
                onClick={handleClear}
                aria-label={m.workbench_custom_bar_clear_aria()}
                className="text-micro font-sans text-theme-muted hover:text-theme-foreground transition-colors cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed"
              >
                {m.workbench_editor_clear_prompt()}
              </button>
            )}

            {canSubmit && !(isApplied && !isDirty) && (
              <button
                type="button"
                disabled={!canSubmit}
                onClick={() => handleSubmit()}
                className="px-2.5 py-1 bg-theme-primary text-theme-primary-fg font-sans font-medium text-micro rounded-lg hover:opacity-90 active:scale-95 transition-all shrink-0 cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed"
              >
                {m.workbench_custom_bar_submit()}
              </button>
            )}
          </div>
        </div>
      </div>

      {expandedDraft !== null && (
        <div className="rounded-xl border border-theme-border bg-theme-bg p-3 space-y-2 shadow-2xs animate-in fade-in duration-150">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-1.5 min-w-0">
              <Sparkles size={12} className="text-theme-muted shrink-0" />
              <span className="text-micro font-medium text-theme-foreground">
                {m.workbench_reorganize_expand_preview_label()}
              </span>
              {expandedLabel && (
                <span className="text-micro text-theme-muted border border-theme-border/60 bg-theme-surface/60 rounded-full px-2 py-0.5 truncate max-w-[140px]">
                  {expandedLabel}
                </span>
              )}
            </div>
            <div className="flex items-center gap-1.5">
              <button
                type="button"
                onClick={handleDiscardExpanded}
                className="px-2 py-0.5 text-micro font-sans rounded-md text-theme-muted hover:text-theme-foreground hover:bg-theme-surface transition-colors cursor-pointer"
              >
                {m.workbench_reorganize_expand_discard()}
              </button>
              <button
                type="button"
                onClick={handleAdoptExpanded}
                className="px-2 py-0.5 text-micro font-medium rounded-md border border-theme-border bg-theme-surface/70 text-theme-foreground hover:bg-theme-surface transition-colors cursor-pointer"
              >
                {m.workbench_custom_bar_adopt_edit()}
              </button>
              <button
                type="button"
                disabled={disabled}
                onClick={() => handleSubmit(expandedDraft)}
                className="px-2.5 py-0.5 text-micro font-medium rounded-md bg-theme-primary text-theme-primary-fg hover:opacity-90 transition-opacity cursor-pointer disabled:opacity-40"
              >
                {m.workbench_custom_bar_adopt_submit()}
              </button>
            </div>
          </div>
          <p className="text-xs font-sans leading-relaxed text-theme-foreground/90 whitespace-pre-wrap max-h-32 overflow-y-auto custom-scrollbar">
            {expandedDraft}
          </p>
        </div>
      )}

      {Boolean(expandError) && (() => {
        const isOffline = typeof navigator !== 'undefined' && !navigator.onLine;
        const retryExpand = () => {
          void handleAiExpand();
        };
        return (
          <UpstreamErrorNotice
            variant="inline"
            isOffline={isOffline}
            error={resolveUpstreamErrorPresentation(expandError, {
              offline: isOffline,
              fallbackTitle: m.workbench_reorganize_expand_failed(),
              fallbackDesc: m.common_retry_later(),
            })}
            onRetry={retryExpand}
            onModelSwitched={retryExpand}
            onOpenPreferencesModal={() => useModalStore.getState().openPreferencesModal('llm')}
            onOpenApiKeyModal={() =>
              useModalStore.getState().openApiKeyModal({
                onCompleted: retryExpand,
              })
            }
          />
        );
      })()}

      {expandedDraft === null && recommendedDirections.length > 0 && (
        <div className="space-y-2">
          <div className="text-micro font-sans text-theme-muted select-none">
            {m.workbench_custom_recommended_title()}
          </div>
          <div className="flex flex-wrap gap-1.5">
            {recommendedDirections.map((item) => {
              const isDirectionActive = trimmedInput === item.prompt.trim();
              return (
                <button
                  key={item.id}
                  type="button"
                  disabled={disabled || isExpanding}
                  onClick={() => handleDirectionClick(item)}
                  title={item.prompt}
                  className={`px-2.5 py-1 rounded-lg border text-caption font-sans transition-all cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed ${
                    item.truncate ? 'max-w-full truncate' : ''
                  } ${
                    isDirectionActive
                      ? 'border-theme-foreground/35 bg-theme-surface text-theme-foreground font-medium shadow-2xs'
                      : 'border-theme-border/70 bg-theme-bg/60 text-theme-muted hover:text-theme-foreground hover:border-theme-foreground/30 hover:bg-theme-bg'
                  }`}
                >
                  {item.label}
                </button>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
}
