import { prisma } from '@/lib/db';
import { ApiError } from '@/lib/api/server/api-error';
import { isAdminRole } from '@/lib/tiers';
import { resolveMaintainerUserId } from '@/lib/repository-maintainer';
import { publicationSnapshot } from '@/lib/credits/import-reward';
import { callSidecar } from '@/lib/sidecar-client';
import { invalidateRepoCaches } from '@/lib/cache/invalidation';
import type { UnpublishRepositoryResult } from '@/types/credits';

export interface UnpublishRepoParams {
  repoId?: string;
  owner?: string;
  repo?: string;
  edition?: string;
}

async function findTargetRepository(input: { repoId?: string; owner?: string; repo?: string; edition?: string }) {
  if (input.repoId) {
    return prisma.repository.findUnique({
      where: { id: input.repoId },
      select: {
        id: true,
        owner: true,
        repo: true,
        edition: true,
        isPublic: true,
        reviewPipeline: true,
        unpublishCooldownUntil: true,
        unpublishRequestedAt: true,
      },
    });
  }
  if (input.owner && input.repo) {
    return prisma.repository.findFirst({
      where: {
        owner: input.owner,
        repo: input.repo,
        ...(input.edition !== undefined ? { edition: input.edition } : {}),
      },
      orderBy: { updatedAt: 'desc' },
      select: {
        id: true,
        owner: true,
        repo: true,
        edition: true,
        isPublic: true,
        reviewPipeline: true,
        unpublishCooldownUntil: true,
        unpublishRequestedAt: true,
      },
    });
  }
  return null;
}

export async function unpublishRepository(
  userId: string,
  input: UnpublishRepoParams
): Promise<UnpublishRepositoryResult> {
  const repository = await findTargetRepository(input);
  if (!repository) {
    throw ApiError.notFound('未找到该仓库记录');
  }

  const maintainerId = await resolveMaintainerUserId(repository.id);
  const publication = publicationSnapshot(repository.reviewPipeline);
  const user = userId ? await prisma.user.findUnique({ where: { id: userId }, select: { role: true } }) : null;
  const isAuthorized = userId === maintainerId || userId === publication?.userId || isAdminRole(user?.role);
  if (!isAuthorized) {
    throw ApiError.forbidden('权限不足，仅教程维护者、发布者或管理员可申请下架');
  }

  if (!repository.isPublic) {
    throw ApiError.badRequest('该教程当前未公开，无需下架');
  }

  const sidecarRes = await callSidecar<{
    ok: boolean;
    isPublic: boolean;
    cancelledPendingGrantsCount: number;
    detachedSavedReposCount: number;
  }>(
    '/v1/repos/unpublish',
    {
      id: repository.id,
      userId,
    },
    { label: 'repo-unpublish' }
  );

  await invalidateRepoCaches('repo:unpublish', { repositoryId: repository.id });

  return {
    success: true,
    isPublic: false,
    cancelledPendingGrantsCount: sidecarRes.cancelledPendingGrantsCount,
    detachedSavedReposCount: sidecarRes.detachedSavedReposCount,
    message: '教程已下架并从广场隐身；未到期的待解冻贡献积分已自动作废，已收藏读者的项目已转为只读快照。',
  };
}

