import { z } from 'zod';
import { normalizeOutlinePlan, normalizeOutlineMap } from './normalizers';
import { learnerArchetypeFocus, normalizeTeachingDepth, type LlmGatewayPurpose } from './types';
import {
  curriculumBlueprintSchema,
  formatCurriculumBlueprint,
  isCheatsheetStyle,
  isFaithfulStyle,
  type CurriculumBlueprint,
} from './meta-briefs';

export const bookConceptPillarSchema = z.object({
  name: z.string().min(1).max(40).describe('本视角下的核心概念、命题或能力支柱短名（<= 20 字）'),
  focus: z.string().min(1).max(120).describe('本支柱聚焦的核心问题、工程张力、常见误区或典型使用场景'),
  takeaway: z.string().min(1).max(140).describe('作者解法或推荐用法为何成立的底层原理、核心结论与关键边界'),
  chapterRefs: z
    .array(z.number().int().min(1).max(20))
    .min(1)
    .max(6)
    .optional()
    .describe('该支柱在哪些章号中重点展开或跨章呼应'),
});

export type BookConceptPillar = z.infer<typeof bookConceptPillarSchema>;

export const bookNarrativeBriefSchema = z.object({
  architectPersona: z.string().min(1).max(80).describe('契合本视角的讲述者人设（由有效视角决定，不预设固定身份）'),
  macroThesis: z.string().min(1).max(240).describe('全书核心主线：在当前有效视角下这套代码最值得掌握的价值或脉络'),
  evaluationAxes: z
    .array(z.string().min(1).max(60))
    .min(2)
    .max(4)
    .describe('本视角专属的 2~4 条评判或组织标尺'),
  conceptPillars: z
    .array(bookConceptPillarSchema)
    .min(2)
    .max(5)
    .optional()
    .describe('本视角下贯穿全书的 3~5 个核心概念/命题/能力支柱图谱（首章立全景、专题章认领深剖、终章纵向收束）'),
  evidencePreference: z
    .enum(['data_contracts', 'execution_flows', 'trust_boundaries', 'public_apis', 'concurrency', 'balanced'])
    .describe('本视角优先倚重的物理代码证据类型'),
  chapterLensProtocol: z
    .array(z.string().min(1).max(120))
    .min(3)
    .max(5)
    .describe('本视角下核心专题章的 3~5 步展开节拍（须匹配当前预设讲法与自定义视角）'),
  openingDirective: z.string().min(1).max(220).describe('开篇章如何定调、亮出支柱图谱并给出研读或查阅坐标（形式由视角决定）'),
  closingDirective: z.string().min(1).max(220).describe('终章如何按概念/能力支柱纵向收束全书回执（形式由视角决定）'),
});

export type BookNarrativeBrief = z.infer<typeof bookNarrativeBriefSchema>;

// Output ceiling shared by both outline purposes. It is coupled to their timeouts: a larger value would be cut by
// the wall-clock budget first (outline_map_v1: Go caller ctx <=90s; outline_plan_v1: 120s), and a length-truncated
// stream is rejected by the gateway instead of being salvaged into a tail-less outline.
const OUTLINE_MAX_TOKENS = 4096;

const chapterRoleSchema = z
  .enum(['opening_thesis', 'core_dissection', 'closing_synthesis'])
  .optional()
  .describe('本章在全书叙事弧中的角色：opening_thesis=开篇定调与导览; core_dissection=核心专题展开; closing_synthesis=终章纵向收束');

const thesisRoleSchema = z
  .string()
  .max(100)
  .optional()
  .describe('可选：本章在全书主线中承担的具体职责（<= 60 字）');

const bookBriefFieldSchema = bookNarrativeBriefSchema
  .optional()
  .describe('全书视角导演剧本（非忠实原文模式均应输出）：统一约束开篇定调、每章展开节拍、优先证据类型与终章纵向收束');

// Both outline entry points (depth-1 map and depth-2 plan) share one lens-neutral compiler contract so every
// non-faithful preset (standard/deep/cheatsheet/analogy) and custom prompt gets consistent opening/closing coherence.
function bookBriefContractLines(presetLensHint: string, hasIntent: boolean): string[] {
  return [
    `全书视角导演剧本（bookBrief + chapterRole，CRITICAL）：当前有效视角为「${presetLensHint}」（若下方含用户自定义意图围栏则以二者融合为准）。在输出 JSON 顶层给出 bookBrief——由你依据当前有效视角与仓库物理事实编译：讲述者人设 architectPersona、全书核心主线 macroThesis、2~4 条本视角标尺 evaluationAxes、贯穿全书的 3~5 个核心概念/命题/能力支柱图谱 conceptPillars（每条含 name 短名、focus 本支柱聚焦的核心问题/工程张力/易错场景、takeaway 作者解法或推荐用法成立的核心原理/结论、chapterRefs 落点与呼应章号）、优先物理代码证据类型 evidencePreference、核心章 3~5 步展开节拍 chapterLensProtocol（严格匹配当前视角：例如深度剖析/自定义视角可走“问题张力 → 源码破局 → 原理与代价”，速查手册可走“使用场景 → 最小可运行示例 → API/参数速查表 → 集成排错”，类比桥接可走“熟悉概念锚点 → 本仓实现对照 → 行为差异边界”）、开篇指令 openingDirective 与收束指令 closingDirective；`,
    ...(hasIntent
      ? [
          '视角统领大纲（因果顺序 CRITICAL：先立 bookBrief，再由其反向长出分卷、章节与标题）：严禁先按源码模块平铺一份通用目录再去硬贴修辞或旁白！当存在用户自定义视角时，分卷名（partTitle/moduleTitle）必须对应本视角下的设计维度或核心支柱；每一章的存在都必须服务于用户指定的视角与核心承载物（高度收敛优先于凑章数，严禁拉入用户未点名的旁支模块稀释主线）；章节标题 name 必须直接由该章的 thesisRole（本视角下要论证的取舍、张力或原则）与真实代码载体共同生成，让读者仅看目录就能一眼认出这是一部紧扣该视角的专题课；',
        ]
      : []),
    '首尾解耦与去同质化（依章数物理拓扑自适应，不设人工章数阈值）：规划为 1 章（如微内核 single_masterclass）时单章合体完成开篇、核心展开与收束；规划为 2 章（如 dual_kernel_app）时第 1 章承担 opening_thesis、第 2 章承担 closing_synthesis；规划为 >= 3 章时（不限预设与视角），首章（chapterRole="opening_thesis"）应作为本视角下的轻源码全局开篇章——仅绑定 1~2 个最具代表性的入口、总控、配置或公开契约文件，立出 macroThesis、conceptPillars 全景地图与按需研读/查阅坐标（既避免塞入大量重型实现文件挤扁全景，也严禁无源码支撑的空洞背景水章，须同时遵守前言体积等比律与微内核约束）；中间章（core_dissection）沿真实模块或使用任务边界深剖并认领 1~2 个支柱；末章（closing_synthesis）按 conceptPillars 纵向汇总全书已验证源码/用法回执、权衡边界或排错清单，避免同时硬塞一个未讲完的重型子系统。首末章标题必须由你结合本视角与仓库真实意象自主起名，严禁机械命名为《引言》《导读》《概览》《结语》《总结》！',
  ];
}

