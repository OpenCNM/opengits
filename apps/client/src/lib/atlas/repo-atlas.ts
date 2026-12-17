import { z } from 'zod';
import { prisma } from '@/lib/db';
import { callSidecar } from '@/lib/sidecar-client';
import { WEB_DOC_OWNER } from '@/lib/constants';
import {
  ATLAS_CONFIDENCE_STATIC,
  ATLAS_CONFIDENCE_SCOUT,
  ATLAS_CONFIDENCE_VERIFIED,
  ATLAS_CONFIDENCE_CURATED,
  ATLAS_MAX_RESPONSIBILITY_RUNES,
  ATLAS_MAX_CAPABILITIES,
  ATLAS_MAX_ENTRY_FILES,
  ATLAS_MAX_SUB_GROUPS,
  ATLAS_MAX_SUB_GROUP_FILES,
  ATLAS_MAX_SOURCE_EDITIONS,
} from '@/lib/generated/contracts';

export const ATLAS_CONFIDENCE = {
  STATIC: ATLAS_CONFIDENCE_STATIC,
  SCOUT: ATLAS_CONFIDENCE_SCOUT,
  VERIFIED: ATLAS_CONFIDENCE_VERIFIED,
  CURATED: ATLAS_CONFIDENCE_CURATED,
} as const;

export type AtlasConfidence = (typeof ATLAS_CONFIDENCE)[keyof typeof ATLAS_CONFIDENCE];

export const ATLAS_LIMITS = {
  maxResponsibilityRunes: ATLAS_MAX_RESPONSIBILITY_RUNES,
  maxCapabilities: ATLAS_MAX_CAPABILITIES,
  maxEntryFiles: ATLAS_MAX_ENTRY_FILES,
  maxSubGroups: ATLAS_MAX_SUB_GROUPS,
  maxSubGroupFiles: ATLAS_MAX_SUB_GROUP_FILES,
  maxSourceEditions: ATLAS_MAX_SOURCE_EDITIONS,
} as const;

export const repoAtlasSubGroupSchema = z.object({
  key: z.string().min(1),
  label: z.string().min(1),
  responsibility: z.string().default(''),
  files: z.array(z.string()).default([]),
  confidence: z.number().int().min(ATLAS_CONFIDENCE.STATIC).max(ATLAS_CONFIDENCE.CURATED).default(0),
  editions: z.array(z.string()).optional().default([]),
});

export const curateRepoAtlasNodeSchema = z.object({
  id: z.string().min(1),
  responsibility: z.string().trim().min(1).max(ATLAS_LIMITS.maxResponsibilityRunes).optional(),
  capabilities: z.array(z.string().min(1).max(40)).max(ATLAS_LIMITS.maxCapabilities).optional(),
  entryFiles: z.array(z.string().min(1).max(200)).max(ATLAS_LIMITS.maxEntryFiles).optional(),
  subGroups: z.array(repoAtlasSubGroupSchema).max(ATLAS_LIMITS.maxSubGroups).optional(),
  lockCurated: z.boolean().optional(),
});

export type RepoAtlasSubGroup = z.infer<typeof repoAtlasSubGroupSchema>;
export type CurateRepoAtlasNodeInput = z.infer<typeof curateRepoAtlasNodeSchema>;

export interface RepoAtlasNodeRecord {
  id: string;
  owner: string;
  repo: string;
  dirPath: string;
  parentPath: string;
  responsibility: string;
  capabilities: string[];
  entryFiles: string[];
  subGroups: RepoAtlasSubGroup[];
  dirStructHash: string;
  verifiedSha: string;
  confidence: number;
  prevConfidence: number;
  sourceEditions: string[];
  updatedAt: Date | string;
}

export function normalizeAtlasOwnerRepo(owner: string, repo: string): { owner: string; repo: string } {
  return {
    owner: owner.trim().toLowerCase(),
    repo: repo.trim().toLowerCase(),
  };
}

