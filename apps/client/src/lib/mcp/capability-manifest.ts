import { prisma } from '@/lib/db';
import { NavNode } from '@/engine/structurizer';
import { getEffectiveNavTree } from '@/lib/mcp/outline-projector';
import { RepoProfile } from '@/engine/repo-sniffer';
import { WEB_DOC_PREFIX } from '@/lib/constants';
import { deriveMcpEditionLabel, expandUserBookshelfRepositories } from '@/lib/mcp/bookshelf-scope';
import { isWebDocRepository, resolveRepositoryDisplayName } from '@/lib/repository-resolver';
import { computeGraphStats, GraphStats } from '@/lib/mcp/graph-condense';

import { MCP_AVAILABLE_TOOLS } from './tool-contracts';
export { MCP_AVAILABLE_TOOLS };

export interface ChapterCapability {
  title: string;
  summary: string;
  contentTypes: string[];
  keyTopics: string[];
}

export interface TutorialCapabilityManifest {
  identity: {
    id: string;
    owner: string;
    repo: string;
    displayName: string;
    category: string | null;
    tags: string[];
    version: string | null;
    edition: string | null;
    editionLabel: string | null;
    verified: boolean;
    stars: number;
    sourceType: 'web' | 'github';
    sourceUrl: string;
    lastSyncedAt: string;
  };
  contentProfile: {
    repoType: string;
    ingestMode: string;
    tier: string;
    docCodeRatio: { docFiles: number; codeFiles: number; ratio: number };
    totalDocuments: number;
    totalChapters: number;
    graphStats?: GraphStats;
  };
  techStack: {
    primaryLanguages: string[];
    framework: string | null;
    architectureStyle: string;
    hasTests: boolean;
    testFramework: string | null;
    entryPoints: string[];
  } | null;
  teachingCapabilities: {
    chapters: ChapterCapability[];
    contentDimensions: {
      architecture: number;
      code: number;
      api_reference: number;
      warning: number;
      prose: number;
    };
  };
  bestUsedFor: string[];
  mcpEndpoint: {
    url: string;
    availableTools: string[];
  };
}

function defaultManifestBestUsedFor(displayName: string, owner: string, repo: string, isWeb: boolean): string[] {
  if (isWeb) {
    return [
      `Consult official ${displayName} API reference, configuration, and guides`,
      `Verify accurate usage patterns and official best practices for ${displayName}`,
      `Search documentation and tutorials for ${displayName}`,
    ];
  }
  return [
    `Learn ${owner}/${repo} architectural patterns and concepts`,
    `Reference code examples and API usage for ${repo}`,
    `Understand project structure and key features`,
  ];
}

export function isGenericBestUsedFor(
  items: string[] | null | undefined,
  displayName: string,
  owner: string,
  repo: string,
  isWeb: boolean
): boolean {
  if (!items || items.length === 0) return true;
  const trimmed = items.map((s) => s.trim());
  const enTmpl = defaultManifestBestUsedFor(displayName, owner, repo, isWeb);
  return trimmed.length === enTmpl.length && trimmed.every((s, idx) => s === enTmpl[idx]);
}

function resolveManifestBestUsedFor(params: {
  stored: string[] | null | undefined;
  displayName: string;
  owner: string;
  repo: string;
  isWeb: boolean;
  rawProfile: Record<string, unknown>;
  reviewLlm: unknown;
  chapters: ChapterCapability[];
}): string[] {
  if (!isGenericBestUsedFor(params.stored, params.displayName, params.owner, params.repo, params.isWeb)) {
    return params.stored!;
  }
  const review =
    params.reviewLlm && typeof params.reviewLlm === 'object' && !Array.isArray(params.reviewLlm)
      ? (params.reviewLlm as Record<string, unknown>)
      : {};
  const focusSummary =
    (!review.unavailable && typeof review.focusSummary === 'string' && review.focusSummary.trim()) ||
    (typeof params.rawProfile.focusSummary === 'string' && params.rawProfile.focusSummary.trim()) ||
    '';

  const projected: string[] = [];
  if (focusSummary) {
    projected.push(focusSummary);
  }
  for (const ch of params.chapters.slice(0, 3)) {
    const title = ch.title.trim();
    if (title && !projected.includes(title)) {
      projected.push(title);
    }
  }
  if (projected.length > 0) {
    return projected;
  }
  return defaultManifestBestUsedFor(params.displayName, params.owner, params.repo, params.isWeb);
}

