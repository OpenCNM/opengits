import { NextRequest, NextResponse } from 'next/server';
import { createHmac } from 'node:crypto';
import { Prisma } from '@prisma/client';
import { GITHUB_ENDPOINTS } from '@/lib/config';
import { prisma } from '@/lib/db';
import { githubFetch } from '@/lib/github/client';
import { callSidecar } from '@/lib/sidecar-client';

function verifySignature(secret: string, body: string, signatureHeader: string | null): boolean {
  if (!signatureHeader?.startsWith('sha256=')) return false;
  const expected = createHmac('sha256', secret).update(body).digest('hex');
  const provided = signatureHeader.slice('sha256='.length);
  if (provided.length !== expected.length) return false;
  let diff = 0;
  for (let i = 0; i < expected.length; i++) {
    diff |= expected.charCodeAt(i) ^ provided.charCodeAt(i);
  }
  return diff === 0;
}

type CommitRelation = 'ahead' | 'diverged_forced' | 'stale' | 'unverified';

const ZERO_SHA = '0000000000000000000000000000000000000000';

async function verifyPushCommitOrder(
  owner: string,
  repoName: string,
  currentSha: string,
  beforeSha: string,
  afterSha: string,
  forced: boolean,
): Promise<CommitRelation> {
  const hasValidBefore = /^[0-9a-f]{40}$/i.test(beforeSha) && beforeSha !== ZERO_SHA;
  if (hasValidBefore && currentSha === beforeSha) {
    return 'ahead';
  }
  try {
    const res = await githubFetch(
      `${GITHUB_ENDPOINTS.api}/repos/${encodeURIComponent(owner)}/${encodeURIComponent(repoName)}/compare/${encodeURIComponent(currentSha)}...${encodeURIComponent(afterSha)}`,
      { signal: AbortSignal.timeout(2500) },
    );
    if (res.ok) {
      const data = (await res.json()) as { status?: string };
      if (data.status === 'behind' || data.status === 'identical') {
        return 'stale';
      }
      if (data.status === 'ahead') {
        return 'ahead';
      }
      if (data.status === 'diverged') {
        return forced ? 'diverged_forced' : 'stale';
      }
    }
  } catch {
    // Compare API unavailable.
  }
  return hasValidBefore ? 'unverified' : 'ahead';
}

