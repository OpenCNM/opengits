'use client';

import { create } from 'zustand';
import { persist, createJSONStorage } from 'zustand/middleware';
import { STORAGE_KEYS } from '@/lib/constants';
import type { DockTutorialStatus } from '@/lib/state/status-vocabularies';

export interface MinimizedTutorial {
  id: string;
  owner: string;
  repo: string;
  edition?: string | null;
  title: string;
  url: string;
  status: DockTutorialStatus;
  startedAt: number;
  activeChapterTitle?: string | null;
  activeDocPath?: string | null;
  completedChapters: number;
  totalChapters: number;
  updatedAt: number;
  isCreating?: boolean;
}

export interface TutorialDockState {
  tutorials: MinimizedTutorial[];
  isOpen: boolean;

  setIsOpen: (open: boolean) => void;
  addOrUpdateTutorial: (tutorial: MinimizedTutorial) => void;
  replaceTutorial: (oldId: string, nextTutorial: MinimizedTutorial) => void;
  removeTutorial: (id: string) => void;
  clearCompleted: () => void;
  getTutorial: (id: string) => MinimizedTutorial | undefined;
}

export function buildCanonicalDockId(
  owner: string,
  repo: string,
  edition?: string | null,
): string {
  const ed = typeof edition === 'string' ? edition.trim() : '';
  return ed ? `${owner}/${repo}:${ed}` : `${owner}/${repo}`;
}

export function isSamePhysicalTutorial(
  a: Pick<MinimizedTutorial, 'owner' | 'repo' | 'edition' | 'isCreating'>,
  b: Pick<MinimizedTutorial, 'owner' | 'repo' | 'edition' | 'isCreating'>,
): boolean {
  if (a.isCreating || b.isCreating) return false;
  return (
    a.owner.toLowerCase() === b.owner.toLowerCase() &&
    a.repo.toLowerCase() === b.repo.toLowerCase() &&
    (a.edition ?? '') === (b.edition ?? '')
  );
}

function pickPreferredDockTitle(a: string, b: string, repo: string): string {
  const ta = (a || '').trim();
  const tb = (b || '').trim();
  const repoLower = (repo || '').trim().toLowerCase();
  const aIsBare = !ta || ta.toLowerCase() === repoLower;
  const bIsBare = !tb || tb.toLowerCase() === repoLower;
  if (aIsBare && !bIsBare) return tb;
  if (bIsBare && !aIsBare) return ta;
  return tb.length > ta.length ? tb : ta || tb;
}

function mergePhysicalDuplicates(
  existing: MinimizedTutorial,
  incoming: MinimizedTutorial,
): MinimizedTutorial {
  const newer = (incoming.updatedAt ?? 0) >= (existing.updatedAt ?? 0) ? incoming : existing;
  const older = newer === incoming ? existing : incoming;
  return {
    ...older,
    ...newer,
    id: buildCanonicalDockId(newer.owner, newer.repo, newer.edition),
    edition: newer.edition || null,
    title: pickPreferredDockTitle(existing.title, incoming.title, newer.repo),
    completedChapters: Math.max(existing.completedChapters ?? 0, incoming.completedChapters ?? 0),
    totalChapters: Math.max(existing.totalChapters ?? 0, incoming.totalChapters ?? 0),
    startedAt: Math.min(existing.startedAt || incoming.startedAt, incoming.startedAt || existing.startedAt),
    activeChapterTitle: newer.activeChapterTitle ?? older.activeChapterTitle ?? null,
    activeDocPath: newer.activeDocPath ?? older.activeDocPath ?? null,
  };
}

export function deduplicateDockTutorials(items: readonly MinimizedTutorial[]): MinimizedTutorial[] {
  const result: MinimizedTutorial[] = [];
  const keyToIndex = new Map<string, number>();

  for (const raw of items) {
    if (!raw || !raw.owner || !raw.repo) continue;
    if (raw.isCreating) {
      if (!keyToIndex.has(raw.id)) {
        keyToIndex.set(raw.id, result.length);
        result.push(raw);
      }
      continue;
    }

    const canonicalId = buildCanonicalDockId(raw.owner, raw.repo, raw.edition);
    const key = canonicalId.toLowerCase();
    const normalized: MinimizedTutorial = {
      ...raw,
      id: canonicalId,
      edition: raw.edition || null,
    };

    const existingIdx = keyToIndex.get(key);
    if (existingIdx !== undefined) {
      result[existingIdx] = mergePhysicalDuplicates(result[existingIdx], normalized);
    } else {
      keyToIndex.set(key, result.length);
      result.push(normalized);
    }
  }

  return result;
}

