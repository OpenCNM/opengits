import { cache } from 'react';
import { ignoreBestEffort } from '@/lib/best-effort';
import { verifyRepoAccessDirect } from '@/lib/auth-utils';
import { findPublicGroupRow, resolveRepository } from '@/lib/repository-resolver';

export type ReadableRepoContext =
  | { status: 'not-found' }
  | { status: 'forbidden' }
  | {
      status: 'allowed';
      repository: any;
      resolvedBranch: string;
      resolvedEdition: string;
      editionMiss?: { requested: string };
      isPublic: boolean;
      switchedToPublicSibling: boolean;
    };

/**
 * Single Resolve-Before-Read barrier shared by docs layout, page, and metadata loaders.
 * Enforces repository visibility before any L1 outline/doc cache or document body lookup.
 */
export async function resolveReadableRepoContext(
  owner: string,
  repo: string,
  branchOrVersion?: string,
  edition?: string,
  viewerUserId?: string | null
): Promise<ReadableRepoContext> {
  const requestedEdition = edition?.trim() ? edition : undefined;
  const resolved = await resolveRepository(owner, repo, branchOrVersion, requestedEdition);
  if (!resolved?.repository) {
    return { status: 'not-found' };
  }

  let repository = resolved.repository;
  let switchedToPublicSibling = false;
  const normalizedUserId =
    typeof viewerUserId === 'string' && viewerUserId.trim().length > 0 ? viewerUserId.trim() : undefined;

  let isAuthorized = Boolean(repository.isPublic);
  if (!isAuthorized && normalizedUserId) {
    isAuthorized = await verifyRepoAccessDirect(repository, normalizedUserId);
  }

  if (!isAuthorized) {
    // Only fall back to a public sibling when no explicit ?edition= was requested.
    if (!requestedEdition) {
      const publicRow = await findPublicGroupRow(owner, repo).catch(() => {
        ignoreBestEffort();
        return null;
      });
      if (publicRow) {
        repository = publicRow;
        switchedToPublicSibling = publicRow.id !== resolved.repository.id;
        isAuthorized = true;
      }
    }
  }

  if (!isAuthorized) {
    return { status: 'forbidden' };
  }

  return {
    status: 'allowed',
    repository,
    resolvedBranch: switchedToPublicSibling ? repository.branch : (resolved.resolvedBranch || repository.branch),
    resolvedEdition: switchedToPublicSibling
      ? (repository.edition ?? '')
      : (resolved.resolvedEdition ?? repository.edition ?? ''),
    editionMiss: switchedToPublicSibling ? undefined : resolved.editionMiss,
    isPublic: Boolean(repository.isPublic),
    switchedToPublicSibling,
  };
}

export const resolveReadableRepoContextCached = cache(resolveReadableRepoContext);
