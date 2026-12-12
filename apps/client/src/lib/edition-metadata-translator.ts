import { prisma } from '@/lib/db';
import { callSidecar } from '@/lib/sidecar-client';
import { ApiError } from '@/lib/api/server/api-error';
import { generateCompletionText, getModel, trackTokenUsage } from '@/lib/ai';
import { parseTranslatedTitleBatch } from '@/lib/ai/salvage-structured';
import { resolveUserModelWithKeyStatus } from '@/lib/ai/user-model-resolver';
import { parseChapterTitle } from '@/lib/chapter-title';
import { DEFAULT_AI_MODEL } from '@/lib/constants';
import { invalidateWebL1Projection } from '@/lib/docs/web-outline-projection';
import { getTranslationRootId, inferEditionLanguage } from '@/lib/edition-languages';
import { normalizeLocale } from '@/lib/languages';

const HAN_CHAR_RE = /\p{Script=Han}/u;
const ENGLISH_WORD_RE = /[a-zA-Z]{4,}/;

export function buildTranslationGlossary(
  pairs: Array<{ source: string; translated: string }>,
): string {
  const seen = new Set<string>();
  const lines: string[] = [];
  let totalChars = 0;
  for (const pair of pairs) {
    const src = pair.source.trim();
    const dst = pair.translated.trim();
    if (!src || !dst || src === dst) continue;
    const dedupKey = src.toLowerCase();
    if (seen.has(dedupKey)) continue;
    seen.add(dedupKey);
    const entry = `- ${src} => ${dst}`;
    if (totalChars + entry.length + 1 > 1800) break;
    lines.push(entry);
    totalChars += entry.length + 1;
    if (lines.length >= 30) break;
  }
  return lines.join('\n');
}

export function buildEditionMetadataTranslationPrompt(
  items: string[],
  targetLanguageName: string,
  targetLanguageCode: string,
  retryHint?: string,
): string {
  const payloadObj: Record<string, string> = {};
  items.forEach((item, idx) => {
    payloadObj[String(idx)] = item;
  });

  const retryBlock = retryHint ? `\nCRITICAL CORRECTION:\n${retryHint}\n` : '';
  return `You are a precision technical translator localizing tutorial curriculum metadata into ${targetLanguageName} (locale code: ${targetLanguageCode}).

TASK:
Translate every value in the input JSON object 1:1 into natural, fluent ${targetLanguageName}.

RULES:
1. Preserve every JSON key ("0" through "${Math.max(0, items.length - 1)}") identically. Return EVERY key in the output JSON object.
2. Translate ALL prose faithfully into ${targetLanguageName} WITHOUT truncating, summarizing, or omitting details (especially chapter summaries or course focus sentences).
3. Localize chapter and module prefixes naturally into ${targetLanguageName} while keeping the numbering exact (e.g., for English use "Chapter 2: ..." and "Module 1: ..."; for Korean use "제 2 장: ..."; for Japanese use "第 2 章：...").
4. Keep technical proper nouns, identifiers, acronyms, code symbols, and file paths intact (e.g., RPC, OAuth, CLI, UI, API, MCP, Web, TypeScript, React, stdio).
5. Output ONLY a valid JSON object mapping string indices ("0", "1", ...) to translated strings. No markdown fences or commentary.
${retryBlock}
INPUT JSON:
${JSON.stringify(payloadObj, null, 2)}`;
}

export function isMetadataTranslatedToTarget(
  sourceItems: string[],
  translatedMap: Map<number, string>,
  targetLangCode: string,
): boolean {
  if (sourceItems.length === 0) return true;
  if (translatedMap.size < sourceItems.length) return false;

  const translatedItems: string[] = [];
  for (let i = 0; i < sourceItems.length; i++) {
    const val = translatedMap.get(i)?.trim() ?? '';
    if (!val) return false;
    translatedItems.push(val);
  }

  const normalizedTarget = (normalizeLocale(targetLangCode) ?? targetLangCode).trim().toLowerCase();
  const hanSourceIndices: number[] = [];
  let nonHanProseCount = 0;

  for (let i = 0; i < sourceItems.length; i++) {
    const src = sourceItems[i];
    if (HAN_CHAR_RE.test(src)) {
      hanSourceIndices.push(i);
    } else if (ENGLISH_WORD_RE.test(src)) {
      nonHanProseCount++;
    }
  }

  if (
    hanSourceIndices.length > 0 &&
    normalizedTarget !== 'zh-cn' &&
    normalizedTarget !== 'zh-tw' &&
    normalizedTarget !== 'ja'
  ) {
    const stillHanCount = hanSourceIndices.filter((idx) => HAN_CHAR_RE.test(translatedItems[idx])).length;
    if (stillHanCount * 2 > hanSourceIndices.length) {
      return false;
    }
    const inferred = inferEditionLanguage({ repoProfile: null, chapterTitles: translatedItems });
    if (inferred === 'zh-CN') {
      return false;
    }
  }

  if ((normalizedTarget === 'zh-cn' || normalizedTarget === 'zh-tw') && nonHanProseCount > 0) {
    const inferred = inferEditionLanguage({ repoProfile: null, chapterTitles: translatedItems });
    if (inferred !== 'zh-CN') {
      return false;
    }
  }

  return true;
}