const bookBriefExampleObject =
  '"bookBrief":{"architectPersona":"契合当前视角的讲述者","macroThesis":"当前视角下的全书核心主线","evaluationAxes":["标尺一","标尺二"],"conceptPillars":[{"name":"核心支柱一","focus":"该支柱聚焦的核心问题或工程张力","takeaway":"作者解法成立的底层原理与核心收益","chapterRefs":[1,3]},{"name":"核心支柱二","focus":"该支柱聚焦的边界退化或常见误区","takeaway":"为何能收敛复杂度及适用边界","chapterRefs":[1,4,5]}],"evidencePreference":"balanced","chapterLensProtocol":["点出核心问题与常见误区","精读代表源码拆解关键机制","阐明成立原理与关键结论","给出代价与适用边界"],"openingDirective":"用代表性入口源码立出全书主线、支柱全景图与研读坐标","closingDirective":"按核心支柱纵向汇总全书源码回执与权衡边界"},';

const cheatsheetBookBriefExampleObject =
  '"bookBrief":{"architectPersona":"务实的技术参考手册作者","macroThesis":"面向集成者的核心能力地图与高频用法主线","evaluationAxes":["上手耗时","配置与参数清晰度"],"conceptPillars":[{"name":"最小可运行接入","focus":"首次安装配置最易踩坑的环境与初始化边界","takeaway":"开箱即用的最小配置模板与核心入口调用","chapterRefs":[1,2]},{"name":"高频任务与排错","focus":"生产集成时的参数组合与常见错误码","takeaway":"首选公开 API/CLI 组合与定位清单","chapterRefs":[1,3,4]}],"evidencePreference":"public_apis","chapterLensProtocol":["明确适用场景与前置条件","给出最小可运行示例","列出公开 API/CLI/配置速查表","点出高频坑点与排错方法"],"openingDirective":"给出 5 分钟最小可运行入口、全书能力速查地图与按需跳转坐标","closingDirective":"按核心能力支柱纵向汇总端到端集成配方与排错速查表"},';

function buildOutlineMapExample(isFaithful: boolean, isCheatsheet: boolean, hasIntent: boolean): string {
  if (isFaithful) {
    return hasIntent
      ? '{"chapters":[{"name":"第 1 章: 会话建立与令牌刷新的状态流转","summary":"剖析会话状态迁移与刷新边界","files":["模型中的真实代表文件或 path#anchor"],"partTitle":"会话状态机与令牌生命周期","phase":"进阶"}]}'
      : '{"chapters":[{"name":"第 1 章: 智能路由分流：基于 matcherset 的域名匹配机制","summary":"剖析域名解析与路由匹配算法设计","files":["模型中的真实代表文件或 path#anchor"],"partTitle":"智能路由与门面调度","phase":"入门"}]}';
  }
  if (isCheatsheet) {
    return (
      '{' +
      cheatsheetBookBriefExampleObject +
      '"chapters":[{"name":"第 1 章: 5 分钟最小接入与核心能力地图","summary":"最小可运行示例与全书速查坐标","files":["README.md","模型中的公开入口或配置清单"],"partTitle":"快速上手与能力总览","phase":"入门","chapterRole":"opening_thesis","thesisRole":"给出最小接入路径与全书能力速查地图"}]}'
    );
  }
  return (
    '{' +
    bookBriefExampleObject +
    (hasIntent
      ? '"chapters":[{"name":"第 1 章: 本视角核心命题与真实代码载体","summary":"围绕该视角命题展开的具体教学意图","files":["模型中的真实代表文件或 path#anchor"],"partTitle":"本视角下的核心设计维度","phase":"入门","chapterRole":"opening_thesis","thesisRole":"立出全书主线、支柱图谱与研读坐标"}]}'
      : '"chapters":[{"name":"第 1 章: 章节标题","summary":"核心教学意图","files":["模型中的真实代表文件或 path#anchor"],"partTitle":"所属分卷","phase":"入门","chapterRole":"opening_thesis","thesisRole":"立出全书主线、支柱图谱与研读坐标"}]}')
  );
}

