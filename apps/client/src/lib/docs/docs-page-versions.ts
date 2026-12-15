import { ignoreBestEffort } from '@/lib/best-effort';
import { prisma } from '@/lib/db';
import { resolveMaintainerUserId } from '@/lib/repository-maintainer';
import type { ChapterVersionSummary } from '@/lib/state/chapter-version-projector';
import type { CachedRepoDocPageMetadata } from './docs-page-helpers';

export async function fetchRepoDocPageMetadata(
  repositoryId: string,
  owner: string,
  repo: string,
  isPublic: boolean,
  hasRepoProfile: boolean
): Promise<CachedRepoDocPageMetadata> {
  const [syncHistory, maintainerId, unprocessedCount, repoWithProfile] = await Promise.all([
    prisma.importUpdateRun.findMany({
      where: { repositoryId, status: 'APPLIED' },
      select: {
        id: true,
        fromSha: true,
        toSha: true,
        finishedAt: true,
        createdAt: true,
        stats: true,
        plan: true,
        user: { select: { name: true, email: true } },
      },
      orderBy: { createdAt: 'desc' },
      take: 5,
    }).catch(() => { ignoreBestEffort(); return []; }),

    isPublic ? resolveMaintainerUserId(repositoryId).catch(() => { ignoreBestEffort(); return null; }) : null,

    !isPublic
      ? prisma.document.count({ where: { repositoryId, ownerUserId: null, status: 'UNPROCESSED' } }).catch(() => { ignoreBestEffort(); return 0; })
      : 0,

    hasRepoProfile ? null : prisma.repository.findUnique({ where: { id: repositoryId }, select: { repoProfile: true } }),
  ]);

  return {
    syncHistory,
    maintainerId,
    unprocessedCount,
    repoProfile: (repoWithProfile?.repoProfile as Record<string, any> | null) ?? null,
  };
}

// Fetch only valid contentId metadata here; fetchActiveVersionContentById loads only the winning active version body.
export async function loadChapterVersionsWithContent(docId: string, userId?: string): Promise<{
  chapterVersions: ChapterVersionSummary[];
  viewerVersionVotes: Set<string>;
  validContentIds: Set<string>;
  inlineContentById: Map<string, string> | null;
}> {
  try {
    const { callSidecar } = await import('@/lib/sidecar-client');
    const res = await callSidecar<{
      ok: boolean;
      versions?: Array<{
        id: string;
        authorId: string;
        voteCount: number;
        isCanonical: boolean;
        visibility: string;
        source: string;
        createdAt: string;
        contentId?: string;
        author: { name?: string | null; image?: string | null };
        hasVoted: boolean;
        isContentValid: boolean;
        content?: string;
      }>;
    }>(
      '/v1/chapter-versions/list',
      {
        documentId: docId,
        userId: userId ?? undefined,
        accessScope: userId ? { viewerUserId: userId } : undefined,
      },
      { label: 'chapter-versions-list /v1/chapter-versions/list', timeoutMs: 3_000 }
    );

    if (res.ok && res.versions) {
      const chapterVersions = res.versions.map((v) => ({
        id: v.id,
        authorId: v.authorId,
        voteCount: v.voteCount,
        isCanonical: v.isCanonical,
        visibility: v.visibility,
        source: v.source,
        createdAt: new Date(v.createdAt),
        contentId: v.contentId ?? null,
        author: {
          name: v.author?.name ?? null,
          image: v.author?.image ?? null,
        },
      }));

      const viewerVersionVotes = new Set<string>(
        res.versions.filter((v) => v.hasVoted).map((v) => v.id)
      );

      const inlineContentById = new Map<string, string>();
      for (const v of res.versions) {
        if (v.isContentValid && v.contentId && v.content) {
          inlineContentById.set(v.contentId, v.content);
        }
      }

      return {
        chapterVersions,
        viewerVersionVotes,
        validContentIds: new Set(inlineContentById.keys()),
        inlineContentById,
      };
    }
  } catch {
    ignoreBestEffort();
  }

  const chapterVersions = await prisma.chapterVersion
    .findMany({
      where: { documentId: docId, OR: [{ visibility: 'PUBLIC' }, ...(userId ? [{ authorId: userId }] : [])] },
      select: {
        id: true,
        authorId: true,
        voteCount: true,
        isCanonical: true,
        visibility: true,
        source: true,
        createdAt: true,
        contentId: true,
        author: { select: { name: true, image: true } },
      },
      orderBy: [{ isCanonical: 'desc' }, { voteCount: 'desc' }, { createdAt: 'desc' }],
    })
    .catch(() => { ignoreBestEffort(); return []; });

  const viewerVersionVotes =
    userId && chapterVersions.length > 0
      ? new Set(
          (
            await prisma.chapterVersionVote
              .findMany({
                where: { userId, versionId: { in: chapterVersions.map((cv) => cv.id) } },
                select: { versionId: true },
              })
              .catch(() => { ignoreBestEffort(); return []; })
          ).map((x) => x.versionId)
        )
      : new Set<string>();

  const contentIds = Array.from(
    new Set(chapterVersions.map((cv) => cv.contentId).filter((id): id is string => Boolean(id)))
  );

  const validRows =
    contentIds.length > 0
      ? await prisma.documentContent
          .findMany({
            where: { id: { in: contentIds }, NOT: [{ content: null }, { content: '' }] },
            select: { id: true },
          })
          .catch(() => { ignoreBestEffort(); return []; })
      : [];

  return {
    chapterVersions,
    viewerVersionVotes,
    validContentIds: new Set(validRows.map((r) => r.id)),
    inlineContentById: null,
  };
}

export async function fetchActiveVersionContentById(contentId: string): Promise<string | null> {
  try {
    const row = await prisma.documentContent.findUnique({
      where: { id: contentId },
      select: { content: true },
    });
    return row?.content || null;
  } catch {
    ignoreBestEffort();
    return null;
  }
}
