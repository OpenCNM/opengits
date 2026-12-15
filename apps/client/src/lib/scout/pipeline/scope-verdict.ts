import { z } from 'zod';
import { ignoreBestEffort } from '@/lib/best-effort';
import { generateStructured, trackTokenUsage } from '@/lib/ai';
import { PromptRegistry } from '@/lib/prompt-registry';
import { resolveActiveUserModel, toInjectableStructuredModel } from '@/lib/ai/user-model-resolver';
import { TRANSLATION_LANGUAGES } from '@/lib/constants';
import { buildDirEvidence } from './ingest-mode-arbiter';
import type { DirTreeNode, DirVerdict } from '@/lib/dir-verdict';
import type { GitHubNode } from '@/engine/fetcher';
import type { RepoProfile } from '@/engine/repo-sniffer';

// LLM recommends targetRoot/auxiliaryPaths; deterministic validation grounds paths against the tree and fails closed to null.

const scopeVerdictSchema = z.object({
  targetRoot: z.string().describe('Primary tutorial content root with trailing slash, empty string for repo root'),
  auxiliaryPaths: z.array(z.string()).catch([]).describe('Non-teaching auxiliary directories with trailing slash, empty array if none'),
  rationale: z.string().max(200).catch(''),
});

export interface ScopeVerdict {
  targetRoot: string;
  auxiliaryPaths: string[];
  rationale: string;
}

export interface ArbitrateScopeInput {
  dirTree: DirTreeNode[];
  markdownFiles: GitHubNode[];
  docCodeRatio: RepoProfile['docCodeRatio'];
  owner: string;
  repo: string;
  sha?: string | null;
  userId?: string;
  targetLanguage?: string | null;
  customPrompt?: string | null;
  readmeSnippet?: string | null;
  forceRefresh?: boolean;
  ingestMode?: RepoProfile['ingestMode'];
  teachingFocus?: 'code' | 'docs';
}

export interface GroundScopeVerdictOptions {
  repo?: string;
  ingestMode?: RepoProfile['ingestMode'];
  teachingFocus?: 'code' | 'docs';
  customPrompt?: string | null;
}

// Cache successes 24h by SHA, but cap failure debounce at 5m so transient errors do not stick.
export const SCOPE_VERDICT_CACHE_TTL_MS = 24 * 60 * 60 * 1000;
export const SCOPE_VERDICT_FAILURE_TTL_MS = 5 * 60 * 1000;
const SCOPE_VERDICT_CACHE_MAX_ENTRIES = 100;
const scopeVerdictCache = new Map<string, { ts: number; verdict: ScopeVerdict | null }>();
const scopeVerdictInFlight = new Map<string, Promise<ScopeVerdict | null>>();

const DOCS_DIR_SEGMENT_RE = /^(?:docs?|documentation|guides?|manual|wiki|handbook)$/i;

const normalizeDir = (p: string): string => {
  let dir = (p || '').trim().replace(/^\/+/, '');
  if (!dir) return '';
  if (!dir.endsWith('/')) dir += '/';
  return dir;
};

function collectDirTreeIndex(
  nodes: DirTreeNode[],
  index: Map<string, DirTreeNode> = new Map()
): Map<string, DirTreeNode> {
  for (const node of nodes) {
    const norm = normalizeDir(node.path);
    if (norm && !index.has(norm)) {
      index.set(norm, node);
    }
    if (Array.isArray(node.children) && node.children.length > 0) {
      collectDirTreeIndex(node.children, index);
    }
  }
  return index;
}

export function isDocsOnlyDirPath(dir: string): boolean {
  const clean = dir.replace(/^\/+|\/+$/g, '');
  if (!clean) return false;
  return clean
    .split('/')
    .filter(Boolean)
    .some((seg) => DOCS_DIR_SEGMENT_RE.test(seg));
}

function isDocsOnlyTargetDir(dir: string, treeIndex: Map<string, DirTreeNode>): boolean {
  if (!dir) return false;
  const node = treeIndex.get(dir);
  if (node && typeof node.codeCount === 'number') {
    if (node.codeCount === 0 && node.mdCount > 0) return true;
    if (isDocsOnlyDirPath(dir) && node.mdCount > node.codeCount * 2) return true;
    return false;
  }
  return isDocsOnlyDirPath(dir);
}