function normalizeDockEntry(input: MinimizedTutorial): MinimizedTutorial {
  if (input.isCreating) return input;
  const ed = typeof input.edition === 'string' ? input.edition.trim() : '';
  return {
    ...input,
    id: buildCanonicalDockId(input.owner, input.repo, ed),
    edition: ed || null,
  };
}

export const useTutorialDockStore = create<TutorialDockState>()(
  persist(
    (set, get) => ({
      tutorials: [],
      isOpen: false,

      setIsOpen: (isOpen) => set({ isOpen }),
      addOrUpdateTutorial: (rawInput) => {
        const input = normalizeDockEntry(rawInput);
        set((state) => {
          const index = state.tutorials.findIndex(
            (t) => t.id === input.id || isSamePhysicalTutorial(t, input),
          );
          let nextList: MinimizedTutorial[];
          if (index >= 0) {
            const existing = state.tutorials[index];
            const preferredTitle = pickPreferredDockTitle(existing.title, input.title, input.repo);
            const hasChanged =
              existing.id !== input.id ||
              existing.status !== input.status ||
              Boolean(existing.isCreating) !== Boolean(input.isCreating) ||
              existing.completedChapters !== input.completedChapters ||
              existing.totalChapters !== input.totalChapters ||
              (existing.activeChapterTitle ?? null) !== (input.activeChapterTitle ?? null) ||
              (existing.activeDocPath ?? null) !== (input.activeDocPath ?? null) ||
              existing.url !== input.url ||
              existing.title !== preferredTitle ||
              (existing.edition ?? null) !== (input.edition ?? null) ||
              existing.owner !== input.owner ||
              existing.repo !== input.repo;

            if (!hasChanged) {
              return state;
            }

            nextList = [...state.tutorials];
            nextList[index] = {
              ...existing,
              ...input,
              title: preferredTitle,
              updatedAt: Date.now(),
            };
          } else {
            nextList = [{ ...input, updatedAt: Date.now() }, ...state.tutorials];
          }
          return { tutorials: deduplicateDockTutorials(nextList) };
        });
      },

      replaceTutorial: (oldId, rawNext) => {
        const nextInput = normalizeDockEntry({ ...rawNext, isCreating: false });
        set((state) => {
          const filtered = state.tutorials.filter(
            (t) => t.id !== oldId && t.id !== nextInput.id && !isSamePhysicalTutorial(t, nextInput),
          );
          const nextList = deduplicateDockTutorials([
            { ...nextInput, updatedAt: Date.now() },
            ...filtered,
          ]);
          return { tutorials: nextList };
        });
      },

      removeTutorial: (id) =>
        set((state) => ({
          tutorials: state.tutorials.filter((t) => t.id !== id),
        })),

      clearCompleted: () =>
        set((state) => ({
          tutorials: state.tutorials.filter((t) => t.status !== 'PROCESSED'),
        })),

      getTutorial: (id) => get().tutorials.find((t) => t.id === id),
    }),
    {
      name: STORAGE_KEYS.TRANSCRIPTION_DOCK_TASKS,
      storage: createJSONStorage(() => {
        if (typeof window !== 'undefined' && window.localStorage) {
          return localStorage;
        }
        return {
          getItem: () => null,
          setItem: () => {},
          removeItem: () => {},
        };
      }),
      partialize: (state) => ({
        tutorials: state.tutorials,
      }),
      merge: (persistedState, currentState) => {
        const persisted = persistedState as Partial<TutorialDockState> | undefined;
        return {
          ...currentState,
          ...(persisted ?? {}),
          tutorials: deduplicateDockTutorials(
            Array.isArray(persisted?.tutorials) ? persisted.tutorials : currentState.tutorials,
          ),
        };
      },
    }
  )
);