export async function buildCapabilityManifest(
  repositoryId: string,
  opts?: { graphStatsLight?: boolean }
): Promise<TutorialCapabilityManifest | null> {
  const repo = await prisma.repository.findUnique({
    where: { id: repositoryId },
    include: {
      documents: {
        // Anonymous manifest includes shared docs only.
        where: { status: 'PROCESSED', ownerUserId: null },
        select: {
          id: true,
          title: true,
          path: true,
          summary: true,
        },
      },
    },
  });

  if (!repo) return null;

  const profile = (repo.repoProfile as unknown as RepoProfile) || {};
  const navTree = await getEffectiveNavTree(repositoryId, {
    owner: repo.owner,
    repo: repo.repo,
    fallbackNavTree: repo.navTree,
  });
  const codebaseProfile = profile.codebaseProfile;

  const dimensionCountsRaw = await prisma.$queryRaw<Array<{ contentType: string; count: bigint }>>`
    SELECT dc."contentType", COUNT(*)::bigint as count
    FROM "DocumentChunk" dc
    JOIN "Document" d ON (
      dc."documentId" = d."id"
      OR (dc."contentId" IS NOT NULL AND dc."contentId" = d."contentId")
    )
    WHERE d."repositoryId" = ${repositoryId}
      AND d."ownerUserId" IS NULL
      AND d."status" = 'PROCESSED'
    GROUP BY dc."contentType"
  `;

  const contentDimensions = {
    architecture: 0,
    code: 0,
    api_reference: 0,
    warning: 0,
    prose: 0,
  };

  for (const row of dimensionCountsRaw) {
    const type = row.contentType;
    const cnt = Number(row.count);
    if (type in contentDimensions) {
      contentDimensions[type as keyof typeof contentDimensions] += cnt;
    } else if (type === 'module_overview' || type === 'architecture_diagram') {
      contentDimensions.architecture += cnt;
    } else if (type === 'type_definition' || type === 'function_impl' || type === 'entry_point') {
      contentDimensions.code += cnt;
    } else {
      contentDimensions.prose += cnt;
    }
  }

  const chapters: ChapterCapability[] = [];
  const docMap = new Map(repo.documents.map(d => [d.path.toLowerCase(), d]));

  for (const node of navTree) {
    const matchedDoc = node.path ? docMap.get(node.path.toLowerCase()) : null;
    const nodeAny = node as any;
    chapters.push({
      title: node.title || node.name || 'Untitled Section',
      summary: matchedDoc?.summary || nodeAny.description || `${node.title || node.name} tutorial section`,
      contentTypes: nodeAny.role ? [nodeAny.role] : ['prose'],
      keyTopics: node.children ? node.children.map(c => c.title || c.name).filter(Boolean).slice(0, 5) : [],
    });
  }

  if (chapters.length === 0 && repo.documents.length > 0) {
    for (const doc of repo.documents.slice(0, 15)) {
      chapters.push({
        title: doc.title || doc.path,
        summary: doc.summary || `${doc.title || doc.path} document section`,
        contentTypes: ['prose'],
        keyTopics: [],
      });
    }
  }

  const isWeb = isWebDocRepository(repo);
  const displayName = resolveRepositoryDisplayName(repo);
  const rawProfile = (profile as unknown as Record<string, unknown>) || {};
  const lastSyncedAt = (
    (typeof rawProfile.syncedAt === 'string' && rawProfile.syncedAt)
      ? rawProfile.syncedAt.slice(0, 10)
      : (repo.updatedAt || repo.createdAt).toISOString().slice(0, 10)
  );
  const sourceUrl = isWeb
    ? ((rawProfile.originalUrl as string) || `https://${repo.repo.replace(new RegExp(`^${WEB_DOC_PREFIX}`), '')}`)
    : `https://github.com/${repo.owner}/${repo.repo}`;

  return {
    identity: {
      id: repo.id,
      owner: repo.owner,
      repo: repo.repo,
      displayName,
      category: repo.category || null,
      tags: repo.tags || [],
      version: repo.semVerLabel || repo.branch || null,
      edition: (repo.edition ?? '') !== '' ? repo.edition : null,
      editionLabel: deriveMcpEditionLabel(repo.repoProfile, repo.reviewLlm, repo.edition),
      verified: repo.isVerified,
      stars: repo.starCount,
      sourceType: isWeb ? 'web' : 'github',
      sourceUrl,
      lastSyncedAt,
    },
    contentProfile: {
      repoType: profile.repoType || (isWeb ? 'web-docs' : 'docs'),
      ingestMode: profile.ingestMode || 'hybrid',
      tier: profile.tier || 'A',
      docCodeRatio: {
        docFiles: profile.docCodeRatio?.docFiles || 0,
        codeFiles: profile.docCodeRatio?.codeFiles || 0,
        ratio: profile.docCodeRatio?.ratio || 0,
      },
      totalDocuments: repo.documents.length,
      totalChapters: chapters.length,
      graphStats: await computeGraphStats(repo.id, repo.repoProfile, {
        light: opts?.graphStatsLight === true,
      }),
    },
    techStack: codebaseProfile
      ? {
          primaryLanguages: codebaseProfile.primaryLanguages || [],
          framework: codebaseProfile.framework || null,
          architectureStyle: codebaseProfile.architectureStyle || 'single_package',
          hasTests: codebaseProfile.hasTests || false,
          testFramework: codebaseProfile.testFramework || null,
          entryPoints: codebaseProfile.entryPoints || [],
        }
      : null,
    teachingCapabilities: {
      chapters,
      contentDimensions,
    },
    bestUsedFor: resolveManifestBestUsedFor({
      stored: repo.bestUsedFor,
      displayName,
      owner: repo.owner,
      repo: repo.repo,
      isWeb,
      rawProfile,
      reviewLlm: repo.reviewLlm,
      chapters,
    }),
    mcpEndpoint: {
      url: `/api/mcp/${repo.owner}/${repo.repo}`,
      availableTools: [...MCP_AVAILABLE_TOOLS],
    },
  };
}

export async function buildBookshelfManifest(userId: string) {
  const repos = await expandUserBookshelfRepositories(userId);
  const repoIds = repos.map((r) => r.id);
  if (repoIds.length === 0) {
    return [];
  }

  // Light mode fetches counts only across N-repo fan-outs to avoid query amplification.
  const manifestPromises = repoIds.map(id => buildCapabilityManifest(id, { graphStatsLight: true }));
  const manifests = await Promise.all(manifestPromises);
  return manifests.filter(Boolean) as TutorialCapabilityManifest[];
}
