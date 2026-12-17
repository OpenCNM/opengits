'use client';

import React from 'react';
import {
  GraduationCap,
  Microscope,
  ListChecks,
  BookMarked,
  FileCode2,
  SearchCode,
  Zap,
  MessageSquareText,
  Lock,
} from 'lucide-react';
import { TRANSCRIPTION_PRESETS } from '@/lib/transcription-presets';
import {
  DEFAULT_OFFICIAL_STYLE_PACK_ID,
  OFFICIAL_STYLE_PACKS,
  getOfficialStylePackPreview,
  isStylePackDisabledForPreset,
  lookupOfficialStylePack,
} from '@/lib/style-pack/presets';
import { useImportWizardStore } from '@/lib/stores/import-wizard-store';
import { useImportWizard } from '../ImportWizardContext';
import * as m from '@/paraglide/messages';

const PRESET_ICONS: Record<string, React.ReactNode> = {
  standard: <GraduationCap size={13} className="shrink-0 text-sky-600 dark:text-sky-400" />,
  deep: <Microscope size={13} className="shrink-0 text-violet-600 dark:text-violet-400" />,
  cheatsheet: <ListChecks size={13} className="shrink-0 text-amber-600 dark:text-amber-400" />,
  faithful: <BookMarked size={13} className="shrink-0 text-emerald-600 dark:text-emerald-400" />,
};

const STYLE_PACK_ICONS: Record<string, React.ReactNode> = {
  'official:engineer-notes@v1': <FileCode2 size={13} className="shrink-0 text-theme-primary" />,
  'official:source-detective@v1': <SearchCode size={13} className="shrink-0 text-violet-600 dark:text-violet-400" />,
  'official:veteran-brief@v1': <Zap size={13} className="shrink-0 text-amber-600 dark:text-amber-400" />,
  'official:intuitive-dialogue@v1': <MessageSquareText size={13} className="shrink-0 text-emerald-600 dark:text-emerald-400" />,
};

const CORE_STYLE_IDS = new Set(['standard', 'deep', 'cheatsheet']);

export function WorkbenchTranscriptionSettings({
  onPresetSelect,
}: {
  onPresetSelect?: (nextPreset: string, prevPreset: string) => void;
} = {}) {
  const transcriptionPreset = useImportWizardStore((s) => s.transcriptionPreset);
  const stylePackId = useImportWizardStore((s) => s.stylePackId);
  const scoutData = useImportWizardStore((s) => s.scoutData);
  const { applyTranscriptionPreset, setStylePackId } = useImportWizard();

  const isTextOnlyRepo = (scoutData as any)?.profile?.ingestMode === 'text_only';
  const visiblePresets = TRANSCRIPTION_PRESETS.filter(
    (preset) =>
      CORE_STYLE_IDS.has(preset.id) ||
      (preset.id === 'faithful' && (isTextOnlyRepo || transcriptionPreset === 'faithful')),
  );

  const gridColsClass = visiblePresets.length > 3 ? 'grid-cols-2' : 'grid-cols-3';
  const stylePackDisabled = isStylePackDisabledForPreset(transcriptionPreset);
  const activeStylePack =
    lookupOfficialStylePack(stylePackId) ??
    lookupOfficialStylePack(DEFAULT_OFFICIAL_STYLE_PACK_ID) ??
    OFFICIAL_STYLE_PACKS[0];
  const activePreview = getOfficialStylePackPreview(activeStylePack.id);

  return (
    <div className="space-y-3 select-none">
      <div className="space-y-1.5">
        <div className="text-xs font-sans font-medium text-theme-muted">
          {m.workbench_style_prefix()}
        </div>
        <div
          role="radiogroup"
          aria-label={m.workbench_style_prefix()}
          className={`grid ${gridColsClass} gap-1 p-1 rounded-xl bg-theme-bg border border-theme-border/70`}
        >
          {visiblePresets.map((preset) => {
            const isActive = transcriptionPreset === preset.id;
            return (
              <button
                key={preset.id}
                type="button"
                role="radio"
                aria-checked={isActive}
                onClick={() => {
                  const prev = transcriptionPreset;
                  applyTranscriptionPreset(preset.id);
                  onPresetSelect?.(preset.id, prev);
                }}
                title={preset.description}
                className={`inline-flex items-center justify-center gap-1.5 px-2 py-1.5 rounded-lg text-caption font-sans transition-all cursor-pointer truncate ${
                  isActive
                    ? 'bg-theme-surface text-theme-foreground border border-theme-border font-semibold shadow-2xs'
                    : 'text-theme-muted hover:text-theme-foreground hover:bg-theme-surface/50 border border-transparent'
                }`}
              >
                {PRESET_ICONS[preset.id]}
                <span className="truncate">{preset.name}</span>
              </button>
            );
          })}
        </div>
      </div>

      <div className="space-y-1.5">
        <div className="text-xs font-sans font-medium text-theme-muted">
          {m.workbench_style_pack_label()}
        </div>

        {stylePackDisabled ? (
          <div className="flex items-start gap-2 rounded-xl border border-theme-border/60 bg-theme-bg/60 px-2.5 py-2 text-caption text-theme-muted leading-relaxed">
            <Lock size={12} className="shrink-0 mt-0.5 text-theme-muted" />
            <span>
              {transcriptionPreset === 'faithful'
                ? m.workbench_style_pack_disabled_faithful()
                : m.workbench_style_pack_disabled_cheatsheet()}
            </span>
          </div>
        ) : (
          <div className="space-y-2">
            <div
              role="radiogroup"
              aria-label={m.workbench_style_pack_label()}
              className="grid grid-cols-2 gap-1 p-1 rounded-xl bg-theme-bg border border-theme-border/70"
            >
              {OFFICIAL_STYLE_PACKS.map((pack) => {
                const isActive = activeStylePack.id === pack.id;
                return (
                  <button
                    key={pack.id}
                    type="button"
                    role="radio"
                    aria-checked={isActive}
                    onClick={() => setStylePackId(pack.id)}
                    title={pack.description}
                    className={`inline-flex items-center justify-center gap-1.5 px-2 py-1.5 rounded-lg text-caption font-sans transition-all cursor-pointer truncate ${
                      isActive
                        ? 'bg-theme-surface text-theme-foreground border border-theme-border font-semibold shadow-2xs'
                        : 'text-theme-muted hover:text-theme-foreground hover:bg-theme-surface/50 border border-transparent'
                    }`}
                  >
                    {STYLE_PACK_ICONS[pack.id]}
                    <span className="truncate">{pack.name}</span>
                  </button>
                );
              })}
            </div>

            {activePreview && (
              <div className="rounded-xl border border-theme-border/60 bg-theme-surface/60 px-3 py-2.5 space-y-1.5">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-theme-muted truncate">
                    {m.workbench_style_pack_preview_label({ topic: activePreview.sampleTopic })}
                  </span>
                </div>
                <p className="text-caption leading-relaxed text-theme-foreground/90 font-sans">
                  {activePreview.excerpt}
                </p>
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
