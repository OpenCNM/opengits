'use client';

import { api, ApiClientError } from '@/lib/api/client';
import { resolveShortLangBadge } from '@/lib/edition-languages';
import { seedDockTutorial } from '@/lib/stores/dock-sync';
import {
  buildCanonicalDockId,
  useTutorialDockStore,
} from '@/lib/stores/transcription-dock-store';
import { useModalStore } from '@/lib/stores/modal-store';
import * as m from '@/paraglide/messages';

export const EDITION_CREATED_EVENT = 'opengits:edition-created';

export interface TranslateEditionResponse {
  repositoryId: string;
  edition: string;
  outlineId?: string;
  queuedCount: number;
  focusDocumentId?: string;
  focusDocumentReady?: boolean;
  targetLanguage: string;
  chapterCount: number;
  processedDocsCount: number;
  alreadyExisted: boolean;
  label: string;
  focusSummary?: string | null;
  chapterTitles: string[];
  repoProfile: Record<string, unknown> | null;
}

export interface RequestEditionTranslationParams {
  owner: string;
  repo: string;
  repoDisplayTitle: string;
  sourceRepositoryId: string;
  targetLanguage: string;
  focusDocPath?: string;
  estimatedChapterCount?: number;
  seedDock?: boolean;
}

const inFlightTranslations = new Map<string, Promise<TranslateEditionResponse>>();

export function pendingTranslationDockId(
  sourceRepositoryId: string,
  targetLanguage: string,
): string {
  return `pending-translate:${sourceRepositoryId}:${targetLanguage.trim().toLowerCase()}`;
}

export function isTranslationCreationInFlight(
  sourceRepositoryId: string,
  targetLanguage?: string,
): boolean {
  if (targetLanguage) {
    return inFlightTranslations.has(
      `${sourceRepositoryId}:${targetLanguage.trim().toLowerCase()}`,
    );
  }
  const prefix = `${sourceRepositoryId}:`;
  for (const key of inFlightTranslations.keys()) {
    if (key.startsWith(prefix)) return true;
  }
  return false;
}

export function buildEditionDocUrl(
  owner: string,
  repo: string,
  edition: string,
  focusDocPath?: string,
): string {
  const cleanSlug = focusDocPath
    ? focusDocPath
        .trim()
        .replace(/^\/+|\/+$/g, '')
        .replace(/\.(md|mdx|markdown)$/i, '')
    : '';
  const basePath = `/docs/${owner}/${repo}${cleanSlug ? `/${cleanSlug}` : ''}`;
  return edition ? `${basePath}?edition=${encodeURIComponent(edition)}` : basePath;
}

export function isByokMissingError(err: unknown): err is ApiClientError {
  return (
    err instanceof ApiClientError &&
    (err.code === 'MISSING_API_KEY' ||
      err.code === 'NO_MODEL' ||
      err.code === 'KEY_DECRYPT_FAILED')
  );
}

export async function requestEditionTranslation(
  params: RequestEditionTranslationParams,
): Promise<TranslateEditionResponse> {
  const {
    owner,
    repo,
    repoDisplayTitle,
    sourceRepositoryId,
    targetLanguage,
    focusDocPath,
    estimatedChapterCount,
    seedDock = true,
  } = params;

  const inflightKey = `${sourceRepositoryId}:${targetLanguage.trim().toLowerCase()}`;
  const existingPromise = inFlightTranslations.get(inflightKey);
  if (existingPromise) {
    return existingPromise;
  }

  const pendingId = pendingTranslationDockId(sourceRepositoryId, targetLanguage);
  const startedAt = Date.now();
  const displayTitle = `${repoDisplayTitle} (${resolveShortLangBadge(targetLanguage)})`;

  if (seedDock) {
    seedDockTutorial({
      id: pendingId,
      owner,
      repo,
      edition: null,
      title: displayTitle,
      url: `/docs/${owner}/${repo}`,
      status: 'PROCESSING',
      isCreating: true,
      startedAt,
      activeChapterTitle: m.edition_lang_creating(),
      completedChapters: 0,
      totalChapters: Math.max(1, estimatedChapterCount || 1),
      updatedAt: startedAt,
    });
  }

  const run = (async (): Promise<TranslateEditionResponse> => {
    try {
      const res = await api.post<TranslateEditionResponse>(
        '/api/repos/translate-edition',
        {
          sourceRepositoryId,
          targetLanguage,
          ...(focusDocPath ? { focusDocPath } : {}),
        },
        { toastOnError: false },
      );

      if (seedDock) {
        const dockStore = useTutorialDockStore.getState();
        if (res.queuedCount > 0) {
          dockStore.replaceTutorial(pendingId, {
            id: buildCanonicalDockId(owner, repo, res.edition),
            owner,
            repo,
            edition: res.edition || null,
            title: `${repoDisplayTitle} (${resolveShortLangBadge(res.targetLanguage)})`,
            url: buildEditionDocUrl(owner, repo, res.edition, focusDocPath),
            status: 'QUEUED',
            isCreating: false,
            startedAt,
            activeChapterTitle: res.chapterTitles[0] || null,
            completedChapters: res.processedDocsCount,
            totalChapters: res.chapterCount > 0 ? res.chapterCount : 1,
            ...(focusDocPath ? { activeDocPath: focusDocPath } : {}),
            updatedAt: Date.now(),
          });
        } else {
          dockStore.removeTutorial(pendingId);
        }
      }

      if (typeof window !== 'undefined') {
        window.dispatchEvent(
          new CustomEvent(EDITION_CREATED_EVENT, {
            detail: { owner, repo, edition: res.edition },
          }),
        );
      }

      return res;
    } catch (err) {
      if (seedDock) {
        useTutorialDockStore.getState().removeTutorial(pendingId);
      }
      throw err;
    } finally {
      inFlightTranslations.delete(inflightKey);
    }
  })();

  inFlightTranslations.set(inflightKey, run);
  return run;
}

export function promptApiKeyForTranslation(onCompleted: () => void): void {
  useModalStore.getState().openApiKeyModal({ onCompleted });
}
