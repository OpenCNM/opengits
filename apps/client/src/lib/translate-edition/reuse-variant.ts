import { revalidatePath } from 'next/cache';
import { prisma } from '@/lib/db';
import { ApiError } from '@/lib/api/server/api-error';
import { docVisibilityFilter } from '@/lib/auth-utils';
import { DocumentStatus, TRANSCRIPTION_JIT_PRIORITY } from '@/lib/constants';
import { normalizeLocale } from '@/lib/languages';
import {
  findOutdatedTranslatedPaths,
  getTranslationRootId,
  inferEditionLanguage,
} from '@/lib/edition-languages';
import { healVariantMetadataIfNeeded } from '@/lib/edition-metadata-translator';
import { deriveEditionLabel } from '@/lib/repository-resolver';
import { enqueueTranscription } from '@/lib/transcription-queue';
import { chargeShelfFeeAndSave, isShelfFeeExempt } from '@/lib/credits/shelf-fee';
import { invalidateWebL1Projection } from '@/lib/docs/web-outline-projection';
import { normalizeContentSha256, normalizeDocStem } from './outline-plan';

export interface SiblingVariantRow {
  id: string;
  edition: string | null;
  isPublic: boolean;
  translationRootId: string | null;
  targetLanguage: string | null;
  repoProfile: unknown;
  transcriptionModels: string[];
  outlines: Array<{
    chapters: Array<{ title: string | null }>;
  }>;
}

export interface TranslateEditionResponseDTO {
  repositoryId: string;
  edition: string;
  outlineId?: string;
  alreadyExisted: boolean;
  targetLanguage: string;
  chapterCount: number;
  processedDocsCount: number;
  queuedCount: number;
  focusDocumentId?: string;
  focusDocumentReady: boolean;
  label: string | null;
  focusSummary: string | null;
  repoProfile: Record<string, unknown> | null;
  chapterTitles: string[];
}

export function queryVisibleSiblingVariants(params: {
  owner: string;
  repo: string;
  branch: string;
  userId: string;
}): Promise<SiblingVariantRow[]> {
  return prisma.repository.findMany({
    where: {
      owner: { equals: params.owner, mode: 'insensitive' },
      repo: { equals: params.repo, mode: 'insensitive' },
      branch: params.branch,
      OR: [
        { isPublic: true },
        { savedRepos: { some: { userId: params.userId } } },
        { importRecords: { some: { userId: params.userId } } },
      ],
    },
    select: {
      id: true,
      edition: true,
      isPublic: true,
      translationRootId: true,
      targetLanguage: true,
      repoProfile: true,
      transcriptionModels: true,
      outlines: {
        where: { isActive: true },
        select: {
          chapters: {
            orderBy: { teachingOrder: 'asc' },
            select: { title: true },
          },
        },
      },
    },
  });
}

export function findMatchingLanguageVariant(
  rows: SiblingVariantRow[],
  rootRepoId: string,
  sourceRepoId: string,
  targetLang: string,
): SiblingVariantRow | undefined {
  return rows
    .filter((row) => {
      const sibProfile =
        row.repoProfile && typeof row.repoProfile === 'object'
          ? (row.repoProfile as Record<string, unknown>)
          : null;
      const sibRootId = row.translationRootId ?? getTranslationRootId(sibProfile) ?? row.id;
      return sibRootId === rootRepoId || row.id === rootRepoId || row.id === sourceRepoId;
    })
    .find((row) => {
      if (row.targetLanguage) {
        return normalizeLocale(row.targetLanguage) === targetLang;
      }
      const sibProfile =
        row.repoProfile && typeof row.repoProfile === 'object'
          ? (row.repoProfile as Record<string, unknown>)
          : null;
      const titles =
        row.outlines?.[0]?.chapters
          ?.map((c) => c.title)
          .filter((t): t is string => Boolean(t && t.trim())) ?? [];
      return inferEditionLanguage({ repoProfile: sibProfile, chapterTitles: titles }) === targetLang;
    });
}

