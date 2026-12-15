import type { DisplayRepo, EditionChip } from '@/lib/home-data';

export interface EditionSaveTarget {
  id: string;
  isSaved?: boolean;
  edition?: string;
}

function repoGroupKey(repo: { owner?: string | null; repo?: string | null }): string {
  return `${(repo.owner || '').toLowerCase()}/${(repo.repo || '').toLowerCase()}`;
}

/**
 * Returns only the editions saved by the current user for a grouped repository.
 * Single-edition repos without `editionGroup.editions` return `[]` (use `hasAnySavedEdition` for membership).
 */
export function getSavedEditions(
  repo: DisplayRepo,
  editions?: EditionChip[]
): EditionChip[] {
  const list = editions && editions.length > 0 ? editions : repo.editionGroup?.editions;
  if (!list || list.length === 0) return [];
  return list.filter((e) => Boolean(e.isSaved));
}

export function hasAnySavedEdition(
  repo: DisplayRepo,
  editions?: EditionChip[]
): boolean {
  const list = editions && editions.length > 0 ? editions : repo.editionGroup?.editions;
  if (list && list.length > 0) {
    return list.some((e) => Boolean(e.isSaved));
  }
  return Boolean(repo.isSaved);
}

/**
 * Resolves the target `/docs/...` URL when opening a project from the sidebar.
 * If the default representative edition is not saved, routes directly to the user's saved edition.
 */
export function resolveSidebarDocUrl(
  repo: DisplayRepo,
  editions?: EditionChip[]
): string {
  const docSlug = repo.lastReadPath ? repo.lastReadPath.replace(/\.mdx?$/, '') : '';
  const basePath = `/docs/${repo.owner}/${repo.repo}`;
  const saved = getSavedEditions(repo, editions);

  if (saved.length > 0) {
    const defaultSaved = saved.some((e) => e.id === repo.id);
    if (!defaultSaved) {
      const target = saved[0];
      if (target?.edition) {
        return `${basePath}?edition=${encodeURIComponent(target.edition)}`;
      }
      return basePath;
    }
  }

  return `${basePath}${docSlug ? '/' + docSlug : ''}`;
}

/**
 * Immutably patches `isSaved` (and `savedCount`/`autoFollow` when matching top-level representative)
 * for a specific edition ID across a list of grouped `DisplayRepo` records.
 */
export function applyEditionSaveState(
  list: DisplayRepo[],
  targetId: string,
  nextSaved: boolean,
  opts?: { autoFollow?: boolean; alreadySaved?: boolean }
): DisplayRepo[] {
  return list.map((r) => {
    const matchesTop = r.id === targetId;
    const editions = r.editionGroup?.editions;
    const matchesEdition = Boolean(editions?.some((e) => e.id === targetId));
    if (!matchesTop && !matchesEdition) return r;

    const nextEditions = editions
      ? editions.map((e) => (e.id === targetId ? { ...e, isSaved: nextSaved } : e))
      : undefined;

    return {
      ...r,
      ...(matchesTop
        ? {
            isSaved: nextSaved,
            ...(opts?.autoFollow !== undefined
              ? { autoFollow: nextSaved ? opts.autoFollow : undefined }
              : {}),
            savedCount: opts?.alreadySaved
              ? r.savedCount
              : nextSaved
                ? (r.savedCount || 0) + 1
                : Math.max(0, (r.savedCount || 0) - 1),
          }
        : {}),
      ...(nextEditions && r.editionGroup
        ? {
            editionGroup: {
              ...r.editionGroup,
              editions: nextEditions,
            },
          }
        : {}),
    };
  });
}

/**
 * Pure read-side projection updater for `myRepos` (sidebar personal shelf).
 * Keeps one grouped `owner/repo` row in `myRepos` iff at least one edition of that repo is saved.
 */
export function syncPersonalReposForEdition(
  prevMyRepos: DisplayRepo[],
  allRepos: DisplayRepo[],
  parentRepo: DisplayRepo,
  targetId: string,
  nextSaved: boolean,
  autoFollow?: boolean
): DisplayRepo[] {
  const key = repoGroupKey(parentRepo);
  const patched = applyEditionSaveState(prevMyRepos, targetId, nextSaved, { autoFollow });

  if (nextSaved) {
    const exists = patched.some((r) => repoGroupKey(r) === key || r.id === parentRepo.id);
    if (exists) {
      return patched;
    }
    const seed =
      allRepos.find((r) => repoGroupKey(r) === key || r.id === parentRepo.id) ?? parentRepo;
    const [inserted] = applyEditionSaveState([seed], targetId, true, { autoFollow });
    return [inserted, ...patched];
  }

  return patched.filter((r) => {
    if (repoGroupKey(r) !== key && r.id !== parentRepo.id) return true;
    return hasAnySavedEdition(r);
  });
}

/**
 * Removes a deleted private edition from both `editionGroup.editions` and top-level lists.
 * If the deleted edition was the representative of a multi-edition group, promotes the first remaining edition.
 */
export function removeDeletedEditionFromList(
  list: DisplayRepo[],
  deletedId: string,
  onlyKeepIfSaved = false
): DisplayRepo[] {
  const result: DisplayRepo[] = [];
  for (const r of list) {
    const editions = r.editionGroup?.editions;
    const hadInEditions = Boolean(editions?.some((e) => e.id === deletedId));
    if (r.id !== deletedId && !hadInEditions) {
      result.push(r);
      continue;
    }
    if (editions && editions.length > 0) {
      const remaining = editions.filter((e) => e.id !== deletedId);
      if (remaining.length === 0) continue;
      const nextPrimary = r.id === deletedId ? remaining[0] : null;
      const updated: DisplayRepo = {
        ...r,
        ...(nextPrimary
          ? {
              id: nextPrimary.id,
              edition: nextPrimary.edition,
              isSaved: Boolean(nextPrimary.isSaved),
              isPublic: nextPrimary.isPublic ?? r.isPublic,
              shelfFeeEstimate: nextPrimary.shelfFeeEstimate ?? r.shelfFeeEstimate,
            }
          : {}),
        editionGroup:
          remaining.length > 1
            ? {
                ...r.editionGroup!,
                editions: remaining,
              }
            : undefined,
      };
      if (onlyKeepIfSaved && !hasAnySavedEdition(updated)) continue;
      result.push(updated);
      continue;
    }
    // Single-edition repo matching deletedId: drop it.
  }
  return result;
}