function isCodeFirstScope(options?: {
  ingestMode?: RepoProfile['ingestMode'];
  teachingFocus?: 'code' | 'docs';
}): boolean {
  return (
    options?.teachingFocus === 'code' ||
    options?.ingestMode === 'hybrid' ||
    options?.ingestMode === 'code_only'
  );
}

export const existsInTree = (
  dir: string,
  dirTree: DirTreeNode[],
  markdownFiles: GitHubNode[],
  treeIndex?: Map<string, DirTreeNode>
): boolean => {
  if (dir === '') return true;
  const index = treeIndex ?? collectDirTreeIndex(dirTree);
  if (index.has(dir)) return true;
  for (const treePath of index.keys()) {
    if (treePath.startsWith(dir)) return true;
  }
  return markdownFiles.some((n) => n.path.replace(/^\/+/, '').startsWith(dir));
};

export function isProtectedSourceDir(dir: string, repo?: string): boolean {
  const cleanDir = dir.replace(/^\/|\/$/g, '').toLowerCase();
  if (!cleanDir) return true;

  if (repo) {
    const cleanRepo = repo.toLowerCase();
    const normRepo = cleanRepo.replace(/[-_.]/g, '');
    const normDir = cleanDir.replace(/[-_.]/g, '');
    if (
      cleanDir === cleanRepo ||
      normDir === normRepo ||
      cleanDir.startsWith(`${cleanRepo}/`) ||
      normDir.startsWith(`${normRepo}/`)
    ) {
      return true;
    }
  }

  const CORE_SOURCE_NAMES = new Set(['src', 'core', 'lib']);
  const topSegment = cleanDir.split('/')[0];
  if (CORE_SOURCE_NAMES.has(topSegment)) {
    return true;
  }

  return false;
}

export function groundScopeVerdict(
  raw: z.infer<typeof scopeVerdictSchema>,
  dirTree: DirTreeNode[],
  markdownFiles: GitHubNode[],
  options?: GroundScopeVerdictOptions
): ScopeVerdict | null {
  const treeIndex = collectDirTreeIndex(dirTree);
  let targetRoot = normalizeDir(raw.targetRoot);
  if (!existsInTree(targetRoot, dirTree, markdownFiles, treeIndex)) return null;

  const isCodeFirst = isCodeFirstScope(options);
  let overriddenDocsTarget = false;
  // Code-first hybrid arbitration must not let scope-verdict lock primary back onto docs/.
  if (isCodeFirst && targetRoot !== '' && isDocsOnlyTargetDir(targetRoot, treeIndex)) {
    targetRoot = '';
    overriddenDocsTarget = true;
  }

  const seen = new Set<string>();
  const auxiliaryPaths: string[] = [];
  const repo = options?.repo;

  for (const p of raw.auxiliaryPaths ?? []) {
    const dir = normalizeDir(p);
    if (!dir || seen.has(dir)) continue;
    if (!existsInTree(dir, dirTree, markdownFiles, treeIndex)) continue;
    if (dir === targetRoot || targetRoot.startsWith(dir)) continue;

    // Never allow core source directories or the primary package directory to be marked as auxiliary noise.
    if (repo && isProtectedSourceDir(dir, repo)) {
      continue;
    }

    seen.add(dir);
    auxiliaryPaths.push(dir);
  }

  let rationale = (raw.rationale || '').trim();
  if (overriddenDocsTarget) {
    rationale = '已裁决为代码优先课程，全仓根目录作为教学主体，文档目录保留为辅助参考';
  } else if (repo && (rationale.includes('产品代码') || rationale.includes('辅助噪声'))) {
    const cleanRepo = repo.replace(/[-_.]/g, '').toLowerCase();
    if (rationale.toLowerCase().replace(/[-_.]/g, '').includes(cleanRepo)) {
      rationale = rationale
        .replace(/[^、；，,。;\n]*产品代码[^、；，,。;\n]*/g, '')
        .replace(/[^、；，,。;\n]*辅助噪声[^、；，,。;\n]*/g, '')
        .replace(/^[、；，,。;\s]+/, '')
        .replace(/[、；，,。;\s]+$/, '')
        .trim();
      if (!rationale) {
        rationale = '全仓根即教程主体，保留核心源码目录';
      }
    }
  }

  return { targetRoot, auxiliaryPaths, rationale };
}

