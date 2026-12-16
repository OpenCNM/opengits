import { runLlmGatewayGenerate } from '@/lib/llm-gateway/service';
import {
  assembleEnrichedMermaid,
  type MacroTopology,
  type DiagramLlmOutput,
  type DiagramLlmNode,
} from '@/lib/mermaid/macro-topology-assembler';
import {
  ATLAS_CONFIDENCE,
  isAtlasNodeFresh,
  loadRepoAtlasNodes,
  normalizeAtlasDirPath,
  upsertScoutAtlasNodes,
  type RepoAtlasNodeRecord,
  type ScoutAtlasNodeInput,
} from '@/lib/atlas/repo-atlas';

export { assembleEnrichedMermaid };
export type { MacroTopology };

export interface MacroTopologyEnrichOptions {
  owner?: string;
  verifiedSha?: string;
  preferredProvider?: string;
  preferredModel?: string;
}

export interface MacroTopologyEnrichDeps {
  loadAtlas?: (owner: string, repo: string) => Promise<RepoAtlasNodeRecord[]>;
  generate?: (
    payload: Parameters<typeof runLlmGatewayGenerate>[0],
  ) => Promise<Awaited<ReturnType<typeof runLlmGatewayGenerate>>>;
  upsertAtlas?: (owner: string, repo: string, inputs: ScoutAtlasNodeInput[]) => Promise<void>;
}

function attachSubtitles(
  topo: MacroTopology,
  subtitleByNodeId: Map<string, string>,
): MacroTopology['nodes'] {
  return topo.nodes.map((node) => {
    const sub = subtitleByNodeId.get(node.id);
    if (!sub) return node;
    return { ...node, subtitle: sub };
  });
}

