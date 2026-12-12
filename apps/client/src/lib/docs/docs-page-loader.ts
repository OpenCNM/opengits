import { cache } from 'react';
import { prisma } from '@/lib/db';
import { getActiveOutline, type OutlineView } from '@/lib/outline-reader';
import { getWebL1OutlineProjectionById } from './web-outline-projection';
import { resolveReadableRepoContext } from './readable-repo-context';
import {
  resolveEffectiveChapterVersion,
  type ChapterVersionSummary,
  type ResolveEffectiveVersionOptions,
  type ResolvedChapterVersionResult,
} from '@/lib/state/chapter-version-projector';
import {
  buildRepoAssetUrl,
  inferDocSubsystem,
  canonicalizeIndexRedirect,
  buildVirtualApiDoc,
  resolveChapterAssets,
  type LoadDocPageOptions,
  type DocCognitiveScaffold,
  type DocPageResolution,
  type CachedRepoDocPageMetadata,
} from './docs-page-helpers';
import {
  fetchRepoDocPageMetadata,
  loadChapterVersionsWithContent,
  fetchActiveVersionContentById,
} from './docs-page-versions';
import {
  resolveLastReadRedirect,
  resolveDocumentBySlug,
  resolveMissingDocRedirect,
} from './docs-page-redirects';

export {
  buildRepoAssetUrl,
  inferDocSubsystem,
  fetchRepoDocPageMetadata,
  resolveEffectiveChapterVersion,
  type LoadDocPageOptions,
  type DocCognitiveScaffold,
  type DocPageResolution,
  type CachedRepoDocPageMetadata,
  type ChapterVersionSummary,
  type ResolveEffectiveVersionOptions,
  type ResolvedChapterVersionResult,
};

