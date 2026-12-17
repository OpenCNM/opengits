import { describe, it, expect } from 'vitest';
import {
  enrichMacroTopologyWithLlm,
  projectAndScheduleAtlasSeed,
  projectMacroTopologyFromAtlas,
  type MacroTopology,
} from '@/engine/macro-topology-enricher';
import { parseMacroTopologyInput } from '@/lib/schemas/import-job';
import {
  ATLAS_CONFIDENCE,
  countAtlasObservedFiles,
  mergeAtlasSubGroupsForSync,
  type RepoAtlasNodeRecord,
  type ScoutAtlasNodeInput,
} from '@/lib/atlas/repo-atlas';

function makeBaseTopology(nodes: MacroTopology['nodes']): MacroTopology {
  return {
    scope: '',
    scale: 1,
    strategy: 'directory',
    nodes,
    edges: [],
    rawMermaid: '```mermaid\nflowchart TD\n  sub_src["src"]\n```',
    mermaid: '```mermaid\nflowchart TD\n  sub_src["src"]\n```',
  };
}

function makeCard(overrides: Partial<RepoAtlasNodeRecord>): RepoAtlasNodeRecord {
  return {
    id: 'atlas_1',
    owner: 'redis',
    repo: 'redis',
    dirPath: 'src',
    parentPath: '',
    responsibility: '核心引擎与内存数据结构',
    capabilities: [],
    entryFiles: [],
    subGroups: [],
    dirStructHash: 'h1',
    verifiedSha: 'sha1',
    confidence: ATLAS_CONFIDENCE.SCOUT,
    prevConfidence: 0,
    sourceEditions: [],
    updatedAt: new Date().toISOString(),
    ...overrides,
  };
}

