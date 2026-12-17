import { z } from 'zod';
import { PromptRegistry } from '@/lib/prompt-registry';
import { RelayTranscriptionSchema } from '@/lib/schemas/relay-contract';
import { chapterMapSchema } from '@/engine/chapter-map';
import {
  formatStylePackForDocEnhance,
  formatStylePackForProsePolish,
  resolveStylePackForLesson,
} from '@/lib/style-pack';
import { learnerArchetypeFocus, type LlmGatewayPurpose } from './types';
import {
  teachingBriefSchema,
  normalizeTeachingBrief,
  curriculumBlueprintSchema,
  normalizeCurriculumBlueprint,
  renderLessonPlan,
  isCheatsheetStyle,
  isFaithfulStyle,
  TEACHING_BRIEF_HEADER,
  STALE_REWRITE_CONTRACT_GUARD,
  CHEATSHEET_PEDAGOGY_COMPILER_DIRECTIVE,
  CHEATSHEET_CURRICULUM_DIRECTIVE,
  SLOT_MENU_HEADER,
  type TeachingBrief,
} from './meta-briefs';

const THINKING_ADVICE_COMPILER_FALLBACK =
  'Also include optional "thinkingAdvice": {"level": "off"|"light"|"deep", "reason": "<=120 chars"} judging how much reasoning the downstream generator needs ("deep" for complex invariants/trade-offs/custom angles/synthesis, "light" for normal code chapters, "off" for simple reference/cheatsheet/config).';

const samplerTopicQuerySchema = z.object({
  topic: z.string().min(1).max(80).describe('用户自定义角度中明确要求精读的单个核心主题/模块名'),
  fileHints: z
    .array(z.string().min(1).max(120))
    .max(8)
    .optional()
    .describe('该主题最可能对应的主源码文件名、前缀或路径线索（优先一等源码 src/core/internal/lib，例如 ["ae.c", "ae.h", "ae_epoll.c"] 或 ["object.c", "object.h"]）'),
  symbolHints: z
    .array(z.string().min(1).max(80))
    .max(8)
    .optional()
    .describe('该主题的关键类型/结构体/函数符号名线索（例如 ["redisObject", "robj", "aeMain"]）'),
});

const outlineSamplerSchema = z.object({
  architectureArchetype: z
    .string()
    .describe('系统架构类型，例如 game_engine, compiler, web_framework, cli_tool, monorepo, library, microservice'),
  subsystemCount: z
    .number()
    .int()
    .describe('识别出的核心子系统/功能分区数量'),
  needFiles: z
    .array(z.string())
    .min(1)
    .max(25)
    .describe('AI 自主挑选的、必须获取源码 AST 以准确设计大纲的核心入口和门面文件路径列表（最多 25 个）'),
  includeTopics: z
    .array(samplerTopicQuerySchema)
    .max(10)
    .optional()
    .describe('当存在用户自定义聚焦意图时，将其拆解为结构化正向主题与文件/符号检索线索；无自定义意图时省略'),
  excludeHints: z
    .array(z.string().min(1).max(80))
    .max(16)
    .optional()
    .describe('当用户明确要求跳过/排除某些模块、工具、CLI、集群或外部依赖目录时，输出简短路径/词干排除线索（如 ["cli", "benchmark", "cluster", "deps"]）；无排除要求时省略'),
});

export const conceptEdgesSchema = z.object({
  edges: z.array(
    z.object({
      fromConcept: z.string().describe('前置/来源概念名（必须来自上方概念清单）'),
      toConcept: z.string().describe('目标概念名（必须来自上方概念清单）'),
      type: z.enum(['prerequisite', 'related', 'part_of']).describe('prerequisite=前置知识；related=相关；part_of=组成部分'),
      weight: z.number().min(0).max(1).describe('关系强度 0-1'),
      evidence: z.string().max(300).describe('从文档摘录的证据句（简短，中文）'),
    }),
  ).max(40),
});