export async function POST(req: NextRequest) {
  const secret = process.env.GITHUB_WEBHOOK_SECRET;
  if (!secret) {
    return NextResponse.json({ error: 'webhook disabled (GITHUB_WEBHOOK_SECRET not set)' }, { status: 503 });
  }

  const body = await req.text();
  if (!verifySignature(secret, body, req.headers.get('x-hub-signature-256'))) {
    console.warn('[GithubWebhook] signature verification failed');
    return NextResponse.json({ error: 'Invalid signature' }, { status: 401 });
  }

  let event: string = req.headers.get('x-github-event') || '';
  let payload: {
    ref?: string;
    before?: string;
    after?: string;
    forced?: boolean;
    repository?: { full_name?: string; owner?: { name?: string; login?: string }; name?: string };
  };
  try {
    payload = JSON.parse(body);
  } catch {
    return NextResponse.json({ error: 'Invalid JSON' }, { status: 400 });
  }

  const fullName = (payload.repository?.full_name || '').toLowerCase();
  const owner = fullName.split('/')[0] || (payload.repository?.owner?.login || payload.repository?.owner?.name || '').toLowerCase();
  const repoName = (payload.repository?.name || fullName.split('/')[1] || '').toLowerCase();
  const ref = payload.ref || '';
  const beforeSha = payload.before || '';
  const afterSha = payload.after || '';
  const branch = ref.startsWith('refs/heads/') ? ref.slice('refs/heads/'.length) : '';
  const deliveryTarget = owner && repoName && branch ? `${owner}/${repoName}@${branch}` : null;

  const deliveryId = (req.headers.get('x-github-delivery') || '').trim();
  let deliveryRecorded = false;
  if (deliveryId) {
    try {
      await prisma.webhookDelivery.create({
        data: {
          deliveryId,
          event: event || 'unknown',
          target: deliveryTarget,
        },
      });
      deliveryRecorded = true;
    } catch (err) {
      if (err instanceof Prisma.PrismaClientKnownRequestError && err.code === 'P2002') {
        return NextResponse.json({ ok: true, duplicate: true });
      }
      throw err;
    }
  }

  if (event === 'ping') {
    return NextResponse.json({ ok: true, pong: true });
  }
  if (event !== 'push') {
    return NextResponse.json({ ok: true, ignored: event });
  }

  if (!owner || !repoName || !branch || !/^[0-9a-f]{40}$/i.test(afterSha)) {
    return NextResponse.json({ ok: true, skipped: 'unusable push payload' });
  }

  const rollbackDelivery = async () => {
    if (deliveryRecorded && deliveryId) {
      await prisma.webhookDelivery.delete({ where: { deliveryId } }).catch((delErr) => {
        console.warn('[GithubWebhook] failed to rollback WebhookDelivery row:', delErr);
      });
    }
  };

  let updatedCount = 0;
  try {
    const rows = await prisma.repository.findMany({
      where: {
        owner: { equals: owner, mode: 'insensitive' },
        repo: { equals: repoName, mode: 'insensitive' },
        branch,
      },
      select: { id: true, gitSha: true },
    });
    updatedCount = rows.length;

    if (rows.length > 0) {
      const noUpdateIds: string[] = [];
      const needsUpdateIds: string[] = [];
      const unverifiedIds: string[] = [];
      const relationBySha = new Map<string, CommitRelation>();

      for (const r of rows) {
        if (!r.gitSha || r.gitSha === afterSha) {
          noUpdateIds.push(r.id);
          continue;
        }
        let rel = relationBySha.get(r.gitSha);
        if (!rel) {
          rel = await verifyPushCommitOrder(owner, repoName, r.gitSha, beforeSha, afterSha, Boolean(payload.forced));
          relationBySha.set(r.gitSha, rel);
        }
        if (rel === 'ahead' || rel === 'diverged_forced') {
          needsUpdateIds.push(r.id);
        } else if (rel === 'unverified') {
          unverifiedIds.push(r.id);
        }
      }

      if (needsUpdateIds.length > 0) {
        await callSidecar(
          '/v1/repos/batch-patch',
          {
            ids: needsUpdateIds,
            hasUpstreamUpdate: true,
            touchUpstreamCheckedAt: true,
            clearUpstreamEtag: true,
          },
          { label: 'github-webhook-repo-batch-update' }
        );
      }
      if (unverifiedIds.length > 0) {
        // Clear upstreamEtag so the next upstream patrol verifies the commit instead of silently dropping the push.
        await callSidecar(
          '/v1/repos/batch-patch',
          {
            ids: unverifiedIds,
            clearUpstreamEtag: true,
          },
          { label: 'github-webhook-repo-batch-unverified' }
        );
      }
      if (noUpdateIds.length > 0) {
        await callSidecar(
          '/v1/repos/batch-patch',
          {
            ids: noUpdateIds,
            hasUpstreamUpdate: false,
            touchUpstreamCheckedAt: true,
            clearUpstreamEtag: true,
          },
          { label: 'github-webhook-repo-batch-noupdate' }
        );
      }
    }
  } catch (err) {
    // Delete the dedup row on transient downstream failure so GitHub retries are not swallowed as duplicates.
    await rollbackDelivery();
    throw err;
  }

  console.log(
    `[GithubWebhook] push ${owner}/${repoName}@${branch} → ${afterSha.slice(0, 7)}; rows updated=${updatedCount}`,
  );

  return NextResponse.json({ ok: true, updated: updatedCount, sha: afterSha.slice(0, 7) });
}
