import { randomUUID } from 'node:crypto';
import { prisma } from '@/lib/db';
import { callSidecar, SidecarError } from '@/lib/sidecar-client';
import { publishFanout } from '@/lib/review/publish-fanout';
import {
  getPublicationContent,
  publicationSnapshot,
} from '@/lib/credits/import-reward';
import { resolveMaintainerUserId } from '@/lib/repository-maintainer';
import { computePipelineScore, type PipelineScore } from '@/lib/review/pipeline-score';
import { reviewTutorialByPlatform } from '@/lib/review/platform-review';
import type { LlmReviewResult } from '@/lib/review/llm-review';
import { decideReview } from '@/lib/review/decision';

const AUTO_REVIEW_LEASE_KEY = 'auto-review-cycle';
// Exceeds max worst-case cycle time (10 LLM evals * 2min timeout + DB overhead) so a healthy cycle never loses its lease.
const AUTO_REVIEW_LEASE_TTL_MS = 25 * 60 * 1000;
const MAX_LLM_EVALS_PER_CYCLE = 10;

export async function isAutoReviewCycleRunning(): Promise<boolean> {
  const lease = await prisma.schedulerLease.findUnique({
    where: { key: AUTO_REVIEW_LEASE_KEY },
    select: { lockedUntil: true },
  });
  return Boolean(lease && lease.lockedUntil > new Date());
}

export interface AutoReviewLogItem {
  id: string;
  action: string;
  target: string;
  details: Record<string, any>;
  createdAt: string;
}

export interface AutoReviewDaemonStatus {
  enabled: boolean;
  isRunning: boolean;
  lastRunAt: string | null;
  logs: AutoReviewLogItem[];
  stats: {
    totalApproved: number;
    totalHeld: number;
    totalFailed: number;
  };
}

export async function getAutoReviewDaemonEnabled(): Promise<boolean> {
  try {
    const lastToggle = await prisma.adminAuditLog.findFirst({
      where: { action: 'AUTO_REVIEW_DAEMON_TOGGLE' },
      orderBy: { createdAt: 'desc' },
      select: { detailsJson: true },
    });
    return (lastToggle?.detailsJson as any)?.enabled ?? false;
  } catch (err) {
    console.warn('[AutoReviewDaemon] failed to read toggle state:', err);
    return false;
  }
}

export async function setAutoReviewDaemonEnabled(
  enabled: boolean,
  adminUserId?: string,
  adminEmail?: string
): Promise<boolean> {
  await prisma.adminAuditLog.create({
    data: {
      adminUserId: adminUserId || null,
      action: 'AUTO_REVIEW_DAEMON_TOGGLE',
      target: 'AutoReviewDaemon',
      detailsJson: {
        enabled,
        operatorEmail: adminEmail || 'admin',
        updatedAt: new Date().toISOString(),
      },
    },
  });
  return enabled;
}

export async function getAutoReviewDaemonStatus(): Promise<AutoReviewDaemonStatus> {
  const [enabled, lease, rawLogs, totalApproved, totalHeld, totalFailed] = await Promise.all([
    getAutoReviewDaemonEnabled(),
    prisma.schedulerLease.findUnique({
      where: { key: AUTO_REVIEW_LEASE_KEY },
      select: { lockedUntil: true },
    }),
    prisma.adminAuditLog.findMany({
      where: {
        action: {
          in: [
            'AUTO_REVIEW_DAEMON_TOGGLE',
            'AUTO_REVIEW_APPROVED',
            'AUTO_REVIEW_HELD',
            'AUTO_REVIEW_FAIL',
            'AUTO_REVIEW_CYCLE_SUMMARY',
          ],
        },
      },
      orderBy: { createdAt: 'desc' },
      take: 60,
    }),
    prisma.adminAuditLog.count({ where: { action: 'AUTO_REVIEW_APPROVED' } }),
    prisma.adminAuditLog.count({ where: { action: 'AUTO_REVIEW_HELD' } }),
    prisma.adminAuditLog.count({ where: { action: 'AUTO_REVIEW_FAIL' } }),
  ]);

  const lastRunLog = rawLogs.find((l) => l.action !== 'AUTO_REVIEW_DAEMON_TOGGLE');

  const logs: AutoReviewLogItem[] = rawLogs.map((l) => ({
    id: l.id,
    action: l.action,
    target: l.target || '系统',
    details: (l.detailsJson as Record<string, any>) || {},
    createdAt: l.createdAt.toISOString(),
  }));

  return {
    enabled,
    isRunning: Boolean(lease && lease.lockedUntil > new Date()),
    lastRunAt: lastRunLog ? lastRunLog.createdAt.toISOString() : null,
    logs,
    stats: {
      totalApproved,
      totalHeld,
      totalFailed,
    },
  };
}

