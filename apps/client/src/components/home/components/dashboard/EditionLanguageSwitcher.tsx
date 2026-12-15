'use client';

import React, { useMemo, useState } from 'react';
import { Globe, Languages, Plus, Check, ChevronDown, Loader2, ArrowRight } from 'lucide-react';
import { Popover, PopoverTrigger, PopoverPopup } from '@/components/ui/popover';
import { toastManager } from '@/components/ui/toast';
import { ENGINE_CONFIG } from '@/lib/config';
import type { EditionChip } from '@/lib/home-data';
import {
  TRANSLATABLE_LANGUAGES,
  COMMON_TRANSLATION_LANGUAGE_CODES,
  type LanguageVariantEntry,
} from '@/lib/edition-languages';
import {
  buildEditionDocUrl,
  isByokMissingError,
  isTranslationCreationInFlight,
  pendingTranslationDockId,
  promptApiKeyForTranslation,
  requestEditionTranslation,
} from '@/lib/translate-edition-client';
import { useTutorialDockStore } from '@/lib/stores/transcription-dock-store';
import { cn } from '@/lib/utils';
import * as m from '@/paraglide/messages';

export interface EditionLanguageSwitcherProps {
  owner: string;
  repo: string;
  repoDisplayTitle: string;
  variants: LanguageVariantEntry<EditionChip>[];
  activeVariant: LanguageVariantEntry<EditionChip>;
  onSelectEdition: (editionKey: string) => void;
  onVariantCreated: (newChip: EditionChip) => void;
}

function isVariantTranscribing(variant: LanguageVariantEntry<EditionChip>): boolean {
  const total = variant.item.chapterCount ?? 0;
  const done = variant.item.processedDocsCount ?? 0;
  if (total <= 0 || done >= total) return false;
  return done > 0 || !variant.isOriginal;
}

