import http from 'node:http';
import { NextRequest } from 'next/server';
import { describe, it, expect, vi } from 'vitest';
import { maskToken, getClientConfigJson, getClientAiPrompt, SUPPORTED_CLIENT_TYPES } from '@/components/mcp-connect/mcp-client-configs';
import { normalizeClientName } from '@/lib/mcp/mcp-heartbeat';
import { registerRuntimeEndpointsResolver } from '@/lib/runtime-endpoints';
import { resolveGoMcpEndpoint, proxyRequestToGoMcp } from '@/lib/mcp/go-proxy';
import { McpRateLimiter } from '@/lib/mcp/rate-limiter';
import { prisma } from '@/lib/db';
import * as repoRoute from '@/app/api/mcp/[owner]/[repo]/route';
import * as bundleRoute from '@/app/api/mcp/bundle/[bundleId]/route';
import * as hubRoute from '@/app/api/mcp/hub/route';
import * as bookshelfRoute from '@/app/api/mcp/bookshelf/route';

async function startStubGoMcpServer(
  handler: (req: http.IncomingMessage, body: string, res: http.ServerResponse) => void,
) {
  const srv = http.createServer((req, res) => {
    const chunks: Buffer[] = [];
    req.on('data', (chunk) => chunks.push(chunk));
    req.on('end', () => handler(req, Buffer.concat(chunks).toString('utf8'), res));
  });
  await new Promise<void>((resolve) => srv.listen(0, 'localhost', resolve));
  const addr = srv.address();
  const port = typeof addr === 'object' && addr ? addr.port : 0;
  return {
    baseUrl: `http://localhost:${port}`,
    close: () => new Promise<void>((resolve, reject) => srv.close((err) => (err ? reject(err) : resolve()))),
  };
}

