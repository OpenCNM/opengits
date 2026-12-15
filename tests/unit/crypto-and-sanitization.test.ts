import { describe, expect, it } from 'vitest';
import { decryptApiKey, encryptApiKey, isEncryptedApiKey, maskApiKey, tryDecryptApiKey } from '@/lib/crypto/api-key-cipher';
import { sanitizeLogPayload } from '@/lib/crypto/sanitize-log-payload';
import { resolveMaintainerUserId } from '@/lib/repository-maintainer';
import { authOptions } from '@/lib/auth-helper';
import { isDeepDiveLayerValue, stripDeepDiveSummaryPrefix } from '@/lib/mdx/deep-dive-normalize';
import { remarkDeepDiveHygiene } from '@/lib/mdx/remark-doc-hygiene';
import { isPublicResolvedIP } from '@/lib/security/safe-external-fetch';

describe('api-key-cipher & sanitizeLogPayload & nextauth-config', () => {
  it('encryptApiKey / decryptApiKey 往返、幂等、随机 IV、明文兼容与掩码', () => {
    const plain = 'sk-test-1234567890abcdef';
    const sealed = encryptApiKey(plain);
    expect(isEncryptedApiKey(sealed)).toBe(true);
    expect(sealed).not.toContain(plain);
    expect(decryptApiKey(sealed)).toBe(plain);
    expect(encryptApiKey(sealed)).toBe(sealed);
    expect(decryptApiKey('sk-legacy-plaintext')).toBe('sk-legacy-plaintext');

    expect([encryptApiKey(''), decryptApiKey(''), isEncryptedApiKey('')]).toEqual(['', '', false]);
    const a = encryptApiKey('sk-same-input');
    const b = encryptApiKey('sk-same-input');
    expect(a).not.toBe(b);
    expect([decryptApiKey(a), decryptApiKey(b)]).toEqual(['sk-same-input', 'sk-same-input']);

    expect(maskApiKey('sk-1234567890wxyz')).toBe('sk-12••••••••••••wxyz');
    expect(maskApiKey('short')).toBe('••••••••');
    expect(maskApiKey('')).toBe('');
  });

  it('decryptApiKey / tryDecryptApiKey 拒绝篡改 GCM tag 及畸变分段/IV/Tag 长度', () => {
    const sealed = encryptApiKey('sk-secret');
    const parts = sealed.split(':');
    const ct = parts[parts.length - 1];
    const tampered = [...parts.slice(0, -1), ct.endsWith('A') ? ct.slice(0, -1) + 'B' : ct.slice(0, -1) + 'A'].join(':');
    expect(() => decryptApiKey(tampered)).toThrow();
    expect(tryDecryptApiKey(tampered)).toBeNull();

    expect(() => decryptApiKey('enc:v1:onlyonepart')).toThrow('malformed ciphertext: expected iv:tag:ct segments');
    expect(() => decryptApiKey('enc:v1:two:parts')).toThrow('malformed ciphertext: expected iv:tag:ct segments');

    const validTagB64 = Buffer.alloc(16).toString('base64');
    const ctB64 = Buffer.from('hello').toString('base64');
    expect(() => decryptApiKey(`enc:v1:${Buffer.from('12345678').toString('base64')}:${validTagB64}:${ctB64}`)).toThrow('invalid iv length');
    expect(() =>
      decryptApiKey(`enc:v1:${Buffer.alloc(12).toString('base64')}:${Buffer.from('123456789012').toString('base64')}:${ctB64}`)
    ).toThrow('invalid auth tag length');
  });

  it('sanitizeLogPayload 敏感字段脱敏、内联 key 替换与循环引用防御', async () => {
    const reexported = (await import('@/lib/crypto/api-key-cipher')).sanitizeLogPayload;
    expect(reexported({ apiKey: 'sk-1234567890abcdef123', provider: 'openai' })).toEqual({ apiKey: '[REDACTED]', provider: 'openai' });

    const sanitized = sanitizeLogPayload({
      name: 'test-model',
      apiKey: 'sk-1234567890abcdef123456',
      nested: { token: 'ghp_abcdefghijklmnopqrstuvwxyz123456', secret: 'my-secret-key', authorization: 'Bearer secret_token_xyz' },
      normalField: 'hello',
    });
    expect(sanitized.apiKey).toBe('[REDACTED]');
    expect(sanitized.nested).toEqual({ token: '[REDACTED]', secret: '[REDACTED]', authorization: '[REDACTED]' });
    expect(sanitized.normalField).toBe('hello');

    expect(sanitizeLogPayload('Failed to connect: sk-abcdef1234567890abcdef invalid')).toBe('Failed to connect: [REDACTED] invalid');

    const circular: any = { name: 'circular' };
    circular.self = circular;
    expect(sanitizeLogPayload(circular)).toEqual({ name: 'circular', self: '[CIRCULAR]' });
  });

  it('NextAuth 配置与维护者身份解析（禁免密凭证登录 + jwt accessToken 映射）', async () => {
    expect(typeof resolveMaintainerUserId).toBe('function');
    expect(authOptions.providers.filter((p) => p.type === 'credentials')).toHaveLength(0);
    const jwtCallback = authOptions.callbacks?.jwt;
    expect(jwtCallback).toBeDefined();
    const token = await jwtCallback!({
      token: {},
      user: { id: 'test-user', email: 'test@example.com', name: 'Test' } as any,
      account: { access_token: 'gho_new_token', provider: 'github' } as any,
    });
    expect([token.accessToken, token.sub]).toEqual(['gho_new_token', 'test-user']);
  });

  it('deep-dive 归一：兼容翻译漂移 data-layer 并统一剥离泛化 summary 前缀', () => {
    const layerCases: Array<[string | null | undefined, boolean]> = [
      ['deep', true],
      ['深挖', true],
      ['deep-dive', true],
      ['源码深潜', true],
      ['main', false],
      ['', false],
      [null, false],
    ];
    for (const [val, want] of layerCases) {
      expect(isDeepDiveLayerValue(val)).toBe(want);
    }

    const prefixCases: Array<[string, string]> = [
      ['深入一步：异步装配入口的迁移与信任读取', '异步装配入口的迁移与信任读取'],
      ['深入细节：订阅意图的串行化收敛', '订阅意图的串行化收敛'],
      ['进阶：会话事件序列与去重窗口', '会话事件序列与去重窗口'],
      ['深挖：日志读取前的前置检查——航班等待与失败短路', '日志读取前的前置检查——航班等待与失败短路'],
      ['深入：WAF 页面与不可渲染错误', 'WAF 页面与不可渲染错误'],
      ['源码深潜：内部状态机', '内部状态机'],
      ['Deep Dive: Internal Buffer Layout', 'Internal Buffer Layout'],
      ['日志分级与重试节奏：为什么普通读取只留开发态调试输出', '日志分级与重试节奏：为什么普通读取只留开发态调试输出'],
      ['同级的迁移辅助：reconcileLegacy', '同级的迁移辅助：reconcileLegacy'],
      ['深入剖析', '深入剖析'],
    ];
    for (const [input, want] of prefixCases) {
      expect(stripDeepDiveSummaryPrefix(input)).toBe(want);
    }

    // AST 读侧投影验证：翻译漂移 data-layer="深挖" 归一为 deep，summary 剥离前缀，标题降级并计数
    const tree: any = {
      type: 'root',
      children: [
        {
          type: 'mdxJsxFlowElement',
          name: 'details',
          attributes: [{ type: 'mdxJsxAttribute', name: 'data-layer', value: '深挖' }],
          children: [
            {
              type: 'mdxJsxFlowElement',
              name: 'summary',
              attributes: [],
              children: [{ type: 'text', value: '深挖：投影内部的事务化 Map' }],
            },
            {
              type: 'heading',
              depth: 3,
              children: [{ type: 'text', value: '回滚细节' }],
            },
          ],
        },
      ],
    };
    const file = { data: {} as Record<string, unknown> };
    remarkDeepDiveHygiene()(tree, file);
    expect(file.data.deepDiveCount).toBe(1);
    expect(tree.children[0].attributes[0].value).toBe('deep');
    expect(tree.children[0].children[0].children[0].value).toBe('投影内部的事务化 Map');
    expect(tree.children[0].children[1].type).toBe('paragraph');
  });

  it('safeExternalFetch: DNS-Pinning 阻断私网/回环、重定向降级并防重绑定', async () => {
    const http = await import('node:http');
    const {
      safeExternalFetch,
      SafeExternalFetchError,
      isPublicResolvedIP,
    } = await import('@/lib/security/safe-external-fetch');

    expect(isPublicResolvedIP('127.0.0.1')).toBe(false);
    expect(isPublicResolvedIP('169.254.169.254')).toBe(false);
    expect(isPublicResolvedIP('::ffff:127.0.0.1')).toBe(false);
    expect(isPublicResolvedIP('fe80::1')).toBe(false);
    expect(isPublicResolvedIP('93.184.216.34')).toBe(true);

    let rebindCalls = 0;
    await expect(
      safeExternalFetch('https://rebind.example.com/openapi.json', {
        _testDeps: {
          lookup: async () => {
            rebindCalls++;
            return [{ address: '169.254.169.254', family: 4 }];
          },
        },
      })
    ).rejects.toMatchObject({ name: 'SafeExternalFetchError', code: 'SSRF_BLOCKED' });
    expect(rebindCalls).toBe(1);

    let secretHeaderSeen: string | undefined;
    let hopSrv: ReturnType<typeof http.createServer> | null = null;
    const srv = http.createServer((req, res) => {
      if (req.url === '/redirect-evil') {
        res.writeHead(302, { location: 'http://127.0.0.1:9999/secret' });
        res.end();
        return;
      }
      if (req.url === '/redirect-cross') {
        const crossHost = (hopSrv?.address() as { port: number } | undefined)?.port;
        res.writeHead(302, { location: `http://127.0.0.1:${crossHost}/landing` });
        res.end();
        return;
      }
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ ok: true }));
    });
    hopSrv = http.createServer((req, res) => {
      secretHeaderSeen = req.headers.authorization as string | undefined;
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ hopped: true }));
    });
    await Promise.all([
      new Promise<void>((resolve) => srv.listen(0, '127.0.0.1', () => resolve())),
      new Promise<void>((resolve) => hopSrv!.listen(0, '127.0.0.1', () => resolve())),
    ]);
    try {
      const addr = srv.address() as { port: number };
      const base = `http://127.0.0.1:${addr.port}`;

      await expect(
        safeExternalFetch(`${base}/redirect-evil`, {
          _testDeps: { allowLoopback: false },
        })
      ).rejects.toBeInstanceOf(SafeExternalFetchError);

      let hopCount = 0;
      const okRes = await safeExternalFetch(`http://pinned-host.example:${addr.port}/redirect-cross`, {
        headers: { authorization: 'Bearer test-secret', 'x-api-key': 'secret-key' },
        _testDeps: {
          allowLoopback: true,
          lookup: async () => {
            hopCount++;
            return [{ address: '127.0.0.1', family: 4 }];
          },
        },
      });
      expect(okRes.status).toBe(200);
      expect(await okRes.json()).toEqual({ hopped: true });
      expect(secretHeaderSeen).toBeUndefined(); // Cross-origin redirect stripped sensitive auth headers
      expect(hopCount).toBe(1); // Hop 1 pinned hostname via lookup once; hop 2 used 127.0.0.1 literal directly
    } finally {
      await Promise.all([
        new Promise<void>((resolve) => srv.close(() => resolve())),
        new Promise<void>((resolve) => hopSrv!.close(() => resolve())),
      ]);
    }
  });

  it('MDX AST 全递归净化与 Mermaid HTML5 AST 净化: 阻断嵌套 XSS 且保留图表语法', async () => {
    const { rehypeSanitizePreservingMdx } = await import('@/lib/mdx/ast-sanitizer-plugins');
    const { mdxSanitizeSchema } = await import('@/lib/mdx/sanitize-schema');
    const { stripMermaidDangerousHtml } = await import('@/lib/mermaid/xss-guard');

    expect(mdxSanitizeSchema.tagNames).not.toContain('iframe');
    expect((mdxSanitizeSchema.protocols as Record<string, string[]>)?.src).not.toContain('data');

    const nestedTree: any = {
      type: 'root',
      children: [
        {
          type: 'mdxJsxFlowElement',
          name: 'Callout',
          attributes: [
            { type: 'mdxJsxAttribute', name: 'title', value: 'Safe Title' },
            { type: 'mdxJsxAttribute', name: 'onClick', value: 'alert(1)' },
            { type: 'mdxJsxAttribute', name: 'src', value: '&#x6a;avascript:alert(1)' },
            { type: 'mdxJsxExpressionAttribute', value: '...spread' },
          ],
          children: [
            { type: 'element', tagName: 'script', properties: {}, children: [{ type: 'text', value: 'alert(1)' }] },
            { type: 'element', tagName: 'iframe', properties: { src: 'https://evil.com' }, children: [] },
            {
              type: 'element',
              tagName: 'img',
              properties: { src: 'https://cdn.example.com/a.png', onError: 'alert(1)' },
              children: [],
            },
            {
              type: 'mdxJsxFlowElement',
              name: 'Card',
              attributes: [{ type: 'mdxJsxAttribute', name: 'href', value: { type: 'mdxJsxAttributeValueExpression', value: '"javascript:alert(2)"' } }],
              children: [
                { type: 'mdxJsxFlowElement', name: 'iframe', attributes: [], children: [] },
                { type: 'element', tagName: 'p', properties: {}, children: [{ type: 'text', value: 'Retained body' }] },
              ],
            },
          ],
        },
      ],
    };

    rehypeSanitizePreservingMdx(mdxSanitizeSchema)(nestedTree);
    const callout = nestedTree.children[0];
    expect(callout.name).toBe('Callout');
    expect(callout.attributes.map((a: any) => a.name)).toEqual(['title']);
    const serialized = JSON.stringify(callout);
    expect(serialized).not.toContain('"script"');
    expect(serialized).not.toContain('"iframe"');
    expect(serialized).not.toContain('onError');
    expect(serialized).not.toContain('javascript:');
    expect(serialized).toContain('Retained body');

    const diagramWithArrows = 'flowchart LR\n  A --> B\n  Animal <|-- Duck\n  Alice->>Bob: C & D';
    expect(stripMermaidDangerousHtml(diagramWithArrows)).toBe(diagramWithArrows);

    const mxss = stripMermaidDangerousHtml('A["<script>alert(1)</script>&lt;script&gt;alert(2)&lt;/script&gt;OK"]');
    expect(mxss).not.toContain('<script');
    expect(mxss).toContain('OK');

    // IPv6 SSRF regression: allow real public IPv6 & block NAT64 / expanded IPv4-mapped / 6to4 private IPv4.
    expect(isPublicResolvedIP('2606:4700:4700::1111')).toBe(true);
    expect(isPublicResolvedIP('2001:4860:4860::8888')).toBe(true);
    expect(isPublicResolvedIP('64:ff9b::127.0.0.1')).toBe(false);
    expect(isPublicResolvedIP('0:0:0:0:0:ffff:127.0.0.1')).toBe(false);
    expect(isPublicResolvedIP('::127.0.0.1')).toBe(false);
    expect(isPublicResolvedIP('2002:7f00:0001::1')).toBe(false);
    expect(isPublicResolvedIP('2001:db8::1')).toBe(false);

    // MDX adversarial regression: expression URL bypass, out-of-range numeric entity DoS, static vault delimiter injection.
    const adversarialTree: any = {
      type: 'root',
      children: [
        {
          type: 'mdxJsxFlowElement',
          name: 'Callout',
          attributes: [
            { type: 'mdxJsxAttribute', name: 'href', value: { type: 'mdxJsxAttributeValueExpression', value: "'java'+'script:alert(1)'" } },
            { type: 'mdxJsxAttribute', name: 'src', value: '&#99999999;https://example.com' },
          ],
          children: [
            { type: 'text', value: '\uE000MDX_VAULT_0\uE001MDX_VAULT_END safe' },
          ],
        },
      ],
    };
    expect(() => rehypeSanitizePreservingMdx(mdxSanitizeSchema)(adversarialTree)).not.toThrow();
    const advCallout = adversarialTree.children[0];
    expect(advCallout.attributes.map((a: any) => a.name)).not.toContain('href');
  });
});
