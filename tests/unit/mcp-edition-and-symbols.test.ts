import { describe, it, expect } from 'vitest';
import { fallbackWarning, renderToolResult, RepoContext } from '@/lib/mcp/tools/shared';
import { isWebDocRepository, resolveRepositoryDisplayName, resolveDocLiveUrl } from '@/lib/repository-resolver';

describe('mcp-edition-and-symbols', () => {
  it('fallbackWarning 讲法回退 fail-loud 警告与 renderToolResult 头部注入', () => {
    const baseCtx = (over: Partial<RepoContext> = {}): RepoContext => ({
      owner: 'acme',
      repo: 'calculator',
      repository: { id: 'repo-1', owner: 'acme', repo: 'calculator', branch: 'main', repoProfile: {}, navTree: [], documents: [] },
      ...over,
    });

    const baseWarn = fallbackWarning(baseCtx({ isFallback: true, requestedEdition: 'ed_deep', edition: '' }));
    expect(baseWarn).toContain('⚠ Edition fallback: requested "ed_deep" was not found');
    expect(baseWarn).toContain('BASE edition');

    const edWarn = fallbackWarning(baseCtx({ isFallback: true, requestedEdition: 'v16', edition: 'ed_deep', editionLabel: '深度剖析版' }));
    expect(edWarn).toContain('edition "深度剖析版"');

    expect(fallbackWarning(baseCtx())).toBe('');
    expect(fallbackWarning(baseCtx({ isFallback: false, requestedEdition: 'ed_deep' }))).toBe('');

    const rendered = renderToolResult(
      { header: 'Outline\n', body: '- intro.md' },
      baseCtx({ isFallback: true, requestedEdition: 'ed_deep' }),
    );
    expect(rendered).toContain('⚠ Edition fallback: requested "ed_deep" was not found');
    expect(rendered).toContain('Outline\n- intro.md');
  });

  it('isWebDocRepository / resolveRepositoryDisplayName / resolveDocLiveUrl 文档站点归属解析', () => {

    expect(isWebDocRepository({ owner: 'web-docs', repo: 'x' })).toBe(true);
    expect(isWebDocRepository({ owner: 'bojieli', repo: 'ai-agent-book', category: 'AI' })).toBe(false);
    expect(resolveRepositoryDisplayName({ owner: 'web-docs', repo: 'x', repoProfile: { siteTitle: 'GPUI', sourceType: 'web' } })).toBe('GPUI');
    expect(resolveRepositoryDisplayName({ owner: 'bojieli', repo: 'ai-agent-book' })).toBe('bojieli/ai-agent-book');

    const webNav = [
      {
        name: 'Guide',
        path: 'docs/guide',
        type: 'directory',
        children: [{ name: 'Installation', path: 'docs/guide/installation.md', type: 'file', sourceUrl: 'https://longbridge.github.io/gpui-component/docs/installation' }],
      },
    ];
    expect(resolveDocLiveUrl(webNav, 'docs/guide/installation.md', 'https://longbridge.github.io/gpui-component')).toBe(
      'https://longbridge.github.io/gpui-component/docs/installation'
    );
    expect(resolveDocLiveUrl(webNav, 'docs/guide/unknown.md', 'https://longbridge.github.io/gpui-component')).toBe(
      'https://longbridge.github.io/gpui-component'
    );
    expect(resolveDocLiveUrl(null, 'any.md')).toBeNull();
  });
});
