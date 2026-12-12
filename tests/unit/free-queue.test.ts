import { describe, expect, it } from 'vitest';
import type { PrismaClient } from '@prisma/client';
import { ENGINE_CONFIG } from '@/lib/config';
import {
  computeDirectionFingerprint,
  computeNextScheduleWindow,
  encodeQueueDescription,
  getShanghaiDayBounds,
  listFreeQueueBoard,
  normalizePrefixFilter,
  parseQueueDescription,
  resolveDirectionMapping,
  submitFreeQueueRequest,
  type FreeQueueServiceDeps,
} from '@/lib/free-queue/service';
import {
  FREE_QUEUE_CUSTOM_PROMPT_MAX_CHARS,
  OFFICIAL_QUEUE_CURATOR_ID,
  OFFICIAL_QUEUE_STATUS,
  SubmitFreeQueueSchema,
  type FreeQueueDirectionKey,
} from '@/lib/schemas/free-queue';
import { isPublicApiPath } from '@/lib/public-routes';

describe('Official Free Queue pure logic', () => {
  it('computes Asia/Shanghai natural day bounds across UTC date rollover', () => {
    // 2026-11-30 23:30 Asia/Shanghai == 2026-11-30T15:30:00.000Z
    const lateNight = getShanghaiDayBounds(new Date('2026-11-30T15:30:00.000Z'));
    expect(lateNight.dateKey).toBe('2026-11-30');
    expect(lateNight.startUtc.toISOString()).toBe('2026-11-29T16:00:00.000Z');
    expect(lateNight.endUtc.toISOString()).toBe('2026-11-30T16:00:00.000Z');

    // 2026-12-01 00:05 Asia/Shanghai == 2026-11-30T16:05:00.000Z
    const afterMidnight = getShanghaiDayBounds(new Date('2026-11-30T16:05:00.000Z'));
    expect(afterMidnight.dateKey).toBe('2026-12-01');
    expect(afterMidnight.startUtc.toISOString()).toBe('2026-11-30T16:00:00.000Z');
    expect(afterMidnight.endUtc.toISOString()).toBe('2026-12-01T16:00:00.000Z');
  });

  it('computes next 06:00 Asia/Shanghai schedule window before, at, and after cutoff', () => {
    const cases = [
      {
        // 05:30 Asia/Shanghai -> same day 06:00 (30m remaining)
        nowIso: '2026-11-29T21:30:00.000Z',
        expectedNextIso: '2026-11-29T22:00:00.000Z',
        expectedRemainingMs: 30 * 60 * 1000,
      },
      {
        // Exactly 06:00 Asia/Shanghai -> next day 06:00 (24h remaining)
        nowIso: '2026-11-29T22:00:00.000Z',
        expectedNextIso: '2026-11-30T22:00:00.000Z',
        expectedRemainingMs: 24 * 60 * 60 * 1000,
      },
      {
        // 09:00 Asia/Shanghai -> next day 06:00 (21h remaining)
        nowIso: '2026-11-30T01:00:00.000Z',
        expectedNextIso: '2026-11-30T22:00:00.000Z',
        expectedRemainingMs: 21 * 60 * 60 * 1000,
      },
    ];

    for (const tc of cases) {
      const win = computeNextScheduleWindow(new Date(tc.nowIso));
      expect(win.nextRunAt).toBe(tc.expectedNextIso);
      expect(win.remainingMs).toBe(tc.expectedRemainingMs);
      expect(win.pickHour).toBe(6);
      expect(win.batchSize).toBe(3);
      expect(win.timezone).toBe('Asia/Shanghai');
    }
  });

  it('maps preset directions and validates/sanitizes custom direction prompt', () => {
    const presetCases: Array<{
      key: FreeQueueDirectionKey;
      depth: string;
      preset: string;
    }> = [
      { key: 'overview', depth: 'overview', preset: 'standard' },
      { key: 'standard', depth: 'standard', preset: 'standard' },
      { key: 'deep', depth: 'deep', preset: 'deep' },
      { key: 'cheatsheet', depth: 'standard', preset: 'cheatsheet' },
    ];

    for (const tc of presetCases) {
      const mapped = resolveDirectionMapping(tc.key, 'ignored custom text');
      expect(mapped.directionKey).toBe(tc.key);
      expect(mapped.teachingDepth).toBe(tc.depth);
      expect(mapped.transcriptionPreset).toBe(tc.preset);
      expect(mapped.customPrompt).toBe('');
    }

    expect(() => resolveDirectionMapping('custom', '   ')).toThrow();

    const custom = resolveDirectionMapping(
      'custom',
      '  重点拆解调度器状态机与并发控制  '
    );
    expect(custom.directionKey).toBe('custom');
    expect(custom.teachingDepth).toBe('standard');
    expect(custom.transcriptionPreset).toBe('standard');
    expect(custom.customPrompt).toBe('重点拆解调度器状态机与并发控制');

    const longPrompt = 'a'.repeat(FREE_QUEUE_CUSTOM_PROMPT_MAX_CHARS + 120);
    expect(resolveDirectionMapping('custom', longPrompt).customPrompt.length).toBeLessThanOrEqual(
      FREE_QUEUE_CUSTOM_PROMPT_MAX_CHARS
    );
  });

  it('normalizes prefix filters and builds deterministic direction fingerprints for coalescing', () => {
    expect(normalizePrefixFilter('  /packages//core/  ')).toBe('packages/core');
    expect(normalizePrefixFilter('packages\\core\\')).toBe('packages/core');
    expect(normalizePrefixFilter('')).toBe('');

    const fp1 = computeDirectionFingerprint({
      owner: 'Vercel',
      repo: 'Next.JS',
      branch: ENGINE_CONFIG.defaultBranch,
      prefixFilter: '/packages/next/',
      targetLanguage: 'zh-CN',
      directionKey: 'custom',
      customPrompt: '  App   Router  缓存机制 ',
    });
    const fp2 = computeDirectionFingerprint({
      owner: 'vercel',
      repo: 'next.js',
      branch: ENGINE_CONFIG.defaultBranch,
      prefixFilter: 'packages/next',
      targetLanguage: 'zh-cn',
      directionKey: 'custom',
      customPrompt: 'app router 缓存机制',
    });
    const fpDifferentDirection = computeDirectionFingerprint({
      owner: 'vercel',
      repo: 'next.js',
      branch: ENGINE_CONFIG.defaultBranch,
      prefixFilter: 'packages/next',
      targetLanguage: 'zh-cn',
      directionKey: 'deep',
      customPrompt: '',
    });

    expect(fp1).toBe(fp2);
    expect(fp1).not.toBe(fpDifferentDirection);
    expect(fp1).toHaveLength(32);
  });

  it('enforces SubmitFreeQueueSchema requirement for non-empty customPrompt when directionKey is custom', () => {
    const emptyCustom = SubmitFreeQueueSchema.safeParse({
      repoUrl: 'https://github.com/vercel/next.js',
      directionKey: 'custom',
      customPrompt: '   ',
      targetLanguage: 'zh-CN',
    });
    expect(emptyCustom.success).toBe(false);

    const validCustom = SubmitFreeQueueSchema.safeParse({
      repoUrl: 'https://github.com/vercel/next.js',
      directionKey: 'custom',
      customPrompt: '只讲编译器与路由核心',
      targetLanguage: 'zh-CN',
    });
    expect(validCustom.success).toBe(true);

    // Guest read endpoint must bypass middleware JWT gate while mutation sub-routes remain protected.
    expect(isPublicApiPath('/api/free-queue')).toBe(true);
    expect(isPublicApiPath('/api/free-queue/req_1/vote')).toBe(false);
    expect(isPublicApiPath('/api/free-queue/req_1/withdraw')).toBe(false);

    // Bilingual queue descriptions encode/decode cleanly and stay backwards-compatible with legacy plain strings.
    const encoded = encodeQueueDescription({
      raw: 'The best way to control coding agents',
      zh: '随时随地操控代码代理的最佳工具',
      en: 'The best way to control coding agents',
    });
    expect(parseQueueDescription(encoded)).toEqual({
      raw: 'The best way to control coding agents',
      zh: '随时随地操控代码代理的最佳工具',
      en: 'The best way to control coding agents',
    });
    expect(parseQueueDescription('Pure English legacy description')).toEqual({
      raw: 'Pure English legacy description',
      zh: null,
      en: 'Pure English legacy description',
    });
    expect(parseQueueDescription('纯中文历史简介')).toEqual({
      raw: '纯中文历史简介',
      zh: '纯中文历史简介',
      en: null,
    });
  });

  it('persists repo defaultBranch for bare GitHub URLs and honors explicit tree branch', async () => {
    const persistedBranches: string[] = [];
    const fixedNow = new Date('2026-12-03T04:00:00.000Z');

    const createDeps = (): FreeQueueServiceDeps => {
      let lastCreatedId: string | null = null;
      const advisoryLocks: string[] = [];
      const txFake = {
        $executeRaw: async (strings: TemplateStringsArray, ...values: unknown[]) => {
          advisoryLocks.push(`${strings.join('?')}::${values.map(String).join(',')}`);
          return 1;
        },
        officialQueueRequest: {
          count: async () => 0,
          create: async ({ data }: { data: Record<string, unknown> }) => {
            const id = `req_${persistedBranches.length + 1}`;
            lastCreatedId = id;
            persistedBranches.push(String(data.branch));
            return {
              id,
              requesterId: String(data.requesterId),
              owner: String(data.owner),
              repo: String(data.repo),
              branch: String(data.branch),
              prefixFilter: String(data.prefixFilter),
              targetLanguage: String(data.targetLanguage),
              directionKey: String(data.directionKey),
              teachingDepth: String(data.teachingDepth),
              transcriptionPreset: String(data.transcriptionPreset),
              customPrompt: String(data.customPrompt),
              starCount: Number(data.starCount),
              description: (data.description as string | null) ?? null,
              voteCount: Number(data.voteCount),
              status: String(data.status),
              batchDate: null,
              claimedAt: null,
              targetEdition: null,
              outlineAttempts: 0,
              healerAttempts: 0,
              progressStep: null,
              processedChapters: 0,
              totalChapters: 0,
              lastError: null,
              finishedAt: null,
              createdAt: data.createdAt as Date,
              requester: { id: String(data.requesterId), name: 'Tester', image: null },
            };
          },
        },
        officialQueueVote: {
          create: async () => ({ id: 'vote_1' }),
        },
      };

      const dbFake = {
        officialQueueRequest: {
          findFirst: async (args: { where?: { directionFingerprint?: string } }) =>
            args?.where?.directionFingerprint ? null : lastCreatedId ? { id: lastCreatedId } : null,
          count: async () => (lastCreatedId ? 1 : 0),
        },
        $transaction: async <T>(fn: (tx: typeof txFake) => Promise<T>): Promise<T> => fn(txFake),
      };

      return {
        db: dbFake as unknown as PrismaClient,
        _advisoryLocks: advisoryLocks,
        now: () => fixedNow,
        probeRepoMeta: async () => ({
          description: '',
          topics: [],
          starCount: 128,
          pushedAt: null,
          defaultBranch: 'dev',
          upstream: null,
          repoSizeBytes: 1024,
          language: 'Rust',
        }),
        localizeDescription: async () => null,
      };
    };

    const deps1 = createDeps() as FreeQueueServiceDeps & { _advisoryLocks?: string[] };
    const bareRes = await submitFreeQueueRequest(
      'user_1',
      {
        repoUrl: 'https://github.com/anomalyco/rune',
        targetLanguage: 'zh-CN',
        directionKey: 'standard',
        customPrompt: '',
        prefixFilter: '',
      },
      deps1
    );
    expect(bareRes.action).toBe('created');
    expect(bareRes.item.branch).toBe('dev');
    expect(deps1._advisoryLocks?.some((sql) => sql.includes('pg_advisory_xact_lock'))).toBe(true);

    const explicitRes = await submitFreeQueueRequest(
      'user_2',
      {
        repoUrl: 'https://github.com/anomalyco/rune/tree/custom-v2',
        targetLanguage: 'zh-CN',
        directionKey: 'standard',
        customPrompt: '',
        prefixFilter: '',
      },
      createDeps()
    );
    expect(explicitRes.action).toBe('created');
    expect(explicitRes.item.branch).toBe('custom-v2');
    expect(persistedBranches).toEqual(['dev', 'custom-v2']);
  });

  it('detaches slow description localization to background with in-flight dedup and aggregates status counts via groupBy', async () => {
    const fixedNow = new Date('2026-12-03T04:00:00.000Z');
    const waitingRow = {
      id: 'req_bg_localize_1',
      requesterId: 'user_1',
      owner: 'astral-sh',
      repo: 'uv',
      branch: ENGINE_CONFIG.defaultBranch,
      prefixFilter: '',
      targetLanguage: 'zh-CN',
      directionKey: 'standard',
      teachingDepth: 'standard',
      transcriptionPreset: 'standard',
      customPrompt: '',
      starCount: 42000,
      description: 'An extremely fast Python package manager',
      voteCount: 12,
      status: OFFICIAL_QUEUE_STATUS.WAITING,
      batchDate: null,
      claimedAt: null,
      targetEdition: null,
      outlineAttempts: 0,
      healerAttempts: 0,
      progressStep: null,
      processedChapters: 0,
      totalChapters: 0,
      lastError: null,
      finishedAt: null,
      createdAt: fixedNow,
      requester: { id: 'user_1', name: 'Tester', image: null },
    };

    let groupByCalls = 0;
    let countCalls = 0;
    let localizeCalls = 0;
    const persistedUpdates: Array<{ id: string; description: string }> = [];
    let resolvePersisted!: () => void;
    const persistedDone = new Promise<void>((resolve) => {
      resolvePersisted = resolve;
    });

    const completedRowWithRepoDesc = {
      ...waitingRow,
      id: 'req_completed_repo_desc_1',
      requesterId: OFFICIAL_QUEUE_CURATOR_ID,
      owner: 'anomalyco',
      repo: 'rune',
      description: 'Rune: Native UI framework',
      voteCount: 0,
      status: OFFICIAL_QUEUE_STATUS.COMPLETED,
      targetEdition: 'ed_fq_12345678',
      requester: {
        id: OFFICIAL_QUEUE_CURATOR_ID,
        name: 'OpenGits Official',
        image: 'https://should-be-stripped.example/a.png',
      },
      targetRepository: {
        repoProfile: {
          descriptionZh: 'Rune：原生 UI 框架',
          descriptionEn: 'Rune: Native UI framework',
        },
      },
    };

    const dbFake = {
      officialQueueRequest: {
        findMany: async (args: { where?: { status?: string | { in?: string[] } } }) => {
          if (args.where?.status === OFFICIAL_QUEUE_STATUS.WAITING) {
            return [waitingRow];
          }
          if (args.where?.status === OFFICIAL_QUEUE_STATUS.COMPLETED) {
            return [completedRowWithRepoDesc];
          }
          return [];
        },
        groupBy: async (args: { by: string[]; _count: { _all: boolean } }) => {
          groupByCalls += 1;
          expect(args.by).toEqual(['status']);
          expect(args._count).toEqual({ _all: true });
          return [
            { status: OFFICIAL_QUEUE_STATUS.WAITING, _count: { _all: 4 } },
            { status: OFFICIAL_QUEUE_STATUS.OUTLINE_RUNNING, _count: { _all: 1 } },
            { status: OFFICIAL_QUEUE_STATUS.TRANSCRIBING, _count: { _all: 2 } },
            { status: OFFICIAL_QUEUE_STATUS.PARTIAL_HOLD, _count: { _all: 1 } },
            { status: OFFICIAL_QUEUE_STATUS.COMPLETED, _count: { _all: 7 } },
            { status: OFFICIAL_QUEUE_STATUS.CANCELLED, _count: { _all: 5 } },
            { status: OFFICIAL_QUEUE_STATUS.REJECTED, _count: { _all: 3 } },
          ];
        },
        count: async () => {
          countCalls += 1;
          return 0;
        },
        update: async (args: { where: { id: string }; data: { description: string } }) => {
          persistedUpdates.push({ id: args.where.id, description: args.data.description });
          resolvePersisted();
          return waitingRow;
        },
      },
      officialQueueVote: {
        findMany: async () => [],
      },
    };

    const deps: FreeQueueServiceDeps = {
      db: dbFake as unknown as PrismaClient,
      now: () => fixedNow,
      localizeDescription: async () => {
        localizeCalls += 1;
        await new Promise((resolve) => setTimeout(resolve, 150));
        return {
          zh: '极速 Python 包管理器',
          en: 'An extremely fast Python package manager',
        };
      },
    };

    const startedAt = performance.now();
    const [boardA, boardB] = await Promise.all([
      listFreeQueueBoard(null, deps),
      listFreeQueueBoard(null, deps),
    ]);
    const elapsedMs = performance.now() - startedAt;

    expect(elapsedMs).toBeLessThan(50);
    expect(groupByCalls).toBe(2);
    expect(countCalls).toBe(0);

    for (const board of [boardA, boardB]) {
      expect(board.waitingCount).toBe(4);
      expect(board.processingCount).toBe(4);
      expect(board.completedCount).toBe(7);
      expect(board.waiting).toHaveLength(1);
      expect(board.waiting[0]?.description).toBe('An extremely fast Python package manager');
      expect(board.waiting[0]?.descriptionZh).toBeNull();
      expect(board.waiting[0]?.isOfficial).toBe(false);
      expect(board.completed).toHaveLength(1);
      expect(board.completed[0]?.isOfficial).toBe(true);
      expect(board.completed[0]?.requester).toEqual({
        id: OFFICIAL_QUEUE_CURATOR_ID,
        name: null,
        image: null,
      });
      expect(board.completed[0]?.descriptionZh).toBe('Rune：原生 UI 框架');
      expect(board.completed[0]?.descriptionEn).toBe('Rune: Native UI framework');
    }

    // Concurrent reads must share the in-flight guard and avoid duplicate LLM calls.
    expect(localizeCalls).toBe(1);
    expect(persistedUpdates).toHaveLength(0);

    await persistedDone;

    expect(localizeCalls).toBe(1);
    expect(persistedUpdates).toHaveLength(1);
    expect(persistedUpdates[0]?.id).toBe('req_bg_localize_1');
    expect(parseQueueDescription(persistedUpdates[0]?.description)).toEqual({
      raw: 'An extremely fast Python package manager',
      zh: '极速 Python 包管理器',
      en: 'An extremely fast Python package manager',
    });
    // Source row objects stay immutable so shared snapshots are never mutated in-place.
    expect(waitingRow.description).toBe('An extremely fast Python package manager');
  });
});
