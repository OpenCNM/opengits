import fs from 'node:fs';
import path from 'node:path';
import { test, expect, describe } from 'vitest';
import {
  deriveCooccurrenceEdges,
  deriveCurriculumOrderEdges,
  computeNeighborMap,
  computeLearningPathChain,
  computeConceptDepths,
  filterPrerequisiteCandidates,
  computeRepoEdgeCap,
  prioritizeEdgesForBudget,
  type DerivedEdge,
} from '@/lib/mcp/concept-graph-pure';
import {
  matchChunkAnchor,
  normalizeHeadingKey,
  resolveConceptChunkAnchor,
} from '@/lib/mcp/concept-extractor';
import { buildCleanSectionAddress, parseSectionAddress } from '@/lib/mcp/section-address';
import { flattenNavTreeEntries } from '@/lib/outline-reader';

describe('concept-graph', () => {
  test('filterPrerequisiteCandidates：矛盾边/传递成环边丢弃，related/part_of 不参与校验', () => {
    const established = [
      { sourceId: 'b', targetId: 'c', type: 'successor', weight: 0.3 },
      { sourceId: 'c', targetId: 'a', type: 'successor', weight: 0.3 },
    ];
    const { kept, dropped } = filterPrerequisiteCandidates(
      [
        { sourceId: 'c', targetId: 'b', type: 'prerequisite', weight: 0.5, source: 'llm_extracted' },
        { sourceId: 'a', targetId: 'b', type: 'prerequisite', weight: 0.5, source: 'llm_extracted' },
        { sourceId: 'b', targetId: 'd', type: 'prerequisite', weight: 0.5, source: 'llm_extracted' },
      ],
      established
    );
    expect(dropped).toBe(2);
    expect(kept.map((k) => `${k.sourceId}->${k.targetId}`)).toEqual(['b->d']);

    const nonPrereq = filterPrerequisiteCandidates(
      [
        { sourceId: 'c', targetId: 'b', type: 'related', weight: 0.5, source: 'llm_extracted' },
        { sourceId: 'b', targetId: 'c', type: 'part_of', weight: 0.5, source: 'llm_extracted' },
      ],
      [{ sourceId: 'b', targetId: 'c', type: 'successor', weight: 0.3 }]
    );
    expect(nonPrereq.dropped).toBe(0);
    expect(nonPrereq.kept).toHaveLength(2);
  });

  test('deriveCooccurrenceEdges & deriveCurriculumOrderEdges：同 Chunk 共现与教学线性化前驱边', () => {
    const cooc = deriveCooccurrenceEdges([
      { id: 'a', documentId: 'doc1', chunkId: 'chunk1' },
      { id: 'b', documentId: 'doc1', chunkId: 'chunk1' },
      { id: 'c', documentId: 'doc1', chunkId: 'chunk2' },
      { id: 'd', documentId: 'doc2', chunkId: null },
      { id: 'e', documentId: null, chunkId: null },
    ]);
    expect(cooc).toHaveLength(1);
    expect(cooc[0]).toMatchObject({ sourceId: 'a', targetId: 'b', weight: 1.0, type: 'related', meta: { chunkId: 'chunk1' } });

    const curr = deriveCurriculumOrderEdges([['a', 'b'], ['c'], ['d', 'e']]);
    expect(curr).toHaveLength(3);
    expect(curr.every((e) => e.type === 'successor' && e.source === 'curriculum_order')).toBe(true);
    expect(new Set(curr.map((e) => e.targetId))).toEqual(new Set(['c', 'd', 'e']));

    const incr = deriveCurriculumOrderEdges([['prev1'], ['this1', 'this2']]);
    expect(incr).toHaveLength(2);
    expect(incr.every((e) => e.sourceId === 'prev1')).toBe(true);
  });

  test('computeNeighborMap / computeLearningPathChain / computeConceptDepths 图遍历与深度传播', () => {
    const edges = [
      { sourceId: 'a', targetId: 'b', type: 'successor', weight: 0.3 },
      { sourceId: 'b', targetId: 'c', type: 'successor', weight: 0.3 },
      { sourceId: 'a', targetId: 'c', type: 'related', weight: 0.5 },
    ];
    const map = computeNeighborMap(edges);
    expect(map.get('a')!.outgoing).toHaveLength(2);
    expect(map.get('a')!.incoming).toHaveLength(0);
    expect(map.get('c')!.incoming).toHaveLength(2);

    const chain = computeLearningPathChain('c', edges, 4);
    expect(chain).toHaveLength(2);
    expect(chain.some((s) => s.conceptId === 'a' && s.depth === 2)).toBe(true);
    expect(chain.some((s) => s.conceptId === 'b' && s.depth === 1)).toBe(true);

    const depths = computeConceptDepths(
      ['a', 'b', 'c', 'x', 'y'],
      [
        { sourceId: 'a', targetId: 'b', type: 'successor', weight: 0.3 },
        { sourceId: 'b', targetId: 'c', type: 'successor', weight: 0.3 },
        { sourceId: 'x', targetId: 'y', type: 'related', weight: 0.5 },
      ],
      4
    );
    expect([depths.get('c'), depths.get('b'), depths.get('a'), depths.get('x')]).toEqual([0, 1, 2, 0]);
  });

  test('Schema 唯一键/级联与 navTree 展平边序一致性', () => {
    const schemaContent = fs.readFileSync(path.join(process.cwd(), 'prisma/schema.prisma'), 'utf-8');
    const edgeBlock = schemaContent.match(/model TutorialConceptEdge\s*\{[\s\S]*?\n\}/)![0];
    expect(edgeBlock).toMatch(/@@unique\(\[sourceId,\s*targetId,\s*type\]\)/);
    expect(edgeBlock).toMatch(/onDelete:\s*Cascade/);

    const goStoreContent = fs.readFileSync(path.join(process.cwd(), 'services/worker-sidecar/internal/userinteraction/store_concept_graph.go'), 'utf-8');
    expect(goStoreContent).toContain('ON CONFLICT ("sourceId", "targetId", "type") DO NOTHING');

    const files = flattenNavTreeEntries([
      {
        name: 'part1',
        title: '第 1 部分',
        type: 'directory',
        path: 'part1',
        children: [
          { name: 'intro.md', title: '介绍', type: 'file', path: 'part1/intro.md' },
          { name: 'setup.md', title: '安装', type: 'file', path: 'part1/setup.md' },
        ],
      },
      { name: 'part2', title: '第 2 部分', type: 'directory', path: 'part2', children: [{ name: 'core.md', title: '核心', type: 'file', path: 'part2/core.md' }] },
    ] as never).map((e) => e.path);
    expect(files).toEqual(['part1/intro.md', 'part1/setup.md', 'part2/core.md']);
  });
});