describe('enrichMacroTopologyWithLlm atlas invariants', () => {
  it('short-circuits with 0 LLM calls and 0 upserts when all L1 cards match canonical dirStructHash', async () => {
    let llmCalls = 0;
    let upsertCalls = 0;
    const topo = makeBaseTopology([
      { id: 'sub_src', path: 'src', name: 'src', fileCount: 10, loc: 500, hotness: 5, structHash: 'h1' },
    ]);

    const res = await enrichMacroTopologyWithLlm(
      topo,
      'redis',
      'u1',
      'zh-CN',
      { owner: 'redis', verifiedSha: 'sha1' },
      {
        loadAtlas: async () => [makeCard({ dirPath: 'src', dirStructHash: 'h1', confidence: ATLAS_CONFIDENCE.SCOUT })],
        generate: async () => {
          llmCalls++;
          return { ok: true, object: { nodes: [] } };
        },
        upsertAtlas: async () => {
          upsertCalls++;
        },
      },
    );

    expect(llmCalls).toBe(0);
    expect(upsertCalls).toBe(0);
    expect(res.nodes[0].subtitle).toBe('核心引擎与内存数据结构');
  });

  it('short-circuits with 0 LLM calls when L2 card matches canonical dirStructHash (no infinite stale loop)', async () => {
    let llmCalls = 0;
    let upsertCalls = 0;
    const topo = makeBaseTopology([
      { id: 'sub_src', path: 'src', name: 'src', fileCount: 10, loc: 500, hotness: 5, structHash: 'h2' },
    ]);

    const res = await enrichMacroTopologyWithLlm(
      topo,
      'redis',
      'u1',
      'zh-CN',
      { owner: 'redis', verifiedSha: 'sha2' },
      {
        loadAtlas: async () => [makeCard({ dirPath: 'src', dirStructHash: 'h2', confidence: ATLAS_CONFIDENCE.VERIFIED })],
        generate: async () => {
          llmCalls++;
          return { ok: true, object: { nodes: [] } };
        },
        upsertAtlas: async () => {
          upsertCalls++;
        },
      },
    );

    expect(llmCalls).toBe(0);
    expect(upsertCalls).toBe(0);
    expect(res.nodes[0].subtitle).toBe('核心引擎与内存数据结构');
  });

  it('invokes LLM once on drifted L2 hash and writes fresh L1 subtitle with new hash (never old L2 text)', async () => {
    let llmCalls = 0;
    const written: ScoutAtlasNodeInput[] = [];
    const topo = makeBaseTopology([
      { id: 'sub_src', path: 'src', name: 'src', fileCount: 11, loc: 550, hotness: 5, structHash: 'h2' },
    ]);

    await enrichMacroTopologyWithLlm(
      topo,
      'redis',
      'u1',
      'zh-CN',
      { owner: 'redis', verifiedSha: 'sha2' },
      {
        loadAtlas: async () => [
          makeCard({
            dirPath: 'src',
            dirStructHash: 'h1',
            responsibility: '旧的 L2 职责',
            confidence: ATLAS_CONFIDENCE.VERIFIED,
          }),
        ],
        generate: async () => {
          llmCalls++;
          return {
            ok: true,
            object: {
              nodes: [{ id: 'sub_src', title: '核心引擎', subtitle: '全新 L1 勘探职责', layer: 'core' }],
              edges: [],
            },
          };
        },
        upsertAtlas: async (_o, _r, inputs) => {
          written.push(...inputs);
        },
      },
    );

    await Promise.resolve();
    expect(llmCalls).toBe(1);
    expect(written).toHaveLength(1);
    expect(written[0]).toMatchObject({
      dirPath: 'src',
      responsibility: '全新 L1 勘探职责',
      dirStructHash: 'h2',
    });
  });

  it('never writes ghost cards for synthetic nodes without structHash', async () => {
    const written: ScoutAtlasNodeInput[] = [];
    const topo = makeBaseTopology([
      { id: 'layer_core', path: 'common', name: 'common', fileCount: 3, loc: 120, hotness: 1 },
    ]);

    await enrichMacroTopologyWithLlm(
      topo,
      'redis',
      'u1',
      'zh-CN',
      { owner: 'redis', verifiedSha: 'sha1' },
      {
        loadAtlas: async () => [],
        generate: async () => ({
          ok: true,
          object: {
            nodes: [{ id: 'layer_core', title: '通用层', subtitle: '合成桶不应落库', layer: 'core' }],
            edges: [],
          },
        }),
        upsertAtlas: async (_o, _r, inputs) => {
          written.push(...inputs);
        },
      },
    );

    await Promise.resolve();
    expect(written).toHaveLength(0);
  });

  it('normalizes root directory path "." to empty string on persistence', async () => {
    const written: ScoutAtlasNodeInput[] = [];
    const topo = makeBaseTopology([
      { id: 'root', path: '.', name: 'root', fileCount: 2, loc: 80, hotness: 1, structHash: 'h_root' },
    ]);

    await enrichMacroTopologyWithLlm(
      topo,
      'redis',
      'u1',
      'zh-CN',
      { owner: 'redis', verifiedSha: 'sha1' },
      {
        loadAtlas: async () => [],
        generate: async () => ({
          ok: true,
          object: {
            nodes: [{ id: 'root', title: '根入口', subtitle: '仓库根入口与配置', layer: 'interface' }],
            edges: [],
          },
        }),
        upsertAtlas: async (_o, _r, inputs) => {
          written.push(...inputs);
        },
      },
    );

    await Promise.resolve();
    expect(written).toHaveLength(1);
    expect(written[0].dirPath).toBe('');
  });

  it('short-circuits with 0 LLM calls for empty-responsibility L3_CURATED card with matching hash', async () => {
    let llmCalls = 0;
    let upsertCalls = 0;
    const topo = makeBaseTopology([
      { id: 'sub_src', path: 'src', name: 'src', fileCount: 10, loc: 500, hotness: 5, structHash: 'h1' },
    ]);

    await enrichMacroTopologyWithLlm(
      topo,
      'redis',
      'u1',
      'zh-CN',
      { owner: 'redis', verifiedSha: 'sha1' },
      {
        loadAtlas: async () => [
          makeCard({
            dirPath: 'src',
            dirStructHash: 'h1',
            responsibility: '',
            confidence: ATLAS_CONFIDENCE.CURATED,
          }),
        ],
        generate: async () => {
          llmCalls++;
          return { ok: true, object: { nodes: [] } };
        },
        upsertAtlas: async () => {
          upsertCalls++;
        },
      },
    );

    expect(llmCalls).toBe(0);
    expect(upsertCalls).toBe(0);
  });

  it('preserves L3_CURATED responsibility in rendered topology on hash drift while advancing hash asynchronously', async () => {
    const written: ScoutAtlasNodeInput[] = [];
    const topo = makeBaseTopology([
      { id: 'sub_src', path: 'src', name: 'src', fileCount: 11, loc: 550, hotness: 5, structHash: 'h2' },
    ]);

    const res = await enrichMacroTopologyWithLlm(
      topo,
      'redis',
      'u1',
      'zh-CN',
      { owner: 'redis', verifiedSha: 'sha2' },
      {
        loadAtlas: async () => [
          makeCard({
            dirPath: 'src',
            dirStructHash: 'h1',
            responsibility: '人工锁定核心目录职责',
            confidence: ATLAS_CONFIDENCE.CURATED,
          }),
        ],
        generate: async () => ({
          ok: true,
          object: {
            nodes: [{ id: 'sub_src', title: '核心源码', subtitle: 'LLM 临时描述不应顶替 L3', layer: 'core' }],
            edges: [],
          },
        }),
        upsertAtlas: async (_o, _r, inputs) => {
          written.push(...inputs);
        },
      },
    );

    await Promise.resolve();
    expect(res.nodes[0].subtitle).toBe('人工锁定核心目录职责');
    expect(res.mermaid).toContain('人工锁定核心目录职责');
    expect(res.mermaid).not.toContain('LLM 临时描述不应顶替 L3');
    expect(written).toHaveLength(1);
    expect(written[0].dirStructHash).toBe('h2');
  });

  it('writes only missing nodes when a fresh L2 node coexists with an uncached node', async () => {
    const written: ScoutAtlasNodeInput[] = [];
    const topo = makeBaseTopology([
      { id: 'sub_src', path: 'src', name: 'src', fileCount: 10, loc: 500, hotness: 5, structHash: 'h_src' },
      { id: 'sub_mod', path: 'modules', name: 'modules', fileCount: 5, loc: 200, hotness: 2, structHash: 'h_mod' },
    ]);

    const res = await enrichMacroTopologyWithLlm(
      topo,
      'redis',
      'u1',
      'zh-CN',
      { owner: 'redis', verifiedSha: 'sha1' },
      {
        loadAtlas: async () => [
          makeCard({
            dirPath: 'src',
            dirStructHash: 'h_src',
            responsibility: '已验证核心引擎',
            confidence: ATLAS_CONFIDENCE.VERIFIED,
          }),
        ],
        generate: async () => ({
          ok: true,
          object: {
            nodes: [
              { id: 'sub_src', title: 'src', subtitle: '不应回写', layer: 'core' },
              { id: 'sub_mod', title: 'modules', subtitle: '扩展模块目录', layer: 'core' },
            ],
            edges: [],
          },
        }),
        upsertAtlas: async (_o, _r, inputs) => {
          written.push(...inputs);
        },
      },
    );

    await Promise.resolve();
    expect(res.nodes[0].subtitle).toBe('已验证核心引擎');
    expect(res.nodes[1].subtitle).toBe('扩展模块目录');
    expect(written).toHaveLength(1);
    expect(written[0]).toMatchObject({ dirPath: 'modules', dirStructHash: 'h_mod' });
  });

  it('projectAndScheduleAtlasSeed returns immediately without blocking on LLM and deduplicates concurrent seeds via singleflight', async () => {
    let llmCalls = 0;
    let releaseLlm!: () => void;
    const llmGate = new Promise<void>((resolve) => {
      releaseLlm = resolve;
    });
    const written: ScoutAtlasNodeInput[] = [];
    const topo = makeBaseTopology([
      { id: 'sub_src', path: 'src', name: 'src', fileCount: 10, loc: 500, hotness: 5, structHash: 'h_async' },
    ]);

    const deps = {
      loadAtlas: async () => [],
      generate: async () => {
        llmCalls++;
        await llmGate;
        return {
          ok: true as const,
          object: {
            nodes: [{ id: 'sub_src', title: '核心引擎', subtitle: '异步 L1 职责', layer: 'core' }],
            edges: [],
          },
        };
      },
      upsertAtlas: async (_o: string, _r: string, inputs: ScoutAtlasNodeInput[]) => {
        written.push(...inputs);
      },
    };

    const first = await projectAndScheduleAtlasSeed(
      topo,
      'redis',
      'u1',
      'zh-CN',
      { owner: 'redis', verifiedSha: 'sha_async_1' },
      deps,
    );
    const second = await projectAndScheduleAtlasSeed(
      topo,
      'redis',
      'u1',
      'zh-CN',
      { owner: 'redis', verifiedSha: 'sha_async_1' },
      deps,
    );

    // Hot path returned immediately with raw skeleton while LLM is still blocked behind llmGate.
    expect(first.topology.mermaid).toBe(topo.rawMermaid);
    expect(first.seedPromise).not.toBeNull();
    expect(second.seedPromise).toBe(first.seedPromise);
    expect(llmCalls).toBe(1);

    releaseLlm();
    await first.seedPromise;
    expect(written).toHaveLength(1);
    expect(written[0]).toMatchObject({
      dirPath: 'src',
      responsibility: '异步 L1 职责',
      dirStructHash: 'h_async',
    });
  });

  it('projectAndScheduleAtlasSeed schedules zero background LLM calls for synthetic nodes without structHash', async () => {
    let llmCalls = 0;
    const topo = makeBaseTopology([
      { id: 'layer_core', path: 'common', name: 'common', fileCount: 3, loc: 120, hotness: 1 },
    ]);

    const res = await projectAndScheduleAtlasSeed(
      topo,
      'redis',
      'u1',
      'zh-CN',
      { owner: 'redis', verifiedSha: 'sha_synth' },
      {
        loadAtlas: async () => [],
        generate: async () => {
          llmCalls++;
          return { ok: true, object: { nodes: [] } };
        },
      },
    );

    expect(res.seedPromise).toBeNull();
    expect(llmCalls).toBe(0);
  });

  it('parseMacroTopologyInput preserves subtitle, strips transient structHash, and projectMacroTopologyFromAtlas overlays persisted cards', async () => {
    const parsed = parseMacroTopologyInput({
      scope: '',
      scale: 1,
      strategy: 'directory',
      nodes: [
        {
          id: 'sub_src',
          path: 'src',
          name: 'src',
          subtitle: '初始职责',
          structHash: 'transient_hash_only',
          fileCount: 10,
          loc: 500,
          hotness: 5,
        },
      ],
      edges: [],
      rawMermaid: '```mermaid\nflowchart TD\n  sub_src["src"]\n```',
      mermaid: '```mermaid\nflowchart TD\n  sub_src["src"]\n```',
    });

    expect(parsed.ok).toBe(true);
    if (!parsed.ok || !parsed.data) throw new Error('expected parsed macroTopology');
    expect(parsed.data.nodes[0].subtitle).toBe('初始职责');
    expect('structHash' in parsed.data.nodes[0]).toBe(false);

    const projected = await projectMacroTopologyFromAtlas(parsed.data, 'redis', 'redis', {
      loadAtlas: async () => [
        makeCard({
          dirPath: 'src',
          responsibility: '后台沉淀后的核心源码职责',
          confidence: ATLAS_CONFIDENCE.SCOUT,
        }),
      ],
    });

    expect(projected.nodes[0].subtitle).toBe('后台沉淀后的核心源码职责');
    expect(projected.mermaid).toContain('后台沉淀后的核心源码职责');
  });

  it('countAtlasObservedFiles deduplicates files and mergeAtlasSubGroupsForSync unions editions & upgrades on broader coverage', () => {
    const count = countAtlasObservedFiles({
      entryFiles: ['src/sds.c', 'src/server.c'],
      subGroups: [
        { key: 'sds', label: 'SDS', responsibility: '动态字符串', files: ['src/sds.c', 'src/sds.h'], confidence: 2, editions: ['ed_1'] },
        { key: 'dict', label: 'Dict', responsibility: '哈希表', files: ['src/dict.c', 'src/dict.h'], confidence: 2, editions: ['ed_1'] },
      ],
    });
    expect(count).toBe(5);

    const merged = mergeAtlasSubGroupsForSync(
      [{ key: 'dict', label: '旧字典', responsibility: '旧窄描述', files: ['src/dict.c', 'src/dict.h'], confidence: 2, editions: ['ed_1'] }],
      [{ key: 'dict', label: '哈希表与分片', responsibility: '维护双表迁移与 kvstore 分片', files: ['src/dict.c', 'src/dict.h', 'src/kvstore.c'], confidence: 2, editions: ['ed_2'] }],
    );
    expect(merged).toHaveLength(1);
    expect(merged[0].responsibility).toBe('维护双表迁移与 kvstore 分片');
    expect(merged[0].editions).toEqual(['ed_1', 'ed_2']);

    // Shared C companion headers must never cause unrelated impl modules (object.c vs aof.c) to collide.
    const distinct = mergeAtlasSubGroupsForSync(
      [{ key: 'object', label: 'redisObject', responsibility: '对象编码', files: ['src/object.c', 'src/cluster_asm.h', 'src/functions.h', 'src/zset_btree.h'], confidence: 2, editions: ['ed_1'] }],
      [{ key: 'aof', label: 'AOF', responsibility: '命令追加落盘', files: ['src/aof.c', 'src/cluster_asm.h', 'src/functions.h', 'src/zset_btree.h'], confidence: 2, editions: ['ed_2'] }],
    );
    expect(distinct).toHaveLength(2);
  });
});