export function EditionLanguageSwitcher({
  owner,
  repo,
  repoDisplayTitle,
  variants,
  activeVariant,
  onSelectEdition,
  onVariantCreated,
}: EditionLanguageSwitcherProps) {
  const [open, setOpen] = useState(false);
  const [pendingTargetLang, setPendingTargetLang] = useState<string | null>(null);
  const [showAllLangs, setShowAllLangs] = useState(false);
  const [submitting, setSubmitting] = useState(false);

  const dockTutorials = useTutorialDockStore((s) => s.tutorials);

  const canonicalVariant = variants.find((v) => v.isOriginal) ?? variants[0];

  const remainingLanguages = useMemo(() => {
    const existingCodes = new Set(variants.map((v) => v.langCode.toLowerCase()));
    return TRANSLATABLE_LANGUAGES.filter((lang) => !existingCodes.has(lang.code.toLowerCase()));
  }, [variants]);

  const isAlreadyCreatingLang = (langCode: string) => {
    if (!canonicalVariant) return false;
    const pendingId = pendingTranslationDockId(canonicalVariant.item.id, langCode);
    return (
      isTranslationCreationInFlight(canonicalVariant.item.id, langCode) ||
      dockTutorials.some((t) => t.id === pendingId && t.isCreating)
    );
  };
  const hasAnyPendingCreation = canonicalVariant
    ? remainingLanguages.some((l) => isAlreadyCreatingLang(l.code))
    : false;

  const visibleTargetLanguages = useMemo(() => {
    if (showAllLangs) return remainingLanguages;
    const common = remainingLanguages.filter((l) => COMMON_TRANSLATION_LANGUAGE_CODES.has(l.code));
    return common.length > 0 ? common : remainingLanguages;
  }, [remainingLanguages, showAllLangs]);

  const hasMoreLanguages =
    !showAllLangs && remainingLanguages.length > visibleTargetLanguages.length;

  const startFullTranslation = async (targetLanguage: string) => {
    if (submitting || !canonicalVariant) return;
    setSubmitting(true);
    try {
      const res = await requestEditionTranslation({
        owner,
        repo,
        repoDisplayTitle,
        sourceRepositoryId: canonicalVariant.item.id,
        targetLanguage,
        estimatedChapterCount: activeVariant.item.chapterCount || 1,
        seedDock: true,
      });

      const baseChip = canonicalVariant.item;
      const newChip: EditionChip = {
        id: res.repositoryId,
        edition: res.edition,
        label: res.label || baseChip.label,
        presetId: baseChip.presetId,
        isDefault: false,
        isSaved: true,
        progress: 0,
        chapterCount: res.chapterCount || baseChip.chapterCount,
        processedDocsCount: res.processedDocsCount,
        shelfFeeEstimate: 0,
        docUrl: buildEditionDocUrl(owner, repo, res.edition),
        createdAt: new Date().toISOString(),
        updatedAt: new Date().toISOString(),
        transcriptionModels: baseChip.transcriptionModels,
        branch: baseChip.branch || ENGINE_CONFIG.defaultBranch,
        gitSha: baseChip.gitSha,
        importedSha: baseChip.importedSha,
        hasUpdate: false,
        canManage: true,
        relayEnabled: false,
        isFullyTranscribed:
          res.chapterCount > 0 && res.processedDocsCount >= res.chapterCount,
        reviewPipeline: baseChip.reviewPipeline ?? null,
        reviewLlm: baseChip.reviewLlm ?? null,
        repoProfile:
          res.repoProfile ?? {
            ...(baseChip.repoProfile ?? {}),
            translationOfRepositoryId: baseChip.id,
            targetLanguage: res.targetLanguage,
            outputLanguage: res.targetLanguage,
          },
        chapterTitles:
          res.chapterTitles.length > 0 ? res.chapterTitles : baseChip.chapterTitles,
      };

      onVariantCreated(newChip);
      onSelectEdition(res.edition);
      setPendingTargetLang(null);
      setOpen(false);
      toastManager.add({ type: 'success', title: m.edition_lang_started_full() });
    } catch (err) {
      if (isByokMissingError(err)) {
        setOpen(false);
        promptApiKeyForTranslation(() => {
          void startFullTranslation(targetLanguage);
        });
        return;
      }
      toastManager.add({
        type: 'error',
        title: m.toast_action_failed(),
        description: err instanceof Error ? err.message : undefined,
      });
    } finally {
      setSubmitting(false);
    }
  };

  const secondaryVariant =
    variants.find((v) => v.item.id !== activeVariant.item.id) ?? variants[0];
  const translationCount = variants.filter((v) => !v.isOriginal).length;
  const hasAnyVariantTranscribing = variants.some(isVariantTranscribing);

  const handleOpenChange = (nextOpen: boolean) => {
    setOpen(nextOpen);
    if (!nextOpen) {
      setPendingTargetLang(null);
    }
  };

  return (
    <div className="shrink-0" onClick={(e) => e.stopPropagation()}>
      <Popover open={open} onOpenChange={handleOpenChange}>
        {variants.length === 1 && (
          <div className="inline-flex items-center gap-1.5 shrink-0">
            <span
              className="text-micro font-sans font-medium text-theme-muted shrink-0"
              title={activeVariant.nativeName}
            >
              {activeVariant.shortLabel}
            </span>
            <PopoverTrigger
              type="button"
              className="inline-flex items-center gap-1 h-5 px-2 rounded-md bg-transparent hover:bg-theme-surface border border-dashed border-theme-border/80 hover:border-theme-primary/50 text-micro leading-none font-sans font-medium text-theme-muted hover:text-theme-foreground transition-colors cursor-pointer shrink-0"
              title={m.edition_lang_add()}
            >
              {hasAnyPendingCreation ? (
                <>
                  <Loader2 className="w-2.5 h-2.5 animate-spin text-theme-primary shrink-0" />
                  <span className="text-theme-foreground/85">{m.edition_lang_creating()}</span>
                </>
              ) : (
                <>
                  <Languages className="w-3 h-3 opacity-80 shrink-0" />
                  <span>{m.edition_lang_ai_action()}</span>
                </>
              )}
              <ChevronDown className="w-2.5 h-2.5 opacity-70 shrink-0" />
            </PopoverTrigger>
          </div>
        )}

        {variants.length === 2 && (
          <div className="inline-flex items-center h-5 rounded-md bg-sky-500/10 border border-sky-500/30 p-0.5 gap-0.5 shrink-0">
            {variants.map((v) => {
              const active = v.item.id === activeVariant.item.id;
              const translating = isVariantTranscribing(v);
              return (
                <button
                  key={v.item.id}
                  type="button"
                  onClick={() => onSelectEdition(v.item.edition)}
                  className={cn(
                    'inline-flex items-center gap-1 h-4 px-1.5 rounded text-micro leading-none font-sans transition-colors cursor-pointer',
                    active
                      ? 'bg-theme-bg text-sky-700 dark:text-sky-300 border border-sky-500/30 font-semibold'
                      : 'text-theme-foreground/80 hover:text-theme-foreground',
                  )}
                  title={v.nativeName}
                >
                  {translating && <Loader2 className="w-2.5 h-2.5 animate-spin shrink-0" />}
                  <span>{v.shortLabel}</span>
                  {translating && (
                    <span className="font-mono">
                      {v.item.processedDocsCount ?? 0}/{v.item.chapterCount ?? 0}
                    </span>
                  )}
                </button>
              );
            })}
            <PopoverTrigger
              type="button"
              className="inline-flex items-center gap-0.5 h-4 px-1 rounded text-micro leading-none text-sky-700 dark:text-sky-300 hover:bg-sky-500/15 transition-colors cursor-pointer"
              title={m.edition_lang_add()}
            >
              {translationCount > 0 && (
                <span className="font-semibold tabular-nums">
                  {m.edition_lang_translations_count({ count: translationCount })}
                </span>
              )}
              <Plus className="w-2.5 h-2.5 shrink-0" />
              <ChevronDown className="w-2.5 h-2.5 opacity-70 shrink-0" />
            </PopoverTrigger>
          </div>
        )}

        {variants.length >= 3 && (
          <PopoverTrigger
            type="button"
            className="inline-flex items-center gap-1 h-5 px-2 rounded-md bg-sky-500/10 hover:bg-sky-500/15 border border-sky-500/30 hover:border-sky-500/50 text-micro leading-none font-sans transition-colors cursor-pointer shrink-0"
            title={m.edition_lang_switcher_label()}
          >
            {hasAnyVariantTranscribing ? (
              <Loader2 className="w-3 h-3 text-sky-600 dark:text-sky-400 animate-spin shrink-0" />
            ) : (
              <Globe className="w-3 h-3 text-sky-600 dark:text-sky-400 shrink-0" />
            )}
            <span className="font-semibold text-theme-foreground">
              {activeVariant.shortLabel}
            </span>
            <span className="text-sky-500/45 select-none">|</span>
            <span className="text-theme-foreground/75 font-medium">{secondaryVariant.shortLabel}</span>
            <span className="text-sky-500/45 select-none">·</span>
            <span className="text-sky-700 dark:text-sky-300 font-semibold tracking-tight tabular-nums">
              {m.edition_lang_translations_count({ count: translationCount })}
            </span>
            <ChevronDown className="w-2.5 h-2.5 text-sky-600 dark:text-sky-400 shrink-0" />
          </PopoverTrigger>
        )}

        <PopoverPopup
          side="bottom"
          align="end"
          sideOffset={6}
          viewportClassName="p-0"
          className="w-72 rounded-xl bg-theme-surface border border-theme-border shadow-xl p-0 overflow-hidden"
        >
          {variants.length === 1 ? (
            <div className="px-3 py-2 bg-theme-bg/40 text-micro font-sans text-theme-muted">
              {m.edition_lang_only_single({
                lang: activeVariant.nativeName,
                count: activeVariant.item.chapterCount ?? 0,
              })}
            </div>
          ) : (
            <>
              <div className="px-3 py-2 border-b border-theme-border/60 bg-theme-bg/40 flex items-center justify-between gap-2">
                <p className="text-micro font-mono uppercase tracking-wider text-theme-muted">
                  {m.edition_lang_supported()}
                </p>
                {translationCount > 0 && (
                  <span className="inline-flex items-center h-4 px-1.5 rounded bg-sky-500/15 border border-sky-500/35 text-micro font-semibold text-sky-700 dark:text-sky-300 tabular-nums">
                    {m.edition_lang_translations_count({ count: translationCount })}
                  </span>
                )}
              </div>

              <div className="p-1.5 space-y-1 max-h-48 overflow-y-auto custom-scrollbar">
                {variants.map((v) => {
                  const total = v.item.chapterCount ?? 0;
                  const done = v.item.processedDocsCount ?? 0;
                  const isActive = v.item.id === activeVariant.item.id;
                  const translating = isVariantTranscribing(v);

                  return (
                    <div
                      key={v.item.id}
                      className={cn(
                        'rounded-lg px-2 py-1.5 transition-colors',
                        isActive
                          ? 'bg-theme-primary/10 border border-theme-primary/30'
                          : 'hover:bg-theme-bg/70 border border-transparent',
                      )}
                    >
                      <button
                        type="button"
                        onClick={() => {
                          onSelectEdition(v.item.edition);
                          setOpen(false);
                        }}
                        className="w-full flex items-center justify-between gap-2 text-left cursor-pointer"
                      >
                        <div className="flex items-center gap-1.5 min-w-0">
                          <span className="text-xs font-sans font-semibold text-theme-foreground truncate">
                            {v.nativeName}
                          </span>
                          <span
                            className={cn(
                              'inline-flex items-center h-4 px-1 rounded text-micro leading-none font-sans shrink-0 border',
                              v.isOriginal
                                ? 'bg-theme-primary/10 text-theme-primary border-theme-primary/20'
                                : 'bg-theme-bg text-theme-muted border-theme-border/70',
                            )}
                          >
                            {v.isOriginal ? m.edition_lang_original() : m.edition_lang_variant()}
                          </span>
                        </div>

                        <div className="flex items-center gap-1.5 shrink-0">
                          <span
                            className={cn(
                              'text-micro font-mono',
                              translating ? 'text-amber-500' : 'text-theme-muted',
                            )}
                          >
                            {translating
                              ? m.edition_lang_translating({ done, total })
                              : m.edition_lang_ready({ count: total })}
                          </span>
                          {isActive && <Check className="w-3.5 h-3.5 text-theme-primary shrink-0" />}
                        </div>
                      </button>
                    </div>
                  );
                })}
              </div>
            </>
          )}

          {remainingLanguages.length > 0 && (
            <div className="border-t border-theme-border/60 bg-theme-bg/30 p-2.5 space-y-2">
              <div className="space-y-0.5">
                <div className="flex items-center justify-between">
                  <p className="text-micro font-sans font-medium text-theme-foreground/85 flex items-center gap-1">
                    <Languages className="w-3 h-3 text-theme-primary shrink-0" />
                    <span>{m.edition_lang_add()}</span>
                  </p>
                  {hasMoreLanguages && (
                    <button
                      type="button"
                      onClick={() => setShowAllLangs(true)}
                      className="text-micro font-sans text-theme-primary hover:underline cursor-pointer"
                    >
                      {m.edition_lang_more()}
                    </button>
                  )}
                </div>
                <p className="text-micro font-sans text-theme-muted leading-snug">
                  {m.edition_lang_byok_hint()}
                </p>
              </div>

              <div className="flex flex-wrap gap-1.5">
                {visibleTargetLanguages.map((lang) => {
                  const selected = pendingTargetLang === lang.code;
                  const creating = isAlreadyCreatingLang(lang.code);
                  return (
                    <button
                      key={lang.code}
                      type="button"
                      disabled={submitting || hasAnyPendingCreation || creating}
                      onClick={() =>
                        setPendingTargetLang((prev) => (prev === lang.code ? null : lang.code))
                      }
                      className={cn(
                        'inline-flex items-center gap-1 h-6 px-2 rounded-md border text-micro font-sans transition-colors cursor-pointer disabled:opacity-50',
                        selected || creating
                          ? 'bg-theme-primary/15 text-theme-primary border-theme-primary/50 font-semibold'
                          : 'bg-transparent hover:bg-theme-surface text-theme-muted hover:text-theme-foreground border-dashed border-theme-border/80 hover:border-theme-primary/40',
                      )}
                    >
                      {creating ? (
                        <Loader2 className="w-2.5 h-2.5 animate-spin shrink-0" />
                      ) : (
                        <Plus className="w-2.5 h-2.5 shrink-0 opacity-75" />
                      )}
                      <span>{lang.nativeName}</span>
                    </button>
                  );
                })}
              </div>

              {pendingTargetLang && (
                <button
                  type="button"
                  disabled={submitting || isAlreadyCreatingLang(pendingTargetLang)}
                  onClick={() => void startFullTranslation(pendingTargetLang)}
                  className="w-full inline-flex items-center justify-center gap-1.5 h-8 px-3 rounded-lg bg-theme-primary hover:bg-theme-primary/90 text-theme-primary-fg text-xs font-sans font-semibold transition-all cursor-pointer disabled:opacity-60 shadow-2xs"
                >
                  {submitting || isAlreadyCreatingLang(pendingTargetLang) ? (
                    <>
                      <Loader2 className="w-3.5 h-3.5 animate-spin shrink-0" />
                      <span>{m.edition_lang_creating()}</span>
                    </>
                  ) : (
                    <>
                      <span>
                        {m.edition_lang_start_full({
                          count: Math.max(1, activeVariant.item.chapterCount || 1),
                        })}
                      </span>
                      <ArrowRight className="w-3.5 h-3.5 shrink-0" />
                    </>
                  )}
                </button>
              )}
            </div>
          )}
        </PopoverPopup>
      </Popover>
    </div>
  );
}