export const OUTLINE_PURPOSES: Record<string, LlmGatewayPurpose> = {
  // Zod enforces shape only; Go sidecar validates real file paths against the repo tree.
  outline_map_v1: {
    kind: 'structured',
    normalizeOutput: normalizeOutlineMap,
    schema: z.object({
      bookBrief: bookBriefFieldSchema,
      chapters: z
        .array(
          z.object({
            name: z.string().min(1).max(100).describe('章节名称，严控 35 字以内 (<= 35 chars, en <= 60 chars)，必须通俗易懂且结合具体代码机制，严禁包含 .py/.ts 等代码文件扩展名，严禁末尾括号罗列符号，严禁使用门面契约/领域模型等抽象套话，严禁出现 subsystem/topology/layer/hot 等内部拓扑与热度指标词'),
            summary: z.string().max(250).describe('本章核心设计动机与教学意图，严控 50 字以内 (<= 50 chars, en <= 80 chars)，一句话说明教学意图'),
            chapterRole: chapterRoleSchema,
            thesisRole: thesisRoleSchema,
            files: z.array(z.string()).min(1),
            partTitle: z.string().max(100).optional().describe('所属教学分卷/模块大标题，自适应结合项目业务角色（如“偏好数据集与加载管线”），严禁使用维度1/维度2等机械套话，严禁携带 Part 1/第 N 卷 等序数前缀（系统按首现次序自动编号），相邻同类章节必须共用同一分卷名').catch(undefined),
            phase: z.string(),
          }),
        )
        .min(1)
        .max(14),
    }),
    metaCompiler: {
      metaPurpose: 'outline_curriculum_compiler',
      briefSchema: curriculumBlueprintSchema,
      timeoutMs: 25_000,
      shouldCompile: (variables) => {
        if (variables.skipMetaCompiler === true) return false;
        if (
          typeof variables.curriculumBlueprintSection === 'string' &&
          variables.curriculumBlueprintSection.trim().length > 0
        ) {
          return false;
        }
        return true;
      },
      prepareMetaVariables: (variables) => ({
        map: variables.map,
        customPrompt: variables.customPrompt,
        targetLanguage: variables.targetLanguage,
        pacing: variables.pacing,
        teachingDepth: variables.teachingDepth,
        learnerArchetype: variables.learnerArchetype,
        stylePreset: variables.stylePreset,
      }),
      injectBrief: (brief: CurriculumBlueprint | null, variables) => {
        if (!brief) {
          return {
            variables: {
              ...variables,
              curriculumBlueprintSection: '',
            },
          };
        }
        return {
          variables: {
            ...variables,
            curriculumBlueprintSection: `\n${formatCurriculumBlueprint(brief)}\n`,
          },
          ...(brief.thinkingAdvice ? { thinkingAdvice: brief.thinkingAdvice } : {}),
        };
      },
    },
    compile: async (variables) => {
      const { assembleSandwichDirective, sanitizePromptText } = await import('@/lib/prompt-safety');
      const { resolveTranscriptionPreset } = await import('@/lib/transcription-presets');
      const map = String(variables.map ?? '');
      const targetLanguage = String(variables.targetLanguage ?? '') || 'zh-CN';
      const customPrompt = String(variables.customPrompt ?? '').trim();
      const hasIntent = customPrompt.length > 0;
      const previousOutline = hasIntent
        ? sanitizePromptText(String(variables.previousOutline ?? ''), { maxChars: 2000 }).trim()
        : '';
      const depth = normalizeTeachingDepth(variables.teachingDepth);
      const isCheatsheet = isCheatsheetStyle(variables.stylePreset);
      const isFaithful = isFaithfulStyle(variables.stylePreset);
      const activePreset = resolveTranscriptionPreset(
        typeof variables.stylePreset === 'string' ? variables.stylePreset : null,
      );
      const presetLensHint = `${activePreset.name}（${activePreset.id}）：${activePreset.description}`;
      const blueprintSection =
        typeof variables.curriculumBlueprintSection === 'string' && variables.curriculumBlueprintSection.trim()
          ? variables.curriculumBlueprintSection.trim()
          : '';
      const coverageFeedback = String(variables.coverageFeedback ?? '').trim();
      const archetypeFocus = learnerArchetypeFocus(variables.learnerArchetype);

      const chapterBand = isCheatsheet
        ? '4-8'
        : depth === 'overview'
        ? '3-6'
        : depth === 'deep'
        ? '10-14'
        : '5-10';
      const fileBand = depth === 'overview' ? '2-3' : depth === 'deep' ? '4-6' : '3-5';
      const depthStrategy = isCheatsheet
        ? `速查手册模式（cheatsheet · Outside-In 使用者视角）：面向“要在自己项目中使用该仓库”的开发者按任务组织大纲（1. 安装配置与最小可运行示例 -> 2. 核心 CLI/环境变量/配置参考 -> 3. 公开 API/组件速查 -> 4. 高频实战配方与排错），每章 files 从地图精选 2-5 个 README、构建/包清单、examples 实战示例与公开 API 门面文件，过滤内部引擎源码`
        : depth === 'overview'
        ? `简单模式（overview）：紧凑主干，以全局全貌、主链路与快速上手为主；每章 files 只精选 ${fileBand} 个门面与契约文件（程序入口、公共接口/类型定义、README），过滤深层内部实现与算法细节`
        : depth === 'deep'
        ? `困难模式（deep）：垂直深潜；每章 files 放宽至 ${fileBand} 个，允许下潜底层实现——算法细节、锁与并发原语、边界防御与错误处理、spec 规格验证文件`
        : `默认模式（standard）：循序渐进，设计动机与实现并重；每章 files 精选 ${fileBand} 个高 hotness 的核心业务流文件（管道与调度核心）`;

      const partBand = depth === 'overview' ? '1~2' : depth === 'deep' ? '3~5' : '2~4';

      const lines = [
        '你是资深技术课程架构师。下面是一个代码仓库的子系统多尺度地图（Subsystem Topology Map）与 AST 拓扑目录，已按物理依赖拓扑组织：',
        '- 子系统全景：每个核心子系统一行紧凑统计（子系统名 | 路径 | 文件数 | 代码行数 | 主语言）；',
        '- 跨子系统依赖：由 AST 调用/导入边聚合的跨模块调用关系（from -> to，附高频符号或权重）；',
        '- 子系统核心锚点：各子系统按教学深度加权挑选的 Top-K 代表文件（path | loc | hot | layer | exports）；微型仓库模式下为完整目录表与细粒度符号锚点清单（path#anchor）。',
        '',
        '任务：依据子系统全景（Subsystem Topology）、跨模块调用依赖与各模块核心文件/导出符号，规划一部面向人类读者的教程大纲（结构清晰，传神精炼）。',
        ...(isCheatsheet
          ? [
              '速查手册定位（Outside-In 使用者视角，MANDATORY）：本章规划服务于“如何在自己项目中安装、配置并调用该仓库”的工程师，严禁以内部引擎/求解器/内部状态机源码章为主线；优先围绕快速上手、CLI/配置清单、公开 API/DSL 语法、examples 用例与集成排错组织章节（建议 4-8 章）。',
            ]
          : []),
        ...(archetypeFocus ? [`学习者画像叙事侧重（必须贯穿章节规划与行文视角）：${archetypeFocus}。`] : []),
        `1. 依据认知规律与技术原理规划章节：整仓通常规划 ${chapterBand} 章（简单模式 3-6 章，困难模式 10-14 章），循序渐进；` +
          '但章节数量必须与代码物理体量强对齐：若为微内核仓库（micro-repo mode）或架构蓝图明确指定范式时，严格遵循范式章数（single_masterclass 为 1 章，dual_kernel_app 为 2 章），严禁机械套用多章规则！' +
          `分卷聚类同理与体量强对齐：常规仓库聚合为 ${partBand} 个高内聚分卷（相邻同类章节归入同一 partTitle，严禁逐章一切一卷，严禁同名分卷交错断续）；` +
          '微内核范式下 single_masterclass 单章大师课不设分卷（省略 partTitle），dual_kernel_app 至多 2 卷（内核原理 + 应用实战）！',
        ...(hasIntent
          ? [
              '专题聚焦与视角收敛（thematic）: 若用户围栏意图聚焦特定子域、机制或评判视角，排除无关子系统的同时将章节聚焦在目标主题的深度拆解上——既不简单删成 2~3 章残缺骨架，也不为凑章数强行拉入用户未点名的旁支模块稀释主线；',
            ]
          : []),
        ...(isFaithful ? [] : bookBriefContractLines(presetLensHint, hasIntent)),
        '2. 通俗易懂与直击机制（认知单元 ≠ 物理文件，杜绝学术八股）：\n' +
          (hasIntent
            ? '  - 【由视角命题驱动分卷与标题】分卷 partTitle 必须体现本视角下的核心维度/支柱（严禁携带 Part 1/维度 1/第 N 卷 等序数前缀）；章节标题必须直接点出本章在当前视角下论证的具体设计取舍、张力或原则及其真实代码载体，让读者仅看目录即能感知视角主线；严禁使用“门面契约/领域模型/核心执行引擎”等抽象分类套话，严禁出现 subsystem/topology/layer/hot 等内部指标词；\n'
            : '  - 【严禁内部维度词汇】严禁直接使用“门面契约”、“领域模型”、“核心执行引擎”、“特化算法”、“规范约束”等架构分类套话作为章节标题！严禁把上方地图的内部指标词带入章节标题（subsystem/topology/layer/hot 等内部拓扑与热度术语，读者不可见）；分卷 partTitle 必须采用工程师业务语境命名（如“智能路由与门面调度”、“偏好数据集与输入预处理”），且严禁携带 Part 1/维度 1/第 N 卷 等序数前缀（系统按首现次序自动编号）；章节标题必须采用工程师日常交流的直观语言，直击具体业务角色与工作机制（如“智能路由分流”、“网络寻址与缓冲区”、“实例状态控制”）；\n') +
          '  - 【严禁末尾括号堆砌符号】严禁在章节名称末尾使用括号罗列符号清单（反例：`第 1 章: 门面契约与域名匹配体系 (Domain、NewDomain 与 matcherset)` ✗，`第 4 章: 核心执行引擎: 命令框架 (Command、errors)` ✗）；\n' +
          '  - 【符号自然融入技术陈述】提取到的核心代码符号必须作为主语或宾语自然融入技术陈述，阐明具体机制（正例：`第 1 章: 智能路由分流：基于 matcherset 的域名匹配机制` ✓，`第 2 章: 高效网络寻址：Address、Port 与 multi_buffer 内存管理` ✓）；若核心文件为脚本或工具（如 train.py, utils.py），必须提炼其业务职责与设计模式（如「训练流程主循环与评估调度」、「分布式通信与辅助工具集」）；严禁直接在章节名称中拼接物理文件名，严禁出现任何代码文件扩展名后缀（如 .py, .ts, .js, .go, .rs, .java, .cpp 等）；',
        '3. 认知粒度守恒与三大物理定律（CRITICAL & MANDATORY）：\n' +
          '  - 【定律一：强内聚原子闭包律 (Atomic Cohesion)】同一物理文件内且总代码量小于 200 行的算法微内核（如标量数据结构 Value 与 backward 逆向求导引擎），物理上属于同一个不可分割的原子整体，必须聚合在同一个章节内完成推导闭环，严禁为了凑章节数跨章拆分！\n' +
          '  - 【定律二：认知物理密度守恒律 (Cognitive Density)】单个代码符号行数小于 30 行的微构件（如标注为 micro-component 或只有 10~20 行的代码结构，如 Neuron/Layer/MLP），严禁为每个符号单独开设 1 节课时！必须作为组合构件合并在同一个课时内以“分层组合”方式教学（一个课时覆盖多个微构件）；\n' +
          '  - 【定律三：前言体积等比律 (Proportional Preamble)】若仓库仅有简短 README（<100行）且无独立 docs/ 目录，严禁单独开设独立的全景大章，必须作为第 1 章的引子或第一课时切入，杜绝概念注水。\n' +
          '  - 【微内核范式死锁】当目录表顶部包含 (micro-repo mode: fine-grained anchors enabled) 时，仓库为高度凝练的核心算法/极简组件库（如 micrograd、mitt 等），必须借助目录表中的符号锚点（path#anchor）保证完整符号覆盖与深度教学，但必须遵循上述三大物理定律合并教学；章节规划自适应遵循下方架构蓝图指令：当教学编排范式为 single_masterclass 时，规划为 1 个高度凝聚的大师课深度专章；为 dual_kernel_app 时规划为 2 章（微内核原理 + 应用实战/模型训练），严禁违背代码体量强行拆分成 3 章及以上！为 author_curated_mirror 时严格对齐原作者目录脉络；常规多模块或标准仓库规划 3~8 个循序渐进章节，严禁违背代码体量强行拆分或粗暴压缩；',
        `4. ${depthStrategy}（每章 files 必须严格使用下方模型中列出的真实代表文件或符号锚点 path#anchor，在微型库模式下若提供微型库符号锚点优先使用；禁止编造不存在的路径）；`,
        '5. 极度紧凑精炼（CRITICAL）：章节名称 name 严控在 35 字以内（英文 <= 60 chars）；本章摘要 summary 严控在 50 字以内（英文 <= 80 chars，仅陈述核心教学意图，严禁展开具体实现细节或撰写长篇小作文）；',
        '6. 每章标注 phase（入门 | 进阶 | 实战）；',
        ...(blueprintSection
          ? [
              '7. 导师级蓝图遵从（CRITICAL）：章节规划遵循下方架构蓝图指令；若提供微型库符号锚点，files 中必须引用相应符号；当教学范式为 single_masterclass 时输出 1 章，dual_kernel_app 时输出 2 章，严禁违背蓝图强行拆分（严禁为 micro_kernel 输出 3 章及以上）；author_curated_mirror 时对齐原作者目录，严禁违背蓝图强行拆分或合并；',
              `8. 全部文字使用 ${targetLanguage}；直接输出 JSON，无任何思考过程或多余说明，结构如下：`,
            ]
          : [`7. 全部文字使用 ${targetLanguage}；直接输出 JSON，无任何思考过程或多余说明，结构如下：`]),
      ];
      lines.push(buildOutlineMapExample(isFaithful, isCheatsheet, hasIntent));
      if (blueprintSection) {
        lines.push('');
        lines.push(blueprintSection);
      }
      lines.push('');
      lines.push('=== 仓库架构全景（子系统多尺度地图） ===');
      lines.push(map);
      if (coverageFeedback) {
        lines.push('');
        lines.push('=== 覆盖率缺口反馈（必须补齐） ===');
        lines.push(coverageFeedback);
        lines.push('要求：上述遗漏的核心子系统必须被章节覆盖——增补新章节或在既有章节的 files 中补入其推荐核心文件（真实路径，禁止编造），确保遗漏子系统至少被一个章节覆盖；其余章节结构保持稳定，仅做必要微调。');
      }
      if (hasIntent && previousOutline) {
        lines.push('');
        lines.push('=== 上一版大纲参考坐标（仅用于解析章节号指代，严禁在此基础上简单删减剩余） ===');
        lines.push(previousOutline);
        lines.push('坐标解析与重构规则：若用户意图提及“第 X 章”，先对照上方参考坐标还原其真实源码路径与主题，剔除被移除内容，再围绕目标主题重新规划完整的多章递进大纲。');
      }
      const sandwich = assembleSandwichDirective(customPrompt, '资深技术课程架构师', [
        `必须且仅能使用 ${targetLanguage} 输出全部文字（语言契约）`,
        '直接输出纯 JSON 对象（格式死锁）：无思考过程、无解释、无 markdown 围栏',
        'files 中的路径必须逐字来自上述子系统多尺度地图：虚构路径一票否决，RealPaths 求交装甲会静默剔除任何幻觉路径',
        '章节名称必须紧扣本视角命题与真实代码载体，严禁出现“门面契约/领域模型”等抽象套话，严禁出现 subsystem/topology/layer/hot 等内部拓扑与热度指标词，严禁末尾带括号罗列符号清单 (A、B 与 C)，严禁出现 .py/.ts/.go 等代码文件扩展名',
        '若沙盒意图含时间预算（如「一天看完」「浓缩为 N 课时」），以该预算压制章节数（极速通关最低可至 1 核心章）',
        '若沙盒意图指定侧重目录，优先将其置于前序核心章节',
        '专题聚焦重构：若围栏意图聚焦特定主题，排除无关子系统并以视角收敛为先——围绕指定核心承载物自然成章，既不简单删成 2~3 章残缺大纲，也不为凑章数拉入未点名的旁支模块',
        ...(isCheatsheet
          ? ['速查手册模式（cheatsheet）：章节必须按安装上手、CLI/配置参考、核心公开 API、examples 实战配方与常见问题等使用者任务组织，优先采用 README、清单文件、examples 与公开门面文件，严禁强行堆砌内部源码实现章']
          : []),
      ]);
      if (sandwich) {
        lines.push('');
        lines.push(sandwich);
      }
      return lines.join('\n');
    },
    source: 'outline-map',
    keyOrigin: 'user',
    priority: 'interactive',
    temperature: 0.3,
    maxTokens: OUTLINE_MAX_TOKENS,
    thinkingPolicy: { kind: 'adaptive', defaultLevel: 'light' },
    // Ceiling above Go caller ctx timeout (10-90s); aborts only hung streams.
    timeoutMs: 95_000,
  },
  outline_plan_v1: {
    kind: 'structured',
    normalizeOutput: normalizeOutlinePlan,
    schema: z.object({
      intentMode: z
        .enum(['full_repo', 'thematic_slice'])
        .optional()
        .describe(
          '本次编排意图模式（由模型依据用户围栏意图语义判定）: full_repo=全仓视角微调; thematic_slice=横切专题切片',
        ),
      curriculumMode: z.enum(['single', 'matrix']).optional(),
      bookBrief: bookBriefFieldSchema,
      chapters: z
        .array(
          z
            .object({
              moduleTitle: z
                .string()
                .min(1)
                .max(120)
                .describe(
                  '所属模块标题，格式必须为“模块 N: [模块主题]”。根据顶层子系统的自然边界进行模块划分（小型系统通常 2~3 个模块，大型/多包系统通常 3~6 个模块，同一模块可包含多个连续章节）',
                ),
              name: z.string().min(1).max(100).describe('章节名称，严控 35 字以内 (<= 35 chars, en <= 60 chars)，必须通俗易懂直击工程机制，严禁包含 .py/.ts/.go 等代码文件扩展名，严禁末尾括号罗列符号，严禁使用抽象架构分类词'),
              summary: z.string().max(250).describe('本章核心教学意图与模块职责，严控 60 字以内 (<= 60 chars, en <= 100 chars)'),
              chapterRole: chapterRoleSchema,
              thesisRole: thesisRoleSchema,
              targetPaths: z
                .array(z.string())
                .max(4)
                .optional()
                .describe('骨架缩进子分区路径（≤4 个,逐字复制骨架行标识）; thematic_slice 模式允许为空数组改由 focusFiles 承载'),
              focusFiles: z
                .array(z.string())
                .max(8)
                .optional()
                .describe(
                  '可选: 本章核心符号/文件路径清单（仅 thematic_slice 输出,每章 ≤8 个,必须逐字来自骨架符号索引/文件清单; full_repo 严禁输出该字段）',
                ),
              phase: z.string(),
              drillDown: z.boolean().optional(),
            })
            .superRefine((ch, ctx) => {
              if ((ch.targetPaths?.length ?? 0) === 0 && (ch.focusFiles?.length ?? 0) === 0) {
                ctx.addIssue({
                  code: 'custom',
                  message: '每章 targetPaths 与 focusFiles 至少一项非空(targetPaths ≤ 4 个, focusFiles ≤ 8 个)',
                });
              }
            }),
        )
        .min(1)
        .max(14),
      needRollup: z
        .array(z.string().min(1))
        .max(10)
        .optional()
        .describe('可选:需要补充一层子树骨架才能规划好的分区路径(仅前 3 个会被采纳,超出部分忽略);无需补充则省略该字段'),
    }),
    metaCompiler: {
      metaPurpose: 'outline_curriculum_compiler',
      briefSchema: curriculumBlueprintSchema,
      timeoutMs: 25_000,
      shouldCompile: (variables) => {
        if (variables.skipMetaCompiler === true) return false;
        if (
          typeof variables.curriculumBlueprintSection === 'string' &&
          variables.curriculumBlueprintSection.trim().length > 0
        ) {
          return false;
        }
        return true;
      },
      prepareMetaVariables: (variables) => ({
        map: variables.skeleton ?? variables.map,
        skeleton: variables.skeleton,
        customPrompt: variables.customPrompt,
        targetLanguage: variables.targetLanguage,
        pacing: variables.pacing,
        teachingDepth: variables.teachingDepth,
        learnerArchetype: variables.learnerArchetype,
        stylePreset: variables.stylePreset,
      }),
      injectBrief: (brief: CurriculumBlueprint | null, variables) => {
        if (!brief) {
          return {
            variables: {
              ...variables,
              curriculumBlueprintSection: '',
            },
          };
        }
        return {
          variables: {
            ...variables,
            curriculumBlueprintSection: `\n${formatCurriculumBlueprint(brief)}\n`,
          },
          ...(brief.thinkingAdvice ? { thinkingAdvice: brief.thinkingAdvice } : {}),
        };
      },
    },
    compile: async (variables) => {
      const { assembleSandwichDirective, sanitizePromptText } = await import('@/lib/prompt-safety');
      const { resolveTranscriptionPreset } = await import('@/lib/transcription-presets');
      const skeleton = String(variables.skeleton ?? '');
      const targetLanguage = String(variables.targetLanguage ?? '') || 'zh-CN';
      const pacing = String(variables.pacing ?? '').trim();
      const depth = normalizeTeachingDepth(variables.teachingDepth);
      const isCheatsheet = isCheatsheetStyle(variables.stylePreset);
      const isFaithful = isFaithfulStyle(variables.stylePreset);
      const activePreset = resolveTranscriptionPreset(
        typeof variables.stylePreset === 'string' ? variables.stylePreset : null,
      );
      const presetLensHint = `${activePreset.name}（${activePreset.id}）：${activePreset.description}`;
      const customPrompt = String(variables.customPrompt ?? '').trim();
      const hasIntent = customPrompt.length > 0;
      const previousOutline = hasIntent
        ? sanitizePromptText(String(variables.previousOutline ?? ''), { maxChars: 2000 }).trim()
        : '';
      const planFeedback = String(variables.planFeedback ?? '').trim();
      const rollups = (variables.rollups ?? {}) as Record<string, string>;
      const archetypeFocus = learnerArchetypeFocus(variables.learnerArchetype);
      const blueprintSection =
        typeof variables.curriculumBlueprintSection === 'string' && variables.curriculumBlueprintSection.trim()
          ? variables.curriculumBlueprintSection.trim()
          : '';

      // Explicit pacing overrides depth when selecting chapter count bounds.
      let maxChapters = Number(variables.maxChapters ?? 10) || 10;
      const chapterGuidance =
        pacing === 'compact'
          ? '紧凑主干,通常 5-7 章'
          : pacing === 'detailed'
          ? '详尽展开,通常 11-14 章'
          : isCheatsheet
          ? '速查手册（Outside-In 使用者视角）,通常 5-8 章,以安装配置、最小可运行示例、CLI/公开 API/DSL 速查与常见集成排错为主'
          : depth === 'overview'
          ? '紧凑主干,通常 3-6 章,以全局全貌、主链路与快速上手为主'
          : depth === 'deep'
          ? '深潜矩阵,通常 10-14 章,垂直拆解各子系统(内容不足时据实收敛)'
          : '循序渐进,通常 7-10 章';
      if (pacing === 'compact') maxChapters = 6;
      else if (pacing === 'detailed') maxChapters = 14;
      else if (isCheatsheet) maxChapters = Math.min(maxChapters, 8);
      else if (depth === 'overview') maxChapters = Math.min(maxChapters, 6);
      else if (depth === 'deep') maxChapters = Math.max(maxChapters, 12);

      const drillGuidance = isCheatsheet
        ? '仅对包含用户可用 CLI、公共 API 或多组核心用法示例的分区设 drillDown: true，对纯内部引擎/求解器/工具实现分区保持 drillDown: false 或直接在速查大纲中略过'
        : depth === 'overview'
        ? '所有章节 drillDown 一律 false——即使目标模块庞大,也只在总览中概括其职责与入口,不拆子课程'
        : depth === 'deep'
        ? '对复杂或高 hot 分区优先设置 drillDown: true 拆出子课程深潜;只在总览中提及的简单分区才设 drillDown: false'
        : '如果其目标模块过于庞大或复杂，值得深挖出一个独立的子课程，则设置 drillDown: true；如果目标模块简单，只需在总览中提及，则设置 drillDown: false';

      const lines = [
        '你是资深技术教程架构师。下面是一个大代码仓库的目录骨架图:每行一个目录分区,',
        '包含文件数(files)、代码行数(loc)、热度(hot = 子树内文件被其他文件调用的程度)与语言分布。',
        '',
        '任务:依据骨架图为整个仓库规划一部教程大纲。你需要作为课程架构师判断：',
        'A. curriculumMode: 该仓库是适合作为一个统一的单一课程(single)教学，还是适合作为一个多课程矩阵(matrix)教学？对于中型以上项目，通常选择 matrix。',
        `B. chapters: 规划具体章节（只定章节与教学意图,不选具体文件）。对于每个章节，${drillGuidance}。`,
        ...(isCheatsheet
          ? [
              '速查手册定位（Outside-In 使用者视角，MANDATORY）：用户目标是“在自己项目中安装、配置并使用该仓库”，优先把 targetPaths 指向 README、examples/demo、CLI、公开 API 门面与配置清单，刻意弱化或略过内部引擎/算法实现分区（最多 5-8 章）。',
            ]
          : []),
        ...(hasIntent
          ? [
              '意图分流（intentMode，CRITICAL）: 先依据下方 <<<USER_INTENT_SANDBOX>>> 围栏内用户意图的语义判定本次作用域模式，并在输出 JSON 顶层给出 intentMode 字段：',
              '- 意图聚焦某个特定领域/子系统/机制，或明确要求排除无关模块/章节 → intentMode = "thematic_slice"（目标域独立重构）；',
              '- 意图为全仓通读、系统全景或未表达作用域聚焦 → intentMode = "full_repo"（全仓视角微调）；',
              '注意：thematic_slice 仅控制作用域边界（允许过滤无关目录），绝不意味着要把完整课程压缩成 2~3 章小碎片！严禁凭猜测判定，判定唯一依据是用户围栏意图的语义；',
            ]
          : []),
        ...(isFaithful ? [] : bookBriefContractLines(presetLensHint, hasIntent)),
        ...(archetypeFocus ? [`学习者画像叙事侧重(必须贯穿章节规划与叙事): ${archetypeFocus}。`] : []),
        '',
        '要求:',
        ...(hasIntent
          ? [
              '1. 认知模块划分随意图分流: full_repo 时全书划分为 2~4 个认知模块（moduleTitle），格式统一为“模块 N: [模块主题]”（例如“模块 1: 架构全景与环境准备”）;thematic_slice（目标域独立重构）时必须以 bookBrief 的核心支柱与用户视角的组织维度划分 2~4 个高内聚认知模块（而非照搬通用模块清单；仅当目标域本身是单一微组件时允许 1 个模块），严禁包含用户明确移除的模块，也严禁在目标域之外编造无关全仓凑数章;',
              `2. 体量守恒与深化重排（CRITICAL）: full_repo 时${chapterGuidance},最多 ${maxChapters} 章,从上手到进阶到实战,循序渐进;thematic_slice 时严禁在旧大纲基础上简单删成 2~3 章残缺骨架，同时严格遵循「视角收敛优先于凑章数」——围绕用户明确指定的视角支柱与核心承载物规划紧凑闭环（常规围绕指定承载物自然形成 5~7 章即可，含多子域深度剖析时按真实机制密度扩展至最多 ${maxChapters} 章），绝不为了填满默认章数而强行拉入用户未点名的旁支模块稀释主线;`,
            ]
          : [
              '1. 全书必须划分为 2~4 个认知模块（moduleTitle），格式统一为“模块 N: [模块主题]”（例如“模块 1: 架构全景与环境准备”）；',
              `2. ${chapterGuidance},最多 ${maxChapters} 章,从上手到进阶到实战,循序渐进;`,
            ]),
        '3. 章节名称 name 统一为“第 1 章: ……”，全书章节全局连续编号，从“第 1 章”到“第 N 章”严格单调递增，教学时序严禁颠倒;',
        '4. 每个章节（无论是模块首章还是后续章节）的 moduleTitle 字段都必须明确填写该章所属的完整模块名称（如“模块 1: 架构全景与环境准备”）；同一模块下的多个连续章节填写相同的 moduleTitle;',
        ...(hasIntent
          ? [
              '5. 每章 targetPaths 从骨架图的缩进子分区行中挑选 0-4 个路径,且必须原样复制骨架行中的路径标识——严禁添加仓库根名前缀(反例: xray-core/transport ✗ 应为 transport)、严禁绝对路径、严禁凭记忆改写;可用 README 等根文件;禁止使用仓库根名,禁止编造;thematic_slice 时允许 targetPaths 为空数组,改由 focusFiles 承载本章核心文件（每章 ≤8 个,路径必须逐字来自骨架图中的符号索引/文件清单,严禁虚构改写;不同章节应分配不同的核心文件,避免多章重复引用同一文件列表;targetPaths 与 focusFiles 至少一项非空）;full_repo 模式严禁输出 focusFiles 字段（严守输出 token 预算）;',
            ]
          : [
              '5. 每章 targetPaths 从骨架图的缩进子分区行中挑选 1-4 个路径,且必须原样复制骨架行中的路径标识——严禁添加仓库根名前缀(反例: xray-core/transport ✗ 应为 transport)、严禁绝对路径、严禁凭记忆改写;可用 README 等根文件;禁止使用仓库根名,禁止编造;',
            ]),
        hasIntent
          ? '6. name 与 summary 必须由 bookBrief 与本章 thesisRole 直接派生：章节名称直陈本章在当前视角下论证的具体设计命题、取舍张力或核心结论及其真实代码载体（让读者仅看目录就能一眼感知自定义视角），严禁退化为脱离视角的通用模块清单，严禁使用“门面契约/领域模型/核心执行引擎”等抽象分类套话，严禁末尾带括号机械堆砌符号，严禁把原始目录名/文件名或代码扩展名（.py/.ts/.go/.rs 等）充当标题；name 严控在 35 字以内（英文 <= 60 chars）；summary 严控在 60 字以内（英文 <= 100 chars，一句话点明本视角下的论证意图）；'
          : '6. name 与 summary 必须通俗易懂，直击核心工程机制与教学意图：用目标语言阐明该模块解决什么问题、如何工作；严禁使用“门面契约”、“领域模型”、“核心执行引擎”等抽象分类套话；严禁在章节名称末尾使用括号机械堆砌符号（反例：“第 2 章: 传输协议 (TCP、UDP)” ✗，正例：“第 2 章: 网络传输层实现：TCP 与 UDP 协议栈封装” ✓）；严禁把骨架行中的原始目录名/文件名直接充当标题（反例：“第 2 章: transport” ✗）；章节名称严禁包含任何代码文件扩展名后缀（如 .py, .ts, .go, .rs 等）；name 严控在 35 字以内（英文 <= 60 chars）；summary 严控在 60 字以内（英文 <= 100 chars，仅陈述教学意图与模块核心职责，严禁长篇展开或写小作文）；',
        '7. 各章 targetPaths 必须以不同分区为主——仅第 1 章允许指向仓库根/README,其余章禁止全部指向同一分区;hot 高的分区优先安排核心章;',
        '8. 每章标注 phase(入门/进阶/实战);骨架未覆盖的分区不必强塞章节;',
        ...(blueprintSection
          ? [
              '9. 导师级蓝图遵从（CRITICAL）：章节与认知模块规划必须严格遵循下方 [Curriculum Blueprint] 的主线立意与认知进阶阶段（Cognitive Progression Phases）；核心模块与章节必须优先覆盖聚焦模块（Spotlight Modules），坚决弱化或过滤剪枝模块（Pruned Modules）；',
              `10. 全部文字使用 ${targetLanguage};直接输出 JSON,无任何思考过程或多余说明,结构如下:`,
            ]
          : [`9. 全部文字使用 ${targetLanguage};直接输出 JSON,无任何思考过程或多余说明,结构如下:`]),
      ];
      const briefPrefix = isFaithful
        ? ''
        : isCheatsheet
          ? cheatsheetBookBriefExampleObject
          : bookBriefExampleObject;
      const fullRepoExample = isFaithful
        ? '{"curriculumMode":"matrix","chapters":[{"moduleTitle":"模块 1: 架构全景与环境准备","name":"第 1 章: 仓库全景与认知地图","summary":"系统全貌与环境准备","targetPaths":["README.md"],"phase":"入门","drillDown":false},{"moduleTitle":"模块 1: 架构全景与环境准备","name":"第 2 章: 核心源码分层与运行入口","summary":"核心分层架构","targetPaths":["src"],"phase":"入门","drillDown":false},{"moduleTitle":"模块 2: 核心引擎与扩展系统","name":"第 3 章: 引擎核心剖析","summary":"核心算法与状态调度","targetPaths":["packages/core"],"phase":"进阶","drillDown":false}],"needRollup":["仅当需补充子树骨架时输出(≤3 个路径,按优先级排序,超出仅前 3 个被采纳),否则省略"]}'
        : '{"curriculumMode":"matrix",' +
          briefPrefix +
          '"chapters":[{"moduleTitle":"模块 1: 全局主线与快速切入","name":"第 1 章: 仓库能力地图与最小入口","summary":"立出全书主线、支柱图谱与研读坐标","targetPaths":["README.md"],"phase":"入门","drillDown":false,"chapterRole":"opening_thesis","thesisRole":"确立视角与全书支柱坐标"},{"moduleTitle":"模块 1: 核心机制与主干路径","name":"第 2 章: 核心模块与运行主干","summary":"沿主干拆解核心支柱","targetPaths":["src"],"phase":"进阶","drillDown":false,"chapterRole":"core_dissection","thesisRole":"展开核心模块与关键机制"},{"moduleTitle":"模块 2: 综合收束与实战边界","name":"第 3 章: 跨模块回执与权衡边界","summary":"按核心支柱纵向收束全书","targetPaths":["packages/core"],"phase":"实战","drillDown":false,"chapterRole":"closing_synthesis","thesisRole":"纵向收束全书证据与适用边界"}],"needRollup":["仅当需补充子树骨架时输出(≤3 个路径,按优先级排序,超出仅前 3 个被采纳),否则省略"]}';
      if (hasIntent) {
        lines.push('输出范例（full_repo 全仓模式，严禁输出 focusFiles 字段）:');
        lines.push(fullRepoExample);
        lines.push('输出范例（thematic_slice 目标域独立重构模式，由 bookBrief 核心支柱反向派生分卷、收敛章节与命题式标题）:');
        const thematicExample = isFaithful
          ? '{"curriculumMode":"matrix","intentMode":"thematic_slice","chapters":[{"moduleTitle":"模块 1: CLI 入口与 Agent 启动链路","name":"第 1 章: CLI 命令解析与运行时上下文初始化","summary":"剖析命令行入口参数解析与 Agent 实例化链路","targetPaths":["apps/cli"],"phase":"入门","drillDown":false},{"moduleTitle":"模块 1: CLI 入口与 Agent 启动链路","name":"第 2 章: Agent 核心抽象与消息流转状态机","summary":"拆解对话循环、上下文窗口与消息调度机制","focusFiles":["apps/examples/cli-agent/src/index.ts"],"phase":"进阶","drillDown":false},{"moduleTitle":"模块 2: 多智能体编排与工具调用实战","name":"第 3 章: 工具注册协议与执行回调闭环","summary":"深入工具定义、权限校验与执行结果回填链路","focusFiles":["apps/examples/code-review/src/index.ts"],"phase":"进阶","drillDown":false},{"moduleTitle":"模块 2: 多智能体编排与工具调用实战","name":"第 4 章: 多智能体任务编排与协作路由","summary":"剖析多 Agent 角色分工与子任务派发机制","targetPaths":["apps/examples"],"phase":"实战","drillDown":false}]}'
          : '{"curriculumMode":"matrix","intentMode":"thematic_slice",' +
            briefPrefix +
            '"chapters":[{"moduleTitle":"模块 1: 视角维度一（由核心支柱派生）","name":"第 1 章: 立论坐标：从最小入口读懂核心设计取舍","summary":"用代表性入口文件立出全书主线、支柱图谱与研读坐标","targetPaths":["apps/cli"],"phase":"入门","drillDown":false,"chapterRole":"opening_thesis","thesisRole":"确立视角主线与核心支柱坐标"},{"moduleTitle":"模块 1: 视角维度一（由核心支柱派生）","name":"第 2 章: 命题一落地：状态边界如何在主循环中收敛","summary":"对比常见冗余写法，拆解主循环的最小状态抽象与取舍","focusFiles":["apps/examples/cli-agent/src/index.ts"],"phase":"进阶","drillDown":false,"chapterRole":"core_dissection","thesisRole":"论证支柱一在主循环中的源码实现与代价"},{"moduleTitle":"模块 2: 视角维度二（由核心支柱派生）","name":"第 3 章: 命题二落地：用回调契约隔离工具扩展边界","summary":"剖析注册协议如何在零继承前提下保持扩展安全边界","focusFiles":["apps/examples/code-review/src/index.ts"],"phase":"进阶","drillDown":false,"chapterRole":"core_dissection","thesisRole":"论证支柱二的接口隔离与边界权衡"},{"moduleTitle":"模块 2: 视角维度二（由核心支柱派生）","name":"第 4 章: 纵向收束：跨模块回执与可迁移设计原则","summary":"按核心支柱汇总全书源码回执、代价账本与适用边界","targetPaths":["apps/examples"],"phase":"实战","drillDown":false,"chapterRole":"closing_synthesis","thesisRole":"按核心支柱纵向收束全书回执与权衡边界"}]}';
        lines.push(thematicExample);
      } else {
        lines.push(fullRepoExample);
      }
      if (blueprintSection) {
        lines.push('');
        lines.push('=== 导师级课程架构蓝图 (Curriculum Blueprint) ===');
        lines.push(blueprintSection);
      }
      lines.push('');
      lines.push('=== 目录骨架图 ===');
      lines.push(skeleton);
      if (planFeedback) {
        lines.push('');
        lines.push('=== 上次规划反馈(必须按反馈修正后重新输出完整 JSON) ===');
        lines.push(planFeedback);
      }
      if (Object.keys(rollups).length > 0) {
        lines.push('');
        lines.push('=== 补充子树骨架(上次请求的 needRollup 上卷) ===');
        for (const [p, sk] of Object.entries(rollups)) {
          lines.push(`--- ${p} ---`);
          lines.push(String(sk ?? ''));
        }
      }
      if (hasIntent && previousOutline) {
        lines.push('');
        lines.push('=== 上一版大纲参考坐标（仅作章节序号指代解析字典，严禁在旧大纲上直接删减剩 2~3 章） ===');
        lines.push(previousOutline);
        lines.push('坐标解析与重构规则：若用户意图提及“第 X 章”（如“移除第 4、7 章”“保留并深化第 5、6 章”“结合第 1 章”），先对照上方参考坐标还原其真实源码目录与技术主题，剔除被移除的模块，再按体量守恒规则围绕目标主题从零重新规划完整的章节体系！');
      }
      const sandwich = assembleSandwichDirective(customPrompt, '资深技术教程架构师', [
        `必须且仅能使用 ${targetLanguage} 输出全部文字（语言契约）`,
        '直接输出纯 JSON 对象（格式死锁）：无思考过程、无解释、无 markdown 围栏',
        'targetPaths 必须逐字来自骨架图：虚构路径一票否决，RealPaths 求交装甲会静默剔除任何幻觉路径',
        '章节名称必须紧扣本视角命题与真实代码载体，严禁使用“门面契约/领域模型”等抽象架构分类词，严禁末尾带括号罗列符号清单，严禁出现 .py/.ts/.go 等代码文件扩展名',
        '若沙盒意图含时间预算（如「一天看完」「浓缩为 N 课时」），以该预算压制章节数（极速通关最低可至 3 核心章）',
        '若沙盒意图指定侧重目录，优先将其置于前序核心章节',
        '专题聚焦重构（thematic_slice）必须排除与用户主题无关的目录，并以视角收敛为先：围绕用户指定的核心承载物自然成章，既不简单删成 2~3 章残缺骨架，也不为凑章数强行拉入未点名的旁支模块',
        'focusFiles 必须逐字来自骨架图中的符号索引与文件清单：虚构路径一票否决，RealPaths 求交装甲会静默剔除任何幻觉路径',
        ...(isCheatsheet
          ? ['速查手册模式（cheatsheet）：规划重点为安装上手、核心公开 API/CLI、配置表与常见用法示例（Outside-In），避免纯内部底层源码章']
          : []),
      ]);
      if (sandwich) {
        lines.push('');
        lines.push(sandwich);
      }

      return lines.join('\n');
    },
    source: 'outline-plan',
    keyOrigin: 'user',
    priority: 'interactive',
    temperature: 0.3,
    maxTokens: OUTLINE_MAX_TOKENS,
    thinkingPolicy: { kind: 'adaptive', defaultLevel: 'light' },
    timeoutMs: 120_000,
  },
};