export const PEDAGOGY_AND_TRANSCRIPTION_PURPOSES: Record<string, LlmGatewayPurpose> = {
  outline_sampler_v1: {
    kind: 'structured',
    schema: outlineSamplerSchema,
    compile: async (variables) => {
      // Empty/unknown depth, archetype, and intent omit optional rules to keep default prompts byte-clean.
      const prefix = typeof variables.prefix === 'string' && variables.prefix.trim() ? variables.prefix.trim() : '';
      const depth = typeof variables.teachingDepth === 'string' ? variables.teachingDepth.trim().toLowerCase() : '';
      const archetype = typeof variables.learnerArchetype === 'string' ? variables.learnerArchetype.trim() : '';
      const archetypeFocus = learnerArchetypeFocus(archetype);
      const { sanitizePromptText, USER_INTENT_MAX_CHARS } = await import('@/lib/prompt-safety');
      const intent = sanitizePromptText(String(variables.customPrompt ?? ''), { maxChars: USER_INTENT_MAX_CHARS }).trim();
      const stylePresetRule = isCheatsheetStyle(variables.stylePreset)
        ? '   - 速查手册模式（cheatsheet）：采用从外到内（Outside-In）使用者视角，优先挑选 README、包配置/构建清单（Cargo.toml/package.json/pyproject.toml/go.mod）、examples/demo 实战示例代码、CLI/公共 API 门面入口，刻意过滤深层内部引擎/求解器实现与内部测试；\n'
        : '';
      const compiled = await PromptRegistry.getCompiledPrompt('outline_sampler_v1', {
        skeleton: String(variables.skeleton ?? ''),
        readme: String(variables.readme ?? '').slice(0, 3000),
        prefixScopeRule: prefix
          ? `   - 本次导入作用域被限制在子卷目录: "${prefix}"，请仅在 "${prefix}" 作用域内挑选核心文件；\n`
          : '',
        stylePresetRule,
        teachingDepthRule:
          depth === 'overview'
            ? '   - 教学深度为 overview：优先各模块对外门面 API、程序入口与示例配置文件，过滤深层内部实现；\n'
            : depth === 'deep'
            ? '   - 教学深度为 deep：优先核心状态机、调度引擎、编译器 Pass、核心数据结构与并发控制等深层实现文件；\n'
            : '',
        archetypeRule: archetypeFocus
          ? `   - 学习者画像为 ${archetype}：${archetypeFocus}——抽样文件应支撑该叙事侧重；\n`
          : '',
        customPromptRule: intent
          ? `   - 用户侧重意图："${intent}"——允许打破跨子系统均匀配额，将抽样名额集中分配给最可能承载用户关注主题的**一等主源码文件**（除非用户明确点名第三方库，否则优先 src/core/internal/lib 等主源码而非 deps/vendor/third_party）；同时必须输出结构化的 includeTopics（将用户点名的每个核心模块/机制拆成独立条目，给出精确 fileHints 与 symbolHints，含 2 字母模块名如 ae→ae.c/ae.h 及别名映射如 robj→object.c/object.h/redisObject）与 excludeHints（把用户要求跳过的 CLI、脚本、集群、外围工具等放入排除列表，严禁把被跳过的模块选进 needFiles）；\n`
          : '',
      });
      if (stylePresetRule && !compiled.compiledPrompt.includes(stylePresetRule.trim())) {
        return `${compiled.compiledPrompt}\n${stylePresetRule}`;
      }
      return compiled.compiledPrompt;
    },
    source: 'outline-sampler',
    keyOrigin: 'user',
    priority: 'interactive',
    temperature: 0.1,
    maxTokens: 2500,
    thinkingPolicy: { kind: 'adaptive', defaultLevel: 'off' },
    timeoutMs: 22_000,
  },
  mcp_concept_edges: {
    kind: 'structured',
    schema: conceptEdgesSchema,
    compile: async (variables) => {
      const compiled = await PromptRegistry.getCompiledPrompt('mcp_concept_edges', {
        conceptList: String(variables.conceptList ?? ''),
        contextText: String(variables.contextText ?? ''),
      });
      return compiled.compiledPrompt;
    },
    source: 'llm-edges',
    keyOrigin: 'user',
    priority: 'batch',
    thinkingPolicy: { kind: 'adaptive', defaultLevel: 'off' },
  },
  chapter_pedagogy_compiler: {
    kind: 'structured',
    schema: teachingBriefSchema,
    normalizeOutput: normalizeTeachingBrief,
    compile: async (variables) => {
      const { sanitizePromptText, USER_INTENT_MAX_CHARS } = await import('@/lib/prompt-safety');
      const architectureSkeleton = typeof variables.architectureSkeletonSection === 'string' && variables.architectureSkeletonSection.trim()
        ? variables.architectureSkeletonSection.trim()
        : '';
      const chapterIndex = variables.chapterIndex && Number(variables.chapterIndex) > 0
        ? Number(variables.chapterIndex)
        : 1;
      const totalChapters = variables.totalChapters && Number(variables.totalChapters) > 0
        ? Number(variables.totalChapters)
        : chapterIndex;
      const isOpeningChapter =
        variables.isOpeningChapter === true ||
        String(variables.isOpeningChapter).toLowerCase() === 'true' ||
        (chapterIndex === 1 && totalChapters > 1);
      const isFinalChapter = variables.isFinalChapter === true || String(variables.isFinalChapter).toLowerCase() === 'true' || chapterIndex >= totalChapters;
      const nextChapterTitle = typeof variables.nextChapterTitle === 'string' && variables.nextChapterTitle.trim()
        ? sanitizePromptText(variables.nextChapterTitle.trim())
        : '';
      const chapterOutline = typeof variables.chapterOutlineSection === 'string' && variables.chapterOutlineSection.trim()
        ? sanitizePromptText(variables.chapterOutlineSection.trim())
        : '';
      const upstreamTerminology = typeof variables.upstreamTerminologySection === 'string' && variables.upstreamTerminologySection.trim()
        ? variables.upstreamTerminologySection.trim()
        : '';
      const intent = sanitizePromptText(String(variables.customPrompt ?? ''), { maxChars: USER_INTENT_MAX_CHARS }).trim();
      const customPromptRule = intent
        ? `[PRIMARY CUSTOM ANGLE CONTRACT — 第一叙事视角]\n用户自定义聚焦意图："${intent}"\n- 本章的 pedagogicalArc、核心心智模型、Mermaid 图表策略与 narrativeGuidelines 必须以该自定义视角为**第一主轴**（而非套用常规机制科普模板再在结尾贴口号）；\n- 每一个教学台阶都必须明确规划对应的真实源码证据（具体结构体/函数/命名/边界取舍）与可验证结论，若用户要求对比或提炼设计原则，必须指定结合本章真实源码的非玩具级工程对照。\n`
        : '';
      const isCheatsheet = isCheatsheetStyle(variables.stylePreset);
      const isFaithful = isFaithfulStyle(variables.stylePreset);
      const stylePresetSection = isCheatsheet ? `\n${CHEATSHEET_PEDAGOGY_COMPILER_DIRECTIVE}\n` : '';
      const slotMenuText = String(variables.slotMenuSection ?? '').trim();
      const executionSpineText = typeof variables.executionSpineSection === 'string' ? variables.executionSpineSection.trim() : '';
      const intentBriefText = typeof variables.intentBriefSection === 'string' ? variables.intentBriefSection.trim() : '';
      // Every non-faithful preset (including cheatsheet) inherits the unified bookBrief compiled for its active lens.
      const bookBriefText = !isFaithful && typeof variables.bookBriefSection === 'string'
        ? variables.bookBriefSection.trim()
        : '';
      const compiled = await PromptRegistry.getCompiledPrompt('chapter_pedagogy_compiler', {
        chapterIndex,
        totalChapters,
        isOpeningChapter: isOpeningChapter ? 'true' : 'false',
        isFinalChapter: isFinalChapter ? 'true' : 'false',
        nextChapterTitle: nextChapterTitle || '(none - this is the final chapter)',
        chapterOutlineSection: chapterOutline ? `\n${chapterOutline}\n` : '',
        chapterTitle: sanitizePromptText(String(variables.chapterTitle ?? '')),
        chapterDescription: sanitizePromptText(String(variables.chapterDescription ?? '')),
        targetLanguage: String(variables.targetLanguage ?? 'zh'),
        stylePresetSection,
        architectureSkeletonSection: architectureSkeleton
          ? `\n[ARCHITECTURE TOPOLOGY SKELETON (Ground Truth Call Flow & Dependencies)]\n${architectureSkeleton}\n`
          : '',
        filesSummary: String(variables.filesSummary ?? ''),
        slotMenuSection: slotMenuText,
        customPromptRule,
      });
      // Append omitted sections deterministically when DB-hosted templates lack newer placeholders.
      let promptText = compiled.compiledPrompt;
      if (isCheatsheet && !promptText.includes(CHEATSHEET_PEDAGOGY_COMPILER_DIRECTIVE)) {
        promptText += `\n\n${CHEATSHEET_PEDAGOGY_COMPILER_DIRECTIVE}\n`;
      }
      if (chapterOutline && !promptText.includes(chapterOutline)) {
        promptText += `\n\n${chapterOutline}\n`;
      }
      if (upstreamTerminology && !promptText.includes(upstreamTerminology)) {
        promptText += `\n\n${upstreamTerminology}\n`;
      }
      if (executionSpineText && !promptText.includes(executionSpineText)) {
        promptText += `\n\n${executionSpineText}\n`;
      }
      if (intentBriefText && !promptText.includes(intentBriefText)) {
        promptText += `\n\n${intentBriefText}\n`;
      }
      if (bookBriefText && !promptText.includes(bookBriefText)) {
        promptText += `\n\n${bookBriefText}\n`;
      }
      if (!promptText.includes('thinkingAdvice')) {
        promptText += `\n${THINKING_ADVICE_COMPILER_FALLBACK}\n`;
      }
      if (slotMenuText && !promptText.includes(slotMenuText)) {
        promptText += `\n\n${SLOT_MENU_HEADER}\n${slotMenuText}\n`;
      }
      if (customPromptRule && !promptText.includes(customPromptRule)) {
        return `${promptText}\n=== 用户聚焦意图(教学叙事必须对齐) ===\n- ${customPromptRule.trim()}\n`;
      }
      return promptText;
    },
    source: 'transcription',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.2,
    thinkingPolicy: { kind: 'adaptive', defaultLevel: 'light' },
  },
  outline_curriculum_compiler: {
    kind: 'structured',
    schema: curriculumBlueprintSchema,
    normalizeOutput: normalizeCurriculumBlueprint,
    compile: async (variables) => {
      const { sanitizePromptText, USER_INTENT_MAX_CHARS } = await import('@/lib/prompt-safety');
      const isCheatsheet = isCheatsheetStyle(variables.stylePreset);
      const stylePresetSection = isCheatsheet ? `\n${CHEATSHEET_CURRICULUM_DIRECTIVE}\n` : '';
      const compiled = await PromptRegistry.getCompiledPrompt('outline_curriculum_compiler', {
        map: String(variables.map ?? variables.skeleton ?? ''),
        customPrompt: sanitizePromptText(String(variables.customPrompt ?? ''), { maxChars: USER_INTENT_MAX_CHARS }),
        targetLanguage: String(variables.targetLanguage ?? 'zh-CN'),
        pacing: String(variables.pacing ?? 'normal'),
        teachingDepth: String(variables.teachingDepth ?? 'standard'),
        learnerArchetype: String(variables.learnerArchetype ?? 'architecture_overview'),
        stylePresetSection,
      });
      let promptText = compiled.compiledPrompt;
      if (isCheatsheet && !promptText.includes(CHEATSHEET_CURRICULUM_DIRECTIVE)) {
        promptText = `${promptText}\n\n${CHEATSHEET_CURRICULUM_DIRECTIVE}\n`;
      }
      if (!promptText.includes('thinkingAdvice')) {
        promptText = `${promptText}\n${THINKING_ADVICE_COMPILER_FALLBACK}\n`;
      }
      return promptText;
    },
    source: 'indexer',
    keyOrigin: 'user',
    priority: 'interactive',
    temperature: 0.2,
    thinkingPolicy: { kind: 'adaptive', defaultLevel: 'light' },
  },
  code_chapter_lesson: {
    kind: 'text',
    source: 'tutor_explanation',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.2,
    // Reserve headroom for reasoning + long-form MDX so thinking-enabled models do not hit 16k length truncation.
    maxTokens: 32768,
    thinkingPolicy: { kind: 'adaptive', defaultLevel: 'off', binaryLightFallback: 'off' },
    metaCompiler: {
      metaPurpose: 'chapter_pedagogy_compiler',
      briefSchema: teachingBriefSchema,
      timeoutMs: 30000,
      shouldCompile: (variables) => {
        if (variables.skipMetaCompiler === true) return false;
        if (typeof variables.teachingBriefSection === 'string' && variables.teachingBriefSection.trim().length > 0) {
          return false;
        }
        return true;
      },
      prepareMetaVariables: (variables) => ({
        chapterIndex: variables.chapterIndex,
        totalChapters: variables.totalChapters,
        isOpeningChapter: variables.isOpeningChapter,
        isFinalChapter: variables.isFinalChapter,
        nextChapterTitle: variables.nextChapterTitle,
        chapterOutlineSection: variables.chapterOutlineSection,
        upstreamTerminologySection: variables.upstreamTerminologySection,
        chapterTitle: variables.chapterTitle,
        chapterDescription: variables.chapterDescription,
        targetLanguage: variables.targetLanguage,
        architectureSkeletonSection: variables.architectureSkeletonSection,
        executionSpineSection: variables.executionSpineSection,
        intentBriefSection: variables.intentBriefSection,
        filesSummary: variables.filesSummary,
        slotMenuSection: variables.slotMenuText,
        bookBriefSection: variables.bookBriefSection,
        chapterRole: variables.chapterRole,
        evidencePreference: variables.evidencePreference,
        customPrompt: variables.customPrompt ?? variables.styleDirective,
        stylePreset: variables.stylePreset,
      }),
      injectBrief: (brief: TeachingBrief | null, variables) => {
        if (!brief) {
          return {
            variables: {
              ...variables,
              teachingBriefSection: '',
            },
          };
        }

        const arcLines = brief.pedagogicalArc.map((step, idx) => `  ${idx + 1}. ${step}`).join('\n');
        const plan = renderLessonPlan(brief, variables);
        const briefBlock = [
          TEACHING_BRIEF_HEADER,
          `- Persona: ${brief.persona}`,
          `- Core Mental Model: ${brief.mentalModel}`,
          `- Pedagogical Arc:`,
          arcLines,
          `- Mermaid Diagram Strategy: Type="${brief.mermaidStrategy.diagramType}", Focus="${brief.mermaidStrategy.focus}"`,
          `- Critical Gotcha / Learner Trap: ${brief.learnerTrap}`,
          `- Narrative & Tone Guidelines: ${brief.narrativeGuidelines}`,
          ...(plan ? ['', ...plan.lines] : []),
        ].join('\n');

        return {
          variables: {
            ...variables,
            teachingBriefSection: `\n${briefBlock}\n`,
          },
          briefState: plan && plan.slotCount > 0 ? 'plan' : 'arc',
          ...(brief.thinkingAdvice ? { thinkingAdvice: brief.thinkingAdvice } : {}),
        };
      },
    },
    compile: async (variables) => {
      const { sanitizePromptText } = await import('@/lib/prompt-safety');
      const { buildStyleDirective } = await import('@/lib/transcription-presets');

      const depthRaw = typeof variables.teachingDepth === 'string' && variables.teachingDepth.trim()
        ? variables.teachingDepth.trim().toLowerCase()
        : 'standard';
      const depth = depthRaw === 'deep' ? 'deep' : depthRaw === 'overview' ? 'overview' : 'standard';
      const depthDesc = depth === 'overview'
        ? '- overview: High-level architectural focus, public APIs only, 1 Mermaid diagram.'
        : depth === 'deep'
            ? '- deep: Every core mechanism is traced through its real source (edge cases, concurrency, failure modes) with explicit design trade-off discussion and Mermaid flowcharts; sibling helper inventories, internal state types and constants are taught inside deep-dive blocks, never listed in mainline prose.'
        : '- standard: Balanced narrative with core code snippets as evidence, intuitive Mermaid architectural pipeline diagrams, key design callouts.';

      let cleanStyle = '';
      if (typeof variables.styleDirective === 'string' && variables.styleDirective.trim()) {
        cleanStyle = sanitizePromptText(variables.styleDirective.trim());
      } else if (typeof variables.stylePreset === 'string' || typeof variables.customPrompt === 'string') {
        const directive = buildStyleDirective(
          typeof variables.stylePreset === 'string' ? variables.stylePreset : null,
          typeof variables.customPrompt === 'string' ? variables.customPrompt : null,
        );
        cleanStyle = directive.trim() ? sanitizePromptText(directive.trim()) : '';
      }

      const cognitiveScaffold = typeof variables.cognitiveScaffold === 'string' && variables.cognitiveScaffold.trim()
        ? variables.cognitiveScaffold.trim()
        : '';
      const architectureSkeleton = typeof variables.architectureSkeletonSection === 'string' && variables.architectureSkeletonSection.trim()
        ? variables.architectureSkeletonSection.trim()
        : '';
      const upstreamTerminology = typeof variables.upstreamTerminologySection === 'string' && variables.upstreamTerminologySection.trim()
        ? variables.upstreamTerminologySection.trim()
        : '';
      const groundingFeedback = typeof variables.groundingFeedback === 'string' && variables.groundingFeedback.trim()
        ? variables.groundingFeedback.trim()
        : '';

      const moduleDirectories = Array.isArray(variables.moduleDirectories)
        ? variables.moduleDirectories.join(', ')
        : (typeof variables.moduleDirectories === 'string' ? variables.moduleDirectories : '');

      const targetLang = typeof variables.targetLanguage === 'string' && variables.targetLanguage.trim()
        ? variables.targetLanguage.trim()
        : 'zh';

      const chapterIndex = variables.chapterIndex && Number(variables.chapterIndex) > 0
        ? Number(variables.chapterIndex)
        : 1;
      const totalChapters = variables.totalChapters && Number(variables.totalChapters) > 0
        ? Number(variables.totalChapters)
        : chapterIndex;
      const isOpeningChapter =
        variables.isOpeningChapter === true ||
        String(variables.isOpeningChapter).toLowerCase() === 'true' ||
        (chapterIndex === 1 && totalChapters > 1);
      const isFinalChapter = variables.isFinalChapter === true || String(variables.isFinalChapter).toLowerCase() === 'true' || chapterIndex >= totalChapters;
      const nextChapterTitle = typeof variables.nextChapterTitle === 'string' && variables.nextChapterTitle.trim()
        ? sanitizePromptText(variables.nextChapterTitle.trim())
        : '';

      const chapterOutline = typeof variables.chapterOutlineSection === 'string' && variables.chapterOutlineSection.trim()
        ? sanitizePromptText(variables.chapterOutlineSection.trim())
        : '';

      const isCheatsheet = isCheatsheetStyle(variables.stylePreset);
      const isFaithful = isFaithfulStyle(variables.stylePreset);
      const promptKey = isCheatsheet ? 'cheatsheet_chapter_author' : 'pedagogy_rewrite';
      const hasCustomPrompt = typeof variables.customPrompt === 'string' && variables.customPrompt.trim().length > 0;
      // Unified bookBrief applies to all non-faithful presets (including cheatsheet); counterfactual contrast & deep-dive
      // essay enforcement still stay off for cheatsheet to preserve its Outside-In concise reference tone.
      const bookBriefText = !isFaithful && typeof variables.bookBriefSection === 'string'
        ? variables.bookBriefSection.trim()
        : '';
      const contractReference = bookBriefText ? ' and [BOOK-LEVEL NARRATIVE CONTRACT] above' : '';
      const customAngleEnforcement = hasCustomPrompt && !isCheatsheet
        ? '\n- PRIMARY LENS ENFORCEMENT: Treat the user custom angle' + contractReference + ' as the chapter\'s governing analytical lens throughout every major section (NOT a decorative intro/outro tag). Structure each major design discussion like a master teacher: stage the real engineering tension / why a naive approach breaks -> dissect the author\'s concrete source mechanism -> explain WHY it works at first principles -> close with its cost and when NOT to copy it. Anchor every thesis, verdict, or contrast in concrete quoted source code from this chapter (`[CONTRACT]` type/struct/header definitions and `[SPINE]` execution functions). When contrasting a common implementation against this codebase\'s choice, you MAY include one short illustrative snippet, labeled as illustrative on its first comment line (e.g. `// 常见写法（示意）`) and carrying NO `[File N]` handle, immediately adjacent to the real `[File N#symbol]` source slot so readers see concrete differences instead of abstract slogans.'
        : '';
      const dualSidedTradeoffDirective = !isCheatsheet
        ? '\n- DUAL-SIDED TRADE-OFF LEDGER & LANGUAGE FACT DISCIPLINE: For each core design choice in the current codebase, state BOTH the concrete physical gain it wins AND the real engineering cost, invariant burden, or applicability boundary where you should NOT copy this pattern—grounded strictly in present source code and author notes (avoid one-sided praise). Never overstate language-level guarantees (e.g. in C, a bare `typedef` alias does NOT trigger a hard nominal compiler error on implicit narrowing; verify exact bit masks, return conventions, and macro expansions against the quoted source). Weave counterfactual failure consequences naturally into fluent prose—NEVER print raw prompt meta-labels like `【反事实推演】` in the lesson text.' +
          '\n- EXPLORABLE INTERACTIVE WIDGETS (OPTIONAL, MAX 1-2 PER CHAPTER): When a concrete mechanism genuinely benefits from hands-on interactive inspection, you MAY embed a strict valid JSON fenced block using one of these 3 exact fence languages (NEVER hand-write JSX for them; omit if plain prose/Mermaid is clearer):' +
          '\n  1) ```memory-layout``` for struct/packet/bit-field layouts & comparisons: {"title":"...","unit":"B"|"bit","variants":[{"label":"...","fields":[{"name":"...","type":"...","size":1,"kind":"meta"|"tag"|"payload"|"padding"|"pointer","pointer":"optional","note":"..."}]}],"sourceRef":{"file":"verified/path","symbol":"..."}}' +
          '\n  2) ```state-stepper``` for 2-6 step state-machine/rehash/scheduler transitions: {"title":"...","frames":[{"label":"...","summary":"...","highlight":"optional","states":[{"name":"...","value":"...","status":"idle"|"active"|"mutated"|"done"|"warn"}],"sourceRef":{"file":"verified/path","symbol":"..."}}]}' +
          '\n  3) ```tradeoff-matrix``` (ideal for closing_synthesis or architecture trade-offs): {"title":"...","rows":[{"decision":"...","gain":"...","cost":"...","avoidWhen":"...","sourceRef":{"file":"verified/path","symbol":"..."}}]}'
        : '';
      const combinedStyleBlock = [
        bookBriefText,
        cleanStyle
          ? `[TRANSCRIPTION STYLE]\n${cleanStyle}${customAngleEnforcement}${dualSidedTradeoffDirective}`
          : dualSidedTradeoffDirective
            ? `[TRANSCRIPTION STYLE]${dualSidedTradeoffDirective}`
            : '',
      ]
        .filter(Boolean)
        .join('\n\n');
      const compiled = await PromptRegistry.getCompiledPrompt(promptKey, {
        chapterIndex,
        totalChapters,
        isOpeningChapter: isOpeningChapter ? 'true' : 'false',
        isFinalChapter: isFinalChapter ? 'true' : 'false',
        nextChapterTitle: nextChapterTitle || '(none - this is the final chapter)',
        chapterTitle: sanitizePromptText(String(variables.chapterTitle ?? '')),
        chapterDescription: sanitizePromptText(String(variables.chapterDescription ?? '')),
        targetLanguage: targetLang,
        teachingDepth: depth.toUpperCase(),
        teachingDepthDescription: depthDesc,
        teachingBriefSection: typeof variables.teachingBriefSection === 'string' ? variables.teachingBriefSection : '',
        styleSection: combinedStyleBlock ? `\n${combinedStyleBlock}` : '',
        moduleDirectories: moduleDirectories || '(repository root)',
        cognitiveScaffoldSection: cognitiveScaffold ? `\n${cognitiveScaffold}\n` : '',
        architectureSkeletonSection: architectureSkeleton
          ? `\n[ARCHITECTURE TOPOLOGY SKELETON (Ground Truth Call Flow & Dependencies)]\n${architectureSkeleton}\n`
          : '',
        upstreamTerminologySection: upstreamTerminology ? `\n${upstreamTerminology}\n` : '',
        chapterOutlineSection: chapterOutline ? `\n${chapterOutline}\n` : '',
        groundingFeedbackSection: groundingFeedback ? `\n[FACT-GROUNDING CORRECTIONS — MANDATORY]\n${groundingFeedback}\n` : '',
        filesSummary: String(variables.filesSummary ?? ''),
      });
      // Append teachingBriefSection / deep-dive guard deterministically if stale DB templates omit placeholders.
      const briefSection = typeof variables.teachingBriefSection === 'string' ? variables.teachingBriefSection : '';
      let promptText = compiled.compiledPrompt;
      if (briefSection.includes(TEACHING_BRIEF_HEADER) && !promptText.includes(TEACHING_BRIEF_HEADER)) {
        promptText += `\n${briefSection}\n`;
      }
      if (!isCheatsheet && !promptText.includes('DEEP-DIVE BLOCK CONTRACT') && !promptText.includes('data-layer="deep"')) {
        promptText += `\n${STALE_REWRITE_CONTRACT_GUARD}\n`;
      }
      return promptText;
    },
  },
  code_slot_repair: {
    kind: 'text',
    compile: async (variables) => {
      const compiled = await PromptRegistry.getCompiledPrompt('code_slot_repair', {
        slotsContext: String(variables.slotsContext ?? ''),
        fileMenu: String(variables.fileMenu ?? ''),
      });
      return compiled.compiledPrompt;
    },
    source: 'tutor_explanation',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.0,
    maxTokens: 2500,
  },
  book_final_audit: {
    kind: 'text',
    compile: async (variables) => {
      const { sanitizePromptText } = await import('@/lib/prompt-safety');
      const rawAtlas = String(variables.existingAtlas ?? '').trim();
      const compiled = await PromptRegistry.getCompiledPrompt('book_final_audit', {
        chapterOutline: sanitizePromptText(String(variables.chapterOutline ?? '')),
        chaptersDigest: String(variables.chaptersDigest ?? ''),
        existingAtlas: rawAtlas ? `\n\n[EXISTING ATLAS SUBGROUPS (for overlapping files)]\n${rawAtlas}` : '',
      });
      return compiled.compiledPrompt;
    },
    source: 'tutor_explanation',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.0,
    maxTokens: 4000,
  },
  chapter_intro_repair: {
    kind: 'text',
    compile: async (variables) => {
      const { sanitizePromptText } = await import('@/lib/prompt-safety');
      const compiled = await PromptRegistry.getCompiledPrompt('chapter_intro_repair', {
        chapterOutline: sanitizePromptText(String(variables.chapterOutline ?? '')),
        chapterTitle: sanitizePromptText(String(variables.chapterTitle ?? '')),
        chapterIndex: String(variables.chapterIndex ?? '1'),
        totalChapters: String(variables.totalChapters ?? '1'),
        introSection: String(variables.introSection ?? ''),
        fixHint: String(variables.fixHint ?? ''),
        targetLanguage: String(variables.targetLanguage ?? 'zh'),
      });
      return compiled.compiledPrompt;
    },
    source: 'tutor_explanation',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.2,
    maxTokens: 3000,
  },
  chapter_code_enrich: {
    kind: 'text',
    compile: async (variables) => {
      const compiled = await PromptRegistry.getCompiledPrompt('chapter_code_enrich', {
        fileMenu: String(variables.fileMenu ?? ''),
        sectionTitles: String(variables.sectionTitles ?? ''),
        fixHint: String(variables.fixHint ?? ''),
      });
      return compiled.compiledPrompt;
    },
    source: 'tutor_explanation',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.0,
    maxTokens: 3000,
  },
  doc_transcribe_enhance_localize: {
    kind: 'text',
    compile: async (variables) => {
      const { buildStyleDirective } = await import('@/lib/transcription-presets');
      const { sanitizePromptText } = await import('@/lib/prompt-safety');
      const stylePreset = typeof variables.stylePreset === 'string' ? variables.stylePreset : null;
      const customPrompt = typeof variables.customPrompt === 'string' ? variables.customPrompt.trim() : '';
      const directive = buildStyleDirective(stylePreset);
      const activeStylePack = resolveStylePackForLesson(
        variables.stylePack ?? variables.stylePackId,
        stylePreset,
      );
      const stylePackBlock = activeStylePack ? formatStylePackForDocEnhance(activeStylePack) : '';
      const combinedStyleParts = [
        directive.trim() ? sanitizePromptText(directive.trim()) : '',
        stylePackBlock,
      ].filter(Boolean);
      const styleInstruction = combinedStyleParts.length > 0
        ? `\nUSER TRANSCRIPTION STYLE (refine tone and presentation only; never violate the integrity and format rules above):\n${combinedStyleParts.join('\n\n')}\n`
        : '';
      const customInstruction = customPrompt
        ? `\nUSER CUSTOM INSTRUCTION: ${sanitizePromptText(customPrompt)}\nYou MUST follow this instruction during enhancement and localization.`
        : '';
      const compiled = await PromptRegistry.getCompiledPrompt('mdx_enhance_localize', {
        targetLanguage: String(variables.targetLanguage ?? ''),
        condensationMode: String(variables.condensationMode ?? 'balanced'),
        styleInstruction,
        customInstruction,
        content: String(variables.content ?? ''),
      });
      return compiled.compiledPrompt;
    },
    source: 'transcription',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.1,
    maxTokens: 16000,
  },
  doc_translate: {
    kind: 'text',
    compile: async (variables) => {
      const customPrompt = typeof variables.customPrompt === 'string' ? variables.customPrompt.trim() : '';
      const customInstruction = customPrompt
        ? `\nUSER CUSTOM INSTRUCTION: ${customPrompt}\nYou MUST follow this instruction during translation.`
        : '';
      const compiled = await PromptRegistry.getCompiledPrompt('markdown_document_translation', {
        targetLanguage: String(variables.targetLanguage ?? ''),
        customInstruction,
        content: String(variables.content ?? ''),
      });
      return compiled.compiledPrompt;
    },
    source: 'transcription',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.1,
    maxTokens: 16000,
    thinkingPolicy: { kind: 'fixed', level: 'off' },
    fastLaneConcurrency: 8,
  },
  tutorial_mdx_translate: {
    kind: 'text',
    compile: async (variables) => {
      const targetLanguage = String(variables.targetLanguage ?? 'en').trim() || 'en';
      const content = String(variables.content ?? '');
      const glossary =
        typeof variables.glossary === 'string' && variables.glossary.trim()
          ? variables.glossary.trim()
          : '';
      const missingSlotsHint =
        typeof variables.missingSlotsHint === 'string' && variables.missingSlotsHint.trim()
          ? `\nRETRY CORRECTION (CODE SLOTS): Previous attempt omitted required slot marker(s): ${variables.missingSlotsHint.trim()}. You MUST copy EVERY [[__OG_CODE_SLOT_N__]] marker line verbatim.`
          : '';
      const structuralDriftHint =
        typeof variables.structuralDriftHint === 'string' && variables.structuralDriftHint.trim()
          ? `\nRETRY CORRECTION (STRUCTURE): ${variables.structuralDriftHint.trim()}`
          : '';
      return [
        `You are an expert technical translator and MDX editor. Perform a strict 1:1 faithful translation of the tutorial chapter below into natural, idiomatic ${targetLanguage} while preserving 100% of its structure, pedagogical sections, and interactive MDX components.`,
        '',
        'STRICT INVARIANTS (MUST FOLLOW EVERY ONE):',
        '1. PRESERVE EVERY CODE SLOT LINE VERBATIM: Every line containing `[[__OG_CODE_SLOT_N__]]` (for every index N) MUST appear verbatim on its own line in exact order. Never translate, modify, delete, duplicate, reorder, or wrap slot markers in code fences.',
        '2. KEEP CODE IDENTIFIERS & ANCHORS INTACT: Never alter `<CodeAnchor ... />` attributes (`path`, `lines`, `symbol`), URLs, hrefs, file paths, CLI flags, or inline `` `code` `` symbol names.',
        '3. PRESERVE JSX / MDX SYNTAX: Keep tag names, closing tags, and non-text props untouched (`type`, `href`, `data-layer="deep"` strictly literal). Translate human-readable prose, headings, lists, table cells, `<summary>...</summary>`, and readable JSX prop values (`title`, `subtitle`, `label`, `question`, `explanation`). If YAML frontmatter exists at the top, keep delimiters `---` and keys unchanged while translating string values like `title` or `description`.',
        '4. MERMAID DIAGRAMS: Keep `mermaid` fences syntactically valid; translate only human-language node labels/captions inside quotes or brackets (never rename node IDs, arrows, or directives), and quote labels containing parentheses or brackets.',
        '5. STRICT 1:1 TRANSLATION (ZERO DRIFT): Translate 1:1 paragraph-by-paragraph and section-by-section. Keep every `##` / `###` heading, `<CodeAnchor>`, Callout, list item, and `data-layer="deep"` block in exact order without summarizing, merging, or omitting anything. Never add `import`/`export` statements.',
        '6. OUTPUT FORMAT: Begin your response immediately with `===CONTENT_BEGIN===` on its own line followed directly by the translated MDX chapter. Never wrap the entire chapter in a markdown code fence.' +
          missingSlotsHint +
          structuralDriftHint,
        ...(glossary
          ? [
              '',
              'BOOK TERMINOLOGY GLOSSARY (keep recurring module and chapter names consistent across parallel chapters):',
              glossary,
            ]
          : []),
        '',
        '<source_mdx>',
        content,
        '</source_mdx>',
      ].join('\n');
    },
    source: 'transcription',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.1,
    maxTokens: 16000,
    thinkingPolicy: { kind: 'fixed', level: 'off' },
    fastLaneConcurrency: 8,
  },
  chapter_prose_polish: {
    kind: 'text',
    compile: async (variables) => {
      const { sanitizePromptText } = await import('@/lib/prompt-safety');
      const targetLanguage = String(variables.targetLanguage ?? 'zh').trim() || 'zh';
      const chapterTitle = sanitizePromptText(String(variables.chapterTitle ?? '')).trim();
      const content = String(variables.content ?? '');
      const activeStylePack = resolveStylePackForLesson(
        variables.stylePack ?? variables.stylePackId,
        variables.stylePreset,
      );
      const voiceProfile = activeStylePack ? formatStylePackForProsePolish(activeStylePack) : '';
      const missingSlotsHint =
        typeof variables.missingSlotsHint === 'string' && variables.missingSlotsHint.trim()
          ? `\nRETRY CORRECTION (LOCKED SLOTS): Previous attempt omitted required slot marker(s): ${variables.missingSlotsHint.trim()}. You MUST copy EVERY [[__OG_CODE_SLOT_N__]] marker line verbatim on its own line.`
          : '';
      const structuralDriftHint =
        typeof variables.structuralDriftHint === 'string' && variables.structuralDriftHint.trim()
          ? `\nRETRY CORRECTION (STRUCTURE): ${variables.structuralDriftHint.trim()}`
          : '';

      return [
        `You are a staff-level technical editor rewriting the prose of a ${targetLanguage} code tutorial chapter${chapterTitle ? ` ("${chapterTitle}")` : ''}.`,
        'The structural skeleton, factual claims, and frozen code/diagram/widget slots are already verified. Your mandate is a REAL prose edit—not a timid copy-edit—to eliminate LLM-generated tone across any model family while keeping continuous reading flow and scannability intact.',
        '',
        'HARD PRESERVATION INVARIANTS (NEVER VIOLATE):',
        '1. LOCKED SLOT LINES VERBATIM: Every `[[__OG_CODE_SLOT_N__]]` line is a frozen code block, Mermaid diagram, or interactive widget. Copy EVERY `[[__OG_CODE_SLOT_N__]]` line verbatim on its own line in exact order. NEVER wrap it in backticks or code fences, NEVER invent new fenced code blocks, and NEVER delete, duplicate, or reorder any slot.',
        '2. PRESERVE STRUCTURE & SCANNABILITY: Keep EVERY `##` and `###` heading, `<details data-layer="deep"><summary>...</summary>...</details>` block, `<CodeAnchor ... />` tag, Markdown table, `> [!WARNING]` / `> [!IMPORTANT]` alert marker, and scannable list intact. Tighten phrasing inside them freely, but NEVER drop headings/alerts/blocks and NEVER flatten clear multi-item lists into walls of prose.',
        '3. PRESERVE CONTINUOUS READING FLOW: Keep opening book/chapter orientation in place so first-time readers stay oriented, and keep concise 1-sentence forward causal handoffs between sections where the draft transitions cleanly.',
        '4. ZERO FACTUAL DRIFT: Preserve every file path, symbol name, inline `` `code` `` identifier, CLI flag, complexity bound, invariant, failure mode, and trade-off caveat verbatim in meaning. Never invent new symbols, unestablished analogies, or `<style>` tags.',
        '',
        'UNIVERSAL EDITORIAL AXIOMS (APPLY TO MAIN PROSE, LIST ITEMS, AND CALLOUT BODIES):',
        '1. INFORMATION-DELTA PRUNING (SHANNON TEST): Inspect every clause, lead-in, contrast framing, and closing line. If deleting it removes zero verifiable technical information (state transitions, invariants, failure modes, costs, or causal links), delete it or fold its concrete fact directly into the main sentence.',
        '2. EPISTEMIC STANCE SHIFT (OUTSIDE REVIEWER -> INSIDE PEER): Rewrite detached narrator/teacher/evaluator commentary—reader greetings, meta-narration about what the chapter will show, praising the design, rhetorical strawman contrasts ("not just X, but Y" / "not defensive X, rather Y"), and ceremonial summaries—into direct peer-engineer prose that states how the mechanism works, what physically breaks if a rule is violated, and what cost you pay. Naturalize any half-translated source-comment jargon into idiomatic ' + targetLanguage + '.',
        '3. INFORMATION-DRIVEN ASYMMETRIC CADENCE: Break uniform, symmetrical LLM rhythm. Let information weight drive sentence length—use crisp short sentences for verdicts and hard constraints, fuller clauses only for multi-step causality. Prefer active voice with concrete system subjects. Replace repetitive rhetorical dashes, mechanical three-part parallelisms, and textbook-style bolding of ordinary words with plain punctuation (periods, commas, parentheses) and selective emphasis.',
        ...(voiceProfile ? ['', voiceProfile] : []),
        '',
        'OUTPUT FORMAT:',
        `Begin your response immediately with \`===CONTENT_BEGIN===\` on its own line followed directly by the edited ${targetLanguage} MDX body. Never wrap the entire response in a markdown code fence and never add commentary before or after.` +
          missingSlotsHint +
          structuralDriftHint,
        '',
        '<draft_mdx>',
        content,
        '</draft_mdx>',
      ].join('\n');
    },
    source: 'transcription',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.4,
    maxTokens: 16000,
    thinkingPolicy: { kind: 'fixed', level: 'off' },
    fastLaneConcurrency: 8,
  },
  doc_translation_sample: {
    kind: 'text',
    compile: async (variables) => {
      const compiled = await PromptRegistry.getCompiledPrompt('doc_translation_sample', {
        targetLanguage: String(variables.targetLanguage ?? 'Chinese'),
        snippet: String(variables.snippet ?? ''),
      });
      return compiled.compiledPrompt;
    },
    source: 'transcription',
    keyOrigin: 'user',
    priority: 'interactive',
    temperature: 0,
    maxTokens: 256,
    thinkingPolicy: { kind: 'fixed', level: 'off' },
  },
  relay_transcription: {
    kind: 'structured',
    schema: RelayTranscriptionSchema,
    compile: async (variables) => {
      const compiled = await PromptRegistry.getCompiledPrompt('relay_transcription_envelope', {
        targetLanguage: String(variables.targetLanguage || '中文'),
        path: String(variables.path ?? ''),
        glossarySection: String(variables.glossarySection ?? ''),
        sourceRaw: String(variables.sourceRaw ?? ''),
      });
      return compiled.compiledPrompt;
    },
    source: 'transcription',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0,
    maxTokens: 16000,
    thinkingPolicy: { kind: 'adaptive', defaultLevel: 'off' },
    timeoutMs: 120_000,
  },
  doc_enhance: {
    kind: 'text',
    compile: async (variables) => {
      const { buildStyleDirective } = await import('@/lib/transcription-presets');
      const { sanitizePromptText } = await import('@/lib/prompt-safety');
      const stylePreset = typeof variables.stylePreset === 'string' ? variables.stylePreset : null;
      const directive = buildStyleDirective(
        stylePreset,
        typeof variables.customPrompt === 'string' ? variables.customPrompt : null,
      );
      const activeStylePack = resolveStylePackForLesson(
        variables.stylePack ?? variables.stylePackId,
        stylePreset,
      );
      const stylePackBlock = activeStylePack ? formatStylePackForDocEnhance(activeStylePack) : '';
      const combinedStyleParts = [
        directive.trim() ? sanitizePromptText(directive.trim()) : '',
        stylePackBlock,
      ].filter(Boolean);
      const styleInstruction = combinedStyleParts.length > 0
        ? `\nUSER TRANSCRIPTION STYLE (refine tone and presentation only; never violate the integrity and format rules above):\n${combinedStyleParts.join('\n\n')}\n`
        : '';
      const compiled = await PromptRegistry.getCompiledPrompt('mdx_enhancer', {
        condensationMode: String(variables.condensationMode ?? 'balanced'),
        styleInstruction,
        content: String(variables.content ?? ''),
      });
      return compiled.compiledPrompt;
    },
    source: 'transcription',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.1,
    maxTokens: 16000,
    thinkingPolicy: { kind: 'adaptive', defaultLevel: 'off' },
  },
  mdx_repair: {
    kind: 'text',
    compile: async (variables) => {
      const compiled = await PromptRegistry.getCompiledPrompt('mdx_repair', {
        compileError: String(variables.compileError ?? ''),
        mdxSource: String(variables.mdxSource ?? ''),
      });
      return compiled.compiledPrompt;
    },
    source: 'mdx-repair',
    keyOrigin: 'user',
    priority: 'batch',
    temperature: 0.0,
    maxTokens: 16000,
    thinkingPolicy: { kind: 'adaptive', defaultLevel: 'light' },
  },
  mermaid_resilience: {
    kind: 'text',
    compile: async (variables) => {
      const raw = String(variables.rawMermaid ?? variables.mermaidCode ?? '');
      const compiled = await PromptRegistry.getCompiledPrompt('mermaid_resilience', {
        rawMermaid: raw,
        mermaidCode: raw,
      });
      return compiled.compiledPrompt;
    },
    source: 'mermaid-resilience',
    keyOrigin: 'user',
    priority: 'interactive',
    temperature: 0.1,
    maxTokens: 2000,
    thinkingPolicy: { kind: 'adaptive', defaultLevel: 'off' },
  },
  chapter_map: {
    kind: 'structured',
    schema: chapterMapSchema,
    compile: async (variables) => {
      const compiled = await PromptRegistry.getCompiledPrompt('chapter_map_builder', {
        owner: String(variables.owner ?? ''),
        repo: String(variables.repo ?? ''),
        textRoot: String(variables.textRoot ?? '(repository root)'),
        docFiles: JSON.stringify(variables.docFiles ?? []),
        codeFiles: JSON.stringify(variables.codeFiles ?? []),
      });
      return compiled.compiledPrompt;
    },
    source: 'indexer',
    keyOrigin: 'user',
    priority: 'interactive',
    thinkingPolicy: { kind: 'adaptive', defaultLevel: 'off' },
  },
};
