import { z } from 'zod';
import { PromptRegistry } from '@/lib/prompt-registry';
import {
  siteTopologyDecisionSchema,
  normalizeSiteTopologyDecision,
  siteContainerProbeDecisionSchema,
  normalizeSiteContainerProbeDecision,
} from '@/lib/schemas/webdoc-topology';
import type { LlmGatewayPurpose } from './types';

export const WEBDOC_AND_DIAGRAM_PURPOSES: Record<string, LlmGatewayPurpose> = {
  diagram_architecture_macro_v1: {
    kind: 'structured',
    schema: z.object({
      nodes: z
        .array(
          z.object({
            id: z.string().describe('物理节点 ID，必须严格对应输入的 nodes 列表中已有的 id'),
            title: z.string().describe('通俗的领域/业务角色名称，如 CLI 控制台入口'),
            subtitle: z.string().describe('简要核心职责描述，15 字以内'),
            layer: z
              .enum(['interface', 'core', 'infra', 'storage', 'utility'])
              .describe(
                '架构分层：interface=接入与交互层, core=核心业务引擎, infra=底层支持与网络, storage=数据存储与持久化, utility=基础工具库',
              ),
          }),
        )
        .describe('节点语义丰富列表'),
      edges: z
        .array(
          z.object({
            from: z.string().describe('源节点 ID，必须严格来自输入的 edges'),
            to: z.string().describe('目标节点 ID，必须严格来自输入的 edges'),
            label: z.string().describe('跨边界业务交互动作，如 传递编译参数并触发构建'),
          }),
        )
        .describe('边动作语义丰富列表'),
      summary: z.string().optional().describe('1~2 句话的宏观系统设计模式与数据流总结'),
    }),
    compile: async (variables) => {
      const repoName = String(variables.repoName ?? 'Repository');
      const scope = String(variables.scope ?? '');
      const scale = Number(variables.scale ?? 1);
      const targetLanguage = String(variables.targetLanguage ?? 'zh-CN') || 'zh-CN';
      const nodes = Array.isArray(variables.nodes) ? variables.nodes : [];
      const edges = Array.isArray(variables.edges) ? variables.edges : [];
      const rawMermaid = String(variables.rawMermaid ?? '');

      const scaleDesc =
        scale === 2
          ? `子系统内部组件协作图 (Scope: ${scope || 'Subsystem'})`
          : `全局宏观系统上下文图 (System Context)`;

      const nodesSummary = nodes
        .map(
          (n: any) =>
            `- ID: ${n.id} | Name: ${n.name} | Path: ${n.path} | Files: ${n.fileCount} | LOC: ${n.loc} | RoleHint: ${n.role || 'core'} | TopExports: ${(n.topExports || []).join(', ')}`,
        )
        .join('\n');

      const edgesSummary = edges
        .map(
          (e: any) =>
            `- ${e.from} -> ${e.to} (Weight: ${e.weight}, CalledSymbols: ${(e.symbols || []).join(', ')})`,
        )
        .join('\n');

      return [
        `你是资深系统架构师。下面是代码仓库「${repoName}」的确定性物理拓扑事实数据 (${scaleDesc})。`,
        '所有节点与跨模块调用边均已由 Tree-sitter AST 真实提取并验证。',
        '',
        '任务：为这些物理节点与物理边注入清晰、易懂、专业的领域工程语义：',
        '1. nodes: 对输入列表中的每个节点（严禁增加或删除 ID）：',
        '   - title: 业务/领域名称（例如 commands -> "CLI 控制台入口", hugolib -> "Hugo 核心引擎"）；',
        '   - subtitle: 15 字以内的简要职责（例如 "命令行参数解析与上下文初始化"）；',
        '   - layer: 归属架构层（interface / core / infra / storage / utility）；',
        '2. edges: 对输入列表中的每条调用边（根据其调用的真实符号 Symbols 和调用权重）：',
        '   - label: 给出清晰的业务交互描述（例如 "传递编译标志与配置", "调用模板解析器渲染页面"）；',
        '3. summary: 用 1~2 句话精辟提炼该系统的核心设计模式与数据流动特点。',
        '',
        `全部描述使用 ${targetLanguage}。`,
        '输出格式：必须严格输出合规 JSON 对象，与所要求的 Schema 结构一致，无思考过程。',
        '',
        '=== 物理节点列表 (Nodes) ===',
        nodesSummary || '(none)',
        '',
        '=== 物理调用边列表 (Edges) ===',
        edgesSummary || '(none)',
        '',
        '=== 物理骨架图参考 (RawMermaid) ===',
        rawMermaid,
      ].join('\n');
    },
    source: 'diagram-macro',
    keyOrigin: 'user',
    priority: 'interactive',
    temperature: 0.2,
    maxTokens: 4000,
    thinkingPolicy: { kind: 'fixed', level: 'off' },
    // Coloring is non-critical; 3s cap prevents thinking models from stalling topology responses.
    timeoutMs: 3_000,
  },
  webdoc_topology_scout: {
    kind: 'structured',
    schema: siteTopologyDecisionSchema,
    normalizeOutput: normalizeSiteTopologyDecision,
    compile: async (variables) => {
      const entryUrl = String(variables.entryUrl ?? '');
      const siteTitle = String(variables.siteTitle ?? 'Documentation');
      const headerLinks = Array.isArray(variables.headerLinks) ? variables.headerLinks : [];
      const candidatePrefixes = Array.isArray(variables.candidatePrefixes) ? variables.candidatePrefixes : [];
      const navBlocks = Array.isArray(variables.navBlocks) ? variables.navBlocks : [];

      const headerLinksText = headerLinks
        .map((h: any) => `- [${h.text || 'Link'}](${h.href || '/'})`)
        .join('\n') || '(No header navigation links detected)';

      const candidatePrefixesText = candidatePrefixes
        .map((p: any) => `- ${p}`)
        .join('\n') || '(None)';

      const navBlocksText = navBlocks.length > 0
        ? navBlocks
            .map((b: any) => {
              const samples = Array.isArray(b.sampleLinks)
                ? b.sampleLinks.map((s: any) => `  - [${s.text || 'Link'}](${s.href || '/'})`).join('\n')
                : '';
              return `- block ${b.id} (${b.regionHint || 'unknown'}, ${b.linkCount ?? 0} links):\n${samples}`;
            })
            .join('\n')
        : '(None)';

      const compiled = await PromptRegistry.getCompiledPrompt('webdoc_topology_scout', {
        entryUrl,
        siteTitle,
        headerLinksText,
        candidatePrefixesText,
        navBlocksText,
      });
      if (navBlocks.length > 0 && !compiled.compiledPrompt.includes('sidebarBlockId')) {
        return `${compiled.compiledPrompt}\n\nCandidate Navigation Blocks:\n${navBlocksText}\n\nAdditionally output "sidebarBlockId": the id (e.g. "b2") of the non-header block that represents the main left documentation sidebar, or "" if none.`;
      }
      return compiled.compiledPrompt;
    },
    source: 'webdoc-scout',
    keyOrigin: 'user',
    priority: 'interactive',
    preferFastFallback: true,
    temperature: 0.1,
    maxTokens: 2000,
    thinkingPolicy: { kind: 'fixed', level: 'off' },
    timeoutMs: 8000,
  },
  webdoc_container_probe: {
    kind: 'structured',
    schema: siteContainerProbeDecisionSchema,
    normalizeOutput: normalizeSiteContainerProbeDecision,
    compile: async (variables) => {
      const entryUrl = String(variables.entryUrl ?? '');
      const degradedCount = String(variables.degradedCount ?? '0');
      const skeletonsText = String(variables.skeletonsText ?? '(none)');

      const compiled = await PromptRegistry.getCompiledPrompt('webdoc_container_probe', {
        entryUrl,
        degradedCount,
        skeletonsText,
      });
      return compiled.compiledPrompt;
    },
    source: 'webdoc-ingest',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.0,
    maxTokens: 1600,
    thinkingPolicy: { kind: 'fixed', level: 'off' },
    timeoutMs: 6000,
  },
  webdoc_outline_synthesizer: {
    kind: 'structured',
    schema: z.object({
      sections: z
        .array(
          z.object({
            title: z.string(),
            items: z.array(z.object({ title: z.string(), href: z.string() })),
          }),
        )
        .min(1),
    }),
    compile: async (variables) => {
      const compiled = await PromptRegistry.getCompiledPrompt('webdoc_outline_synthesizer', {
        entryUrl: String(variables.entryUrl ?? ''),
        siteTitle: String(variables.siteTitle ?? 'Documentation'),
        sidebarLinksText: String(variables.sidebarLinksText ?? ''),
      });
      return compiled.compiledPrompt;
    },
    source: 'webdoc-scout',
    keyOrigin: 'user',
    priority: 'interactive',
    preferFastFallback: true,
    temperature: 0.1,
    maxTokens: 4096,
    thinkingPolicy: { kind: 'fixed', level: 'off' },
    timeoutMs: 8000,
  },
};