export async function translateEditionMetadataStrings(params: {
  items: string[];
  targetLanguageCode: string;
  targetLanguageName: string;
  userId: string;
  repositoryId: string;
  modelOverride?: string;
}): Promise<{ translatedTexts: Map<number, string>; resolvedModel: string }> {
  const { items, targetLanguageCode, targetLanguageName, userId, repositoryId, modelOverride } = params;
  if (items.length === 0) {
    return { translatedTexts: new Map(), resolvedModel: modelOverride?.trim() || DEFAULT_AI_MODEL };
  }

  const keyResolution = await resolveUserModelWithKeyStatus(userId);
  if (!keyResolution.ok) {
    throw ApiError.fromCode(keyResolution.code);
  }
  const userModel = keyResolution.model;
  const resolvedModel =
    (modelOverride && modelOverride.trim()) || userModel.modelId?.trim() || DEFAULT_AI_MODEL;
  const modelInstance = getModel(userModel.provider, resolvedModel, {
    apiKey: userModel.apiKey,
    baseURL: userModel.baseURL,
    apiFormat: userModel.apiFormat,
  });

  let retryHint: string | undefined;

  for (let attempt = 0; attempt < 2; attempt++) {
    const prompt = buildEditionMetadataTranslationPrompt(
      items,
      targetLanguageName,
      targetLanguageCode,
      retryHint,
    );
    try {
      const aiRes = await generateCompletionText({
        prompt,
        model: modelInstance,
        modelHandle: userModel,
        provider: userModel.provider,
        modelId: resolvedModel,
        userId,
        source: 'tutor_explanation',
        temperature: 0.1,
        disableThinking: true,
      });

      if (aiRes.usage) {
        trackTokenUsage(aiRes.usage, {
          userId,
          keyOrigin: 'user',
          repositoryId,
          source: 'tutor_explanation',
          model: resolvedModel,
          provider: userModel.provider,
        });
      }

      const parsed = parseTranslatedTitleBatch(aiRes.text, items.length);
      if (isMetadataTranslatedToTarget(items, parsed, targetLanguageCode)) {
        return { translatedTexts: parsed, resolvedModel };
      }

      retryHint = `Previous output was incomplete or still in the source language (${parsed.size}/${items.length} keys parsed). Translate EVERY key "0".."${items.length - 1}" completely into ${targetLanguageName} (${targetLanguageCode}) as valid JSON.`;
    } catch (err) {
      if (attempt === 1) {
        throw err;
      }
      console.warn('[edition-metadata-translator] attempt failed, retrying:', err);
      retryHint = `Previous request failed; respond strictly with a valid JSON object containing keys "0".."${items.length - 1}" translated into ${targetLanguageName}.`;
    }
  }

  throw ApiError.fromCode('UPSTREAM_SERVER_ERROR', {
    message: '章节标题翻译校验未通过，请稍后重试',
  });
}

function asProfileRecord(raw: unknown): Record<string, unknown> {
  return raw && typeof raw === 'object' && !Array.isArray(raw)
    ? (raw as Record<string, unknown>)
    : {};
}

function isTargetTextHealthy(text: string, targetLang: string): boolean {
  const trimmed = text.trim();
  if (!trimmed) return false;
  const inferred = inferEditionLanguage({ repoProfile: null, chapterTitles: [trimmed] });
  const normTarget = (normalizeLocale(targetLang) ?? targetLang).toLowerCase();
  if (normTarget === 'zh-cn' || normTarget === 'zh-tw') {
    return inferred === 'zh-CN';
  }
  if (normTarget === 'ja') {
    return inferred === 'ja' || !HAN_CHAR_RE.test(trimmed);
  }
  return inferred !== 'zh-CN' && !HAN_CHAR_RE.test(trimmed);
}

