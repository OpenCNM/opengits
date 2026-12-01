'use client';

import { useImportWizardStore } from '@/lib/stores/import-wizard-store';
import { EditorHeaderBar } from './editor/EditorHeaderBar';
import { OutlineCategoryBlock, type WorkbenchOutlineCategory } from './editor/OutlineCategoryBlock';
import { ExcludedFilesPanel } from './editor/ExcludedFilesPanel';

export function WorkbenchOutlineEditor() {
  const customOutline = useImportWizardStore((s) => s.customOutline);
  const translatingIndices = useImportWizardStore((s) => s.translatingIndices);

  return (
    <section className="flex-1 min-w-0 min-h-0 flex flex-col bg-theme-bg overflow-hidden">
      <EditorHeaderBar chapterCount={customOutline.length} />

      <div className="flex-1 min-h-0 overflow-y-auto custom-scrollbar px-6 py-4 space-y-2">
        {customOutline.map((cat: WorkbenchOutlineCategory, catIndex: number) => {
          const prevCat = catIndex > 0 ? (customOutline[catIndex - 1] as WorkbenchOutlineCategory) : null;
          const showPartDivider = !!cat.partTitle && (!prevCat || prevCat.partTitle !== cat.partTitle);
          return (
            <div key={`cat-group-${catIndex}`} className="space-y-2">
              {showPartDivider && (
                <div className="flex items-center gap-2.5 pt-3 first:pt-0 pb-1">
                  <span className="text-micro font-sans font-semibold uppercase tracking-wider text-theme-muted">
                    {cat.partTitle}
                  </span>
                  <div className="flex-1 h-px bg-theme-border/50" />
                </div>
              )}
              <OutlineCategoryBlock
                key={`cat-${catIndex}`}
                cat={cat}
                catIndex={catIndex}
                translatingIndices={translatingIndices}
              />
            </div>
          );
        })}
      </div>

      <ExcludedFilesPanel />
    </section>
  );
}
