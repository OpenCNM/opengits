import http from 'node:http';
import { NextRequest } from 'next/server';
import { describe, test, expect, afterAll } from 'vitest';
import { prisma } from '@/lib/db';
import { generateApiToken, hashApiToken } from '@/lib/mcp/token-auth';
import { registerRuntimeEndpointsResolver } from '@/lib/runtime-endpoints';
import * as repoRoute from '@/app/api/mcp/[owner]/[repo]/route';
import * as bundleRoute from '@/app/api/mcp/bundle/[bundleId]/route';
import * as hubRoute from '@/app/api/mcp/hub/route';
import * as bookshelfRoute from '@/app/api/mcp/bookshelf/route';

const HAS_TEST_DB = Boolean(process.env.DATABASE_URL);
const createdUserIds: string[] = [];

async function startStubGoMcpServer(
  onRequest: (req: http.IncomingMessage, body: string, res: http.ServerResponse) => void,
) {
  const srv = http.createServer((req, res) => {
    const chunks: Buffer[] = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => onRequest(req, Buffer.concat(chunks).toString('utf8'), res));
  });
  await new Promise<void>((resolve) => srv.listen(0, 'localhost', resolve));
  const addr = srv.address();
  const port = typeof addr === 'object' && addr ? addr.port : 0;
  return {
    baseUrl: `http://localhost:${port}`,
    close: () => new Promise<void>((resolve, reject) => srv.close((err) => (err ? reject(err) : resolve()))),
  };
}

afterAll(async () => {
  registerRuntimeEndpointsResolver(null);
  if (createdUserIds.length > 0) {
    await prisma.mcpApiToken.deleteMany({ where: { userId: { in: createdUserIds } } }).catch(() => {});
    await prisma.user.deleteMany({ where: { id: { in: createdUserIds } } }).catch(() => {});
  }
});

test('Next.js /api/mcp/* 路由拒绝无效 Bearer（401 + WWW-Authenticate challenge）', async () => {
  const res = await repoRoute.POST(
    new NextRequest('http://localhost/api/mcp/acme/demo', {
      method: 'POST',
      headers: { authorization: `Bearer opgts_invalid_${Date.now()}` },
      body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/list' }),
    }),
    { params: Promise.resolve({ owner: 'acme', repo: 'demo' }) },
  );
  expect(res.status).toBe(401);
  expect(res.headers.get('WWW-Authenticate')).toContain('Bearer');
});

describe.skipIf(!HAS_TEST_DB)('Go MCP Proxy Route Convergence (Real DB Token + Local Go MCP Stub)', () => {
  test('POST & GET on /api/mcp/{[owner]/[repo], bundle/[bundleId], hub, bookshelf} proxy to Go MCP with trusted headers', async () => {
    const user = await prisma.user.create({
      data: { email: `mcp-proxy-${Date.now()}@test.local`, name: 'MCP Proxy Integration' },
    });
    createdUserIds.push(user.id);

    const plaintext = generateApiToken();
    await prisma.mcpApiToken.create({
      data: {
        userId: user.id,
        name: 'integration-proxy',
        tokenHash: hashApiToken(plaintext),
        prefix: plaintext.slice(0, 8),
      },
    });

    const recorded: Array<{ method?: string; url?: string; headers: http.IncomingHttpHeaders }> = [];
    const stub = await startStubGoMcpServer((req, _body, res) => {
      if (req.url?.startsWith('/v1/')) {
        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ ok: true }));
        return;
      }
      recorded.push({ method: req.method, url: req.url, headers: req.headers });
      res.writeHead(200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ jsonrpc: '2.0', id: 1, result: { path: req.url } }));
    });

    try {
      registerRuntimeEndpointsResolver(() => ({
        mcpGo: stub.baseUrl,
        workerSidecar: stub.baseUrl,
        internalApiToken: 'integration-secret-token',
      } as any));

      const authHeaders = {
        authorization: `Bearer ${plaintext}`,
        'content-type': 'application/json',
      };

      const repoPost = await repoRoute.POST(
        new NextRequest('http://localhost/api/mcp/vercel/next.js?edition=ed_pro', {
          method: 'POST',
          headers: authHeaders,
          body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name: 'browse' } }),
        }),
        { params: Promise.resolve({ owner: 'vercel', repo: 'next.js' }) },
      );
      expect(repoPost.status).toBe(200);

      const bundleGet = await bundleRoute.GET(
        new NextRequest('http://localhost/api/mcp/bundle/demo-bundle', {
          method: 'GET',
          headers: { authorization: `Bearer ${plaintext}` },
        }),
        { params: Promise.resolve({ bundleId: 'demo-bundle' }) },
      );
      expect(bundleGet.status).toBe(200);

      const hubPost = await hubRoute.POST(
        new NextRequest('http://localhost/api/mcp/hub', {
          method: 'POST',
          headers: authHeaders,
          body: JSON.stringify({ jsonrpc: '2.0', id: 2, method: 'tools/list' }),
        }),
      );
      expect(hubPost.status).toBe(200);

      const bookshelfPost = await bookshelfRoute.POST(
        new NextRequest('http://localhost/api/mcp/bookshelf', {
          method: 'POST',
          headers: authHeaders,
          body: JSON.stringify({ jsonrpc: '2.0', id: 3, method: 'initialize' }),
        }),
      );
      expect(bookshelfPost.status).toBe(200);

      expect(recorded).toHaveLength(4);
      expect(recorded[0].url).toBe('/api/mcp/vercel/next.js?edition=ed_pro');
      expect(recorded[0].headers['x-internal-token']).toBe('integration-secret-token');
      expect(recorded[0].headers['x-mcp-user-id']).toBe(user.id);
      expect(recorded[0].headers['x-mcp-quota-checked']).toBe('1');
      expect(recorded[1].url).toBe('/api/mcp/bundle/demo-bundle');
      expect(recorded[1].headers['x-mcp-quota-checked']).toBeUndefined();
      expect(recorded[2].url).toBe('/api/mcp/hub');
      expect(recorded[3].url).toBe('/api/mcp/hub');

      await stub.close();
      const downRes = await hubRoute.POST(
        new NextRequest('http://localhost/api/mcp/hub', {
          method: 'POST',
          headers: authHeaders,
          body: JSON.stringify({ jsonrpc: '2.0', id: 4, method: 'tools/list' }),
        }),
      );
      expect(downRes.status).toBe(502);
    } finally {
      registerRuntimeEndpointsResolver(null);
      await stub.close().catch(() => {});
    }
  });
});
