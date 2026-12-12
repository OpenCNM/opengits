import { renderToStaticMarkup } from 'react-dom/server';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  __resetHealedSourceCacheForTests,
  buildDocCustomComponents,
  compileDocMdx,
} from '@/components/docs/docs-mdx-runtime';
import GfmFallbackRenderer, { resolveGfmImageSrc } from '@/components/mdx/GfmFallbackRenderer';
import { __resetRenderCacheForTests } from '@/lib/mdx/compile-cache';
import { ENGINE_CONFIG, GITHUB_ENDPOINTS } from '@/lib/config';
import { computeContentHash } from '@/lib/content-addressing';
import {
  l0Gate,
  persistStagedContentLayer,
  resolveStagedContentLang,
  validateStagedMdxFailClosed,
} from '@/lib/update-market/jobs';

describe('client MDX runtime, fallback image resolution & staged relay alignment', () => {
  beforeEach(() => {
    __resetRenderCacheForTests();
    __resetHealedSourceCacheForTests();
  });

  it('compileDocMdx: Layer 2 AST heal feeds healedSource into H1-strip instead of broken source and shares heal cache', async () => {
    // Prose `{key: val}` breaks Layer 1 remark-mdx; matching H1 triggers the H1-strip recompile branch.
    const brokenRaw = '# Architecture Guide\n\nConfig payload {key: val} explains routing.\n\n## Details\n\nBody text.';
    const healedMdx = '# Architecture Guide\n\nConfig payload &#123;key: val&#125; explains routing.\n\n## Details\n\nBody text.';

    const healSpy = vi.fn(async (input: string) => {
      expect(input).toBe(brokenRaw);
      return healedMdx;
    });

    const first = await compileDocMdx(brokenRaw, 'docs/arch.mdx', 'Architecture Guide', {
      healSource: healSpy,
    });
    expect(first.compileFailed).toBe(false);
    expect(first.safeToc.map((item) => item.title)).toEqual(['Details']);

    const components = buildDocCustomComponents({ owner: 'acme', repo: 'demo' });
    const html = renderToStaticMarkup(await first.MdxContent({ components }));
    expect(html).not.toContain('Architecture Guide');
    expect(html).toContain('Details');
    expect(html).toContain('{key: val}');

    // Hot-doc repeat read must hit healedSourceCache + healed:h1s cache without invoking healSource again.
    const second = await compileDocMdx(brokenRaw, 'docs/arch.mdx', 'Architecture Guide', {
      healSource: healSpy,
    });
    expect(second.compileFailed).toBe(false);
    expect(healSpy).toHaveBeenCalledTimes(1);
    const secondHtml = renderToStaticMarkup(await second.MdxContent({ components }));
    expect(secondHtml).toBe(html);
  });

  it('compileDocMdx: Layer 2 failure falls back to Layer 3 without caching transient healer errors', async () => {
    const brokenRaw = '# Broken Title\n\nUnescaped {bad: object} syntax.\n\n## Fallback Section\n\nText.';
    let attempts = 0;
    const flakyHeal = async () => {
      attempts += 1;
      if (attempts === 1) {
        throw new Error('sidecar temporarily unavailable');
      }
      return '# Broken Title\n\nUnescaped &#123;bad: object&#125; syntax.\n\n## Fallback Section\n\nText.';
    };

    const failed = await compileDocMdx(brokenRaw, 'docs/broken.mdx', 'Broken Title', {
      healSource: flakyHeal,
    });
    expect(failed.compileFailed).toBe(true);
    expect(failed.safeToc.map((item) => item.title)).toEqual(['Fallback Section']);

    const recovered = await compileDocMdx(brokenRaw, 'docs/broken.mdx', 'Broken Title', {
      healSource: flakyHeal,
    });
    expect(recovered.compileFailed).toBe(false);
    expect(attempts).toBe(2);
  });

  it('compileDocMdx: primary and healed cache variants never collide on identical heading titles', async () => {
    const primaryValid = '# Shared Heading\n\nValid paragraph.\n\n## Sub\n\nPrimary body.';
    const brokenNeedingHeal = '# Shared Heading\n\nBroken {k: v} paragraph.\n\n## Sub\n\nHealed body.';
    const healedValid = '# Shared Heading\n\nBroken &#123;k: v&#125; paragraph.\n\n## Sub\n\nHealed body.';

    const primaryRes = await compileDocMdx(primaryValid, 'docs/p.mdx', 'Shared Heading');
    const healedRes = await compileDocMdx(brokenNeedingHeal, 'docs/h.mdx', 'Shared Heading', {
      healSource: async () => healedValid,
    });

    const components = buildDocCustomComponents({ owner: 'acme', repo: 'demo' });
    const primaryHtml = renderToStaticMarkup(await primaryRes.MdxContent({ components }));
    const healedHtml = renderToStaticMarkup(await healedRes.MdxContent({ components }));
    expect(primaryHtml).toContain('Primary body.');
    expect(healedHtml).toContain('Healed body.');
    expect(healedHtml).toContain('{k: v}');
  });

  it('GfmFallbackRenderer & docs-mdx-runtime: relative image URLs respect branch, gitSha, and ENGINE_CONFIG.defaultBranch', () => {
    expect(resolveGfmImageSrc('./assets/arch.png', 'acme', 'demo', 'develop')).toBe(
      `${GITHUB_ENDPOINTS.raw}/acme/demo/develop/assets/arch.png`
    );
    expect(resolveGfmImageSrc('/images/diagram.svg', 'acme', 'demo', 'release-v2', 'abc1234')).toBe(
      `${GITHUB_ENDPOINTS.raw}/acme/demo/abc1234/images/diagram.svg`
    );
    expect(resolveGfmImageSrc('./pic.png', 'acme', 'demo', '  ', null)).toBe(
      `${GITHUB_ENDPOINTS.raw}/acme/demo/${ENGINE_CONFIG.defaultBranch}/pic.png`
    );
    expect(resolveGfmImageSrc('https://cdn.example.com/a.png', 'acme', 'demo', 'develop')).toBe(
      'https://cdn.example.com/a.png'
    );
    expect(resolveGfmImageSrc('/api/assets/acme/demo/x.png', 'acme', 'demo', 'develop')).toBe(
      '/api/assets/acme/demo/x.png'
    );
    expect(resolveGfmImageSrc('data:image/png;base64,AAAA', 'acme', 'demo', 'develop')).toBe(
      'data:image/png;base64,AAAA'
    );

    const components = buildDocCustomComponents({
      owner: 'acme',
      repo: 'demo',
      branch: 'feature/docs',
    });
    const imgMarkup = renderToStaticMarkup(components.img({ src: './img/flow.png', alt: 'Flow', width: '100' }));
    expect(imgMarkup).toContain(`${GITHUB_ENDPOINTS.raw}/acme/demo/feature/docs/img/flow.png`);

    const gfmHtml = renderToStaticMarkup(
      GfmFallbackRenderer({
        content: '![Arch](./assets/arch.png)',
        owner: 'acme',
        repo: 'demo',
        branch: 'release-v3',
      })
    );
    expect(gfmHtml).toContain(`${GITHUB_ENDPOINTS.raw}/acme/demo/release-v3/assets/arch.png`);
    expect(gfmHtml).not.toContain(`/${ENGINE_CONFIG.defaultBranch}/assets/arch.png`);
  });

  it('resolveStagedContentLang aligns content hash language across sidecar, repoProfile, and document', () => {
    expect(
      resolveStagedContentLang({
        sidecarLang: ' ja ',
        repoProfile: { targetLanguage: 'zh-CN' },
        documentLang: 'en',
      })
    ).toBe('ja');

    expect(
      resolveStagedContentLang({
        sidecarLang: '   ',
        repoProfile: { targetLanguage: 'zh-CN' },
        documentLang: 'en',
      })
    ).toBe('zh-CN');

    expect(
      resolveStagedContentLang({
        sidecarLang: undefined,
        repoProfile: { targetLanguage: '' },
        documentLang: 'en',
      })
    ).toBe('en');

    expect(
      resolveStagedContentLang({
        sidecarLang: null,
        repoProfile: null,
        documentLang: null,
      })
    ).toBe('');

    expect(
      resolveStagedContentLang({
        sidecarLang: 'none',
        repoProfile: { targetLanguage: 'NONE' },
        documentLang: 'other',
      })
    ).toBe('');

    expect(
      resolveStagedContentLang({
        sidecarLang: 'none',
        repoProfile: { targetLanguage: 'zh-CN' },
        documentLang: 'en',
      })
    ).toBe('zh-CN');

    expect(typeof persistStagedContentLayer).toBe('function');

    const content = '# Chapter 1\r\n\r\nHello world.';
    const zhHash = computeContentHash(content, 'zh-CN');
    const emptyHash = computeContentHash(content, '');
    expect(zhHash).not.toBe(emptyHash);
    expect(zhHash).toBe(computeContentHash('# Chapter 1\n\nHello world.', 'zh-CN'));
  });

  it('validateStagedMdxFailClosed rejects empty, corrupted, and uncompilable MDX while allowing valid MDX', async () => {
    await expect(validateStagedMdxFailClosed('   ')).rejects.toThrow('生成的章节内容为空');
    await expect(validateStagedMdxFailClosed('# Title\n\nBroken CODE_BLOCK_0 marker.')).rejects.toThrow(
      '损坏占位符'
    );
    await expect(validateStagedMdxFailClosed('# Title\n\nBroken {key: val} prose.')).rejects.toThrow(
      'MDX 语法校验未过'
    );
    await expect(validateStagedMdxFailClosed('# Title\n\n<Card title="x">unclosed')).rejects.toThrow(
      'MDX 语法校验未过'
    );

    const validMdx = [
      '# Relay Chapter',
      '',
      'Valid prose with {dynamicName} and escaped &#123;key: val&#125;.',
      '',
      '<Callout type="info">Works cleanly.</Callout>',
    ].join('\n');
    await expect(validateStagedMdxFailClosed(validMdx)).resolves.toBeUndefined();
    expect(l0Gate(validMdx, null).passed).toBe(true);
  });
});
