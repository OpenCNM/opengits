import { createHash } from 'node:crypto';
import { z } from 'zod';
import { revalidatePath } from 'next/cache';
import { prisma } from '@/lib/db';
import { defineRoute, ok } from '@/lib/api/server/define-route';
import { ApiError } from '@/lib/api/server/api-error';
import { assert } from '@/lib/api/server/api-guards';
import { isEmergencyReadOnly } from '@/lib/gateway/policy';
import { checkRepositoryAccess, docVisibilityFilter, verifyRepoAccessDirect } from '@/lib/auth-utils';
import { ENGINE_CONFIG } from '@/lib/config';
import {
  DEFAULT_AI_MODEL,
  DocumentStatus,
  TRANSCRIPTION_JIT_PRIORITY,
  TRANSLATION_LANGUAGES,
} from '@/lib/constants';
import { normalizeLocale } from '@/lib/languages';
import {
  TRANSLATABLE_LANGUAGES,
  findOutdatedTranslatedPaths,
  getTranslationRootId,
  inferEditionLanguage,
} from '@/lib/edition-languages';
import {
  buildTranslationGlossary,
  healVariantMetadataIfNeeded,
  translateEditionMetadataStrings,
} from '@/lib/edition-metadata-translator';
import { generateEditionKey } from '@/lib/edition';
import { deriveEditionLabel } from '@/lib/repository-resolver';
import { allChaptersInTeachingOrder, getActiveOutline, type OutlineView } from '@/lib/outline-reader';
import { resolveUserModelWithKeyStatus } from '@/lib/ai/user-model-resolver';
import { callSidecar } from '@/lib/sidecar-client';
import { enqueueTranscription } from '@/lib/transcription-queue';
import { chargeShelfFeeAndSave, isShelfFeeExempt } from '@/lib/credits/shelf-fee';
import { invalidateWebL1Projection } from '@/lib/docs/web-outline-projection';
import type { OutlineDraft } from '@/lib/mcp/ingest-orchestrator';

export const dynamic = 'force-dynamic';

const translateEditionBodySchema = z.object({
  sourceRepositoryId: z.string().trim().min(1),
  targetLanguage: z.string().trim().min(1).max(40),
  focusDocPath: z.string().trim().max(500).optional(),
  model: z.string().trim().max(120).optional(),
});

const LINEAGE_PROFILE_KEYS = [
  'description',
  'descriptionZh',
  'descriptionEn',
  'scopeKind',
  'scopePath',
  'ingestPrefix',
  'preset',
  'transcriptionPreset',
  'editionPreset',
  'teachingDepth',
  'aiCondensation',
  'enableAiEnhance',
  'codeClusters',
  'archetype',
  'primaryDocPrefix',
  'allowedPrefixes',
  'moduleTabs',
  'hasOpenApi',
  'openApiUrl',
  'openApiTitle',
  'globalAssets',
  'originalUrl',
  'siteTitle',
  'sourceType',
  'focusSummary',
] as const;

function fallbackTitleFromPath(docPath: string): string {
  const base = docPath.split('/').pop() || docPath;
  return base.replace(/\.(md|mdx|markdown|rst|adoc|tex|txt)$/i, '') || docPath;
}

function normalizeContentSha256(content: string): string {
  const normalized = content.replace(/\r\n/g, '\n').trim();
  return createHash('sha256').update(`${normalized}\0`, 'utf8').digest('hex');
}

function normalizeDocStem(p: string): string {
  return p.trim().toLowerCase().replace(/^\/+|\/+$/g, '').replace(/\.(md|mdx|markdown)$/i, '');
}

function pickSourceDocsByPath<T extends { path: string; ownerUserId: string | null; status: string }>(
  docs: T[],
): T[] {
  const byPath = new Map<string, T>();
  for (const d of docs) {
    const existing = byPath.get(d.path);
    if (!existing) {
      byPath.set(d.path, d);
      continue;
    }
    if (existing.status !== 'PROCESSED' && d.status === 'PROCESSED') {
      byPath.set(d.path, d);
      continue;
    }
    if (existing.ownerUserId !== null && d.ownerUserId === null) {
      byPath.set(d.path, d);
    }
  }
  return Array.from(byPath.values());
}

