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

export interface AtlasSeedProjectionResult {
  topology: MacroTopology;
  seedPromise: Promise<void> | null;
}

// Singleflight registry keyed by (owner/repo@sha) so repeated outline retries never stack duplicate L1 LLM calls.
const inFlightAtlasSeeds = new Map<string, Promise<void>>();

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

async function loadAtlasCardMap(
  owner: string,
  repoName: string,
  loadAtlasFn: (owner: string, repo: string) => Promise<RepoAtlasNodeRecord[]>,
): Promise<Map<string, RepoAtlasNodeRecord>> {
  const cachedByPath = new Map<string, RepoAtlasNodeRecord>();
  if (!owner) return cachedByPath;
  try {
    const existing = await loadAtlasFn(owner, repoName);
    for (const row of existing) {
      cachedByPath.set(normalizeAtlasDirPath(row.dirPath), row);
    }
  } catch (err) {
    console.warn('[MacroTopologyEnricher] atlas read degraded, continuing without cache:', err);
  }
  return cachedByPath;
}

interface CachedProjection {
  topology: MacroTopology;
  reusableNodes: DiagramLlmNode[];
  subtitleByNodeId: Map<string, string>;
  hasStaleAny: boolean;
  hasPersistableStaleDir: boolean;
}

function applyCachedAtlasCards(
  topo: MacroTopology,
  cachedByPath: Map<string, RepoAtlasNodeRecord>,
  owner: string,
): CachedProjection {
  const reusableNodes: DiagramLlmNode[] = [];
  const subtitleByNodeId = new Map<string, string>();
  let hasStaleAny = false;
  let hasPersistableStaleDir = false;

  for (const node of topo.nodes) {
    const normPath = normalizeAtlasDirPath(node.path || node.name);
    const card = cachedByPath.get(normPath);
    const structHash = (node.structHash ?? '').trim();
    const fresh = isAtlasNodeFresh(card, structHash);

    if (!fresh) {
      hasStaleAny = true;
      if (owner && structHash) {
        hasPersistableStaleDir = true;
      }
    }

    const sub = card?.responsibility?.trim() ?? '';
    if (sub) {
      subtitleByNodeId.set(node.id, sub);
      reusableNodes.push({
        id: node.id,
        title: node.name,
        subtitle: sub,
        layer: node.role || 'core',
      });
    }
  }

  const topology: MacroTopology =
    reusableNodes.length > 0
      ? {
          ...topo,
          nodes: attachSubtitles(topo, subtitleByNodeId),
          mermaid: assembleEnrichedMermaid(topo, { nodes: reusableNodes }),
        }
      : {
          ...topo,
          mermaid: topo.mermaid || topo.rawMermaid,
        };

  return {
    topology,
    reusableNodes,
    subtitleByNodeId,
    hasStaleAny,
    hasPersistableStaleDir,
  };
}

async function runLlmAtlasEnrichment(
  topo: MacroTopology,
  repoName: string,
  userId: string | null | undefined,
  targetLanguage: string,
  options: MacroTopologyEnrichOptions | undefined,
  cachedByPath: Map<string, RepoAtlasNodeRecord>,
  cachedProjection: CachedProjection,
  generateFn: NonNullable<MacroTopologyEnrichDeps['generate']>,
  upsertAtlasFn: NonNullable<MacroTopologyEnrichDeps['upsertAtlas']>,
  awaitUpsert: boolean,
): Promise<MacroTopology> {
  const owner = options?.owner?.trim() ?? '';
  const verifiedSha = options?.verifiedSha?.trim() ?? '';
  const subtitleByNodeId = new Map(cachedProjection.subtitleByNodeId);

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
        // advancing dirStructHash when drifted so the next request hits 0-LLM shortcut.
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

      if (owner && scoutWrites.length > 0) {
        const persistPromise = upsertAtlasFn(owner, repoName, scoutWrites).catch((persistErr) => {
          console.warn('[MacroTopologyEnricher] atlas L1 persist degraded:', persistErr);
        });
        if (awaitUpsert) {
          await persistPromise;
        }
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
    if (!res.ok) {
      console.warn(
        `[MacroTopologyEnricher] LLM enrichment degraded (${res.code}): ${res.message ?? 'no detail'}`,
      );
    }
  } catch (err) {
    console.warn('[MacroTopologyEnricher] LLM enrichment error, falling back to cached/physical skeleton:', err);
  }

  return cachedProjection.topology;
}