export async function reuseExistingTranslationVariant(params: {
  variant: SiblingVariantRow;
  sourceOwner: string;
  sourceRepoName: string;
  rootRepoId: string;
  translationOriginId: string;
  translationOriginIsPublic: boolean;
  targetLang: string;
  targetLangName: string;
  userId: string;
  focusDocPath?: string;
  modelOverride?: string;
}): Promise<TranslateEditionResponseDTO> {
  const {
    variant,
    sourceOwner,
    sourceRepoName,
    rootRepoId,
    translationOriginId,
    translationOriginIsPublic,
    targetLang,
    targetLangName,
    userId,
    focusDocPath,
    modelOverride,
  } = params;

  if (variant.isPublic) {
    const exempt = await isShelfFeeExempt(userId, variant.id);
    if (exempt) {
      await chargeShelfFeeAndSave(userId, variant.id, true).catch((err) => {
        console.warn('[translate-edition] auto-save existing sibling failed:', err);
        return null;
      });
    }
  }

  const [existingDocs, motherDocs] = await Promise.all([
    prisma.document.findMany({
      where: { repositoryId: variant.id, ...docVisibilityFilter(userId) },
      select: { id: true, path: true, status: true },
      orderBy: [{ createdAt: 'asc' }, { path: 'asc' }],
    }),
    variant.id !== translationOriginId
      ? prisma.document.findMany({
          where: {
            repositoryId: translationOriginId,
            status: DocumentStatus.PROCESSED,
            ...(translationOriginIsPublic ? { ownerUserId: null } : docVisibilityFilter(userId)),
          },
          select: { path: true, content: true, contentRef: { select: { content: true } } },
        })
      : Promise.resolve([]),
  ]);
  const processedCount = existingDocs.filter((d) => d.status === DocumentStatus.PROCESSED).length;

  const motherHashesByPath: Record<string, string> = {};
  for (const md of motherDocs) {
    const rawBody = md.contentRef?.content ?? md.content ?? '';
    if (rawBody.trim()) {
      motherHashesByPath[md.path] = normalizeContentSha256(rawBody);
    }
  }

  let effectiveProfile = (variant.repoProfile as Record<string, unknown> | null) ?? null;
  let effectiveChapterTitles =
    variant.outlines?.[0]?.chapters
      ?.map((c) => c.title)
      .filter((t): t is string => Boolean(t && t.trim())) ?? [];

  if (variant.id !== translationOriginId) {
    try {
      const healResult = await healVariantMetadataIfNeeded({
        repositoryId: variant.id,
        rootRepositoryId: rootRepoId,
        targetLang,
        targetLangName,
        userId,
        modelOverride,
      });
      if (healResult.healed) {
        effectiveProfile = healResult.repoProfile ?? effectiveProfile;
        if (healResult.chapterTitles.length > 0) {
          effectiveChapterTitles = healResult.chapterTitles;
        }
      }
    } catch (err) {
      const code = err instanceof ApiError ? err.code : undefined;
      if (
        code !== 'MISSING_API_KEY' &&
        code !== 'NO_MODEL' &&
        code !== 'KEY_DECRYPT_FAILED' &&
        code !== 'FORBIDDEN'
      ) {
        console.warn('[translate-edition] metadata self-heal skipped:', err);
      }
    }
  }

  const outdatedPaths = new Set(
    variant.id !== translationOriginId
      ? findOutdatedTranslatedPaths(motherHashesByPath, effectiveProfile)
      : [],
  );

  const focusStem = focusDocPath ? normalizeDocStem(focusDocPath) : '';
  const focusDoc =
    (focusStem
      ? existingDocs.find(
          (d) => d.path === focusDocPath || normalizeDocStem(d.path) === focusStem,
        )
      : undefined) ?? existingDocs[0];
  const focusDocumentId = focusDoc?.id;
  const focusDocumentReady = Boolean(
    focusDoc &&
      focusDoc.status === DocumentStatus.PROCESSED &&
      !outdatedPaths.has(focusDoc.path),
  );

  let queuedCount = 0;
  for (let i = 0; i < existingDocs.length; i++) {
    const doc = existingDocs[i];
    const isOutdated = outdatedPaths.has(doc.path);
    if (doc.status === DocumentStatus.PROCESSED && !isOutdated) continue;
    const isFocus = focusDoc ? doc.id === focusDoc.id : false;
    await enqueueTranscription(doc.id, userId, {
      ...(doc.status === DocumentStatus.PROCESSED ? { enhance: true } : {}),
      targetLanguage: targetLang,
      model: modelOverride,
      priority: isFocus ? TRANSCRIPTION_JIT_PRIORITY : Math.max(0, 10000 - i * 20),
    });
    queuedCount++;
  }

  invalidateWebL1Projection(variant.id);
  invalidateWebL1Projection(`${sourceOwner}/${sourceRepoName}`);
  revalidatePath(`/docs/${sourceOwner}/${sourceRepoName}`, 'layout');
  revalidatePath('/');

  return {
    repositoryId: variant.id,
    edition: variant.edition ?? '',
    alreadyExisted: true,
    targetLanguage: targetLang,
    chapterCount: existingDocs.length,
    processedDocsCount: processedCount,
    queuedCount,
    focusDocumentId,
    focusDocumentReady,
    label: deriveEditionLabel(effectiveProfile, variant.transcriptionModels),
    focusSummary:
      typeof effectiveProfile?.focusSummary === 'string'
        ? effectiveProfile.focusSummary
        : null,
    repoProfile: effectiveProfile,
    chapterTitles: effectiveChapterTitles,
  };
}