export function normalizeAtlasDirPath(raw: string): string {
  const cleaned = raw.trim().replace(/\\/g, '/').replace(/^\/+|\/+$/g, '');
  if (!cleaned || cleaned === '.') return '';
  return cleaned;
}

export function parentAtlasDirPath(dirPath: string): string {
  const norm = normalizeAtlasDirPath(dirPath);
  if (!norm) return '';
  const idx = norm.lastIndexOf('/');
  return idx < 0 ? '' : norm.slice(0, idx);
}

export function parseAtlasSubGroups(raw: unknown): RepoAtlasSubGroup[] {
  if (!Array.isArray(raw)) return [];
  const out: RepoAtlasSubGroup[] = [];
  for (const item of raw) {
    const parsed = repoAtlasSubGroupSchema.safeParse(item);
    if (parsed.success && parsed.data.files.length > 0) {
      out.push(parsed.data);
    }
  }
  return out;
}

export function isAtlasNodeFresh(card: Pick<RepoAtlasNodeRecord, 'dirStructHash' | 'confidence' | 'responsibility'> | undefined, currentStructHash?: string): boolean {
  if (!card || card.confidence < ATLAS_CONFIDENCE.SCOUT) {
    return false;
  }
  const cur = (currentStructHash ?? '').trim();
  const persisted = (card.dirStructHash ?? '').trim();
  // Fail-closed: empty hashes never count as fresh.
  if (!cur || !persisted) return false;
  // L3_CURATED cards are manually locked; matching canonical hash short-circuits unconditionally
  // so even a legacy empty-responsibility curated row can never trap outline planning in an LLM loop.
  if (card.confidence >= ATLAS_CONFIDENCE.CURATED) {
    return cur === persisted;
  }
  if (!card.responsibility.trim()) {
    return false;
  }
  return cur === persisted;
}

export async function loadRepoAtlasNodes(owner: string, repo: string): Promise<RepoAtlasNodeRecord[]> {
  const norm = normalizeAtlasOwnerRepo(owner, repo);
  if (!norm.owner || !norm.repo || norm.owner === WEB_DOC_OWNER) return [];

  const rows = await prisma.repoAtlasNode.findMany({
    where: { owner: norm.owner, repo: norm.repo },
    orderBy: { dirPath: 'asc' },
  });

  return rows.map((row) => ({
    ...row,
    subGroups: parseAtlasSubGroups(row.subGroups),
  }));
}

export interface ScoutAtlasNodeInput {
  dirPath: string;
  responsibility: string;
  capabilities?: string[];
  entryFiles?: string[];
  dirStructHash: string;
  verifiedSha?: string;
}

/**
 * Delegates L1_SCOUT directory responsibility persistence to Go sidecar single-writer (/v1/atlas/upsert).
 * Only real directory nodes carrying a non-empty canonical dirStructHash are persisted (zero ghost cards).
 */
export async function upsertScoutAtlasNodes(
  owner: string,
  repo: string,
  inputs: ScoutAtlasNodeInput[],
): Promise<void> {
  const norm = normalizeAtlasOwnerRepo(owner, repo);
  if (!norm.owner || !norm.repo || norm.owner === WEB_DOC_OWNER || inputs.length === 0) return;

  const deduped = new Map<string, ScoutAtlasNodeInput>();
  for (const item of inputs) {
    const structHash = item.dirStructHash.trim();
    const resp = item.responsibility.trim().slice(0, ATLAS_LIMITS.maxResponsibilityRunes);
    if (!structHash || !resp) continue;
    const dirPath = normalizeAtlasDirPath(item.dirPath);
    deduped.set(dirPath, { ...item, dirPath, dirStructHash: structHash, responsibility: resp });
  }
  if (deduped.size === 0) return;

  const nodes = Array.from(deduped.values()).map((item) => ({
    owner: norm.owner,
    repo: norm.repo,
    dirPath: item.dirPath,
    parentPath: parentAtlasDirPath(item.dirPath),
    responsibility: item.responsibility,
    capabilities: (item.capabilities ?? []).filter(Boolean).slice(0, ATLAS_LIMITS.maxCapabilities),
    entryFiles: (item.entryFiles ?? []).filter(Boolean).slice(0, ATLAS_LIMITS.maxEntryFiles),
    dirStructHash: item.dirStructHash,
    verifiedSha: (item.verifiedSha ?? '').trim().toLowerCase(),
    confidence: ATLAS_CONFIDENCE.SCOUT,
  }));

  await callSidecar<{ ok: boolean; upserted?: number }>(
    '/v1/atlas/upsert',
    { owner: norm.owner, repo: norm.repo, nodes },
    { label: 'atlas /v1/atlas/upsert', timeoutMs: 5_000 },
  );
}

