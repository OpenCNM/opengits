'use client';

import { stripPhaseSuffix } from '@/engine/tree-batch-utils';
import type { WorkbenchOutlineFile } from './OutlineFileRow';

export interface WorkbenchOutlineCategory {
  name: string;
  title?: string;
  partTitle?: string;
  files?: WorkbenchOutlineFile[];
}

interface OutlineCategoryBlockProps {
  cat: WorkbenchOutlineCategory;
  catIndex: number;
  translatingIndices: Set<string>;
}

export function OutlineCategoryBlock({
  cat,
  catIndex,
  translatingIndices,
}: OutlineCategoryBlockProps) {
  const isTranslatingCatName = translatingIndices.has(`name-${catIndex}`);
  const rawTitle = cat.title || cat.name || '';
  const categoryTitle = stripPhaseSuffix(rawTitle);

  return (
    <div className="rounded-xl border border-theme-border/60 bg-theme-surface/20 hover:bg-theme-surface/45 hover:border-theme-border transition-colors px-4 py-2.5 flex items-center gap-3">
      <span
        className={`font-serif font-medium text-xs flex-1 min-w-0 truncate ${
          isTranslatingCatName ? 'animate-pulse text-theme-primary' : 'text-theme-foreground'
        }`}
      >
        {categoryTitle}
      </span>
    </div>
  );
}