export async function loadDocPageData({
  owner,
  repo,
  slug,
  version,
  branch,
  edition,
  versionParam,
  userId,
}: LoadDocPageOptions): Promise<DocPageResolution> {
  const editionQuery = edition ? `?edition=${encodeURIComponent(edition)}` : '';

  const access = await resolveReadableRepoContext(owner, repo, version || branch, edition, userId);
  if (access.status !== 'allowed') {
    return { type: 'not-found' };
  }

  let repository = access.repository;
  let outlineCache: OutlineView | null | undefined = undefined;

  if (repository?.id) {
    const l1Proj = await getWebL1OutlineProjectionById(repository.id);
    if (l1Proj && l1Proj.repositoryId === repository.id && l1Proj.repoSnapshot) {
      repository = { ...l1Proj.repoSnapshot, ...repository };
      if (l1Proj.outline && l1Proj.outline.outlineId) {
        outlineCache = l1Proj.outline;
      }
    }
  }

  // 307 strips stale ?edition= so the URL bar and cache reflect the resolved edition.
  if (edition && access.editionMiss) {
    const slugPath = slug && slug.length > 0 ? `/${slug.join('/')}` : '';
    return { type: 'redirect', url: `/docs/${owner}/${repo}${slugPath}` };
  }

  const editionFallback =
    edition && access.resolvedEdition !== edition
      ? { requestedEdition: edition }
      : undefined;

  const rawPath = slug ? slug.join('/') : '';
  const canonicalRedirect = canonicalizeIndexRedirect(owner, repo, rawPath, editionQuery);
  if (canonicalRedirect) {
    return canonicalRedirect;
  }

  let relativePath = rawPath;
  if (!relativePath) {
    relativePath = 'README.md';
  } else if (!/\.(md|mdx|markdown)$/i.test(relativePath)) {
    relativePath = `${relativePath}.md`;
  }

  const getOutline = async () => {
    if (outlineCache === undefined) {
      try {
        const l1Proj = await getWebL1OutlineProjectionById(repository.id);
        if (l1Proj?.outline && l1Proj.outline.outlineId) {
          outlineCache = l1Proj.outline;
          return outlineCache;
        }
        outlineCache = await getActiveOutline(repository.id);
      } catch (e) {
        console.warn('[DocsPageLoader] Failed to read active outline:', e);
        outlineCache = null;
      }
    }
    return outlineCache;
  };

  if (!slug || slug.length === 0) {
    const lastReadRedirect = await resolveLastReadRedirect(userId, repository.id, owner, repo, editionQuery);
    if (lastReadRedirect) {
      return lastReadRedirect;
    }
  }

  const resolved = await resolveDocumentBySlug({
    repository,
    owner,
    repo,
    slug,
    rawPath,
    initialRelativePath: relativePath,
    userId,
    getOutline,
  });
  let doc = resolved.doc;
  relativePath = resolved.relativePath;

  if (!doc) {
    const virtualDoc = buildVirtualApiDoc(repository, rawPath);
    if (virtualDoc) {
      doc = virtualDoc;
      relativePath = 'api-reference.md';
    }
  }

  if (!doc) {
    const redirect = await resolveMissingDocRedirect({
      owner,
      repo,
      slug,
      rawPath,
      editionQuery,
      repository,
      userId,
      getOutline,
    });
    return redirect ?? { type: 'not-found' };
  }

  // Never persist reading bookmarks for virtual API reference docs.
  const isVirtualDoc = Boolean((doc as { isVirtual?: boolean }).isVirtual);
  if (userId && prisma.userReadingProgress && !isVirtualDoc) {
    try {
      await prisma.userReadingProgress.upsert({
        where: { userId_repositoryId: { userId, repositoryId: repository.id } },
        update: { lastReadPath: doc.path },
        create: { userId, repositoryId: repository.id, lastReadPath: doc.path },
      });
    } catch (e) {
      console.warn('[DocsPageLoader] Failed to update reading bookmark:', e);
    }
  }

  const isPublic = !!doc.repository?.isPublic;
  const hasRepoProfile = !!doc.repository?.repoProfile;

  const [repoMeta, versionData, activeUpdateJob] = await Promise.all([
    fetchRepoDocPageMetadata(doc.repositoryId, owner, repo, isPublic, hasRepoProfile),
    isVirtualDoc
      ? Promise.resolve({
          chapterVersions: [],
          viewerVersionVotes: new Set<string>(),
          validContentIds: new Set<string>(),
          inlineContentById: new Map(),
        })
      : loadChapterVersionsWithContent(doc.id, userId ?? undefined),
    isVirtualDoc
      ? Promise.resolve(null)
      : prisma.chapterUpdateJob.findFirst({
          where: { documentId: doc.id, status: { in: ['PENDING', 'CLAIMED', 'TRIAL'] } },
          select: { id: true, status: true, kind: true, frozenCredits: true, voteDeadline: true, claimedBy: true },
          orderBy: { createdAt: 'asc' },
        }).catch((e) => {
          console.warn('[DocsPageLoader] Failed to fetch active chapter update job:', e);
          return null;
        }),
  ]);

  const { chapterVersions, viewerVersionVotes, validContentIds, inlineContentById } = versionData;
  const { syncHistory, maintainerId, unprocessedCount } = repoMeta;
  const showAutoSyncSwitch = !!userId && maintainerId === userId;

  const { activeVersion, sanitizedVersions, hasFallback } = resolveEffectiveChapterVersion(
    chapterVersions,
    { versionParam, userId, validContentIds }
  );

  if (activeVersion?.contentId && validContentIds.has(activeVersion.contentId)) {
    const inline = inlineContentById?.get(activeVersion.contentId);
    const activeContent =
      inline !== undefined ? inline : await fetchActiveVersionContentById(activeVersion.contentId);
    if (activeContent) {
      doc = { ...doc, content: activeContent };
    }
  } else if (hasFallback) {
    console.warn(
      `[DocsPageLoader] Version corrupted or fallback applied for doc=${doc.id}, requestedParam=${versionParam}`
    );
  }

  if (!doc) {
    return { type: 'not-found' };
  }

  const repoProfile = (doc.repository?.repoProfile || repoMeta.repoProfile || null) as Record<string, any> | null;
  const chapterAssets = resolveChapterAssets(owner, repo, doc.repository?.branch, doc.path, repoProfile);

  return {
    type: 'doc',
    repository,
    doc,
    relativePath,
    rawPath,
    syncHistory,
    showAutoSyncSwitch,
    unprocessedCount,
    chapterVersions: sanitizedVersions,
    viewerVersionVotes,
    activeVersion,
    activeUpdateJob,
    repoProfile,
    chapterAssets,
    editionFallback,
    cognitiveScaffold: null,
    activeOutline: outlineCache,
  };
}

// Request-scoped memo deduplicates generateMetadata + Page calls and evicts failures so Page retries transient errors.
const getDocPageRequestCache = cache(() => new Map<string, Promise<DocPageResolution>>());

function docPageRequestCacheKey(o: LoadDocPageOptions): string {
  return JSON.stringify([
    o.owner,
    o.repo,
    o.slug ?? null,
    o.version ?? null,
    o.branch ?? null,
    o.edition ?? null,
    o.versionParam ?? null,
    o.userId ?? null,
  ]);
}

export function withRequestMemo<T>(
  store: Map<string, Promise<T>>,
  key: string,
  load: () => Promise<T>
): Promise<T> {
  let p = store.get(key);
  if (!p) {
    p = load().catch((err) => {
      store.delete(key);
      throw err;
    });
    store.set(key, p);
  }
  return p;
}

export function loadDocPageDataCached(options: LoadDocPageOptions): Promise<DocPageResolution> {
  return withRequestMemo(getDocPageRequestCache(), docPageRequestCacheKey(options), () =>
    loadDocPageData(options)
  );
}