/**
 * Admin curation entry point via Go sidecar single-writer (/v1/atlas/curate).
 * Shares the same per-(owner,repo) advisory xact lock and triggers narrow MCP atlas cache invalidation.
 */
export async function curateRepoAtlasNode(
  input: CurateRepoAtlasNodeInput,
): Promise<RepoAtlasNodeRecord> {
  const res = await callSidecar<{ ok: boolean; node: RepoAtlasNodeRecord }>(
    '/v1/atlas/curate',
    input,
    { label: 'atlas /v1/atlas/curate', timeoutMs: 5_000 },
  );
  if (!res?.ok || !res.node) {
    throw new Error('Failed to curate repo atlas node via sidecar');
  }
  return {
    ...res.node,
    subGroups: parseAtlasSubGroups(res.node.subGroups),
  };
}

/**
 * Admin single-node reset via Go sidecar single-writer (/v1/atlas/delete).
 */
export async function deleteRepoAtlasNode(id: string): Promise<void> {
  await callSidecar<{ ok: boolean }>(
    '/v1/atlas/delete',
    { id },
    { label: 'atlas /v1/atlas/delete', timeoutMs: 5_000 },
  );
}

/**
 * Pure read-side derivation of unique physical files verified/observed across entryFiles & subGroups
 * (Zero-Materialization: never persisted as a column).
 */
export function countAtlasObservedFiles(
  node: Pick<RepoAtlasNodeRecord, 'entryFiles' | 'subGroups'>,
): number {
  const seen = new Set<string>();
  for (const raw of node.entryFiles ?? []) {
    const f = normalizeExactFile(raw);
    if (f) seen.add(f);
  }
  for (const sg of node.subGroups ?? []) {
    for (const raw of sg.files ?? []) {
      const f = normalizeExactFile(raw);
      if (f) seen.add(f);
    }
  }
  return seen.size;
}

function normalizeExactFile(raw: string): string {
  return raw.trim().replace(/\\/g, '/').replace(/^\.\//, '').replace(/^\/+/, '');
}

function isHeaderLikeFile(p: string): boolean {
  const lower = p.toLowerCase();
  return (
    lower.endsWith('.d.ts') ||
    lower.endsWith('.h') ||
    lower.endsWith('.hh') ||
    lower.endsWith('.hpp') ||
    lower.endsWith('.hxx') ||
    lower.endsWith('.h++') ||
    lower.endsWith('.inl')
  );
}

function subGroupOverlap(a: string[], b: string[]): number {
  if (a.length === 0 || b.length === 0) return 0;
  const implA = a.filter((f) => !isHeaderLikeFile(f));
  const implB = b.filter((f) => !isHeaderLikeFile(f));
  const cmpA = implA.length > 0 && implB.length > 0 ? implA : a;
  const cmpB = implA.length > 0 && implB.length > 0 ? implB : b;
  const setA = new Set(cmpA);
  let inter = 0;
  for (const f of cmpB) {
    if (setA.has(f)) inter++;
  }
  if (inter === 0) return 0;
  const overlapCoeff = inter / Math.min(cmpA.length, cmpB.length);
  const jaccard = inter / (cmpA.length + cmpB.length - inter);
  return overlapCoeff >= 0.5 || jaccard >= 0.35 ? jaccard : 0;
}

function mergeTagSet(existing: string[] | undefined, incoming: string[] | undefined, limit: number): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  const add = (raw: string, enforceCap: boolean) => {
    const t = raw.trim();
    if (!t) return;
    const k = t.toLowerCase();
    if (seen.has(k)) return;
    if (enforceCap && limit > 0 && out.length >= limit) return;
    seen.add(k);
    out.push(t);
  };
  for (const t of existing ?? []) add(t, false);
  for (const t of incoming ?? []) add(t, true);
  return out;
}

