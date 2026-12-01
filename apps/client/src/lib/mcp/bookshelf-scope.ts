import { prisma } from '@/lib/db';
import { isTranslatedEdition } from '@/lib/edition-languages';
import { deriveEditionLabel } from '@/lib/repository-resolver';

const PEDAGOGICAL_ARCHETYPE_LABELS: Record<string, string> = {
  CODE_DIVER: '深度源码',
  SYSTEM_ARCHITECT: '宏观架构',
  ARCHITECTURE: '宏观架构',
  HOLISTIC_PRIMER: '通俗入门',
  COMPREHENSIVE: '通俗入门',
  TUTORIAL: '通俗入门',
  FOCUSED_CORE: '直击核心',
  PRACTICAL: '直击核心',
  PRODUCTION: '直击核心',
  BALANCED: '全能综合',
};

export function deriveArchetypeLabel(reviewLlm: unknown): string | null {
  if (!reviewLlm || typeof reviewLlm !== 'object' || Array.isArray(reviewLlm)) {
    return null;
  }
  const obj = reviewLlm as Record<string, unknown>;
  if (obj.unavailable === true) return null;
  const raw = typeof obj.archetype === 'string' ? obj.archetype.trim().toUpperCase() : '';
  return PEDAGOGICAL_ARCHETYPE_LABELS[raw] ?? null;
}

export function deriveMcpEditionLabel(
  repoProfile: unknown,
  reviewLlm?: unknown,
  edition?: string | null,
): string | null {
  const rawBase = deriveEditionLabel(repoProfile);
  const base = rawBase === '标准教程' ? '' : rawBase;
  const arch = deriveArchetypeLabel(reviewLlm) ?? '';
  if (base && arch && !base.includes(arch)) {
    return `${base} · ${arch}`;
  }
  if (base) return base;
  if (arch) return arch;
  return (edition ?? '') !== '' ? rawBase : null;
}

export interface ExpandedBookshelfRepo {
  id: string;
  owner: string;
  repo: string;
  branch: string;
  edition: string;
  mcpStatus: string;
  repoProfile: unknown;
  reviewLlm: unknown;
  updatedAt: Date;
  isDirectSaved: boolean;
  [key: string]: unknown;
}

/**
 * Expand a user's saved repositories by (owner, repo) to include all public,
 * non-paused, non-disabled sibling editions alongside directly saved rows,
 * while strictly confining private editions to direct SavedRepo membership.
 */
export async function expandUserBookshelfRepositories(
  userId: string,
  opts?: { includeTranslated?: boolean },
): Promise<ExpandedBookshelfRepo[]> {
  const user = await prisma.user.findUnique({
    where: { id: userId },
    select: {
      disabledMcpRepoIds: true,
      savedRepos: {
        select: {
          repositoryId: true,
          repository: {
            select: {
              owner: true,
              repo: true,
            },
          },
        },
      },
    },
  });

  const savedEntries = user?.savedRepos ?? [];
  if (savedEntries.length === 0) return [];

  const savedIdSet = new Set(savedEntries.map((sr) => sr.repositoryId));
  const disabledIds = user?.disabledMcpRepoIds ?? [];

  const ownerRepoPairs = new Map<string, { owner: string; repo: string }>();
  for (const sr of savedEntries) {
    const key = `${sr.repository.owner.toLowerCase()}/${sr.repository.repo.toLowerCase()}`;
    if (!ownerRepoPairs.has(key)) {
      ownerRepoPairs.set(key, { owner: sr.repository.owner, repo: sr.repository.repo });
    }
  }

  const rows = await prisma.repository.findMany({
    where: {
      mcpStatus: { not: 'PAUSED' },
      ...(disabledIds.length > 0 ? { id: { notIn: disabledIds } } : {}),
      OR: [
        { id: { in: Array.from(savedIdSet) } },
        ...Array.from(ownerRepoPairs.values()).map((pair) => ({
          isPublic: true,
          owner: { equals: pair.owner, mode: 'insensitive' as const },
          repo: { equals: pair.repo, mode: 'insensitive' as const },
        })),
      ],
    },
    select: {
      id: true,
      owner: true,
      repo: true,
      branch: true,
      edition: true,
      mcpStatus: true,
      repoProfile: true,
      reviewLlm: true,
      updatedAt: true,
    },
  });

  const includeTranslated = opts?.includeTranslated === true;
  return rows
    .filter(
      (r) =>
        includeTranslated ||
        !isTranslatedEdition(r.repoProfile as Record<string, unknown> | null | undefined),
    )
    .map((r) => ({
      ...r,
      isDirectSaved: savedIdSet.has(r.id),
    }))
    .sort((a, b) => {
      if (a.isDirectSaved !== b.isDirectSaved) return a.isDirectSaved ? -1 : 1;
      const edCmp = (a.edition ?? '').localeCompare(b.edition ?? '');
      if (edCmp !== 0) return edCmp;
      return b.updatedAt.getTime() - a.updatedAt.getTime();
    });
}
