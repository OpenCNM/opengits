import { ignoreBestEffort } from '@/lib/best-effort';
import { prisma } from '@/lib/db';
import { invalidateRepoCaches } from '@/lib/cache/invalidation';
import { grantImportReward } from '@/lib/credits/import-reward';
import { invalidateWebL1Projection } from '@/lib/docs/web-outline-projection';
import { callSidecar } from '@/lib/sidecar-client';
import { resolveRuntimeEndpoints } from '@/lib/runtime-endpoints';
import { NOTIFICATION_TYPES } from '@/lib/schemas/notification';

// Idempotent post-publish saga: relay notifications use Repository.relayNotifiedAt as a physical dedup stamp.

export type PublishFanoutReason = 'publish' | 'retry' | 'reconcile' | 'admin-approve' | 'relay-toggle';

export type FanoutStepStatus = 'ok' | 'skipped' | 'failed';

export interface PublishFanoutResult {
  repositoryId: string;
  reason: PublishFanoutReason;
  steps: Record<string, FanoutStepStatus>;
  hasFailures: boolean;
}

async function captureFanoutError(err: unknown, repositoryId: string, step: string): Promise<void> {
  const { captureError } = await import('@/lib/observability/errors');
  void captureError(err, { scope: `publish-fanout/${step}`, extra: { repositoryId } });
}

// Pushes cache/L1 invalidation across processes when internal endpoint is configured.
export async function notifyClientRevalidate(tags: string[], repositoryIds: string[] = []): Promise<void> {
  const runtime = resolveRuntimeEndpoints();
  const base = runtime?.webInternalUrl !== undefined ? runtime.webInternalUrl : process.env.WEB_INTERNAL_URL;
  const token = runtime?.internalApiToken ?? process.env.INTERNAL_API_TOKEN;
  if (!base || !token) return;
  try {
    await fetch(`${base.replace(/\/+$/, '')}/api/internal/revalidate`, {
      method: 'POST',
      headers: { 'content-type': 'application/json', 'x-internal-token': token },
      body: JSON.stringify({ tags, repositoryIds }),
      signal: AbortSignal.timeout(3000),
    });
  } catch (err) {
    console.warn('[publish-fanout] client revalidate notify failed (TTL fallback applies):', err);
  }
}

async function runStep(
  repositoryId: string,
  step: string,
  fn: () => Promise<'ok' | 'skipped'>
): Promise<FanoutStepStatus> {
  try {
    return await fn();
  } catch (err) {
    await captureFanoutError(err, repositoryId, step).catch(ignoreBestEffort);
    return 'failed';
  }
}

export async function sendRelayOpenNotificationsOnce(
  repository: { id: string; owner: string; repo: string; relayNotifiedAt: Date | null }
): Promise<'ok' | 'skipped' | 'failed'> {
  return runStep(repository.id, 'relay-notify', async () => {
    if (repository.relayNotifiedAt) {
      return 'skipped';
    }
    // Atomically claim the CAS notification stamp before sending so concurrent/reconcile passes cannot duplicate.
    const casRes = await callSidecar<{ ok: boolean; patched?: boolean }>(
      '/v1/repos/patch',
      { id: repository.id, touchRelayNotifiedAt: true, requireRelayNotifiedNull: true },
      { label: 'publish-fanout-relay-notified' }
    );
    if (!casRes.patched) {
      return 'skipped';
    }

    try {
      const followers = await prisma.savedRepo.findMany({
        where: { repositoryId: repository.id, autoFollow: true },
        select: { userId: true },
      });
      if (followers.length === 0) {
        return 'ok';
      }

      const followerIds = followers.map((f) => f.userId);
      const existingDelivered = await prisma.notification.findMany({
        where: {
          userId: { in: followerIds },
          type: NOTIFICATION_TYPES.RELAY_OPEN,
          payload: { path: ['repositoryId'], equals: repository.id },
        },
        select: { userId: true },
      });
      const alreadyDeliveredUsers = new Set(existingDelivered.map((n) => n.userId));
      const pendingRecipients = followers.filter((f) => !alreadyDeliveredUsers.has(f.userId));
      if (pendingRecipients.length > 0) {
        // Await sidecar creation synchronously (never fire-and-forget) so delivery failure rolls back the CAS stamp for reconcile retry.
        await callSidecar<{ ok: boolean; count: number }>(
          '/v1/notifications/create',
          {
            notifications: pendingRecipients.map((f) => ({
              userId: f.userId,
              type: NOTIFICATION_TYPES.RELAY_OPEN,
              title: `${repository.owner}/${repository.repo} 开启社区接力`,
              body: `本教程有章节待社区首译，欢迎认领共同完善文档`,
              payload: { repositoryId: repository.id, owner: repository.owner, repo: repository.repo },
            })),
          },
          { label: 'publish-fanout-notifications-create' }
        );
      }
      return 'ok';
    } catch (err) {
      // Roll back the CAS stamp on delivery failure so publish-fanout-reconcile can retry without permanent loss.
      await callSidecar(
        '/v1/repos/patch',
        { id: repository.id, clearRelayNotifiedAt: true },
        { label: 'publish-fanout-relay-notified-rollback' }
      ).catch((rbErr) => {
        console.warn('[publish-fanout] failed to rollback relayNotifiedAt:', rbErr);
      });
      throw err;
    }
  });
}

export async function publishFanout(
  repositoryId: string,
  reason: PublishFanoutReason = 'publish',
  opts?: { relayEnabledOverride?: boolean }
): Promise<PublishFanoutResult> {
  const repository = await prisma.repository.findUnique({
    where: { id: repositoryId },
    select: { id: true, owner: true, repo: true, relayEnabled: true, relayNotifiedAt: true },
  });
  if (!repository) {
    return { repositoryId, reason, steps: { overall: 'skipped' }, hasFailures: false };
  }

  const steps: Record<string, FanoutStepStatus> = {};

  steps['revalidate-home'] = await runStep(repositoryId, 'revalidate-home', async () => {
    await invalidateRepoCaches('repo:publish', { repositoryId });
    return 'ok';
  });

  steps['l1-invalidate'] = await runStep(repositoryId, 'l1-invalidate', async () => {
    invalidateWebL1Projection(repositoryId);
    return 'ok';
  });

  steps['import-reward'] = await runStep(repositoryId, 'import-reward', async () => {
    await grantImportReward(repositoryId);
    return 'ok';
  });

  const relayEnabled = opts?.relayEnabledOverride ?? repository.relayEnabled;
  steps['relay-notify'] = relayEnabled
    ? await sendRelayOpenNotificationsOnce(repository)
    : 'skipped';

  const hasFailures = Object.values(steps).includes('failed');
  return { repositoryId, reason, steps, hasFailures };
}