/**
 * Shared physical-file-anchor subgroup merge used by Admin local-sync when syncing across DBs directly.
 * Exact case-sensitive file sets are sorted and intersected in full before capping storage output.
 */
export function mergeAtlasSubGroupsForSync(
  existing: RepoAtlasSubGroup[],
  incoming: RepoAtlasSubGroup[],
): RepoAtlasSubGroup[] {
  const work = existing
    .map((sg) => {
      const files = Array.from(new Set(sg.files.map(normalizeExactFile).filter(Boolean))).sort();
      return {
        sg: { ...sg, files, editions: mergeTagSet(sg.editions, [], ATLAS_LIMITS.maxSourceEditions) },
        fullFiles: files,
      };
    })
    .filter((w) => w.fullFiles.length > 0);

  for (const raw of incoming) {
    const fullFiles = Array.from(new Set(raw.files.map(normalizeExactFile).filter(Boolean))).sort();
    if (fullFiles.length === 0) continue;
    const inc: RepoAtlasSubGroup = {
      ...raw,
      files: fullFiles,
      editions: mergeTagSet(raw.editions, [], ATLAS_LIMITS.maxSourceEditions),
    };

    let bestIdx = -1;
    let bestScore = 0;
    for (let i = 0; i < work.length; i++) {
      const score = subGroupOverlap(work[i].fullFiles, fullFiles);
      if (score > bestScore) {
        bestScore = score;
        bestIdx = i;
      }
    }
    if (bestIdx < 0) {
      work.push({ sg: inc, fullFiles });
      continue;
    }

    const cur = work[bestIdx];
    const prevFileCount = cur.fullFiles.length;
    const unionFull = Array.from(new Set([...cur.fullFiles, ...fullFiles])).sort();
    const mergedEditions = mergeTagSet(cur.sg.editions, inc.editions, ATLAS_LIMITS.maxSourceEditions);
    cur.fullFiles = unionFull;
    cur.sg.files = unionFull;
    cur.sg.editions = mergedEditions;
    if (cur.sg.confidence < ATLAS_CONFIDENCE.CURATED) {
      const shouldUpgrade =
        inc.confidence > cur.sg.confidence ||
        (inc.confidence === cur.sg.confidence &&
          Boolean(inc.responsibility.trim()) &&
          (!cur.sg.responsibility.trim() || fullFiles.length > prevFileCount));
      if (shouldUpgrade) {
        cur.sg = {
          ...cur.sg,
          label: inc.label || cur.sg.label,
          responsibility: inc.responsibility || cur.sg.responsibility,
          confidence: Math.max(cur.sg.confidence, inc.confidence),
          files: unionFull,
          editions: mergedEditions,
        };
      }
    }
  }

  return work
    .sort((a, b) => b.sg.confidence - a.sg.confidence || b.fullFiles.length - a.fullFiles.length || a.sg.key.localeCompare(b.sg.key))
    .slice(0, ATLAS_LIMITS.maxSubGroups)
    .map((w) => ({
      ...w.sg,
      files: w.sg.confidence >= ATLAS_CONFIDENCE.CURATED ? w.fullFiles : w.fullFiles.slice(0, ATLAS_LIMITS.maxSubGroupFiles),
    }));
}