export function toDirVerdict(
  verdict: ScopeVerdict,
  options?: Pick<GroundScopeVerdictOptions, 'ingestMode' | 'teachingFocus'>
): DirVerdict {
  const effectiveTargetRoot =
    isCodeFirstScope(options) && verdict.targetRoot !== '' && isDocsOnlyDirPath(verdict.targetRoot)
      ? ''
      : verdict.targetRoot;
  return {
    primaryRoot: effectiveTargetRoot,
    candidates: [
      { dir: effectiveTargetRoot, lang: null, role: 'primary', confidence: 1, reason: verdict.rationale },
      ...verdict.auxiliaryPaths.map((dir) => ({ dir, lang: null as string | null, role: 'auxiliary' as const, confidence: 1 })),
    ],
  };
}

function cacheVerdict(key: string, verdict: ScopeVerdict | null): void {
  if (scopeVerdictCache.size >= SCOPE_VERDICT_CACHE_MAX_ENTRIES) {
    const oldest = scopeVerdictCache.keys().next().value;
    if (oldest !== undefined) scopeVerdictCache.delete(oldest);
  }
  scopeVerdictCache.set(key, { ts: Date.now(), verdict });
}

export async function arbitrateScopeVerdict(input: ArbitrateScopeInput): Promise<ScopeVerdict | null> {
  const { dirTree, markdownFiles, docCodeRatio, owner, repo, sha, userId, targetLanguage } = input;

  const userModel = await resolveActiveUserModel(userId).catch(() => { ignoreBestEffort(); return null; });
  const injectable = toInjectableStructuredModel(userModel);
  if (!injectable || !userModel) {
    console.log(`[scope-verdict] outcome=no_model repo=${owner}/${repo}`);
    return null;
  }

  console.log(`[scope-verdict] call repo=${owner}/${repo} sha=${sha ?? 'no-sha'} forceRefresh=${Boolean(input.forceRefresh)}`);

  const modeKey = input.ingestMode ? `@mode:${input.ingestMode}` : '';
  const focusKey = input.teachingFocus ? `@focus:${input.teachingFocus}` : '';
  const promptHash = input.customPrompt?.trim() ? `@prompt:${input.customPrompt.trim().slice(0, 32)}` : '';
  const cacheKey = `${owner}/${repo}@${sha ?? 'no-sha'}@model:${userModel.modelId}${modeKey}${focusKey}${promptHash}`;
  if (!input.forceRefresh) {
    const hit = scopeVerdictCache.get(cacheKey);
    if (hit && Date.now() - hit.ts < (hit.verdict ? SCOPE_VERDICT_CACHE_TTL_MS : SCOPE_VERDICT_FAILURE_TTL_MS)) {
      console.log(
        `[scope-verdict] outcome=${hit.verdict ? 'cache_hit' : 'cache_failure_ttl'} repo=${owner}/${repo}`
      );
      return hit.verdict ? { ...hit.verdict } : null;
    }
  }

  if (!input.forceRefresh) {
    const pending = scopeVerdictInFlight.get(cacheKey);
    if (pending) return pending;
    const run = arbitrateScopeVerdictUncached(input, cacheKey, injectable, userModel).finally(() => {
      if (scopeVerdictInFlight.get(cacheKey) === run) scopeVerdictInFlight.delete(cacheKey);
    });
    scopeVerdictInFlight.set(cacheKey, run);
    return run;
  }
  return arbitrateScopeVerdictUncached(input, cacheKey, injectable, userModel);
}