async function approveRepositoryTx(
  repository: { id: string; owner: string; repo: string; reviewPipeline: any },
  adminUserId?: string,
  reasonText = '无人值守自动审核通过并公开'
) {
  const current = await prisma.repository.findUnique({ where: { id: repository.id } });
  if (!current) throw new Error('Repository not found');
  if (current.reviewStatus === 'APPROVED') return;
  if (current.reviewStatus !== 'PENDING') throw new Error('Review state changed');

  let publication = publicationSnapshot(current.reviewPipeline);
  if (!publication) {
    const maintainerId = (await resolveMaintainerUserId(repository.id)) || (current as any).userId;
    if (maintainerId) {
      const content = await getPublicationContent(prisma, repository.id, maintainerId);
      if (content.ready) {
        publication = { userId: maintainerId, contentHash: content.contentHash };
      }
    }
  }
  if (!publication) throw new Error('未包含有效发布快照，请重新提交发布审核');

  const content = await getPublicationContent(prisma, repository.id, publication.userId);
  if (!content.ready || content.contentHash !== publication.contentHash) {
    throw new Error('内容已变化，请重新提交发布审核');
  }

  let publishRes: { alreadyApproved?: boolean };
  try {
    publishRes = await callSidecar<{ ok: boolean; alreadyApproved?: boolean }>(
      '/v1/repos/publish',
      {
        id: repository.id,
        publisherUserId: publication.userId,
        expectedReviewStatuses: ['PENDING'],
        allowAlreadyApproved: true,
        expectedCanonicalDigest: content.canonicalDigest,
        requireReadyDocs: true,
        isPublic: true,
        reviewStatus: 'APPROVED',
        reviewAutoApproved: true,
        clearRejectionReason: true,
        touchReviewedAt: true,
        touchPublishedAt: true,
      },
      { label: 'auto review approve' }
    );
  } catch (err) {
    if (err instanceof SidecarError && err.status === 409) {
      throw new Error(
        err.message.includes('content') ? '内容已变化，请重新提交发布审核' : 'Review state changed'
      );
    }
    throw err;
  }

  if (publishRes.alreadyApproved) return;

  await prisma.adminAuditLog.create({
    data: {
      adminUserId: adminUserId || null,
      action: 'REVIEW_APPROVE',
      target: `${repository.owner}/${repository.repo}`,
      detailsJson: { reason: reasonText, isAutoApproved: true },
    },
  });

  await publishFanout(repository.id, 'admin-approve');
}

