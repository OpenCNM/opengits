import { describe, it, expect } from 'vitest';
import {
  countPedagogicalEditions,
  countTranslatedEditions,
  findOutdatedTranslatedPaths,
  groupEditionsByPedagogy,
  inferEditionLanguage,
  resolveShortLangBadge,
  type EditionLanguageLike,
} from '@/lib/edition-languages';
import { translationFastCoordinator } from '@/lib/llm-gateway/concurrency-coordinator';
import {
  buildCanonicalDockId,
  deduplicateDockTutorials,
  useTutorialDockStore,
  type MinimizedTutorial,
} from '@/lib/stores/transcription-dock-store';
import { parseTranslatedTitleBatch } from '@/lib/ai/salvage-structured';
import { isMetadataTranslatedToTarget } from '@/lib/edition-metadata-translator';
import { parseChapterTitle, splitChapterHeading } from '@/lib/chapter-title';

describe('edition-languages', () => {
  it('inferEditionLanguage detects explicit metadata and falls back to Unicode script heuristics', () => {
    const cases: Array<{
      input: {
        repoProfile?: Record<string, unknown> | null;
        chapterTitles?: string[];
        label?: string | null;
      };
      expected: string;
    }> = [
      {
        input: {
          repoProfile: { targetLanguage: 'en' },
          chapterTitles: ['不应该覆盖显式元数据的中文标题'],
        },
        expected: 'en',
      },
      {
        input: {
          repoProfile: { outputLanguage: 'zh_CN' },
          chapterTitles: ['English fallback'],
        },
        expected: 'zh-CN',
      },
      {
        input: {
          repoProfile: { targetLanguage: 'none' },
          chapterTitles: ['第一章：系统启动与事件循环'],
        },
        expected: 'zh-CN',
      },
      {
        input: {
          repoProfile: null,
          chapterTitles: ['アーキテクチャ概要', 'リクエスト処理'],
        },
        expected: 'ja',
      },
      {
        input: {
          repoProfile: null,
          chapterTitles: ['아키텍처 개요 및 요청 흐름'],
        },
        expected: 'ko',
      },
      {
        input: {
          repoProfile: null,
          chapterTitles: ['Request Lifecycle and Plugin Host'],
        },
        expected: 'en',
      },
    ];

    for (const tc of cases) {
      expect(inferEditionLanguage(tc.input)).toBe(tc.expected);
    }
  });

  it('resolveShortLangBadge formats short badges concisely', () => {
    const cases: Array<[string | null | undefined, string]> = [
      ['zh-CN', '简中'],
      ['zh-TW', '繁中'],
      ['en', 'EN'],
      ['ja', '日本語'],
      ['ko', '한국어'],
      [null, ''],
    ];

    for (const [input, expected] of cases) {
      expect(resolveShortLangBadge(input)).toBe(expected);
    }
  });

  it('groupEditionsByPedagogy collapses star translations under one pedagogical group while separating independent editions', () => {
    const editions: EditionLanguageLike[] = [
      {
        id: 'repo-base',
        edition: '',
        label: '标准教程',
        repoProfile: { transcriptionPreset: 'standard' },
        chapterTitles: ['架构总览', '状态机循环'],
        chapterCount: 6,
        processedDocsCount: 6,
      },
      {
        id: 'repo-base-en',
        edition: 'ed_en0001',
        label: '标准教程',
        repoProfile: {
          translationOfRepositoryId: 'repo-base',
          targetLanguage: 'en',
        },
        chapterTitles: ['Architecture Overview', 'State Machine Loop'],
        chapterCount: 6,
        processedDocsCount: 6,
      },
      {
        id: 'repo-base-ja',
        edition: 'ed_ja0002',
        label: '标准教程',
        repoProfile: {
          translationOfRepositoryId: 'repo-base',
          sourceRepositoryIdForTranslation: 'repo-base-en',
          targetLanguage: 'ja',
        },
        chapterTitles: ['アーキテクチャ概要'],
        chapterCount: 6,
        processedDocsCount: 2,
      },
      {
        id: 'repo-deep',
        edition: 'ed_deep99',
        label: '源码深潜',
        repoProfile: { transcriptionPreset: 'deep' },
        chapterTitles: ['Core Runtime Internals'],
        chapterCount: 8,
        processedDocsCount: 8,
      },
    ];

    const groups = groupEditionsByPedagogy(editions);
    expect(groups).toHaveLength(2);
    expect(countPedagogicalEditions(editions)).toBe(2);
    expect(countTranslatedEditions(editions)).toBe(2);
    expect(countTranslatedEditions([...editions, editions[1]])).toBe(2);
    expect(countTranslatedEditions(null)).toBe(0);

    expect(groups[0].rootId).toBe('repo-base');
    expect(groups[0].canonical.id).toBe('repo-base');
    expect(groups[0].variants.map((v) => v.langCode)).toEqual(['zh-CN', 'en', 'ja']);
    expect(groups[0].variants[0].isOriginal).toBe(true);
    expect(groups[0].variants[1].isOriginal).toBe(false);

    expect(groups[1].rootId).toBe('repo-deep');
    expect(groups[1].variants).toHaveLength(1);
    expect(groups[1].variants[0].langCode).toBe('en');
  });

  it('groupEditionsByPedagogy degrades safely when mother edition is absent and deduplicates duplicate language variants', () => {
    const orphanAndDuplicates: EditionLanguageLike[] = [
      {
        id: 'dup-stale',
        edition: 'ed_old',
        repoProfile: { targetLanguage: 'en', translationOfRepositoryId: 'missing-mother' },
        chapterCount: 6,
        processedDocsCount: 1,
        updatedAt: '2026-11-26T00:00:00Z',
      },
      {
        id: 'mother',
        edition: '',
        chapterTitles: ['第一章：导论'],
        chapterCount: 6,
        processedDocsCount: 6,
      },
      {
        id: 'child-en-1',
        edition: 'ed_en1',
        repoProfile: { targetLanguage: 'en', translationOfRepositoryId: 'mother' },
        chapterCount: 6,
        processedDocsCount: 2,
        updatedAt: '2026-11-26T10:00:00Z',
      },
      {
        id: 'child-en-2',
        edition: 'ed_en2',
        repoProfile: { targetLanguage: 'en', translationOfRepositoryId: 'mother' },
        chapterCount: 6,
        processedDocsCount: 6,
        updatedAt: '2026-11-27T10:00:00Z',
      },
    ];

    const groups = groupEditionsByPedagogy(orphanAndDuplicates);
    expect(groups).toHaveLength(2);
    expect(groups[0].rootId).toBe('dup-stale');
    expect(groups[1].variants.map((v) => v.item.id)).toEqual(['mother', 'child-en-2']);
  });

  it('dock deduplication collapses physical duplicates and atomically replaces pending translations', () => {
    const legacyUuidEntry: MinimizedTutorial = {
      id: 'cmo-uuid-123',
      owner: 'zai-org',
      repo: 'zcode',
      edition: 'ed_6b134aa7',
      title: 'zai-org/zcode (EN)',
      url: '/docs/zai-org/zcode?edition=ed_6b134aa7',
      status: 'PROCESSING',
      startedAt: 1000,
      completedChapters: 0,
      totalChapters: 6,
      updatedAt: 1000,
    };
    const bareDocsSyncEntry: MinimizedTutorial = {
      id: 'zai-org/zcode:ed_6b134aa7',
      owner: 'zai-org',
      repo: 'zcode',
      edition: 'ed_6b134aa7',
      title: 'zcode',
      url: '/docs/zai-org/zcode/chapters/01?edition=ed_6b134aa7',
      status: 'PROCESSING',
      startedAt: 2000,
      completedChapters: 2,
      totalChapters: 6,
      updatedAt: 2000,
    };

    const deduped = deduplicateDockTutorials([legacyUuidEntry, bareDocsSyncEntry]);
    expect(deduped).toHaveLength(1);
    expect(deduped[0].id).toBe(buildCanonicalDockId('zai-org', 'zcode', 'ed_6b134aa7'));
    expect(deduped[0].title).toBe('zai-org/zcode (EN)');
    expect(deduped[0].completedChapters).toBe(2);

    const store = useTutorialDockStore.getState();
    store.addOrUpdateTutorial({
      id: 'pending-translate:repo-1:en',
      owner: 'zai-org',
      repo: 'zcode',
      edition: null,
      title: 'zai-org/zcode (EN)',
      url: '/docs/zai-org/zcode',
      status: 'PROCESSING',
      isCreating: true,
      startedAt: 3000,
      completedChapters: 0,
      totalChapters: 6,
      updatedAt: 3000,
    });
    store.addOrUpdateTutorial(bareDocsSyncEntry);
    store.replaceTutorial('pending-translate:repo-1:en', legacyUuidEntry);

    const current = useTutorialDockStore.getState().tutorials;
    expect(current).toHaveLength(1);
    expect(current[0].id).toBe('zai-org/zcode:ed_6b134aa7');
    expect(current[0].title).toBe('zai-org/zcode (EN)');
    expect(current[0].isCreating).toBe(false);
    useTutorialDockStore.setState({ tutorials: [] });
  });

  it('parseTranslatedTitleBatch handles JSON objects, thinking prefixes, and numbered line lists', () => {
    const cases: Array<{ raw: string; expected: Array<[number, string]> }> = [
      {
        raw: '{"0": "Session Panel", "1": "RPC Gateway"}',
        expected: [
          [0, 'Session Panel'],
          [1, 'RPC Gateway'],
        ],
      },
      {
        raw: '<think>reasoning...</think>\n```json\n{"0": "UI Layer", "1": "Settings Sync"}\n```',
        expected: [
          [0, 'UI Layer'],
          [1, 'Settings Sync'],
        ],
      },
      {
        raw: '0. OAuth Credential Flow\n1. Plugin API Guide',
        expected: [
          [0, 'OAuth Credential Flow'],
          [1, 'Plugin API Guide'],
        ],
      },
    ];

    for (const tc of cases) {
      const parsed = parseTranslatedTitleBatch(tc.raw, 4);
      for (const [idx, val] of tc.expected) {
        expect(parsed.get(idx)).toBe(val);
      }
    }
  });

  it('findOutdatedTranslatedPaths flags modified mother chapters and ignores synced ones', async () => {
    const outdated = findOutdatedTranslatedPaths(
      {
        'chapters/01.mdx': 'hash-v2',
        'chapters/02.mdx': 'hash-same',
        'chapters/03.mdx': 'hash-new',
      },
      {
        sourceContentHashes: {
          'chapters/01.mdx': 'hash-v1',
          'chapters/02.mdx': 'hash-same',
        },
      },
    );
    expect(outdated).toEqual(['chapters/01.mdx']);

    expect(translationFastCoordinator.getLimits().maxConcurrency).toBe(8);
    expect(translationFastCoordinator.getLimits().batchLimit).toBe(8);
  });

  it('isMetadataTranslatedToTarget enforces localized outputs and parseChapterTitle strips localized prefixes', () => {
    const metadataCases: Array<{
      sources: string[];
      translated: Array<[number, string]>;
      targetLang: string;
      expected: boolean;
    }> = [
      {
        sources: ['第 1 章：会话面板', '第 2 章：RPC 协议网关'],
        translated: [
          [0, 'Chapter 1: Session Panel'],
          [1, 'Chapter 2: RPC Protocol Gateway'],
        ],
        targetLang: 'en',
        expected: true,
      },
      {
        sources: ['第 1 章：会话面板', '第 2 章：RPC 协议网关'],
        translated: [
          [0, '第 1 章：会话面板'],
          [1, '第 2 章：RPC 协议网关'],
        ],
        targetLang: 'en',
        expected: false,
      },
      {
        sources: ['第 1 章：会话面板', '第 2 章：RPC 协议网关'],
        translated: [[0, 'Chapter 1: Session Panel']],
        targetLang: 'en',
        expected: false,
      },
      {
        sources: ['Chapter 1: Session Panel', 'Chapter 2: RPC Protocol Gateway'],
        translated: [
          [0, '第 1 章：会话面板'],
          [1, '第 2 章：RPC 协议网关'],
        ],
        targetLang: 'zh-CN',
        expected: true,
      },
    ];

    for (const tc of metadataCases) {
      expect(
        isMetadataTranslatedToTarget(tc.sources, new Map(tc.translated), tc.targetLang),
      ).toBe(tc.expected);
    }

    const prefixCases: Array<{
      raw: string;
      index: string | null;
      cleanTitle: string;
    }> = [
      { raw: '第 2 章：RPC 协议网关', index: '02', cleanTitle: 'RPC 协议网关' },
      { raw: 'Chapter 2: RPC Protocol Gateway', index: '02', cleanTitle: 'RPC Protocol Gateway' },
      { raw: '제 2 장: RPC 프로토콜 게이트웨이', index: '02', cleanTitle: 'RPC 프로토콜 게이트웨이' },
      { raw: 'Chapitre 2 : Passerelle RPC', index: '02', cleanTitle: 'Passerelle RPC' },
    ];

    for (const tc of prefixCases) {
      expect(parseChapterTitle(tc.raw)).toEqual({
        index: tc.index,
        cleanTitle: tc.cleanTitle,
      });
    }

    expect(splitChapterHeading('ae 事件循环：多路复用后端与时间事件')).toEqual({
      mainTitle: 'ae 事件循环',
      subtitle: '多路复用后端与时间事件',
    });
    expect(splitChapterHeading('Event Loop: Multiplexing and Timers')).toEqual({
      mainTitle: 'Event Loop',
      subtitle: 'Multiplexing and Timers',
    });
    expect(splitChapterHeading('std::vector 内存布局')).toEqual({
      mainTitle: 'std::vector 内存布局',
      subtitle: null,
    });
    expect(splitChapterHeading('单行完整章节标题')).toEqual({
      mainTitle: '单行完整章节标题',
      subtitle: null,
    });
    expect(splitChapterHeading('以代码设计美学为主线精读核心源码：sds…')).toEqual({
      mainTitle: '以代码设计美学为主线精读核心源码',
      subtitle: null,
    });
  });
});
