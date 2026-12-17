import { describe, it, expect } from 'vitest';
import {
  DEFAULT_OFFICIAL_STYLE_PACK_ID,
  OFFICIAL_STYLE_PACKS,
  OFFICIAL_STYLE_PACK_PREVIEWS,
  STYLE_PACK_COMPILER_HEADER,
  STYLE_PACK_DOC_ENHANCE_HEADER,
  STYLE_PACK_WRITER_HEADER,
  clampVisualBudgetToQuota,
  formatStylePackForCompiler,
  getOfficialStylePackPreview,
  isStylePackDisabledForPreset,
  resolveCanonicalStylePackId,
  resolveStylePackForLesson,
  selectContrastiveAtoms,
  stylePackIRSchema,
} from '@/lib/style-pack';
import { lookupLlmPurpose, normalizeTeachingBrief, teachingBriefSchema } from '@/lib/llm-gateway/registry';
import { runLlmGatewayGenerate } from '@/lib/llm-gateway/service';

describe('StylePack IR & Meta-Compiler Craft Hooks', () => {
  it('validates all official presets and their static previews', () => {
    expect(OFFICIAL_STYLE_PACKS.length).toBeGreaterThanOrEqual(4);
    for (const pack of OFFICIAL_STYLE_PACKS) {
      const parsed = stylePackIRSchema.safeParse(pack);
      expect(parsed.success, pack.id).toBe(true);
      expect(OFFICIAL_STYLE_PACK_PREVIEWS.some((p) => p.packId === pack.id)).toBe(true);
    }
    expect(resolveStylePackForLesson('engineer-notes', 'standard')?.id).toBe(DEFAULT_OFFICIAL_STYLE_PACK_ID);
    expect(resolveStylePackForLesson(DEFAULT_OFFICIAL_STYLE_PACK_ID, 'deep')?.id).toBe(DEFAULT_OFFICIAL_STYLE_PACK_ID);
  });

  it('disables narrative StylePacks on cheatsheet and faithful presets', () => {
    expect(resolveStylePackForLesson(DEFAULT_OFFICIAL_STYLE_PACK_ID, 'cheatsheet')).toBeNull();
    expect(resolveStylePackForLesson(DEFAULT_OFFICIAL_STYLE_PACK_ID, 'faithful')).toBeNull();
    expect(resolveStylePackForLesson(OFFICIAL_STYLE_PACKS[0], 'cheatsheet')).toBeNull();
  });

  it('selects contrastive atoms matching arcMoves within strict char budget', () => {
    const pack = OFFICIAL_STYLE_PACKS[0];
    const atoms = selectContrastiveAtoms(pack, ['pitfall_case', 'tradeoff_boundary'], {
      maxAtoms: 3,
      maxChars: 900,
    });
    expect(atoms.length).toBeGreaterThanOrEqual(2);
    expect(atoms.length).toBeLessThanOrEqual(3);
    expect(atoms[0].move).toBe('pitfall_case');
    expect(atoms[1].move).toBe('tradeoff_boundary');
    const totalChars = atoms.reduce((s, a) => s + a.aiSlop.length + a.humanTarget.length, 0);
    expect(totalChars).toBeLessThanOrEqual(900);
  });

  it('clamps Phase 1 visualBudget to StylePack visualQuota caps and clamps out-of-pack suggestedOpeningMove', () => {
    const veteran = resolveStylePackForLesson('veteran-brief', 'deep')!;
    const clamped = clampVisualBudgetToQuota(
      { mermaidCount: 2, widgetCount: 2, calloutCount: 2 },
      veteran.visualQuota,
    );
    expect(clamped).toEqual({ mermaidCount: 1, widgetCount: 1, calloutCount: 0 });

    // veteran-brief does not allow counterexample_first; Phase 1 prompt must clamp to pack allowlist.
    const compilerBlock = formatStylePackForCompiler(veteran, 'counterexample_first');
    expect(compilerBlock).toContain('Recommended Opening Move For This Chapter');
    expect(compilerBlock).toContain(': data_layout_first');
    expect(compilerBlock).not.toContain(': counterexample_first');

    expect(resolveCanonicalStylePackId('veteran-brief', 'deep')).toBe('official:veteran-brief@v1');
    expect(resolveCanonicalStylePackId('veteran-brief', 'cheatsheet')).toBeNull();
    expect(resolveCanonicalStylePackId('unknown-pack', 'standard')).toBeNull();
    expect(isStylePackDisabledForPreset('cheatsheet')).toBe(true);
    expect(isStylePackDisabledForPreset('faithful')).toBe(true);
    expect(isStylePackDisabledForPreset('deep')).toBe(false);
    expect(getOfficialStylePackPreview('veteran-brief')?.packId).toBe('official:veteran-brief@v1');
  });

  it('normalizes optional craft fields on TeachingBrief without invalidating legacy briefs', () => {
    const legacy = normalizeTeachingBrief({
      persona: '系统工程师',
      mentalModel: '单线程事件循环',
      pedagogicalArc: ['主循环入口', '多路复用分发'],
      mermaidStrategy: { diagramType: 'flowchart', focus: '3 节点数据流' },
      learnerTrap: '回调阻塞 I/O',
      narrativeGuidelines: '结论先行',
      steps: null,
    });
    expect(teachingBriefSchema.safeParse(legacy).success).toBe(true);

    const rich = normalizeTeachingBrief({
      persona: '系统工程师',
      mentalModel: '单线程事件循环',
      pedagogicalArc: ['主循环入口', '多路复用分发'],
      mermaidStrategy: { diagramType: 'flowchart', focus: '3 节点数据流' },
      learnerTrap: '回调阻塞 I/O',
      narrativeGuidelines: '结论先行',
      openingMove: 'DATA-LAYOUT-FIRST',
      arcMoves: ['data_layout', 'pitfall_case', 'invalid_move'],
      visualBudget: { mermaidCount: '0', widgetCount: 1, calloutCount: 5 },
      steps: null,
    });
    const parsed = teachingBriefSchema.parse(rich);
    expect(parsed.openingMove).toBe('data_layout_first');
    expect(parsed.arcMoves).toEqual(['data_layout', 'pitfall_case']);
    expect(parsed.visualBudget).toEqual({ mermaidCount: 0, widgetCount: 1, calloutCount: 2 });
  });

  it('wires StylePack grammar into Phase 1 compiler and matched contrastive atoms into Phase 2 via TS injectBrief, while omitting on L2 grounding rewrite', async () => {
    const compilerPrompts: string[] = [];
    const writerPrompts: string[] = [];

    const res = await runLlmGatewayGenerate(
      {
        purpose: 'code_chapter_lesson',
        variables: {
          chapterIndex: 2,
          totalChapters: 5,
          isFinalChapter: false,
          nextChapterTitle: '第 3 章：事件循环',
          chapterTitle: '第 2 章：动态字符串 SDS',
          chapterDescription: '变长头部与内存布局',
          targetLanguage: 'zh',
          stylePreset: 'deep',
          stylePackId: 'engineer-notes',
          suggestedOpeningMove: 'data_layout_first',
          filesSummary: '[File 1] src/sds.h',
        },
        userId: 'user-style-pack-test',
      },
      {
        cascadeCandidates: [{ provider: 'openai', modelId: 'gpt-4o', apiKey: 'k' }],
        generateFn: (async (opts: { prompt: string }) => {
          compilerPrompts.push(opts.prompt);
          return {
            object: {
              persona: 'C 内存布局工程师',
              mentalModel: '返回指针指向柔性数组 buf，左侧紧贴变长头',
              pedagogicalArc: ['sdshdr8 字段布局', '扩容策略与指针重赋陷阱'],
              mermaidStrategy: { diagramType: 'flowchart', focus: '分配到扩容数据流' },
              learnerTrap: '忘记接住 sdscat 返回的新指针',
              narrativeGuidelines: '短句直给结论',
              openingMove: 'data_layout_first',
              arcMoves: ['data_layout', 'pitfall_case'],
              visualBudget: { mermaidCount: 0, widgetCount: 1, calloutCount: 2 },
              steps: null,
            },
            mode: 'json_schema' as const,
            finishReason: 'stop',
            usage: { promptTokens: 20, completionTokens: 20, totalTokens: 40 },
          };
        }) as never,
        completeFn: (async (opts: { prompt: string }) => {
          writerPrompts.push(opts.prompt);
          return {
            text: '---\nsummary: "SDS 布局"\n---\n## 布局\n正文',
            finishReason: 'stop',
            usage: { promptTokens: 40, completionTokens: 30, totalTokens: 70 },
          };
        }) as never,
      },
    );

    expect(res.ok).toBe(true);
    expect(compilerPrompts).toHaveLength(1);
    expect(compilerPrompts[0]).toContain(STYLE_PACK_COMPILER_HEADER);
    expect(compilerPrompts[0]).toContain('data_layout_first');

    expect(writerPrompts).toHaveLength(1);
    expect(writerPrompts[0]).toContain(STYLE_PACK_WRITER_HEADER);
    expect(writerPrompts[0]).toContain('Mermaid <= 0, Explorable Widgets <= 1, Callout Alerts <= 1');
    expect(writerPrompts[0]).toContain('CONTRASTIVE CRAFT ANCHORS');
    expect(writerPrompts[0]).toContain('(data_layout)');
    expect(writerPrompts[0]).toContain('(pitfall_case)');

    // L2 grounding rewrite must omit craft style noise to protect fact-repair focus.
    const lessonPurpose = lookupLlmPurpose('code_chapter_lesson')!;
    const rewritePrompt = await lessonPurpose.compile({
      chapterIndex: 2,
      totalChapters: 5,
      chapterTitle: '第 2 章：动态字符串 SDS',
      targetLanguage: 'zh',
      stylePreset: 'deep',
      stylePackId: 'engineer-notes',
      groundingFeedback: 'symbol FakeFn not declared in src/sds.h',
      filesSummary: '[File 1] src/sds.h',
    });
    expect(rewritePrompt).not.toContain(STYLE_PACK_WRITER_HEADER);
    expect(rewritePrompt).toContain('FACT-GROUNDING CORRECTIONS');
  });

  it('injects lightweight prose-only StylePack into doc_transcribe_enhance_localize and doc_enhance, while disabling on cheatsheet/faithful', async () => {
    const localizePurpose = lookupLlmPurpose('doc_transcribe_enhance_localize')!;
    const enhancePurpose = lookupLlmPurpose('doc_enhance')!;

    const localizeWithPack = await localizePurpose.compile({
      targetLanguage: 'zh-CN',
      condensationMode: 'balanced',
      stylePreset: 'standard',
      stylePackId: 'veteran-brief',
      content: '# Intro\nSome markdown.',
    });
    expect(localizeWithPack).toContain(STYLE_PACK_DOC_ENHANCE_HEADER);
    expect(localizeWithPack).toContain('老手速览');
    expect(localizeWithPack).toContain('CONTRASTIVE CRAFT ANCHORS');
    expect(localizeWithPack).not.toContain('Chapter Visual Budget');

    const enhanceWithPack = await enhancePurpose.compile({
      condensationMode: 'balanced',
      stylePreset: 'deep',
      stylePackId: 'engineer-notes',
      content: '# Intro\nSome markdown.',
    });
    expect(enhanceWithPack).toContain(STYLE_PACK_DOC_ENHANCE_HEADER);
    expect(enhanceWithPack).toContain('工程师手记');

    const faithfulPrompt = await localizePurpose.compile({
      targetLanguage: 'zh-CN',
      condensationMode: 'faithful',
      stylePreset: 'faithful',
      stylePackId: 'engineer-notes',
      content: '# Intro\nSome markdown.',
    });
    expect(faithfulPrompt).not.toContain(STYLE_PACK_DOC_ENHANCE_HEADER);

    const cheatsheetPrompt = await enhancePurpose.compile({
      condensationMode: 'tldr',
      stylePreset: 'cheatsheet',
      stylePackId: 'engineer-notes',
      content: '# Intro\nSome markdown.',
    });
    expect(cheatsheetPrompt).not.toContain(STYLE_PACK_DOC_ENHANCE_HEADER);
  });
});
