import { describe, it, expect } from 'vitest';
import {
  enrichMacroTopologyWithLlm,
  type MacroTopology,
} from '@/engine/macro-topology-enricher';
import {
  ATLAS_CONFIDENCE,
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
});