describe('mcp-primitives-and-contracts', () => {
  it('mcp-client-configs: maskToken 脱敏与各客户端 JSON/Prompt 配置生成', () => {
    expect(maskToken('')).toBe('');
    expect(maskToken('12345678')).toBe('123456****');
    const realToken = 'opgts_f9b27b59789fa1530ee063a8f20c5560';
    const masked = maskToken(realToken);
    expect(masked).toBe('opgts_f9****5560');
    expect(masked).not.toContain('789fa1530ee063a8f20c');

    const endpoint = 'http://localhost:3000/api/mcp/hub';
    expect(JSON.parse(getClientConfigJson('cursor', endpoint)).mcpServers.opengits.headers.Authorization).toBe('Bearer YOUR_MCP_API_TOKEN');
    expect(getClientConfigJson('cursor', endpoint, masked)).not.toContain(realToken);
    expect(JSON.parse(getClientConfigJson('cursor', endpoint, realToken)).mcpServers.opengits.headers.Authorization).toBe(`Bearer ${realToken}`);
    for (const client of SUPPORTED_CLIENT_TYPES) {
      const parsed = JSON.parse(getClientConfigJson(client, endpoint, masked));
      expect(parsed.mcpServers.opengits.headers.Authorization).toBe(`Bearer ${masked}`);
      expect(parsed.mcpServers.opengits.headers['X-Mcp-Client-Name']).toBeTruthy();
    }
    expect(JSON.parse(getClientConfigJson('antigravity', endpoint, masked)).mcpServers.opengits.headers['X-Mcp-Client-Name']).toBe('Antigravity');
    expect(JSON.parse(getClientConfigJson('cursor', endpoint, masked)).mcpServers.opengits.headers['X-Mcp-Client-Name']).toBe('Cursor');
    expect(getClientAiPrompt('cursor', endpoint, realToken)).toContain(realToken);
    expect(getClientAiPrompt('claude-code', endpoint, realToken)).toContain('X-Mcp-Client-Name: Claude Code');

    const normalizeCases: Array<[string, string]> = [
      ['antigravity', 'Antigravity'],
      ['cursor-vscode', 'Cursor IDE'],
      ['claude-code', 'Claude Code'],
      ['claude-desktop', 'Claude Desktop'],
      ['zcode', 'ZCode'],
      ['codex-mcp-client', 'Codex'],
      ['Visual Studio Code', 'VS Code'],
      ['Cherry Studio', 'Cherry Studio'],
    ];
    for (const [raw, expected] of normalizeCases) {
      expect(normalizeClientName(raw)).toBe(expected);
    }
  });

  it('resolveGoMcpEndpoint & proxyRequestToGoMcp: 透传鉴权/配额头/查询参数并 fail-closed', async () => {
    const captured: Array<{ method?: string; url?: string; headers: http.IncomingHttpHeaders; body: string }> = [];
    const stub = await startStubGoMcpServer((req, body, res) => {
      captured.push({ method: req.method, url: req.url, headers: req.headers, body });
      res.writeHead(200, { 'content-type': 'application/json', 'mcp-session-id': 'sess-go-1' });
      res.end(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { ok: true } }));
    });

    const prevTokenEnv = process.env.INTERNAL_API_TOKEN;
    try {
      registerRuntimeEndpointsResolver(() => ({ workerSidecar: 'http://worker-go:8082' }));
      delete process.env.MCP_SIDECAR_URL;
      expect(resolveGoMcpEndpoint()).toBe('http://worker-go:8081');

      registerRuntimeEndpointsResolver(() => ({ mcpGo: stub.baseUrl, internalApiToken: 'secret-go-tok' } as any));
      expect(resolveGoMcpEndpoint()).toBe(stub.baseUrl);

      const postReq = new NextRequest('http://localhost/api/mcp/acme/demo?edition=ed_pro', {
        method: 'POST',
        headers: {
          authorization: 'Bearer opgts_raw_client',
          'content-type': 'application/json',
          'x-mcp-client-name': 'Cursor',
        },
        body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name: 'browse' } }),
      });
      const postRes = await proxyRequestToGoMcp(
        postReq,
        '/api/mcp/acme/demo',
        { userId: 'u-123', role: 'ADMIN', response: null },
        { rpc: true, quotaChecked: true },
      );
      expect(postRes.status).toBe(200);
      expect(postRes.headers.get('mcp-session-id')).toBe('sess-go-1');
      expect(captured[0].method).toBe('POST');
      expect(captured[0].url).toBe('/api/mcp/acme/demo?edition=ed_pro');
      expect(captured[0].headers['x-internal-token']).toBe('secret-go-tok');
      expect(captured[0].headers['x-mcp-user-id']).toBe('u-123');
      expect(captured[0].headers['x-mcp-user-role']).toBe('ADMIN');
      expect(captured[0].headers['x-mcp-quota-checked']).toBe('1');
      expect(captured[0].headers['x-mcp-upstream-hop']).toBe('ts-proxy');
      expect(captured[0].headers.authorization).toBe('Bearer opgts_raw_client');

      const getReq = new NextRequest('http://localhost/api/mcp/hub', { method: 'GET' });
      const getRes = await proxyRequestToGoMcp(
        getReq,
        '/api/mcp/hub',
        { userId: 'u-123', role: 'USER', response: null },
        { rpc: false },
      );
      expect(getRes.status).toBe(200);
      expect(captured[1].method).toBe('GET');
      expect(captured[1].headers['x-mcp-quota-checked']).toBeUndefined();

      // Loop detection fails closed 502.
      const loopReq = new NextRequest('http://localhost/api/mcp/hub', {
        method: 'POST',
        headers: { 'x-mcp-upstream-hop': 'ts-proxy' },
        body: '{}',
      });
      const loopRes = await proxyRequestToGoMcp(
        loopReq,
        '/api/mcp/hub',
        { userId: 'u-123', role: 'USER', response: null },
        { rpc: true },
      );
      expect(loopRes.status).toBe(502);

      // Missing INTERNAL_API_TOKEN fails closed 500.
      delete process.env.INTERNAL_API_TOKEN;
      registerRuntimeEndpointsResolver(() => ({ mcpGo: stub.baseUrl, internalApiToken: '' } as any));
      const noTokRes = await proxyRequestToGoMcp(
        new NextRequest('http://localhost/api/mcp/hub', { method: 'POST', body: '{}' }),
        '/api/mcp/hub',
        { userId: 'u-123', role: 'USER', response: null },
        { rpc: true },
      );
      expect(noTokRes.status).toBe(500);

      // Unreachable upstream fails closed 502.
      await stub.close();
      registerRuntimeEndpointsResolver(() => ({ mcpGo: stub.baseUrl, internalApiToken: 'secret-go-tok' } as any));
      const downRes = await proxyRequestToGoMcp(
        new NextRequest('http://localhost/api/mcp/hub', { method: 'POST', body: '{}' }),
        '/api/mcp/hub',
        { userId: 'u-123', role: 'USER', response: null },
        { rpc: true },
      );
      expect(downRes.status).toBe(502);
    } finally {
      registerRuntimeEndpointsResolver(null);
      if (prevTokenEnv === undefined) delete process.env.INTERNAL_API_TOKEN;
      else process.env.INTERNAL_API_TOKEN = prevTokenEnv;
      await stub.close().catch(() => {});
    }
  });

  it('Next.js /api/mcp/* 路由收敛 Go 代理与协议免配额放行', async () => {
    const paths: string[] = [];
    const stub = await startStubGoMcpServer((req, _body, res) => {
      paths.push(`${req.method} ${req.url} quota=${req.headers['x-mcp-quota-checked'] ?? ''}`);
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { proxied: req.url } }));
    });

    const tokenValue = `opgts_unit_route_${Date.now()}`;
    const findTokenSpy = vi.spyOn(prisma.mcpApiToken, 'findFirst').mockImplementation(async (args: any) => {
      if (args?.where?.tokenHash && typeof args.where.tokenHash === 'string') {
        return { id: 'tok-u1', userId: 'user-route-1' } as any;
      }
      return null;
    });
    const findUserSpy = vi.spyOn(prisma.user, 'findUnique').mockResolvedValue({ role: 'PRO' } as any);
    const rateSpy = vi.spyOn(McpRateLimiter, 'checkLimit').mockResolvedValue({ allowed: true } as any);

    try {
      registerRuntimeEndpointsResolver(() => ({ mcpGo: stub.baseUrl, internalApiToken: 'route-secret' } as any));

      // Bad token rejects 401 before touching upstream.
      findTokenSpy.mockResolvedValueOnce(null);
      const unauth = await repoRoute.POST(
        new NextRequest('http://localhost/api/mcp/acme/demo', {
          method: 'POST',
          headers: { authorization: `Bearer opgts_bad_${Date.now()}` },
          body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call' }),
        }),
        { params: Promise.resolve({ owner: 'acme', repo: 'demo' }) },
      );
      expect(unauth.status).toBe(401);
      expect(unauth.headers.get('WWW-Authenticate')).toContain('Bearer');

      // Free protocol methods (notifications/*, resources/templates/list, completion/complete) skip rate limiter.
      for (const freeMethod of ['notifications/progress', 'resources/templates/list', 'completion/complete']) {
        const freeRes = await hubRoute.POST(
          new NextRequest('http://localhost/api/mcp/hub', {
            method: 'POST',
            headers: { authorization: `Bearer ${tokenValue}` },
            body: JSON.stringify({ jsonrpc: '2.0', id: 2, method: freeMethod }),
          }),
        );
        expect(freeRes.status).toBe(200);
      }
      expect(rateSpy).not.toHaveBeenCalled();

      // Metered tools/call increments rate limit once and forwards x-mcp-quota-checked: 1.
      const repoRes = await repoRoute.POST(
        new NextRequest('http://localhost/api/mcp/acme/demo?edition=ed_a', {
          method: 'POST',
          headers: { authorization: `Bearer ${tokenValue}` },
          body: JSON.stringify({ jsonrpc: '2.0', id: 3, method: 'tools/call' }),
        }),
        { params: Promise.resolve({ owner: 'acme', repo: 'demo' }) },
      );
      expect(repoRes.status).toBe(200);
      expect(rateSpy).toHaveBeenCalledTimes(1);

      // /api/mcp/bookshelf forwards to canonical Go /api/mcp/hub; bundle validates non-empty bundleId.
      const bookshelfRes = await bookshelfRoute.GET(
        new NextRequest('http://localhost/api/mcp/bookshelf', {
          method: 'GET',
          headers: { authorization: `Bearer ${tokenValue}` },
        }),
      );
      expect(bookshelfRes.status).toBe(200);

      const emptyBundle = await bundleRoute.GET(
        new NextRequest('http://localhost/api/mcp/bundle/%20', {
          method: 'GET',
          headers: { authorization: `Bearer ${tokenValue}` },
        }),
        { params: Promise.resolve({ bundleId: '   ' }) },
      );
      expect(emptyBundle.status).toBe(400);

      const okBundle = await bundleRoute.POST(
        new NextRequest('http://localhost/api/mcp/bundle/bun-1', {
          method: 'POST',
          headers: { authorization: `Bearer ${tokenValue}` },
          body: JSON.stringify({ jsonrpc: '2.0', id: 4, method: 'tools/list' }),
        }),
        { params: Promise.resolve({ bundleId: 'bun-1' }) },
      );
      expect(okBundle.status).toBe(200);

      expect(paths).toContain('POST /api/mcp/acme/demo?edition=ed_a quota=1');
      expect(paths).toContain('GET /api/mcp/hub quota=');
      expect(paths).toContain('POST /api/mcp/bundle/bun-1 quota=1');
    } finally {
      findTokenSpy.mockRestore();
      findUserSpy.mockRestore();
      rateSpy.mockRestore();
      registerRuntimeEndpointsResolver(null);
      await stub.close().catch(() => {});
    }
  });
});
