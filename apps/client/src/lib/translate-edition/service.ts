import { revalidatePath } from 'next/cache';
import { prisma } from '@/lib/db';
import { ApiError } from '@/lib/api/server/api-error';
import { assert } from '@/lib/api/server/api-guards';
import { checkRepositoryAccess, docVisibilityFilter, verifyRepoAccessDirect } from '@/lib/auth-utils';
import { DEFAULT_AI_MODEL, DocumentStatus, TRANSLATION_LANGUAGES } from '@/lib/constants';
import { normalizeLocale } from '@/lib/languages';
import {
  TRANSLATABLE_LANGUAGES,
  getTranslationRootId,
  inferEditionLanguage,
} from '@/lib/edition-languages';
import { generateEditionKey } from '@/lib/edition';
import { deriveEditionLabel } from '@/lib/repository-resolver';
import { allChaptersInTeachingOrder, getActiveOutline } from '@/lib/outline-reader';
import { resolveUserModelWithKeyStatus } from '@/lib/ai/user-model-resolver';
import { callSidecar } from '@/lib/sidecar-client';
import { invalidateWebL1Projection } from '@/lib/docs/web-outline-projection';
import { buildTranslatedOutlinePlan, pickSourceDocsByPath } from './outline-plan';
import {
  findMatchingLanguageVariant,
  queryVisibleSiblingVariants,
  reuseExistingTranslationVariant,
  type TranslateEditionResponseDTO,
} from './reuse-variant';

export interface TranslateEditionInput {
  sourceRepositoryId: string;
  targetLanguage: string;
  focusDocPath?: string;
  model?: string;
}

