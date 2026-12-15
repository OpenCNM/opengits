import { afterAll, describe, expect, it } from 'vitest';
import { prisma } from '@/lib/db';
import { ENGINE_CONFIG } from '@/lib/config';
import {
  listFreeQueueBoard,
  submitFreeQueueRequest,
  toggleFreeQueueVote,
  withdrawFreeQueueRequest,
  type FreeQueueServiceDeps,
} from '@/lib/free-queue/service';
import { OFFICIAL_QUEUE_STATUS } from '@/lib/schemas/free-queue';
import { HAS_TEST_DB, createTestUser, uniqueTestTag } from './_test-env';

describe.skipIf(!HAS_TEST_DB)('Official Free Queue DB lifecycle (quota, coalescing, voting, withdrawal)', () => {
  const createdUserIds: string[] = [];
  const createdRequestIds: string[] = [];

  afterAll(async () => {
    if (createdRequestIds.length > 0) {
      await prisma.officialQueueVote
        .deleteMany({ where: { requestId: { in: createdRequestIds } } })
        .catch(() => {});
      await prisma.officialQueueRequest
        .deleteMany({ where: { id: { in: createdRequestIds } } })
        .catch(() => {});
    }
    if (createdUserIds.length > 0) {
      await prisma.user
        .deleteMany({ where: { id: { in: createdUserIds } } })
        .catch(() => {});
    }
  });

  it('enforces 1/day quota, coalesces duplicate requests into upvotes, toggles votes, and refunds quota on withdraw', async () => {
    const userA = await createTestUser('fq-a');
    const userB = await createTestUser('fq-b');
    createdUserIds.push(userA.id, userB.id);

    const repoSlug1 = uniqueTestTag('fq-repo-one');
    const repoSlug2 = uniqueTestTag('fq-repo-two');
    const fixedNow = new Date('2026-11-30T02:00:00.000Z'); // 10:00 Asia/Shanghai

    const deps: FreeQueueServiceDeps = {
      db: prisma,
      now: () => fixedNow,
      probeRepoMeta: async (owner, repo) => ({
        defaultBranch: ENGINE_CONFIG.defaultBranch,
        description: `Mock repo ${owner}/${repo}`,
        starCount: 4200,
      }),
      localizeDescription: async (_owner, repo) => ({
        zh: `测试仓库 ${repo} 的中文简介`,
        en: `English summary for ${repo}`,
      }),
    };

    // 1. User A submits a custom-angle request -> created with 1 auto-vote and 1/1 quota consumed.
    const submit1 = await submitFreeQueueRequest(
      userA.id,
      {
        repoUrl: `https://github.com/opengits-test/${repoSlug1}`,
        directionKey: 'custom',
        customPrompt: '聚焦状态机与事件循环源码',
        targetLanguage: 'zh-CN',
        prefixFilter: 'packages/core',
      },
      deps
    );
    createdRequestIds.push(submit1.item.id);
    expect(submit1.action).toBe('created');
    expect(submit1.voteAdded).toBe(true);
    expect(submit1.item.voteCount).toBe(1);
    expect(submit1.item.hasVoted).toBe(true);
    expect(submit1.item.canWithdraw).toBe(true);
    expect(submit1.item.descriptionZh).toContain('中文简介');
    expect(submit1.item.descriptionEn).toContain('English summary');
    expect(submit1.quota.usedToday).toBe(1);
    expect(submit1.quota.canSubmitToday).toBe(false);

    // 2. User A cannot submit a second distinct repo on the same Asia/Shanghai day.
    await expect(
      submitFreeQueueRequest(
        userA.id,
        {
          repoUrl: `https://github.com/opengits-test/${repoSlug2}`,
          directionKey: 'deep',
          targetLanguage: 'zh-CN',
        },
        deps
      )
    ).rejects.toMatchObject({ status: 429 });

    // 3. User B submits identical repo + direction + normalized customPrompt -> coalesces into upvote without burning User B's daily quota.
    const coalesced = await submitFreeQueueRequest(
      userB.id,
      {
        repoUrl: `https://github.com/OPENGITS-TEST/${repoSlug1}`,
        directionKey: 'custom',
        customPrompt: '  聚焦状态机与事件循环源码  ',
        targetLanguage: 'zh-CN',
        prefixFilter: '/packages/core/',
      },
      deps
    );
    expect(coalesced.action).toBe('coalesced');
    expect(coalesced.voteAdded).toBe(true);
    expect(coalesced.item.id).toBe(submit1.item.id);
    expect(coalesced.item.voteCount).toBe(2);
    expect(coalesced.quota.usedToday).toBe(0);
    expect(coalesced.quota.canSubmitToday).toBe(true);

    // 4. User B toggles vote off and back on.
    const unvoted = await toggleFreeQueueVote(userB.id, submit1.item.id, deps);
    expect(unvoted.hasVoted).toBe(false);
    expect(unvoted.voteCount).toBe(1);

    const revoted = await toggleFreeQueueVote(userB.id, submit1.item.id, deps);
    expect(revoted.hasVoted).toBe(true);
    expect(revoted.voteCount).toBe(2);

    // 5. Board lists the item with viewer vote state and quota.
    const boardForA = await listFreeQueueBoard(userA.id, deps);
    const listed = boardForA.waiting.find((x) => x.id === submit1.item.id);
    expect(listed).toBeDefined();
    expect(listed?.voteCount).toBe(2);
    expect(listed?.hasVoted).toBe(true);
    expect(listed?.canWithdraw).toBe(true);

    // 6. User B cannot withdraw User A's request.
    await expect(withdrawFreeQueueRequest(userB.id, submit1.item.id, deps)).rejects.toMatchObject({
      status: 403,
    });

    // 7. User A withdraws -> status becomes CANCELLED and today's 1/1 quota is refunded.
    const withdrawn = await withdrawFreeQueueRequest(userA.id, submit1.item.id, deps);
    expect(withdrawn.status).toBe(OFFICIAL_QUEUE_STATUS.CANCELLED);
    expect(withdrawn.quota.usedToday).toBe(0);
    expect(withdrawn.quota.canSubmitToday).toBe(true);

    // 8. User A can immediately submit a replacement request on the same day.
    const submit2 = await submitFreeQueueRequest(
      userA.id,
      {
        repoUrl: `https://github.com/opengits-test/${repoSlug2}`,
        directionKey: 'deep',
        targetLanguage: 'zh-CN',
      },
      deps
    );
    createdRequestIds.push(submit2.item.id);
    expect(submit2.action).toBe('created');
    expect(submit2.item.directionKey).toBe('deep');
    expect(submit2.item.teachingDepth).toBe('deep');
    expect(submit2.item.transcriptionPreset).toBe('deep');
    expect(submit2.quota.usedToday).toBe(1);
    expect(submit2.quota.canSubmitToday).toBe(false);

    // 9. Concurrent submissions for a fresh user under advisory lock allow strictly 1 request.
    const userC = await createTestUser('fq-race');
    createdUserIds.push(userC.id);
    const raceA = `${repoSlug1}-race-a`;
    const raceB = `${repoSlug1}-race-b`;
    const [resA, resB] = await Promise.allSettled([
      submitFreeQueueRequest(
        userC.id,
        { repoUrl: `https://github.com/opengits-test/${raceA}`, directionKey: 'standard', targetLanguage: 'zh-CN' },
        deps
      ),
      submitFreeQueueRequest(
        userC.id,
        { repoUrl: `https://github.com/opengits-test/${raceB}`, directionKey: 'standard', targetLanguage: 'zh-CN' },
        deps
      ),
    ]);
    for (const r of [resA, resB]) {
      if (r.status === 'fulfilled') createdRequestIds.push(r.value.item.id);
    }
    const fulfilled = [resA, resB].filter((r) => r.status === 'fulfilled');
    const rejected = [resA, resB].filter((r) => r.status === 'rejected') as PromiseRejectedResult[];
    expect(fulfilled).toHaveLength(1);
    expect(rejected).toHaveLength(1);
    expect(rejected[0].reason).toMatchObject({ status: 429 });
  });
});
