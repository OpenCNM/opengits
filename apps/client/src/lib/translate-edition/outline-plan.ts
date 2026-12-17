import { createHash } from 'node:crypto';
import {
  buildTranslationGlossary,
  translateEditionMetadataStrings,
} from '@/lib/edition-metadata-translator';
import { deriveEditionLabel } from '@/lib/repository-resolver';
import { allChaptersInTeachingOrder, type OutlineView } from '@/lib/outline-reader';
import type { OutlineDraft } from '@/lib/mcp/ingest-orchestrator';

export const LINEAGE_PROFILE_KEYS = [
  'description',
  'descriptionZh',
  'descriptionEn',
  'scopeKind',
  'scopePath',
  'ingestPrefix',
  'preset',
  'transcriptionPreset',
  'editionPreset',
  'stylePackId',
  'stylePackSnapshot',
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

export function fallbackTitleFromPath(docPath: string): string {
  const base = docPath.split('/').pop() || docPath;
  return base.replace(/\.(md|mdx|markdown|rst|adoc|tex|txt)$/i, '') || docPath;
}

export function normalizeContentSha256(content: string): string {
  const normalized = content.replace(/\r\n/g, '\n').trim();
  return createHash('sha256').update(`${normalized}\0`, 'utf8').digest('hex');
}

export function normalizeDocStem(p: string): string {
  return p.trim().toLowerCase().replace(/^\/+|\/+$/g, '').replace(/\.(md|mdx|markdown)$/i, '');
}

export function pickSourceDocsByPath<T extends { path: string; ownerUserId: string | null; status: string }>(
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

export function flattenNavTreeForTranslation(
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

export interface BuildTranslatedOutlinePlanParams {
  sourceRepoId: string;
  rootRepo: {
    id: string;
    edition: string | null;
    repoProfile: unknown;
    reviewLlm?: unknown;
    transcriptionModels: string[];
  };
  translationOriginId: string;
  translationOriginNavTree: unknown;
  translationOriginProfile: Record<string, unknown>;
  originReviewLlm: unknown;
  activeOutline: OutlineView | null;
  sourceDocs: Array<{ id: string; path: string; title: string | null; status: string; ownerUserId: string | null }>;
  targetLang: string;
  targetLangName: string;
  userId: string;
  resolvedModel: string;
}

export interface TranslatedOutlinePlan {
  outlineDraft: OutlineDraft;
  translatedDocuments: Array<{ path: string; title: string }>;
  derivedProfile: Record<string, unknown>;
  translatedFocusSummary?: string;
  chapterTitles: string[];
}

export async function buildTranslatedOutlinePlan(
  params: BuildTranslatedOutlinePlanParams,
): Promise<TranslatedOutlinePlan> {
  const {
    sourceRepoId,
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
  } = params;

  const sourceDocsByPath = new Map(sourceDocs.map((d) => [d.path, d]));
  const orderedDocs: Array<{ path: string; title: string }> = [];
  const seenDocPaths = new Set<string>();

  if (activeOutline) {
    for (const ch of allChaptersInTeachingOrder(activeOutline)) {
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

  const partSpecs = (activeOutline?.parts ?? [])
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
  for (const part of activeOutline?.parts ?? []) {
    for (const ch of part.chapters) {
      partByChapterId.set(ch.id, part.id);
    }
  }

  const chapterSpecs = activeOutline
    ? allChaptersInTeachingOrder(activeOutline)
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
    targetLanguageName: targetLangName,
    userId,
    repositoryId: sourceRepoId,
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
  const glossaryPairs = chapterSpecs.map((ch) => ({
    source: ch.fallbackTitle,
    translated: getText(ch.titleIdx, ch.fallbackTitle),
  }));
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

  return {
    outlineDraft,
    translatedDocuments,
    derivedProfile,
    translatedFocusSummary,
    chapterTitles: translatedChapters.map((c) => c.title),
  };
}