export async function executeTranslateEdition(
  body: TranslateEditionInput,
  userId: string,
): Promise<{ status: 200 | 201; data: TranslateEditionResponseDTO }> {
  const normalizedLang = normalizeLocale(body.targetLanguage);
  const targetLangMeta = normalizedLang
    ? TRANSLATABLE_LANGUAGES.find((l) => l.code === normalizedLang)
    : undefined;
  assert(
    Boolean(normalizedLang && normalizedLang !== TRANSLATION_LANGUAGES.NONE_CODE && targetLangMeta),
    'INVALID_PARAM',
    '不支持的目标语言',
  );
  const targetLang = normalizedLang!;
  const targetLangName = targetLangMeta?.name || targetLang;

  const sourceRepo = await prisma.repository.findUnique({
    where: { id: body.sourceRepositoryId },
    select: {
      id: true,
      owner: true,
      repo: true,
      branch: true,
      edition: true,
      gitSha: true,
      starCount: true,
      category: true,
      tags: true,
      isPublic: true,
      reviewStatus: true,
      reviewPipeline: true,
      reviewLlm: true,
      bestUsedFor: true,
      skeleton: true,
      skeletonHash: true,
      repoProfile: true,
      translationRootId: true,
      navTree: true,
      transcriptionModels: true,
    },
  });
  if (!sourceRepo) {
    throw ApiError.notFound('源教程版本不存在');
  }

  if (!sourceRepo.isPublic) {
    const hasSavedAccess = await verifyRepoAccessDirect(sourceRepo, userId);
    const hasImportAccess = hasSavedAccess
      ? true
      : Boolean(
          await prisma.importRecord.findFirst({
            where: { repositoryId: sourceRepo.id, userId },
            select: { id: true },
          }),
        );
    assert(hasImportAccess || (await checkRepositoryAccess(sourceRepo.id, userId)), 'FORBIDDEN');
  }

  const sourceProfile =
    sourceRepo.repoProfile && typeof sourceRepo.repoProfile === 'object'
      ? (sourceRepo.repoProfile as Record<string, unknown>)
      : {};
  const requestedRootId = sourceRepo.translationRootId ?? getTranslationRootId(sourceProfile) ?? sourceRepo.id;
  const rootRepo =
    requestedRootId !== sourceRepo.id
      ? (await prisma.repository.findUnique({
          where: { id: requestedRootId },
          select: {
            id: true,
            edition: true,
            isPublic: true,
            navTree: true,
            repoProfile: true,
            reviewLlm: true,
            transcriptionModels: true,
          },
        })) ?? sourceRepo
      : sourceRepo;

  const rootHasProcessedDocs =
    rootRepo.id === sourceRepo.id
      ? true
      : (await prisma.document.count({
          where: { repositoryId: rootRepo.id, status: DocumentStatus.PROCESSED },
        })) > 0;
  const translationOriginId = rootHasProcessedDocs ? rootRepo.id : sourceRepo.id;
  const translationOriginIsPublic = rootHasProcessedDocs ? rootRepo.isPublic : sourceRepo.isPublic;
  const translationOriginNavTree = rootHasProcessedDocs ? rootRepo.navTree : sourceRepo.navTree;
  const translationOriginProfile =
    translationOriginId === sourceRepo.id
      ? sourceProfile
      : rootRepo.repoProfile && typeof rootRepo.repoProfile === 'object'
        ? (rootRepo.repoProfile as Record<string, unknown>)
        : sourceProfile;

  const querySiblings = () =>
    queryVisibleSiblingVariants({
      owner: sourceRepo.owner,
      repo: sourceRepo.repo,
      branch: sourceRepo.branch,
      userId,
    });

  const [activeOutline, siblingRows] = await Promise.all([
    getActiveOutline(translationOriginId).catch((err) => {
      console.warn('[translate-edition] active outline lookup failed, falling back to navTree:', err);
      return null;
    }),
    querySiblings(),
  ]);

  const sourceChapterTitles = activeOutline
    ? allChaptersInTeachingOrder(activeOutline).map((c) => c.title)
    : [];
  const sourceLang = inferEditionLanguage({
    repoProfile: sourceProfile,
    chapterTitles: sourceChapterTitles,
  });
  assert(sourceLang !== targetLang, 'CONFLICT', '当前版本已是该语言');

  const reuse = (variant: NonNullable<ReturnType<typeof findMatchingLanguageVariant>>) =>
    reuseExistingTranslationVariant({
      variant,
      sourceOwner: sourceRepo.owner,
      sourceRepoName: sourceRepo.repo,
      rootRepoId: rootRepo.id,
      translationOriginId,
      translationOriginIsPublic,
      targetLang,
      targetLangName,
      userId,
      focusDocPath: body.focusDocPath,
      modelOverride: body.model,
    });

  const existingVariant = findMatchingLanguageVariant(siblingRows, rootRepo.id, sourceRepo.id, targetLang);
  if (existingVariant) {
    return { status: 200, data: await reuse(existingVariant) };
  }

  const keyResolution = await resolveUserModelWithKeyStatus(userId);
  if (!keyResolution.ok) {
    throw ApiError.fromCode(keyResolution.code);
  }
  const resolvedModel =
    (body.model && body.model.trim()) || keyResolution.model.modelId?.trim() || DEFAULT_AI_MODEL;

  const rawSourceDocs = await prisma.document.findMany({
    where: {
      repositoryId: translationOriginId,
      ...(translationOriginIsPublic ? { ownerUserId: null } : docVisibilityFilter(userId)),
    },
    select: { id: true, path: true, title: true, status: true, ownerUserId: true },
    orderBy: [{ createdAt: 'asc' }, { path: 'asc' }],
  });
  const sourceDocs = pickSourceDocsByPath(rawSourceDocs);
  const hasProcessedSource = sourceDocs.some((d) => d.status === DocumentStatus.PROCESSED);
  assert(
    hasProcessedSource && sourceDocs.length > 0,
    'INVALID_PARAM',
    '当前教程尚无已转录完成的章节，请等待至少一章完成后再翻译',
  );

  const originReviewLlm =
    rootRepo.id === sourceRepo.id
      ? sourceRepo.reviewLlm
      : (rootRepo as { reviewLlm?: unknown }).reviewLlm;

  const plan = await buildTranslatedOutlinePlan({
    sourceRepoId: sourceRepo.id,
    rootRepo,
    translationOriginId,
    translationOriginNavTree,
    translationOriginProfile,
    originReviewLlm,
    activeOutline,
    sourceDocs,
    targetLang,
    targetLangName,
    userId,
    resolvedModel,
  });

  // Re-check after outline title translation to prevent concurrent requests creating duplicate variants.
  const postLlmSiblings = await querySiblings();
  const concurrentVariant = findMatchingLanguageVariant(postLlmSiblings, rootRepo.id, sourceRepo.id, targetLang);
  if (concurrentVariant) {
    return { status: 200, data: await reuse(concurrentVariant) };
  }

  const newEditionKey = generateEditionKey();
  const sidecarRes = await callSidecar<{
    ok: boolean;
    repositoryId: string;
    edition: string;
    outlineId: string;
    queuedCount: number;
    focusDocumentId?: string;
    reusedExisting?: boolean;
  }>(
    '/v1/repos/translate-edition',
    {
      userId,
      sourceRepositoryId: translationOriginId,
      translationRootId: rootRepo.id,
      owner: sourceRepo.owner,
      repo: sourceRepo.repo,
      branch: sourceRepo.branch,
      edition: newEditionKey,
      gitSha: sourceRepo.gitSha ?? '',
      starCount: sourceRepo.starCount ?? 0,
      category: sourceRepo.category ?? 'Others',
      tags: sourceRepo.tags ?? [],
      isPublic: sourceRepo.isPublic,
      reviewStatus: sourceRepo.reviewStatus,
      reviewPipeline: sourceRepo.reviewPipeline ?? null,
      reviewLlm: sourceRepo.reviewLlm ?? null,
      bestUsedFor: sourceRepo.bestUsedFor ?? [],
      skeleton: sourceRepo.skeleton ?? '',
      skeletonHash: sourceRepo.skeletonHash ?? '',
      repoProfile: plan.derivedProfile,
      documents: plan.translatedDocuments,
      outlineDraft: plan.outlineDraft,
      focusDocPath: body.focusDocPath ?? '',
      model: resolvedModel,
      targetLanguage: targetLang,
    },
    { label: 'translate-edition /v1/repos/translate-edition', timeoutMs: 30_000 },
  );

  if (sidecarRes.reusedExisting) {
    const winnerSiblings = await querySiblings();
    const winner = findMatchingLanguageVariant(winnerSiblings, rootRepo.id, sourceRepo.id, targetLang);
    if (winner) {
      return { status: 200, data: await reuse(winner) };
    }
  }

  invalidateWebL1Projection(sidecarRes.repositoryId);
  invalidateWebL1Projection(`${sourceRepo.owner}/${sourceRepo.repo}`);
  revalidatePath(`/docs/${sourceRepo.owner}/${sourceRepo.repo}`, 'layout');
  revalidatePath('/');

  return {
    status: 201,
    data: {
      repositoryId: sidecarRes.repositoryId,
      edition: sidecarRes.edition,
      outlineId: sidecarRes.outlineId,
      queuedCount: sidecarRes.queuedCount,
      focusDocumentId: sidecarRes.focusDocumentId,
      focusDocumentReady: false,
      targetLanguage: targetLang,
      chapterCount: plan.translatedDocuments.length,
      processedDocsCount: 0,
      alreadyExisted: false,
      label: deriveEditionLabel(plan.derivedProfile, [resolvedModel]),
      focusSummary: plan.translatedFocusSummary ?? null,
      chapterTitles: plan.chapterTitles,
      repoProfile: plan.derivedProfile,
    },
  };
}
