import { revalidatePath, revalidateTag } from 'next/cache';
import { PUBLIC_HOME_CACHE_TAG } from '@/lib/home/public-home-data';
import { invalidateWebL1Projection } from '@/lib/docs/web-outline-projection';

export type RepoCacheEvent =
  | 'repo:publish'
  | 'repo:unpublish'
  | 'repo:promote'
  | 'repo:delete'
  | 'repo:unsave'
  | 'repo:withdraw-review'
  | 'repo:safety-demote'
  | 'repo:favorite'
  | 'repo:sync';

export interface RepoCacheInvalidationContext {
  repositoryId?: string;
  extraRepositoryIds?: string[];
  owner?: string;
  repo?: string;
}

interface CacheInvalidationPolicy {
  publicHomeTag: boolean;
  webL1Projection: boolean;
  docsLayoutPath: boolean;
  notifyPeerClients: boolean;
}

/**
 * Single Source of Truth for repository write-event cache invalidation.
 * Adding a new cache layer/tag here automatically propagates to all mutation paths.
 */
export const REPO_CACHE_INVALIDATION_MATRIX: Record<RepoCacheEvent, CacheInvalidationPolicy> = {
  'repo:publish': {
    publicHomeTag: true,
    webL1Projection: false,
    docsLayoutPath: false,
    notifyPeerClients: true,
  },
  'repo:unpublish': {
    publicHomeTag: true,
    webL1Projection: true,
    docsLayoutPath: false,
    notifyPeerClients: true,
  },
  'repo:promote': {
    publicHomeTag: true,
    webL1Projection: true,
    docsLayoutPath: true,
    notifyPeerClients: true,
  },
  'repo:delete': {
    publicHomeTag: true,
    webL1Projection: true,
    docsLayoutPath: false,
    notifyPeerClients: true,
  },
  'repo:unsave': {
    publicHomeTag: false,
    webL1Projection: true,
    docsLayoutPath: true,
    notifyPeerClients: false,
  },
  'repo:withdraw-review': {
    publicHomeTag: true,
    webL1Projection: false,
    docsLayoutPath: false,
    notifyPeerClients: false,
  },
  'repo:safety-demote': {
    publicHomeTag: false,
    webL1Projection: true,
    docsLayoutPath: false,
    notifyPeerClients: true,
  },
  'repo:favorite': {
    publicHomeTag: true,
    webL1Projection: false,
    docsLayoutPath: false,
    notifyPeerClients: false,
  },
  'repo:sync': {
    publicHomeTag: true,
    webL1Projection: false,
    docsLayoutPath: true,
    notifyPeerClients: false,
  },
};

export async function invalidateRepoCaches(
  event: RepoCacheEvent,
  ctx: RepoCacheInvalidationContext = {}
): Promise<void> {
  const policy = REPO_CACHE_INVALIDATION_MATRIX[event];
  const repoIds: string[] = [];
  if (ctx.repositoryId) repoIds.push(ctx.repositoryId);
  if (ctx.extraRepositoryIds) {
    for (const id of ctx.extraRepositoryIds) {
      if (id && !repoIds.includes(id)) repoIds.push(id);
    }
  }

  if (policy.publicHomeTag) {
    try {
      revalidateTag(PUBLIC_HOME_CACHE_TAG, 'max');
    } catch (err) {
      console.warn(`[cache-invalidation] revalidateTag failed on ${event}:`, err);
    }
  }

  if (policy.webL1Projection) {
    for (const id of repoIds) {
      invalidateWebL1Projection(id);
    }
    if (ctx.owner && ctx.repo) {
      invalidateWebL1Projection(`${ctx.owner}/${ctx.repo}`);
    }
  }

  if (policy.docsLayoutPath && ctx.owner && ctx.repo) {
    try {
      revalidatePath(`/docs/${ctx.owner}/${ctx.repo}`, 'layout');
    } catch (err) {
      console.warn(`[cache-invalidation] revalidatePath failed on ${event}:`, err);
    }
  }

  if (policy.notifyPeerClients) {
    const { notifyClientRevalidate } = await import('@/lib/review/publish-fanout');
    await notifyClientRevalidate([PUBLIC_HOME_CACHE_TAG], repoIds);
  }
}