async function arbitrateScopeVerdictUncached(
  input: ArbitrateScopeInput,
  cacheKey: string,
  injectable: NonNullable<ReturnType<typeof toInjectableStructuredModel>>,
  userModel: NonNullable<Awaited<ReturnType<typeof resolveActiveUserModel>>>
): Promise<ScopeVerdict | null> {
  const { dirTree, markdownFiles, docCodeRatio, owner, repo, sha, userId, targetLanguage } = input;

  const languageHint =
    targetLanguage && targetLanguage !== TRANSLATION_LANGUAGES.NONE_CODE
      ? `=== 用户期望教程语言 ===\n${targetLanguage}（存在与之匹配的语言镜像目录时优先选为 targetRoot）\n`
      : '';

  const customPromptHint = input.customPrompt?.trim()
    ? `=== 用户定制大纲/教学偏好 ===\n${input.customPrompt.trim()}（请在裁决目标目录与辅助目录时充分考虑用户的定制意图）\n`
    : '';

  const readmeText = (input.readmeSnippet || '').trim();
  const readmeHint = readmeText
    ? `=== 项目 README 摘要（最关键的意图与定位证据） ===\n${readmeText.slice(0, 2500)}`
    : '=== 项目 README 摘要 ===\n（未检测到项目 README）';

  const codeFiles = docCodeRatio?.codeFiles ?? 0;
  const isCodeFirst = isCodeFirstScope(input);
  const isCodebase = isCodeFirst || codeFiles > 0 || markdownFiles.length <= 1;
  const codebaseHint = isCodebase
    ? isCodeFirst
      ? `=== 仓库代码性质提示 ===\n上游形态仲裁已判定本项目为代码优先课程（ingestMode=${input.ingestMode ?? 'hybrid'}, teachingFocus=${input.teachingFocus ?? 'code'}，代码文件数: ${codeFiles}）。教学主体为全仓源码架构或核心源码目录，targetRoot 应当输出 ""（全仓根目录）或核心代码子目录（如 packages/core/），严禁将 docs/、doc/、documentation/、guide/ 等纯文档目录作为 targetRoot；核心源码目录严禁加入 auxiliaryPaths！\n`
      : `=== 仓库代码性质提示 ===\n本项目包含程序源码（代码文件数: ${codeFiles}）。若结合 README 研判本项目为软件产品/应用/框架，教程学习目标是全盘源码架构设计，targetRoot 应当输出 ""（全仓根目录 /）；核心源码目录（如与项目同名的包目录、src/、lib/、core/ 等）是代码教学的主题骨干，绝对不是辅助噪声，严禁加入 auxiliaryPaths！\n`
    : '';

  try {
    const compiled = await PromptRegistry.getCompiledPrompt('scout_scope_verdict', {
      owner,
      repo,
      docCodeRatio: JSON.stringify(docCodeRatio ?? {}),
      dirEvidence: buildDirEvidence(dirTree),
      docSamples: markdownFiles.slice(0, 30).map((n) => n.path).join('\n'),
      targetLanguageHint: languageHint,
      customPromptHint,
      readmeHint,
      codebaseHint,
    });

    let raw: z.infer<typeof scopeVerdictSchema> | null = null;
    for (let attempt = 0; attempt < 2 && !raw; attempt++) {
      try {
        const result = await generateStructured({
          model: injectable,
          modelHandle: userModel,
          userId,
          schema: scopeVerdictSchema,
          prompt: compiled.compiledPrompt,
          disableThinking: true,
        });
        trackTokenUsage(result.usage, {
          source: 'scout_scope_verdict',
          userId,
          keyOrigin: 'user',
          model: userModel.modelId,
          provider: userModel.provider,
        });
        raw = result.object;
      } catch (err) {
        if (attempt === 1) throw err;
        console.warn('[scope-verdict] 裁决首次调用失败，重试一次:', err);
      }
    }
    if (!raw) throw new Error('scope verdict produced no object');

    const verdict = groundScopeVerdict(raw, dirTree, markdownFiles, {
      repo,
      ingestMode: input.ingestMode,
      teachingFocus: input.teachingFocus,
      customPrompt: input.customPrompt,
    });
    cacheVerdict(cacheKey, verdict);
    console.log(
      `[scope-verdict] outcome=${verdict ? 'verdict' : 'ungrounded_rejected'} repo=${owner}/${repo} targetRoot="${verdict?.targetRoot ?? ''}"`
    );
    return verdict ? { ...verdict } : null;
  } catch (err) {
    console.warn('[scope-verdict] 目标目录裁决失败，fail-closed 回落人工选择:', err);
    console.log(`[scope-verdict] outcome=fallback_error repo=${owner}/${repo}`);
    cacheVerdict(cacheKey, null);
    return null;
  }
}