export async function healVariantMetadataIfNeeded(params: {
  repositoryId: string;
  rootRepositoryId?: string;
  targetLang: string;
  targetLangName: string;
  userId: string;
  modelOverride?: string;
}): Promise<{
  healed: boolean;
  chapterTitles: string[];
  repoProfile: Record<string, unknown> | null;
}> {
  const variant = await prisma.repository.findUnique({
    where: { id: params.repositoryId },
    select: {
      id: true,
      owner: true,
      repo: true,
      repoProfile: true,
      documents: {
        orderBy: [{ createdAt: 'asc' }, { path: 'asc' }],
        select: { id: true, path: true, title: true },
      },
      outlines: {
        where: { isActive: true },
        orderBy: { version: 'desc' },
        take: 1,
        select: {
          id: true,
          parts: {
            orderBy: { teachingOrder: 'asc' },
            select: {
              id: true,
              teachingOrder: true,
              title: true,
              summary: true,
              chapters: {
                orderBy: { teachingOrder: 'asc' },
                select: {
                  id: true,
                  teachingOrder: true,
                  title: true,
                  summary: true,
                  nodes: {
                    orderBy: { teachingOrder: 'asc' },
                    select: { id: true, documentId: true, title: true },
                  },
                },
              },
            },
          },
          chapters: {
            where: { partId: null },
            orderBy: { teachingOrder: 'asc' },
            select: {
              id: true,
              teachingOrder: true,
              title: true,
              summary: true,
              nodes: {
                orderBy: { teachingOrder: 'asc' },
                select: { id: true, documentId: true, title: true },
              },
            },
          },
        },
      },
    },
  });

  if (!variant) {
    return { healed: false, chapterTitles: [], repoProfile: null };
  }

  const variantProfile = asProfileRecord(variant.repoProfile);
  const variantOutline = variant.outlines[0];
  const variantParts = (variantOutline?.parts ?? []).slice().sort((a, b) => a.teachingOrder - b.teachingOrder);
  const variantChapters = [
    ...(variantOutline?.chapters ?? []),
    ...variantParts.flatMap((p) => p.chapters),
  ].sort((a, b) => a.teachingOrder - b.teachingOrder);

  const currentTitles: string[] =
    variantChapters.length > 0
      ? variantChapters.map((c) => c.title).filter((t) => t.trim().length > 0)
      : variant.documents.map((d) => d.title).filter((t): t is string => Boolean(t && t.trim()));

  const rootId = params.rootRepositoryId || getTranslationRootId(variantProfile) || variant.id;
  const rootRepo =
    rootId !== variant.id
      ? await prisma.repository.findUnique({
          where: { id: rootId },
          select: {
            id: true,
            repoProfile: true,
            reviewLlm: true,
            documents: {
              orderBy: [{ createdAt: 'asc' }, { path: 'asc' }],
              select: { id: true, path: true, title: true },
            },
            outlines: {
              where: { isActive: true },
              orderBy: { version: 'desc' },
              take: 1,
              select: {
                parts: {
                  orderBy: { teachingOrder: 'asc' },
                  select: {
                    teachingOrder: true,
                    title: true,
                    summary: true,
                    chapters: {
                      orderBy: { teachingOrder: 'asc' },
                      select: {
                        teachingOrder: true,
                        title: true,
                        summary: true,
                        nodes: {
                          orderBy: { teachingOrder: 'asc' },
                          select: { documentId: true, title: true },
                        },
                      },
                    },
                  },
                },
                chapters: {
                  where: { partId: null },
                  orderBy: { teachingOrder: 'asc' },
                  select: {
                    teachingOrder: true,
                    title: true,
                    summary: true,
                    nodes: {
                      orderBy: { teachingOrder: 'asc' },
                      select: { documentId: true, title: true },
                    },
                  },
                },
              },
            },
          },
        })
      : null;

  const rootProfile = asProfileRecord(rootRepo?.repoProfile);
  const rootReviewLlm = asProfileRecord(rootRepo?.reviewLlm);
  const rootOutline = rootRepo?.outlines[0];
  const rootParts = (rootOutline?.parts ?? []).slice().sort((a, b) => a.teachingOrder - b.teachingOrder);
  const rootChapters = [
    ...(rootOutline?.chapters ?? []),
    ...rootParts.flatMap((p) => p.chapters),
  ].sort((a, b) => a.teachingOrder - b.teachingOrder);

  const explicitMotherFocus =
    (typeof rootProfile.focusSummary === 'string' && rootProfile.focusSummary.trim()) ||
    (typeof rootReviewLlm.focusSummary === 'string' && rootReviewLlm.focusSummary.trim()) ||
    '';
  const motherChapterTitles = rootChapters.map((c) => c.title).filter((t) => t.trim().length > 0);
  const fallbackMotherFocus =
    motherChapterTitles.length > 0
      ? motherChapterTitles
          .map((t) => parseChapterTitle(t).cleanTitle || t)
          .slice(0, 6)
          .join(' → ')
      : '';
  const motherFocusSummary = explicitMotherFocus || fallbackMotherFocus;

  const normTarget = (normalizeLocale(params.targetLang) ?? params.targetLang).toLowerCase();
  const detectedLang = inferEditionLanguage({ repoProfile: null, chapterTitles: currentTitles });
  const titlesHealthy =
    currentTitles.length > 0 &&
    (detectedLang.toLowerCase() === normTarget ||
      (normTarget !== 'zh-cn' &&
        normTarget !== 'zh-tw' &&
        normTarget !== 'ja' &&
        detectedLang !== 'zh-CN' &&
        currentTitles.every((t) => !HAN_CHAR_RE.test(t))));

  const currentVariantFocus =
    typeof variantProfile.focusSummary === 'string' ? variantProfile.focusSummary.trim() : '';
  const focusHealthy =
    (!motherFocusSummary && !currentVariantFocus) ||
    (Boolean(currentVariantFocus) && isTargetTextHealthy(currentVariantFocus, params.targetLang));

  if (titlesHealthy && focusHealthy) {
    return {
      healed: false,
      chapterTitles: currentTitles,
      repoProfile: Object.keys(variantProfile).length > 0 ? variantProfile : null,
    };
  }

  const rootDocPathById = new Map((rootRepo?.documents ?? []).map((d) => [d.id, d.path]));
  const rootDocTitleByPath = new Map((rootRepo?.documents ?? []).map((d) => [d.path, d.title]));
  const variantDocPathById = new Map(variant.documents.map((d) => [d.id, d.path]));
  const { matchedPartByVariantId, matchedChapterByVariantId, rootNodeTitleByDocPath } =
    resolveAlignedRootSource({
      rootParts,
      rootChapters,
      rootDocPathById,
      variantParts,
      variantChapters,
      variantDocPathById,
    });

  const stringsToTranslate: string[] = [];
  const indexByText = new Map<string, number>();
  const registerText = (raw?: string | null): number | null => {
    const trimmed = typeof raw === 'string' ? raw.trim() : '';
    if (!trimmed) return null;
    const existing = indexByText.get(trimmed);
    if (existing !== undefined) return existing;
    const idx = stringsToTranslate.length;
    stringsToTranslate.push(trimmed);
    indexByText.set(trimmed, idx);
    return idx;
  };

  const partUpdates = variantParts.map((part) => {
    const srcPart = matchedPartByVariantId.get(part.id);
    const srcTitle = srcPart?.title?.trim() || part.title;
    const srcSummary = srcPart?.summary?.trim() || part.summary;
    return {
      id: part.id,
      titleIdx: registerText(srcTitle),
      summaryIdx: registerText(srcSummary),
      fallbackTitle: srcTitle,
      fallbackSummary: srcSummary ?? null,
    };
  });

  const chapterUpdates = variantChapters.map((ch) => {
    const srcCh = matchedChapterByVariantId.get(ch.id);
    const srcTitle = srcCh?.title?.trim() || ch.title;
    const srcSummary = srcCh?.summary?.trim() || ch.summary;
    const nodeUpdates = ch.nodes.map((node) => {
      const docPath = node.documentId ? variantDocPathById.get(node.documentId) : undefined;
      const srcNodeTitle =
        (docPath ? rootNodeTitleByDocPath.get(docPath) : undefined) || srcTitle || node.title;
      return {
        id: node.id,
        docPath,
        titleIdx: registerText(srcNodeTitle),
        fallbackTitle: srcNodeTitle,
      };
    });
    return {
      id: ch.id,
      sourceTitle: srcTitle,
      titleIdx: registerText(srcTitle),
      summaryIdx: registerText(srcSummary),
      fallbackTitle: srcTitle,
      fallbackSummary: srcSummary ?? null,
      nodeUpdates,
    };
  });

  const chapterTitleByDocPath = new Map<string, { titleIdx: number | null; fallbackTitle: string }>();
  for (const ch of chapterUpdates) {
    if (ch.nodeUpdates.length === 1 && ch.nodeUpdates[0].docPath) {
      chapterTitleByDocPath.set(ch.nodeUpdates[0].docPath, {
        titleIdx: ch.titleIdx,
        fallbackTitle: ch.fallbackTitle,
      });
    }
  }

  const docUpdates = variant.documents.map((doc) => {
    const fromSingleChapter = chapterTitleByDocPath.get(doc.path);
    if (fromSingleChapter) {
      return {
        id: doc.id,
        titleIdx: fromSingleChapter.titleIdx,
        fallbackTitle: fromSingleChapter.fallbackTitle,
      };
    }
    const srcDocTitle = rootDocTitleByPath.get(doc.path)?.trim() || doc.title || '';
    return {
      id: doc.id,
      titleIdx: registerText(srcDocTitle),
      fallbackTitle: srcDocTitle,
    };
  });

  const focusSummaryIdx = registerText(motherFocusSummary);

  const { translatedTexts } = await translateEditionMetadataStrings({
    items: stringsToTranslate,
    targetLanguageCode: params.targetLang,
    targetLanguageName: params.targetLangName,
    userId: params.userId,
    repositoryId: variant.id,
    modelOverride: params.modelOverride,
  });

  const getText = (idx: number | null, fallback?: string | null): string => {
    if (idx === null) return fallback ?? '';
    return translatedTexts.get(idx) || fallback || '';
  };

  const updatedChapterTitles = chapterUpdates.map((ch) => getText(ch.titleIdx, ch.fallbackTitle));
  const translatedFocusSummary =
    focusSummaryIdx !== null ? getText(focusSummaryIdx, motherFocusSummary) : currentVariantFocus;
  const glossaryPairs = chapterUpdates.map((ch, i) => ({
    source: ch.sourceTitle,
    translated: updatedChapterTitles[i] || ch.fallbackTitle,
  }));
  const glossary = buildTranslationGlossary(glossaryPairs);

  const updatedProfile: Record<string, unknown> = {
    ...variantProfile,
    ...(translatedFocusSummary ? { focusSummary: translatedFocusSummary } : {}),
    ...(glossary ? { translationGlossary: glossary } : {}),
  };

  const repoProfilePatch: Record<string, unknown> = {
    ...(translatedFocusSummary ? { focusSummary: translatedFocusSummary } : {}),
    ...(glossary ? { translationGlossary: glossary } : {}),
  };

  await callSidecar<{ ok: boolean }>(
    '/v1/repos/heal-edition-metadata',
    {
      repositoryId: variant.id,
      parts: partUpdates.map((p) => ({
        id: p.id,
        title: getText(p.titleIdx, p.fallbackTitle),
        ...(p.summaryIdx !== null ? { summary: getText(p.summaryIdx, p.fallbackSummary) } : {}),
      })),
      chapters: chapterUpdates.map((c) => ({
        id: c.id,
        title: getText(c.titleIdx, c.fallbackTitle),
        ...(c.summaryIdx !== null ? { summary: getText(c.summaryIdx, c.fallbackSummary) } : {}),
      })),
      nodes: chapterUpdates.flatMap((c) =>
        c.nodeUpdates.map((n) => ({
          id: n.id,
          title: getText(n.titleIdx, n.fallbackTitle),
        })),
      ),
      documents: docUpdates.map((d) => ({
        id: d.id,
        title: getText(d.titleIdx, d.fallbackTitle),
      })),
      repoProfilePatch,
    },
    { label: 'edition-metadata-translator /v1/repos/heal-edition-metadata', timeoutMs: 15_000 },
  );

  invalidateWebL1Projection(variant.id);
  invalidateWebL1Projection(`${variant.owner}/${variant.repo}`);

  return {
    healed: true,
    chapterTitles:
      updatedChapterTitles.length > 0
        ? updatedChapterTitles
        : docUpdates.map((d) => getText(d.titleIdx, d.fallbackTitle)),
    repoProfile: updatedProfile,
  };
}

