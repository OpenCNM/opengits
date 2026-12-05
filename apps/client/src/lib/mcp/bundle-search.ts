import { prisma } from '@/lib/db';
import { searchRepositoryDocs, ChunkSearchResult, DocSearchUnavailableError } from './doc-search';

export interface BundleSearchResult {
  repositoryId: string;
  owner: string;
  repo: string;
  heading: string | null;
  content: string;
  title: string | null;
  path: string;
  similarity: number;
}

export async function searchBundleDocs(
  bundleId: string,
  query: string,
  limitPerRepo: number = 4,
  totalLimit: number = 10,
  contentTypes?: string[],
  locale?: string,
  options?: { gotchasOnly?: boolean }
): Promise<BundleSearchResult[]> {
  try {
    if (!bundleId || typeof bundleId !== 'string' || !query || typeof query !== 'string' || !query.trim()) {
      return [];
    }

    const safeLimitPerRepo = Math.max(1, Math.min(50, Math.floor(Number(limitPerRepo) || 4)));
    const safeTotalLimit = Math.max(1, Math.min(100, Math.floor(Number(totalLimit) || 10)));

    const bundle = await prisma.mcpBundle.findFirst({
      where: {
        OR: [{ id: bundleId }, { slug: bundleId }],
      },
      include: {
        repositories: {
          // Defense-in-depth: exclude PAUSED repos at query time alongside route checks.
          where: { mcpStatus: { not: 'PAUSED' } },
          select: {
            id: true,
            owner: true,
            repo: true,
          },
        },
      },
    });

    if (!bundle || !Array.isArray(bundle.repositories) || bundle.repositories.length === 0) {
      return [];
    }

    const repositories = bundle.repositories;
    const repoMap = new Map(repositories.map(r => [r.id, r]));
    const repositoryIds = repositories.map(r => r.id).filter(Boolean);

    if (repositoryIds.length === 0) {
      return [];
    }

    interface RankedResult {
      repositoryId: string;
      owner: string;
      repo: string;
      heading: string | null;
      content: string;
      title: string | null;
      path: string;
      similarity: number;
      rrfScore: number;
    }

    const isGotchasMode = Boolean(
      options?.gotchasOnly || (contentTypes?.length === 1 && contentTypes[0] === 'warning')
    );
    const effectiveContentTypes = isGotchasMode ? undefined : contentTypes;

    const repoPromises = repositoryIds.map(async (repoId) => {
      try {
        const repoMeta = repoMap.get(repoId)!;
        const docs = await searchRepositoryDocs(
          repoId,
          query,
          safeLimitPerRepo * 2,
          undefined,
          effectiveContentTypes,
          undefined,
          locale,
          undefined,
          undefined,
          isGotchasMode ? { gotchasOnly: true, snippetMaxLen: 320 } : undefined
        );

        return docs.map((d, index) => ({
          repositoryId: repoId,
          owner: repoMeta.owner,
          repo: repoMeta.repo,
          heading: d.heading,
          content: d.content,
          title: d.title,
          path: d.path,
          similarity: d.similarity,
          rrfScore: 1 / (60 + index + 1),
        }));
      } catch (err) {
        // Rethrow DocSearchUnavailableError fail-closed so backend outages are not counted as empty hits.
        if (err instanceof DocSearchUnavailableError) throw err;
        console.warn(`Error processing repository ${repoId} in bundle search:`, err);
        return [];
      }
    });

    const allRepoResults = await Promise.all(repoPromises);
    const aggregatedResults: RankedResult[] = [];

    for (const results of allRepoResults) {
      aggregatedResults.push(...results);
    }

    aggregatedResults.sort((a, b) => {
      const scoreA = a.similarity + a.rrfScore;
      const scoreB = b.similarity + b.rrfScore;
      return scoreB - scoreA;
    });

    const repoCounts = new Map<string, number>();
    const finalResults: BundleSearchResult[] = [];

    for (const r of aggregatedResults) {
      const count = repoCounts.get(r.repositoryId) || 0;
      if (count >= safeLimitPerRepo) continue;

      repoCounts.set(r.repositoryId, count + 1);
      finalResults.push({
        repositoryId: r.repositoryId,
        owner: r.owner,
        repo: r.repo,
        heading: r.heading,
        content: r.content,
        title: r.title,
        path: r.path,
        similarity: r.similarity,
      });

      if (finalResults.length >= safeTotalLimit) break;
    }

    return finalResults;
  } catch (error) {
    console.error('Error in searchBundleDocs:', error);
    return [];
  }
}