/**
 * Pure read-side projection (<2ms, 0 LLM calls): overlays persisted RepoAtlasNode directory
 * responsibilities onto a topology snapshot before ingest persistence.
 */
export async function projectMacroTopologyFromAtlas(
  topo: MacroTopology,
  owner: string,
  repoName: string,
  deps?: Pick<MacroTopologyEnrichDeps, 'loadAtlas'>,
): Promise<MacroTopology> {
  if (!topo || !Array.isArray(topo.nodes) || topo.nodes.length === 0) {
    return topo;
  }
  const cleanOwner = owner.trim();
  if (!cleanOwner) return topo;

  const loadAtlasFn = deps?.loadAtlas ?? loadRepoAtlasNodes;
  const cachedByPath = await loadAtlasCardMap(cleanOwner, repoName, loadAtlasFn);
  if (cachedByPath.size === 0) return topo;

  const projection = applyCachedAtlasCards(topo, cachedByPath, cleanOwner);
  return projection.reusableNodes.length > 0 ? projection.topology : topo;
}

/**
 * Interactive outline hot-path entry point:
 * 1. Synchronously projects any persisted RepoAtlasNode cards (<2ms, 0ms LLM wait).
 * 2. When persistable directories are missing or drifted, schedules a singleflight background
 *    L1 seeding task in the batch lane so outline responses never block on diagram coloring.
 */
export async function projectAndScheduleAtlasSeed(
  topo: MacroTopology,
  repoName: string,
  userId?: string | null,
  targetLanguage: string = 'zh-CN',
  options?: MacroTopologyEnrichOptions,
  deps?: MacroTopologyEnrichDeps,
): Promise<AtlasSeedProjectionResult> {
  if (!topo || !Array.isArray(topo.nodes) || topo.nodes.length === 0) {
    return { topology: topo, seedPromise: null };
  }

  const loadAtlasFn = deps?.loadAtlas ?? loadRepoAtlasNodes;
  const generateFn = deps?.generate ?? runLlmGatewayGenerate;
  const upsertAtlasFn = deps?.upsertAtlas ?? upsertScoutAtlasNodes;

  const owner = options?.owner?.trim() ?? '';
  const verifiedSha = options?.verifiedSha?.trim() ?? '';
  const cachedByPath = await loadAtlasCardMap(owner, repoName, loadAtlasFn);
  const projection = applyCachedAtlasCards(topo, cachedByPath, owner);

  if (!projection.hasPersistableStaleDir || !owner) {
    return { topology: projection.topology, seedPromise: null };
  }

  const seedKey = `${owner.toLowerCase()}/${repoName.toLowerCase()}@${verifiedSha || 'head'}`;
  const existing = inFlightAtlasSeeds.get(seedKey);
  if (existing) {
    return { topology: projection.topology, seedPromise: existing };
  }

  const seedPromise = runLlmAtlasEnrichment(
    topo,
    repoName,
    userId,
    targetLanguage,
    options,
    cachedByPath,
    projection,
    generateFn,
    upsertAtlasFn,
    true,
  )
    .then(() => undefined)
    .catch((err) => {
      console.warn('[MacroTopologyEnricher] background L1 seed failed:', err);
    })
    .finally(() => {
      inFlightAtlasSeeds.delete(seedKey);
    });

  inFlightAtlasSeeds.set(seedKey, seedPromise);
  return { topology: projection.topology, seedPromise };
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
  const cachedByPath = await loadAtlasCardMap(owner, repoName, loadAtlasFn);
  const projection = applyCachedAtlasCards(topo, cachedByPath, owner);

  // Zero-LLM fast path when every topology directory card is already fresh by canonical dirStructHash.
  if (!projection.hasStaleAny) {
    return projection.topology;
  }

  return runLlmAtlasEnrichment(
    topo,
    repoName,
    userId,
    targetLanguage,
    options,
    cachedByPath,
    projection,
    generateFn,
    upsertAtlasFn,
    false,
  );
}
