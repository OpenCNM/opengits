'use client';

import React from 'react';
import {
  GraduationCap,
  Microscope,
  ListChecks,
  BookMarked,
} from 'lucide-react';
import { TRANSCRIPTION_PRESETS } from '@/lib/transcription-presets';
import { useImportWizardStore } from '@/lib/stores/import-wizard-store';
import { useImportWizard } from '../ImportWizardContext';
import * as m from '@/paraglide/messages';

const PRESET_ICONS: Record<string, React.ReactNode> = {
  standard: <GraduationCap size={13} className="shrink-0 text-sky-600 dark:text-sky-400" />,
  deep: <Microscope size={13} className="shrink-0 text-violet-600 dark:text-violet-400" />,
  cheatsheet: <ListChecks size={13} className="shrink-0 text-amber-600 dark:text-amber-400" />,
  faithful: <BookMarked size={13} className="shrink-0 text-emerald-600 dark:text-emerald-400" />,
};

const CORE_STYLE_IDS = new Set(['standard', 'deep', 'cheatsheet']);

export function WorkbenchTranscriptionSettings({
  onPresetSelect,
}: {
  onPresetSelect?: (nextPreset: string, prevPreset: string) => void;
} = {}) {
  const transcriptionPreset = useImportWizardStore((s) => s.transcriptionPreset);
  const scoutData = useImportWizardStore((s) => s.scoutData);
  const { applyTranscriptionPreset } = useImportWizard();

  const isTextOnlyRepo = (scoutData as any)?.profile?.ingestMode === 'text_only';
  const visiblePresets = TRANSCRIPTION_PRESETS.filter(
    (preset) =>
      CORE_STYLE_IDS.has(preset.id) ||
      (preset.id === 'faithful' && (isTextOnlyRepo || transcriptionPreset === 'faithful')),
  );

  const gridColsClass = visiblePresets.length > 3 ? 'grid-cols-2' : 'grid-cols-3';

  return (
    <div className="space-y-1.5 select-none">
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
  );
}
