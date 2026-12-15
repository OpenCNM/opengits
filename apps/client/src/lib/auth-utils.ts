import { prisma } from './db';
import { isPlatformAdmin } from './tier-limits';

export { isPlatformAdmin };

export async function checkRepositoryAccess(repositoryId: string, userId?: string): Promise<boolean> {
 const repo = await prisma.repository.findUnique({
 where: { id: repositoryId },
 select: {
 id: true,
 isPublic: true,
 savedRepos: userId ? {
 where: { userId },
 select: { id: true }
 } : undefined
 }
 });

 if (!repo) return false;
 return verifyRepoAccessDirect(repo, userId);
}

export async function verifyRepoAccessDirect(
 repo: { id: string; isPublic: boolean; savedRepos?: Array<{ userId: string }> },
 userId?: string
): Promise<boolean> {
 if (repo.isPublic) return true;
 if (!userId) return false;

 if (repo.savedRepos && Array.isArray(repo.savedRepos)) {
 return repo.savedRepos.length > 0;
 }
 const saved = await prisma.savedRepo.findFirst({
 where: {
 repositoryId: repo.id,
 userId,
 },
 select: { id: true },
 });
 return !!saved;
}

export async function checkDocumentAccess(documentId: string, userId?: string): Promise<boolean> {
  if (!documentId) return false;
  const doc = await prisma.document.findUnique({
    where: { id: documentId },
    select: { repositoryId: true, ownerUserId: true },
  });

  if (!doc) return false;
  const validUserId = typeof userId === 'string' && userId.trim().length > 0 ? userId.trim() : undefined;
  if (doc.ownerUserId && doc.ownerUserId !== validUserId) return false;
  return checkRepositoryAccess(doc.repositoryId, validUserId);
}

export function docVisibilityFilter(userId?: string | null): { OR?: Array<{ ownerUserId: string | null }>; ownerUserId?: null } {
  const validUserId = typeof userId === 'string' && userId.trim().length > 0 ? userId.trim() : null;
  return validUserId
    ? { OR: [{ ownerUserId: null }, { ownerUserId: validUserId }] }
    : { ownerUserId: null };
}

export async function verifyRepoMutationAccess(
  repo: { id: string; isPublic?: boolean },
  userId?: string | null,
  role?: string | null
): Promise<boolean> {
  const validUserId = typeof userId === 'string' && userId.trim().length > 0 ? userId.trim() : '';
  if (!validUserId || !repo?.id) return false;

  let resolvedRole = role;
  if (resolvedRole === undefined) {
    const actor = await prisma.user.findUnique({
      where: { id: validUserId },
      select: { role: true },
    });
    resolvedRole = actor?.role ?? null;
  }
  if (isPlatformAdmin(resolvedRole)) {
    return true;
  }

  const earliestImport = await prisma.importRecord.findFirst({
    where: { repositoryId: repo.id },
    orderBy: [{ createdAt: 'asc' }, { id: 'asc' }],
    select: { userId: true },
  });
  if (earliestImport) {
    return earliestImport.userId === validUserId;
  }

  // Without an ImportRecord, only the sole personal owner of a private repository may mutate it.
  if (repo.isPublic === true) {
    return false;
  }

  const [repoRow, ownDoc, extDoc, ownSaved, extSaved] = await Promise.all([
    repo.isPublic === undefined
      ? prisma.repository.findUnique({ where: { id: repo.id }, select: { isPublic: true } })
      : Promise.resolve({ isPublic: repo.isPublic }),
    prisma.document.findFirst({
      where: { repositoryId: repo.id, ownerUserId: validUserId },
      select: { id: true },
    }),
    prisma.document.findFirst({
      where: { repositoryId: repo.id, ownerUserId: { not: null, notIn: [validUserId] } },
      select: { id: true },
    }),
    prisma.savedRepo.findFirst({
      where: { repositoryId: repo.id, userId: validUserId },
      select: { id: true },
    }),
    prisma.savedRepo.findFirst({
      where: { repositoryId: repo.id, userId: { not: validUserId } },
      select: { id: true },
    }),
  ]);

  if (!repoRow || repoRow.isPublic) {
    return false;
  }
  if (extDoc || extSaved) {
    return false;
  }
  return Boolean(ownDoc || ownSaved);
}

export async function verifyDocumentMutationAccess(
  documentId: string,
  userId?: string | null,
  role?: string | null
): Promise<{ found: false } | { found: true; allowed: boolean; repositoryId: string; ownerUserId: string | null }> {
  const validUserId = typeof userId === 'string' && userId.trim().length > 0 ? userId.trim() : '';
  if (!documentId) return { found: false };

  const doc = await prisma.document.findUnique({
    where: { id: documentId },
    select: {
      id: true,
      repositoryId: true,
      ownerUserId: true,
      repository: { select: { id: true, isPublic: true } },
    },
  });
  if (!doc || !doc.repository) {
    return { found: false };
  }
  if (!validUserId) {
    return { found: true, allowed: false, repositoryId: doc.repositoryId, ownerUserId: doc.ownerUserId };
  }

  let resolvedRole = role;
  if (resolvedRole === undefined) {
    const actor = await prisma.user.findUnique({
      where: { id: validUserId },
      select: { role: true },
    });
    resolvedRole = actor?.role ?? null;
  }

  if (isPlatformAdmin(resolvedRole)) {
    return { found: true, allowed: true, repositoryId: doc.repositoryId, ownerUserId: doc.ownerUserId };
  }

  // Personal frozen document copies belong solely to their owner (who must still have repo access).
  if (doc.ownerUserId !== null) {
    if (doc.ownerUserId !== validUserId) {
      return { found: true, allowed: false, repositoryId: doc.repositoryId, ownerUserId: doc.ownerUserId };
    }
    const repoReadable = await verifyRepoAccessDirect(doc.repository, validUserId);
    return { found: true, allowed: repoReadable, repositoryId: doc.repositoryId, ownerUserId: doc.ownerUserId };
  }

  const allowed = await verifyRepoMutationAccess(doc.repository, validUserId, resolvedRole);
  return { found: true, allowed, repositoryId: doc.repositoryId, ownerUserId: doc.ownerUserId };
}