export async function enrichMacroTopologyWithLlm(
  topo: MacroTopology,
  repoName: string,
  userId?: string | null,
  targetLanguage: string = 'zh-CN',
  options?: MacroTopologyEnrichOptions,
  deps?: MacroTopologyEnrichDeps,
): Promise<MacroTopology> {
  if (!topo || !Array.isArray(topo.nodes) || topo.nodes.length === 0) {
    return topo;
  }

  const loadAtlasFn = deps?.loadAtlas ?? loadRepoAtlasNodes;
  const generateFn = deps?.generate ?? runLlmGatewayGenerate;
  const upsertAtlasFn = deps?.upsertAtlas ?? upsertScoutAtlasNodes;

  const owner = options?.owner?.trim() ?? '';
  const verifiedSha = options?.verifiedSha?.trim() ?? '';

  // 1. Fast read path: load persisted directory cards in 1 indexed query (<2ms).
  const cachedByPath = new Map<string, RepoAtlasNodeRecord>();
  if (owner) {
    try {
      const existing = await loadAtlasFn(owner, repoName);
      for (const row of existing) {
        cachedByPath.set(normalizeAtlasDirPath(row.dirPath), row);
      }
    } catch (err) {
      console.warn('[MacroTopologyEnricher] atlas read degraded, continuing without cache:', err);
    }
  }

  const reusableNodes: DiagramLlmNode[] = [];
  const subtitleByNodeId = new Map<string, string>();
  let needsLlmEnrichment = false;

  for (const node of topo.nodes) {
    const normPath = normalizeAtlasDirPath(node.path || node.name);
    const card = cachedByPath.get(normPath);
    if (isAtlasNodeFresh(card, node.structHash)) {
      const sub = card!.responsibility.trim();
      if (sub) {
        subtitleByNodeId.set(node.id, sub);
        reusableNodes.push({
          id: node.id,
          title: node.name,
          subtitle: sub,
          layer: node.role || 'core',
        });
      }
    } else {
      needsLlmEnrichment = true;
      if (card && card.responsibility.trim()) {
        subtitleByNodeId.set(node.id, card.responsibility);
        reusableNodes.push({
          id: node.id,
          title: node.name,
          subtitle: card.responsibility,
          layer: node.role || 'core',
        });
      }
    }
  }

  // Zero-LLM fast path when every topology directory card is already fresh by canonical dirStructHash.
  if (!needsLlmEnrichment) {
    return {
      ...topo,
      nodes: attachSubtitles(topo, subtitleByNodeId),
      mermaid: reusableNodes.length > 0 ? assembleEnrichedMermaid(topo, { nodes: reusableNodes }) : topo.rawMermaid,
    };
  }

  try {
    const res = await generateFn({
      purpose: 'diagram_architecture_macro_v1',
      userId: userId ?? null,
      preferredProvider: options?.preferredProvider,
      preferredModel: options?.preferredModel,
      variables: {
        repoName,
        scope: topo.scope,
        scale: topo.scale,
        strategy: topo.strategy,
        targetLanguage,
        nodes: topo.nodes,
        edges: topo.edges,
        rawMermaid: topo.rawMermaid,
      },
    });

    if (res.ok && res.object) {
      const llmOutput = res.object as DiagramLlmOutput;
      const mergedLlmNodes: DiagramLlmNode[] = [];
      const llmById = new Map((llmOutput.nodes ?? []).map((n) => [n.id, n]));
      const scoutWrites: ScoutAtlasNodeInput[] = [];

      for (const node of topo.nodes) {
        const normPath = normalizeAtlasDirPath(node.path || node.name);
        const card = cachedByPath.get(normPath);
        const llmNode = llmById.get(node.id);
        const structHash = (node.structHash ?? '').trim();

        // Only persist genuine directory nodes that carry a canonical structHash (blocks synthetic/file ghost cards).
        const canPersistDir = Boolean(owner && structHash);
        const fresh = isAtlasNodeFresh(card, structHash);

        // Decouple display stability from hash convergence: L2/L3 cards always keep their verified/curated
        // responsibility in the rendered topology (zero L3 override or L2->L1->L2 flicker), while still
        // advancing dirStructHash asynchronously when drifted so the next request hits 0-LLM shortcut.
        if (card && card.confidence >= ATLAS_CONFIDENCE.VERIFIED && card.responsibility.trim()) {
          subtitleByNodeId.set(node.id, card.responsibility);
          mergedLlmNodes.push({
            id: node.id,
            title: llmNode?.title || node.name,
            subtitle: card.responsibility,
            layer: llmNode?.layer || node.role || 'core',
          });
          if (canPersistDir && !fresh && llmNode?.subtitle?.trim()) {
            scoutWrites.push({
              dirPath: normPath,
              responsibility: llmNode.subtitle.trim(),
              dirStructHash: structHash,
              verifiedSha,
            });
          }
          continue;
        }

        if (llmNode?.subtitle?.trim()) {
          const resp = llmNode.subtitle.trim();
          subtitleByNodeId.set(node.id, resp);
          mergedLlmNodes.push(llmNode);
          if (canPersistDir && !fresh) {
            scoutWrites.push({
              dirPath: normPath,
              responsibility: resp,
              dirStructHash: structHash,
              verifiedSha,
            });
          }
        }
      }

      // Non-blocking fire-and-forget write-back so sidecar latency never stalls outline responses.
      if (owner && scoutWrites.length > 0) {
        void upsertAtlasFn(owner, repoName, scoutWrites).catch((persistErr) => {
          console.warn('[MacroTopologyEnricher] atlas L1 persist degraded:', persistErr);
        });
      }

      const nodesWithSubtitles = attachSubtitles(topo, subtitleByNodeId);
      const enrichedMermaid = assembleEnrichedMermaid(topo, {
        ...llmOutput,
        nodes: mergedLlmNodes.length > 0 ? mergedLlmNodes : llmOutput.nodes,
      });
      return {
        ...topo,
        nodes: nodesWithSubtitles,
        mermaid: enrichedMermaid,
        summary: llmOutput.summary || topo.summary,
      };
    }
    if (!res.ok && (res.code === 'MISSING_API_KEY' || res.code === 'KEY_DECRYPT_FAILED')) {
      console.warn(`[MacroTopologyEnricher] key-unavailable (${res.code}), keeping cached/raw skeleton`);
    }
  } catch (err) {
    console.warn('[MacroTopologyEnricher] LLM enrichment error, falling back to cached/physical skeleton:', err);
  }

  if (reusableNodes.length > 0) {
    return {
      ...topo,
      nodes: attachSubtitles(topo, subtitleByNodeId),
      mermaid: assembleEnrichedMermaid(topo, { nodes: reusableNodes }),
    };
  }

  return {
    ...topo,
    mermaid: topo.rawMermaid,
  };
}
