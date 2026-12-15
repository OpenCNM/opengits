import { prisma } from '@/lib/db';
import { getAsset } from '@/lib/storage/assets-store';
import { SidecarError } from '@/lib/sidecar-client';
import { buildRepoBinaryIndexViaSidecar } from '@/engine/search-driver';
import { tokenizeSearchText } from './binary-index-tokenizer';

export { tokenizeSearchText };

// Singleflight deduplicates concurrent cold-cache index builds per repo.
const inFlightGenerations = new Map<string, Promise<Buffer>>();

export async function getOrGenerateRepoBinaryIndex(
  owner: string,
  repo: string,
  targetGitSha?: string,
): Promise<{ buffer: Buffer; gitSha: string } | null> {
  const repository = await prisma.repository.findFirst({
    where: { owner, repo },
    select: {
      id: true,
      owner: true,
      repo: true,
      gitSha: true,
    },
  });

  if (!repository) return null;

  const gitSha = targetGitSha || repository.gitSha || 'head';
  const assetKey = `search-index-${gitSha}.bin`;

  const existing = await getAsset(owner, repo, assetKey);
  if (existing) {
    return { buffer: existing, gitSha };
  }

  let generation = inFlightGenerations.get(repository.id);
  if (!generation) {
    generation = (async () => {
      await buildRepoBinaryIndexViaSidecar(repository.id);
      const fresh = await getAsset(owner, repo, assetKey);
      if (!fresh) {
        throw new SidecarError(
          `Sidecar reported index built for repo ${repository.id} but asset ${assetKey} not found in storage`,
          502,
        );
      }
      return fresh;
    })().finally(() => {
      inFlightGenerations.delete(repository.id);
    });
    inFlightGenerations.set(repository.id, generation);
  }
  const newlyGenerated = await generation;

  return { buffer: newlyGenerated, gitSha };
}