describe('edge-budget', () => {
  const edge = (sourceId: string, targetId: string, weight = 0.5): DerivedEdge => {
    const [s, t] = [sourceId, targetId].sort();
    return { sourceId: s, targetId: t, type: 'related', weight, source: 'cooccurrence' };
  };
  const curriculum = (sourceId: string, targetId: string): DerivedEdge => ({
    sourceId,
    targetId,
    type: 'successor',
    weight: 0.3,
    source: 'curriculum_order',
  });

  test('prioritizeEdgesForBudget & computeRepoEdgeCap 预算截断、长尾优先与区间夹紧', () => {
    const res1 = prioritizeEdgesForBudget(
      [curriculum('a', 'b'), curriculum('b', 'c'), curriculum('c', 'd')],
      Array.from({ length: 20 }, (_, i) => edge(`n${i}`, `n${i + 1}`)),
      5
    );
    expect(res1.filter((e) => e.source === 'curriculum_order')).toHaveLength(3);
    expect(res1).toHaveLength(5);

    const hubEdges = Array.from({ length: 8 }, (_, i) => edge('hub', `leaf${i}`));
    const resTail = prioritizeEdgesForBudget([], [...hubEdges, edge('tail-a', 'tail-b')], 1);
    expect(resTail.map((e) => `${e.sourceId}:${e.targetId}`)).toEqual(['tail-a:tail-b']);

    expect(prioritizeEdgesForBudget([curriculum('a', 'b')], [], 0)).toEqual([]);
    expect(computeRepoEdgeCap(0, 0)).toBe(500);
    expect(computeRepoEdgeCap(100, 50)).toBe(1600);
    expect(computeRepoEdgeCap(100000, 5000)).toBe(4000);
    expect(computeRepoEdgeCap(100, 30)).toBeLessThan(computeRepoEdgeCap(200, 30));
  });
});

describe('concept-extractor', () => {
  test('normalizeHeadingKey / matchChunkAnchor / resolveConceptChunkAnchor 鲁棒性', () => {
    for (const [raw, expected] of [
      ['## **加粗重要章节**', '加粗重要章节'],
      ['01_architecture', 'architecture'],
      ['1.2.3 核心组件', '核心组件'],
      ['(1) 核心组件', '核心组件'],
      ['## .NET Core 运行机制', '.net core 运行机制'],
    ]) {
      expect(normalizeHeadingKey(raw), raw).toBe(expected);
    }

    const chunks = [
      { id: 'chunk-1', heading: '核心架构机制', headingPath: '系统概览 > 核心架构机制' },
      { id: 'chunk-2', heading: 'Chapter 1 > 状态机设计', headingPath: 'Chapter 1 > 状态机设计' },
      { id: 'chunk-3', heading: 'Architecture Overview', headingPath: 'Architecture Overview' },
      { id: 'chunk-4', heading: 'Module A > 01_状态机设计', headingPath: 'Module A > 01_状态机设计' },
      { id: 'chunk-5', heading: 'AuthModule > 登录认证流程 (Part 1)', headingPath: 'AuthModule > 登录认证流程 (Part 1)' },
    ];
    expect(matchChunkAnchor(chunks, '## **核心架构机制**')?.id).toBe('chunk-1');
    expect(matchChunkAnchor(chunks, '状态机设计')?.id).toBe('chunk-2');
    expect(matchChunkAnchor(chunks, '01_architecture_overview')?.id).toBe('chunk-3');
    expect(matchChunkAnchor([chunks[3]], '状态机设计')?.id).toBe('chunk-4');
    expect(matchChunkAnchor([chunks[4]], '登录认证流程')?.id).toBe('chunk-5');
    expect(matchChunkAnchor(chunks, '不存在')).toBeNull();

    const emptyAnchor = resolveConceptChunkAnchor(
      { conceptName: 'Event Loop', slug: 'event-loop', category: 'workflow', principlesText: 'p', sopSteps: [], summary: 's', subTopics: [], tags: [], sourceHeading: 'Missing' },
      []
    );
    expect(emptyAnchor.chunkId).toBeNull();
    expect(parseSectionAddress(buildCleanSectionAddress('docs/tutorial', emptyAnchor.headingPath))).toEqual({
      docPath: 'docs/tutorial',
      headingPath: '',
    });
  });
});