export interface OutlineAlignRootPart {
  teachingOrder: number;
  title: string;
  summary: string | null;
  chapters: OutlineAlignRootChapter[];
}

export interface OutlineAlignRootChapter {
  teachingOrder: number;
  title: string;
  summary: string | null;
  nodes: Array<{ documentId: string | null; title: string }>;
}

export function resolveAlignedRootSource(params: {
  rootParts: OutlineAlignRootPart[];
  rootChapters: OutlineAlignRootChapter[];
  rootDocPathById: Map<string, string>;
  variantParts: Array<{
    id: string;
    teachingOrder: number;
    title: string;
    summary: string | null;
    chapters: Array<{ nodes: Array<{ documentId: string | null }> }>;
  }>;
  variantChapters: Array<{
    id: string;
    teachingOrder: number;
    title: string;
    summary: string | null;
    nodes: Array<{ id: string; documentId: string | null; title: string }>;
  }>;
  variantDocPathById: Map<string, string>;
}): {
  matchedPartByVariantId: Map<string, OutlineAlignRootPart>;
  matchedChapterByVariantId: Map<string, OutlineAlignRootChapter>;
  rootNodeTitleByDocPath: Map<string, string>;
} {
  const rootPartByOrder = new Map(params.rootParts.map((p) => [p.teachingOrder, p]));
  const rootChapterByOrder = new Map(params.rootChapters.map((c) => [c.teachingOrder, c]));
  const rootPartByDocPath = new Map<string, OutlineAlignRootPart>();
  const rootChapterByDocPath = new Map<string, OutlineAlignRootChapter>();
  const rootNodeTitleByDocPath = new Map<string, string>();

  for (const part of params.rootParts) {
    for (const ch of part.chapters) {
      for (const n of ch.nodes) {
        if (!n.documentId) continue;
        const docPath = params.rootDocPathById.get(n.documentId);
        if (docPath) rootPartByDocPath.set(docPath, part);
      }
    }
  }

  for (const ch of params.rootChapters) {
    for (const n of ch.nodes) {
      if (!n.documentId) continue;
      const docPath = params.rootDocPathById.get(n.documentId);
      if (docPath) {
        rootChapterByDocPath.set(docPath, ch);
        if (n.title.trim()) rootNodeTitleByDocPath.set(docPath, n.title);
      }
    }
  }

  const pickMajority = <T>(candidates: T[]): T | undefined => {
    if (candidates.length === 0) return undefined;
    const counts = new Map<T, number>();
    let best = candidates[0];
    let bestCount = 0;
    for (const item of candidates) {
      const next = (counts.get(item) ?? 0) + 1;
      counts.set(item, next);
      if (next > bestCount) {
        best = item;
        bestCount = next;
      }
    }
    return best;
  };

  const matchedPartByVariantId = new Map<string, OutlineAlignRootPart>();
  for (const part of params.variantParts) {
    const candidates: OutlineAlignRootPart[] = [];
    for (const ch of part.chapters) {
      for (const n of ch.nodes) {
        if (!n.documentId) continue;
        const docPath = params.variantDocPathById.get(n.documentId);
        const match = docPath ? rootPartByDocPath.get(docPath) : undefined;
        if (match) candidates.push(match);
      }
    }
    const aligned = pickMajority(candidates) ?? rootPartByOrder.get(part.teachingOrder);
    if (aligned) matchedPartByVariantId.set(part.id, aligned);
  }

  const matchedChapterByVariantId = new Map<string, OutlineAlignRootChapter>();
  for (const ch of params.variantChapters) {
    const candidates: OutlineAlignRootChapter[] = [];
    for (const n of ch.nodes) {
      if (!n.documentId) continue;
      const docPath = params.variantDocPathById.get(n.documentId);
      const match = docPath ? rootChapterByDocPath.get(docPath) : undefined;
      if (match) candidates.push(match);
    }
    const aligned = pickMajority(candidates) ?? rootChapterByOrder.get(ch.teachingOrder);
    if (aligned) matchedChapterByVariantId.set(ch.id, aligned);
  }

  return { matchedPartByVariantId, matchedChapterByVariantId, rootNodeTitleByDocPath };
}