function flattenNavTreeForTranslation(
  navTree: unknown,
): Array<{ path: string; title: string }> {
  if (!Array.isArray(navTree)) return [];
  const out: Array<{ path: string; title: string }> = [];
  const walk = (nodes: unknown[]) => {
    for (const raw of nodes) {
      if (!raw || typeof raw !== 'object') continue;
      const node = raw as Record<string, unknown>;
      if (typeof node.path === 'string' && node.path.trim() && node.type !== 'directory') {
        const title =
          (typeof node.shortTitle === 'string' && node.shortTitle.trim()) ||
          (typeof node.title === 'string' && node.title.trim()) ||
          fallbackTitleFromPath(node.path);
        out.push({ path: node.path.trim(), title });
      }
      if (Array.isArray(node.children)) {
        walk(node.children);
      }
    }
  };
  walk(navTree);
  return out;
}

export const POST = defineRoute({
  scope: 'POST /api/repos/translate-edition',
  auth: 'user',
  rateLimit: {
    limit: ENGINE_CONFIG.rateLimit.ingestMaxRequests,
    windowMs: ENGINE_CONFIG.rateLimit.ingestWindowMs,
    identifier: ({ userId }) => `translate-edition:${userId ?? 'anonymous'}`,
  },
  bodySchema: translateEditionBodySchema,
  handler: async ({ body, userId }) => {
    if (!userId) throw ApiError.unauthorized();
    assert(!(await isEmergencyReadOnly()), 'SERVICE_UNAVAILABLE');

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
    const requestedRootId = getTranslationRootId(sourceProfile) ?? sourceRepo.id;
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

    const siblingQuery = () =>
      prisma.repository.findMany({
        where: {
          owner: { equals: sourceRepo.owner, mode: 'insensitive' },
          repo: { equals: sourceRepo.repo, mode: 'insensitive' },
          branch: sourceRepo.branch,
          OR: [
            { isPublic: true },
            { savedRepos: { some: { userId } } },
            { importRecords: { some: { userId } } },
          ],
        },
        select: {
          id: true,
          edition: true,
          isPublic: true,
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

    const [activeOutline, siblingRows] = await Promise.all([
      getActiveOutline(translationOriginId).catch((err) => {
        console.warn('[translate-edition] active outline lookup failed, falling back to navTree:', err);
        return null;
      }),
      siblingQuery(),
    ]);

    const findMatchingVariant = (rows: typeof siblingRows) =>
      rows
        .filter((row) => {
          const sibProfile =
            row.repoProfile && typeof row.repoProfile === 'object'
              ? (row.repoProfile as Record<string, unknown>)
              : null;
          const sibRootId = getTranslationRootId(sibProfile) ?? row.id;
          return sibRootId === rootRepo.id || row.id === rootRepo.id || row.id === sourceRepo.id;
        })
        .find((row) => {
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

    const reuseExistingVariant = async (variant: NonNullable<ReturnType<typeof findMatchingVariant>>) => {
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
            rootRepositoryId: rootRepo.id,
            targetLang,
            targetLangName: targetLangMeta?.name || targetLang,
            userId,
            modelOverride: body.model,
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

      const focusStem = body.focusDocPath ? normalizeDocStem(body.focusDocPath) : '';
      const focusDoc =
        (focusStem
          ? existingDocs.find(
              (d) => d.path === body.focusDocPath || normalizeDocStem(d.path) === focusStem,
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
          model: body.model,
          priority: isFocus ? TRANSCRIPTION_JIT_PRIORITY : Math.max(0, 10000 - i * 20),
        });
        queuedCount++;
      }

      invalidateWebL1Projection(variant.id);
      invalidateWebL1Projection(`${sourceRepo.owner}/${sourceRepo.repo}`);
      revalidatePath(`/docs/${sourceRepo.owner}/${sourceRepo.repo}`, 'layout');
      revalidatePath('/');

      return ok({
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
      });
    };

    const sourceChapterTitles = activeOutline
      ? allChaptersInTeachingOrder(activeOutline).map((c) => c.title)
      : [];
    const sourceLang = inferEditionLanguage({
      repoProfile: sourceProfile,
      chapterTitles: sourceChapterTitles,
    });
    assert(sourceLang !== targetLang, 'CONFLICT', '当前版本已是该语言');

    const existingVariant = findMatchingVariant(siblingRows);
    if (existingVariant) {
      return reuseExistingVariant(existingVariant);
    }

    const keyResolution = await resolveUserModelWithKeyStatus(userId);
    if (!keyResolution.ok) {
      throw ApiError.fromCode(keyResolution.code);
    }
    const userModel = keyResolution.model;
    const resolvedModel =
      (body.model && body.model.trim()) || userModel.modelId?.trim() || DEFAULT_AI_MODEL;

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

    const sourceDocsByPath = new Map(sourceDocs.map((d) => [d.path, d]));
    const orderedDocs: Array<{ path: string; title: string }> = [];
    const seenDocPaths = new Set<string>();

    const outlineSource: OutlineView | null = activeOutline;
    if (outlineSource) {
      for (const ch of allChaptersInTeachingOrder(outlineSource)) {
        for (const n of ch.nodes) {
          if (!n.docPath || seenDocPaths.has(n.docPath)) continue;
          if (!sourceDocsByPath.has(n.docPath)) continue;
          seenDocPaths.add(n.docPath);
          orderedDocs.push({
            path: n.docPath,
            title: n.title?.trim() || sourceDocsByPath.get(n.docPath)?.title || fallbackTitleFromPath(n.docPath),
          });
        }
      }
    } else {
      for (const entry of flattenNavTreeForTranslation(translationOriginNavTree)) {
        if (!sourceDocsByPath.has(entry.path) || seenDocPaths.has(entry.path)) continue;
        seenDocPaths.add(entry.path);
        orderedDocs.push(entry);
      }
    }
    for (const d of sourceDocs) {
      if (seenDocPaths.has(d.path)) continue;
      seenDocPaths.add(d.path);
      orderedDocs.push({
        path: d.path,
        title: d.title?.trim() || fallbackTitleFromPath(d.path),
      });
    }

    const stringsToTranslate: string[] = [];
    const indexByText = new Map<string, number>();
    const registerText = (value?: string | null): number | null => {
      const trimmed = typeof value === 'string' ? value.trim() : '';
      if (!trimmed) return null;
      const existing = indexByText.get(trimmed);
      if (existing !== undefined) return existing;
      const idx = stringsToTranslate.length;
      stringsToTranslate.push(trimmed);
      indexByText.set(trimmed, idx);
      return idx;
    };

    const partSpecs = (outlineSource?.parts ?? [])
      .slice()
      .sort((a, b) => a.teachingOrder - b.teachingOrder)
      .map((part) => ({
        id: part.id,
        teachingOrder: part.teachingOrder,
        titleIdx: registerText(part.title),
        summaryIdx: registerText(part.summary),
        fallbackTitle: part.title,
        fallbackSummary: part.summary ?? undefined,
      }));

    const partByChapterId = new Map<string, string>();
    for (const part of outlineSource?.parts ?? []) {
      for (const ch of part.chapters) {
        partByChapterId.set(ch.id, part.id);
      }
    }

    const chapterSpecs = outlineSource
      ? allChaptersInTeachingOrder(outlineSource)
          .map((ch) => {
            const nodes = ch.nodes
              .filter((n) => n.docPath && seenDocPaths.has(n.docPath))
              .map((n) => ({
                sourcePath: n.docPath!,
                nodeType: (n.nodeType === 'code' ? 'code' : 'doc') as 'doc' | 'code',
                titleIdx: registerText(n.title),
                fallbackTitle: n.title || fallbackTitleFromPath(n.docPath!),
              }));
            if (nodes.length === 0) return null;
            return {
              partId: partByChapterId.get(ch.id) ?? null,
              chapterType: ch.chapterType || 'doc',
              teachingOrder: ch.teachingOrder,
              titleIdx: registerText(ch.title),
              summaryIdx: registerText(ch.summary),
              fallbackTitle: ch.title,
              fallbackSummary: ch.summary ?? undefined,
              nodes,
            };
          })
          .filter((c): c is NonNullable<typeof c> => c !== null)
      : orderedDocs.map((doc, idx) => ({
          partId: null as string | null,
          chapterType: 'doc',
          teachingOrder: idx + 1,
          titleIdx: registerText(doc.title),
          summaryIdx: null as number | null,
          fallbackTitle: doc.title,
          fallbackSummary: undefined as string | undefined,
          nodes: [
            {
              sourcePath: doc.path,
              nodeType: 'doc' as const,
              titleIdx: registerText(doc.title),
              fallbackTitle: doc.title,
            },
          ],
        }));

    const originReviewLlm =
      rootRepo.id === sourceRepo.id
        ? sourceRepo.reviewLlm
        : (rootRepo as { reviewLlm?: unknown }).reviewLlm;
    const reviewFocusSummary =
      originReviewLlm &&
      typeof originReviewLlm === 'object' &&
      !Array.isArray(originReviewLlm) &&
      typeof (originReviewLlm as Record<string, unknown>).focusSummary === 'string'
        ? String((originReviewLlm as Record<string, unknown>).focusSummary).trim()
        : '';
    const focusSummaryRaw =
      (typeof translationOriginProfile.focusSummary === 'string' &&
        translationOriginProfile.focusSummary.trim()) ||
      reviewFocusSummary ||
      chapterSpecs
        .map((ch) => ch.fallbackTitle)
        .slice(0, 6)
        .join(' → ');
    const focusSummaryIdx = registerText(focusSummaryRaw);

    const { translatedTexts } = await translateEditionMetadataStrings({
      items: stringsToTranslate,
      targetLanguageCode: targetLang,
      targetLanguageName: targetLangMeta?.name || targetLang,
      userId,
      repositoryId: sourceRepo.id,
      modelOverride: resolvedModel,
    });

    const getText = (idx: number | null, fallback?: string): string => {
      if (idx === null) return fallback ?? '';
      return translatedTexts.get(idx) || fallback || '';
    };

    const partTitleById = new Map<string, string>();
    const translatedParts = partSpecs.map((p) => {
      const title = getText(p.titleIdx, p.fallbackTitle);
      partTitleById.set(p.id, title);
      const summary = p.summaryIdx !== null ? getText(p.summaryIdx, p.fallbackSummary) : undefined;
      return {
        title,
        ...(summary ? { summary } : {}),
        teachingOrder: p.teachingOrder,
      };
    });

    const translatedDocTitleByPath = new Map<string, string>();
    const translatedChapters = chapterSpecs.map((ch) => {
      const chapterTitle = getText(ch.titleIdx, ch.fallbackTitle);
      const chapterSummary = ch.summaryIdx !== null ? getText(ch.summaryIdx, ch.fallbackSummary) : undefined;
      const nodes = ch.nodes.map((n) => {
        const nodeTitle = getText(n.titleIdx, n.fallbackTitle);
        if (!translatedDocTitleByPath.has(n.sourcePath)) {
          translatedDocTitleByPath.set(n.sourcePath, ch.nodes.length === 1 ? chapterTitle : nodeTitle);
        }
        return {
          sourcePath: n.sourcePath,
          title: nodeTitle,
          nodeType: n.nodeType,
        };
      });
      const partTitle = ch.partId ? partTitleById.get(ch.partId) : undefined;
      const chapterType: 'code' | 'doc' | 'mixed' =
        ch.chapterType === 'code' || ch.chapterType === 'doc' ? ch.chapterType : 'mixed';
      return {
        title: chapterTitle,
        ...(chapterSummary ? { summary: chapterSummary } : {}),
        chapterType,
        teachingOrder: ch.teachingOrder,
        ...(partTitle ? { partTitle } : {}),
        nodes,
      };
    });

    const outlineDraft: OutlineDraft = {
      parts: translatedParts,
      chapters: translatedChapters,
    };

    const translatedDocuments = orderedDocs.map((d) => ({
      path: d.path,
      title: translatedDocTitleByPath.get(d.path) || d.title,
    }));

    const translatedFocusSummary =
      focusSummaryIdx !== null ? getText(focusSummaryIdx, focusSummaryRaw) : undefined;

    const derivedProfile: Record<string, unknown> = {};
    for (const key of LINEAGE_PROFILE_KEYS) {
      if (translationOriginProfile[key] !== undefined) {
        derivedProfile[key] = translationOriginProfile[key];
      }
    }
    const baseLabel = deriveEditionLabel(rootRepo.repoProfile, rootRepo.transcriptionModels);
    const glossaryPairs: Array<{ source: string; translated: string }> = [];
    for (const ch of chapterSpecs) {
      const translatedTitle = getText(ch.titleIdx, ch.fallbackTitle);
      const originalTitle = ch.fallbackTitle;
      glossaryPairs.push({ source: originalTitle, translated: translatedTitle });
    }
    const translationGlossary = buildTranslationGlossary(glossaryPairs);

    derivedProfile.targetLanguage = targetLang;
    derivedProfile.translationOfRepositoryId = rootRepo.id;
    derivedProfile.translationOfEdition = rootRepo.edition ?? '';
    derivedProfile.sourceRepositoryIdForTranslation = translationOriginId;
    derivedProfile.transcriptionModel = resolvedModel;
    if (translationGlossary) {
      derivedProfile.translationGlossary = translationGlossary;
    }
    if (baseLabel) {
      derivedProfile.editionLabel = baseLabel;
    }
    if (translatedFocusSummary) {
      derivedProfile.focusSummary = translatedFocusSummary;
    }

    // Re-check after outline title translation to prevent concurrent requests creating duplicate variants.
    const postLlmSiblings = await siblingQuery();
    const concurrentVariant = findMatchingVariant(postLlmSiblings);
    if (concurrentVariant) {
      return reuseExistingVariant(concurrentVariant);
    }

    const newEditionKey = generateEditionKey();
    const sidecarRes = await callSidecar<{
      ok: boolean;
      repositoryId: string;
      edition: string;
      outlineId: string;
      queuedCount: number;
      focusDocumentId?: string;
    }>(
      '/v1/repos/translate-edition',
      {
        userId,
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
        repoProfile: derivedProfile,
        documents: translatedDocuments,
        outlineDraft,
        focusDocPath: body.focusDocPath ?? '',
        model: resolvedModel,
        targetLanguage: targetLang,
      },
      { label: 'translate-edition /v1/repos/translate-edition', timeoutMs: 30_000 },
    );

    invalidateWebL1Projection(sidecarRes.repositoryId);
    invalidateWebL1Projection(`${sourceRepo.owner}/${sourceRepo.repo}`);
    revalidatePath(`/docs/${sourceRepo.owner}/${sourceRepo.repo}`, 'layout');
    revalidatePath('/');

    return ok(
      {
        repositoryId: sidecarRes.repositoryId,
        edition: sidecarRes.edition,
        outlineId: sidecarRes.outlineId,
        queuedCount: sidecarRes.queuedCount,
        focusDocumentId: sidecarRes.focusDocumentId,
        focusDocumentReady: false,
        targetLanguage: targetLang,
        chapterCount: translatedDocuments.length,
        processedDocsCount: 0,
        alreadyExisted: false,
        label: deriveEditionLabel(derivedProfile, [resolvedModel]),
        focusSummary: translatedFocusSummary ?? null,
        chapterTitles: translatedChapters.map((c) => c.title),
        repoProfile: derivedProfile,
      },
      201,
    );
  },
});