export async function runAutoReviewCycle(options?: {
  adminUserId?: string;
  force?: boolean;
}): Promise<{
  scanned: number;
  approved: number;
  held: number;
  failed: number;
  message: string;
}> {
  const enabled = options?.force ? true : await getAutoReviewDaemonEnabled();
  if (!enabled) {
    return {
      scanned: 0,
      approved: 0,
      held: 0,
      failed: 0,
      message: '无人值守守护已停用',
    };
  }

  const leaseOwnerId = `auto-review-${randomUUID()}`;
  const leaseRes = await callSidecar<{ acquired: boolean }>(
    '/v1/scheduler/lease/acquire',
    {
      key: AUTO_REVIEW_LEASE_KEY,
      ttlMs: AUTO_REVIEW_LEASE_TTL_MS,
      ownerId: leaseOwnerId,
    },
    { label: 'auto-review-lease-acquire' }
  );
  if (!leaseRes.acquired) {
    return {
      scanned: 0,
      approved: 0,
      held: 0,
      failed: 0,
      message: '上一轮无人值守审核正在运行中，跳过本次重入',
    };
  }

  const startTime = Date.now();
  let scanned = 0;
  let approved = 0;
  let held = 0;
  let failed = 0;

  try {
    const pendingItems = await prisma.repository.findMany({
      where: { reviewStatus: 'PENDING' },
      select: {
        id: true,
        owner: true,
        repo: true,
        updatedAt: true,
        reviewPipeline: true,
        reviewLlm: true,
      },
      orderBy: [{ createdAt: 'asc' }, { id: 'asc' }],
      take: 100,
    });

    if (pendingItems.length === 0) {
      return {
        scanned: 0,
        approved: 0,
        held: 0,
        failed: 0,
        message: '待审队列为空，巡检完成',
      };
    }

    const targets = pendingItems.map((p) => `${p.owner}/${p.repo}`);
    const [reviewConfig, heldLogs] = await Promise.all([
      prisma.platformReviewConfig.findUnique({ where: { id: 'singleton' } }),
      prisma.adminAuditLog.findMany({
        where: { action: 'AUTO_REVIEW_HELD', target: { in: targets } },
        orderBy: [{ createdAt: 'desc' }],
        select: { target: true, detailsJson: true },
        take: Math.max(targets.length * 3, 100),
      }),
    ]);

    const heldSignatureByTarget = new Map<string, string>();
    for (const log of heldLogs) {
      if (!log.target || heldSignatureByTarget.has(log.target)) continue;
      const sig = (log.detailsJson as Record<string, unknown> | null)?.itemSignature;
      if (typeof sig === 'string') {
        heldSignatureByTarget.set(log.target, sig);
      }
    }

    const thresholds = {
      pipelinePass: reviewConfig?.pipelinePassThreshold ?? 70,
      llmPass: reviewConfig?.llmPassThreshold ?? 75,
      confidenceMin: reviewConfig?.confidenceThreshold ?? 0.7,
      enforceQualityGate: reviewConfig?.enforceQualityGate ?? false,
    };
    const configVersion = reviewConfig?.updatedAt ? reviewConfig.updatedAt.toISOString() : 'default';

    let llmEvalsThisCycle = 0;

    for (const item of pendingItems) {
      const repoRef = `${item.owner}/${item.repo}`;
      const existingLlm = item.reviewLlm as LlmReviewResult | null;
      const needsLlmEval = !existingLlm || (existingLlm as any).unavailable;
      const itemSignature = `${item.updatedAt.toISOString()}|${configVersion}`;

      if (!options?.force && !needsLlmEval && heldSignatureByTarget.get(repoRef) === itemSignature) {
        continue;
      }

      if (needsLlmEval && llmEvalsThisCycle >= MAX_LLM_EVALS_PER_CYCLE) {
        continue;
      }

      scanned++;
      try {
        let pipelineScore = item.reviewPipeline as unknown as PipelineScore | null;
        const hasPhysicalPipelineDims = Boolean(
          pipelineScore?.dimensions?.some((d) => d.key === 'completeness')
        );
        if (!pipelineScore || (pipelineScore as any).unavailable || !pipelineScore.total || !hasPhysicalPipelineDims) {
          pipelineScore = await computePipelineScore(item.id);
          const pub = publicationSnapshot(item.reviewPipeline);
          const patchedPipeline = {
            ...pipelineScore,
            dimensions: pipelineScore.dimensions.map((d) => ({ ...d })),
            ...(pub ? { publication: pub } : {}),
          };
          await callSidecar(
            '/v1/repos/patch',
            { id: item.id, reviewPipeline: patchedPipeline as any },
            { label: 'auto review pipeline patch' }
          );
        }

        let llmReview = existingLlm;
        if (needsLlmEval) {
          llmEvalsThisCycle++;
          llmReview = await reviewTutorialByPlatform(item.id, undefined, { timeoutMs: 120000 });
          if (llmReview.unavailable) {
            failed++;
            await prisma.adminAuditLog.create({
              data: {
                adminUserId: options?.adminUserId || null,
                action: 'AUTO_REVIEW_FAIL',
                target: repoRef,
                detailsJson: {
                  error: llmReview.summary || '初审通道调用失败',
                  concerns: llmReview.concerns,
                  timestamp: new Date().toISOString(),
                },
              },
            });
            continue;
          }

          await callSidecar(
            '/v1/repos/patch',
            { id: item.id, reviewLlm: llmReview as any },
            { label: 'auto review llm patch' }
          );
        }

        const decision = decideReview(pipelineScore, llmReview!, thresholds);

        if (decision.action === 'AUTO_PUBLISH') {
          await approveRepositoryTx(item, options?.adminUserId, '无人值守自动评估达标公开');
          approved++;
          await prisma.adminAuditLog.create({
            data: {
              adminUserId: options?.adminUserId || null,
              action: 'AUTO_REVIEW_APPROVED',
              target: repoRef,
              detailsJson: {
                pipelineScore: pipelineScore.total,
                llmScore: llmReview!.overallScore,
                confidence: llmReview!.confidence,
                archetype: llmReview!.archetype,
                rationale: decision.rationale,
                status: 'APPROVED',
                timestamp: new Date().toISOString(),
              },
            },
          });
        } else {
          held++;
          await prisma.adminAuditLog.create({
            data: {
              adminUserId: options?.adminUserId || null,
              action: 'AUTO_REVIEW_HELD',
              target: repoRef,
              detailsJson: {
                pipelineScore: pipelineScore.total,
                llmScore: llmReview!.overallScore,
                confidence: llmReview!.confidence,
                safetyFlag: llmReview!.safetyFlag,
                concerns: llmReview!.concerns,
                rationale: decision.rationale,
                itemSignature,
                status: 'HELD',
                timestamp: new Date().toISOString(),
              },
            },
          });
        }
      } catch (itemErr: any) {
        failed++;
        console.error(`[AutoReview] error processing ${repoRef}:`, itemErr);
        await prisma.adminAuditLog.create({
          data: {
            adminUserId: options?.adminUserId || null,
            action: 'AUTO_REVIEW_FAIL',
            target: repoRef,
            detailsJson: {
              error: itemErr instanceof Error ? itemErr.message : String(itemErr),
              timestamp: new Date().toISOString(),
            },
          },
        });
      }
    }

    const durationMs = Date.now() - startTime;
    if (scanned > 0 || options?.force) {
      await prisma.adminAuditLog.create({
        data: {
          adminUserId: options?.adminUserId || null,
          action: 'AUTO_REVIEW_CYCLE_SUMMARY',
          target: 'System',
          detailsJson: {
            scanned,
            approved,
            held,
            failed,
            durationMs,
            timestamp: new Date().toISOString(),
          },
        },
      });
    }

    return {
      scanned,
      approved,
      held,
      failed,
      message: `无人值守巡检完成：扫描 ${scanned} 篇，自动公开 ${approved} 篇，留审 ${held} 篇，异常 ${failed} 篇（耗时 ${(
        durationMs / 1000
      ).toFixed(1)}s）`,
    };
  } finally {
    await callSidecar(
      '/v1/scheduler/lease/release',
      {
        key: AUTO_REVIEW_LEASE_KEY,
        ownerId: leaseOwnerId,
      },
      { label: 'auto-review-lease-release' }
    ).catch((err) => {
      console.warn('[AutoReviewDaemon] lease release failed:', err);
    });
  }
}
