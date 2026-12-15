import type { OutlineView } from '@/lib/outline-reader';
import type { ChapterAsset } from '@/components/mdx/ChapterFoldout';
import type { ChapterMapEntry } from '@/engine/chapter-map';
import { GITHUB_ENDPOINTS, ENGINE_CONFIG } from '@/lib/config';
import { isWebDocRepository } from '@/lib/repository-origin';
import { MODULE_ROLE_PATTERNS } from '@/engine/language-map';

// Repo-relative assets must expand to GitHub blob URLs so the app router does not treat them as 404 routes.
export function buildRepoAssetUrl(
  owner: string,
  repo: string,
  branch: string | null | undefined,
  assetPath: string
): string | undefined {
  if (/^https?:\/\//i.test(assetPath)) return assetPath;
  if (isWebDocRepository({ owner, repo })) return undefined;
  const ref = branch || ENGINE_CONFIG.defaultBranch;
  return `${GITHUB_ENDPOINTS.web}/${owner}/${repo}/blob/${encodeURIComponent(ref)}/${assetPath.split('/').map(encodeURIComponent).join('/')}`;
}

export interface LoadDocPageOptions {
  owner: string;
  repo: string;
  slug?: string[];
  version?: string;
  branch?: string;
  edition?: string;
  versionParam?: string;
  userId?: string | null;
}

export interface DocCognitiveScaffold {
  subsystemName: string;
  subsystemDuty?: string;
  backboneFiles: Array<{
    path: string;
    role: string;
    pageRank: number;
  }>;
}

export type DocPageResolution =
  | { type: 'not-found' }
  | { type: 'redirect'; url: string }
  | {
      type: 'doc';
      repository: any;
      doc: any & { cognitiveScaffold?: DocCognitiveScaffold | null };
      relativePath: string;
      rawPath: string;
      syncHistory: any[];
      showAutoSyncSwitch: boolean;
      unprocessedCount: number;
      chapterVersions: any[];
      viewerVersionVotes: Set<string>;
      activeVersion: any | null;
      activeUpdateJob: any | null;
      repoProfile: any | null;
      chapterAssets?: ChapterAsset[] | null;
      editionFallback?: { requestedEdition: string };
      cognitiveScaffold?: DocCognitiveScaffold | null;
      activeOutline?: OutlineView | null;
    };

export interface CachedRepoDocPageMetadata {
  syncHistory: any[];
  maintainerId: string | null;
  unprocessedCount: number;
  repoProfile?: Record<string, any> | null;
}

export function inferDocSubsystem(
  docPath: string,
  docTitle?: string | null
): { subsystemName: string; subsystemDuty: string } {
  const cleanPath = (docPath || '').replace(/^[0-9]+[_-]/, '').replace(/\.mdx?$/, '');
  let segments = cleanPath.split('/').filter(Boolean);
  if (segments.length > 1 && /^(docs?|documentation|guide|manual|book|wiki|site)$/i.test(segments[0])) {
    segments = segments.slice(1);
  }
  const subsystemRaw = segments.length > 1 ? segments[0] : (segments[0] || 'core');
  const subsystemName = subsystemRaw.replace(/^[0-9]+[_-]/, '') || 'core';

  let subsystemDuty: string | undefined;
  const combinedContext = `${subsystemName} ${docPath} ${docTitle || ''}`;
  for (const rule of MODULE_ROLE_PATTERNS.subsystemDuties) {
    if (rule.pattern.test(combinedContext)) {
      subsystemDuty = rule.description;
      break;
    }
  }
  if (!subsystemDuty) {
    subsystemDuty = `负责 ${subsystemName} 子模块的核心功能实现与物理代码拓扑流。`;
  }

  return { subsystemName, subsystemDuty };
}

// 301 canonicalizes /index and /readme variants to prevent duplicate URL caching.
export function canonicalizeIndexRedirect(
  owner: string,
  repo: string,
  rawPath: string,
  editionQuery: string
): { type: 'redirect'; url: string } | null {
  if (!rawPath) return null;
  const normRaw = rawPath.toLowerCase();
  if (normRaw === 'index' || normRaw === 'readme') {
    return { type: 'redirect', url: `/docs/${owner}/${repo}${editionQuery}` };
  }
  if (normRaw.endsWith('/index') || normRaw.endsWith('/readme')) {
    const parentPath = rawPath.slice(0, rawPath.lastIndexOf('/'));
    return { type: 'redirect', url: `/docs/${owner}/${repo}/${parentPath}${editionQuery}` };
  }
  return null;
}

export function buildVirtualApiDoc(repository: any, rawPath: string): any | null {
  const profile = (repository.repoProfile as Record<string, unknown> | null) ?? {};
  const normRaw = (rawPath || '').toLowerCase().replace(/^\/+|\/+$/g, '');
  if (
    (normRaw === 'api-reference' || normRaw === 'api' || normRaw === 'openapi') &&
    (profile.hasOpenApi || profile.openApiUrl)
  ) {
    const apiTitle = (profile.openApiTitle as string) || 'API Reference';
    return {
      id: `virtual-api-${repository.id}`,
      repositoryId: repository.id,
      path: 'api-reference.md',
      title: apiTitle,
      content: `# ${apiTitle}\n\nOpenAPI 规范驱动的 1:1 双栏交互式参考视窗。`,
      contentId: null,
      ownerUserId: null,
      status: 'PROCESSED',
      generationLevel: 1,
      repository,
      isVirtual: true,
    };
  }
  return null;
}

export function resolveChapterAssets(
  owner: string,
  repo: string,
  branch: string | null | undefined,
  docPath: string | null | undefined,
  repoProfile: Record<string, any> | null
): ChapterAsset[] | null {
  if (!repoProfile || typeof repoProfile !== 'object' || !docPath) return null;

  const chapterMap = (repoProfile as { chapterMap?: ChapterMapEntry[] }).chapterMap;
  if (Array.isArray(chapterMap) && chapterMap.length > 0) {
    const entry =
      chapterMap.find((e) => e.mainPath === docPath) ??
      chapterMap.find((e) => (e.assetPaths || []).some((a) => a.path === docPath));
    if (entry && entry.assetPaths && entry.assetPaths.length > 0) {
      return entry.assetPaths.map((a) => ({
        path: a.path,
        type: (a.kind || 'resource').toUpperCase(),
        downloadUrl: buildRepoAssetUrl(owner, repo, branch, a.path),
      }));
    }
    return null;
  }

  if (repoProfile.chapterAssets) {
    const rawChapterAssets = repoProfile.chapterAssets as Record<string, ChapterAsset[]>;
    const pathSegments = docPath.split('/').filter(Boolean);
    for (const seg of pathSegments) {
      if (rawChapterAssets[seg] && rawChapterAssets[seg].length > 0) {
        return rawChapterAssets[seg].map((a) => ({
          ...a,
          downloadUrl: a.downloadUrl || buildRepoAssetUrl(owner, repo, branch, a.path),
        }));
      }
    }
  }
  return null;
}

export function findFirstNavFileUrl(nodes: any[], owner: string, repo: string): string | null {
  for (const node of nodes) {
    if (node.type === 'file') {
      if (node.path) {
        const clean = node.path.replace(/\.mdx?$/i, '');
        const lower = clean.toLowerCase();
        if (lower === 'index' || lower === 'readme') {
          return `/docs/${owner}/${repo}`;
        }
        if (lower.endsWith('/index') || lower.endsWith('/readme')) {
          const parent = clean.slice(0, clean.lastIndexOf('/'));
          return `/docs/${owner}/${repo}/${parent}`;
        }
        return `/docs/${owner}/${repo}/${clean}`;
      }
      if (node.url && !/^https?:\/\//i.test(node.url)) {
        return node.url;
      }
    }
    if (node.children) {
      const url = findFirstNavFileUrl(node.children, owner, repo);
      if (url) return url;
    }
  }
  return null;
}
