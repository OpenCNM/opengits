import { NextRequest, NextResponse } from 'next/server';
import { ENGINE_CONFIG } from '@/lib/config';
import { getCorsHeaders } from '@/lib/constants';
import { resolveRuntimeEndpoints } from '@/lib/runtime-endpoints';
import { recordMcpClientPresence } from './mcp-heartbeat';
import type { McpGuardResult } from './request-guard';

const DEFAULT_MCP_SIDECAR_PORT = '8081';
const DEFAULT_WORKER_SIDECAR_PORT = '8082';
const DEFAULT_MCP_PROXY_TIMEOUT_MS = 30_000;
const MCP_UPSTREAM_HOP_HEADER = 'x-mcp-upstream-hop';

const PASSTHROUGH_REQUEST_HEADERS = [
  'accept',
  'authorization',
  'content-type',
  'cookie',
  'mcp-client-name',
  'mcp-client-version',
  'mcp-protocol-version',
  'mcp-session-id',
  'user-agent',
  'x-client-version',
  'x-forwarded-for',
  'x-mcp-client-name',
] as const;

const PASSTHROUGH_RESPONSE_HEADERS = [
  'content-type',
  'mcp-session-id',
  'retry-after',
  'www-authenticate',
  'x-ratelimit-limit',
  'x-ratelimit-remaining',
  'x-ratelimit-reset',
] as const;

type ExtendedRuntimeEndpoints = ReturnType<typeof resolveRuntimeEndpoints> & {
  mcpGo?: string;
  mcpSidecar?: string;
};

function parseListenPort(addr: string | undefined): string | null {
  if (!addr) return null;
  const trimmed = addr.trim();
  if (!trimmed) return null;
  const colonIdx = trimmed.lastIndexOf(':');
  const candidate = colonIdx >= 0 ? trimmed.slice(colonIdx + 1) : trimmed;
  return /^\d+$/.test(candidate) ? candidate : null;
}

export function resolveGoMcpEndpoint(): string {
  const runtime = resolveRuntimeEndpoints() as ExtendedRuntimeEndpoints | null;
  const direct =
    runtime?.mcpGo?.trim() ||
    runtime?.mcpSidecar?.trim() ||
    process.env.MCP_SIDECAR_URL?.trim() ||
    process.env.MCP_GO_URL?.trim();
  if (direct) {
    return direct.replace(/\/+$/, '');
  }

  const workerBase = (
    runtime?.workerSidecar?.trim() || ENGINE_CONFIG.endpoints.workerSidecar
  ).replace(/\/+$/, '');
  const parsed = new URL(workerBase);
  const mcpPort = parseListenPort(process.env.MCP_SIDECAR_ADDR) || DEFAULT_MCP_SIDECAR_PORT;
  if (parsed.port === DEFAULT_WORKER_SIDECAR_PORT || (!parsed.port && parsed.protocol === 'http:')) {
    parsed.port = mcpPort;
  }
  return parsed.toString().replace(/\/+$/, '');
}

export function resolveInternalApiToken(): string {
  const runtime = resolveRuntimeEndpoints();
  return runtime?.internalApiToken?.trim() || process.env.INTERNAL_API_TOKEN?.trim() || '';
}

function mcpProxyError(
  status: number,
  message: string,
  opts: { rpc: boolean; cors: Record<string, string> },
): NextResponse {
  if (opts.rpc) {
    return NextResponse.json(
      { jsonrpc: '2.0', error: { code: -32603, message }, id: null },
      { status, headers: opts.cors },
    );
  }
  return NextResponse.json({ error: message }, { status, headers: opts.cors });
}

export interface ProxyGoMcpOptions {
  rpc: boolean;
  quotaChecked?: boolean;
  cors?: Record<string, string>;
}

export async function proxyRequestToGoMcp(
  request: NextRequest,
  targetPathname: string,
  guard: McpGuardResult,
  options: ProxyGoMcpOptions,
): Promise<NextResponse> {
  const cors = options.cors ?? getCorsHeaders('GET, POST, OPTIONS');

  if (request.headers.get(MCP_UPSTREAM_HOP_HEADER)) {
    return mcpProxyError(502, 'MCP proxy loop detected', { rpc: options.rpc, cors });
  }

  const internalToken = resolveInternalApiToken();
  if (!internalToken) {
    console.error('[mcp-go-proxy] INTERNAL_API_TOKEN is not configured; failing closed');
    return mcpProxyError(500, 'MCP proxy internal authentication is not configured', {
      rpc: options.rpc,
      cors,
    });
  }

  if (options.rpc && guard.userId) {
    const clientHeader =
      request.headers.get('x-mcp-client-name') ||
      request.headers.get('mcp-client-name') ||
      request.headers.get('user-agent') ||
      'Unknown Client';
    const clientVer =
      request.headers.get('x-client-version') ||
      request.headers.get('mcp-client-version') ||
      undefined;
    recordMcpClientPresence(
      guard.userId,
      clientHeader,
      request.headers.get('x-forwarded-for')?.split(',')[0] || undefined,
      clientVer,
    );
  }

  let targetUrl: URL;
  try {
    targetUrl = new URL(targetPathname, resolveGoMcpEndpoint());
    const incomingUrl = new URL(request.url);
    targetUrl.search = incomingUrl.search;
  } catch (err) {
    console.error('[mcp-go-proxy] Invalid Go MCP endpoint URL:', err);
    return mcpProxyError(500, 'Invalid MCP backend endpoint configuration', {
      rpc: options.rpc,
      cors,
    });
  }

  const forwardHeaders = new Headers();
  for (const name of PASSTHROUGH_REQUEST_HEADERS) {
    const val = request.headers.get(name);
    if (val) {
      forwardHeaders.set(name, val);
    }
  }
  forwardHeaders.set('x-internal-token', internalToken);
  forwardHeaders.set('x-mcp-user-id', guard.userId);
  forwardHeaders.set('x-mcp-user-role', guard.role || 'USER');
  forwardHeaders.set(MCP_UPSTREAM_HOP_HEADER, 'ts-proxy');
  if (options.quotaChecked) {
    forwardHeaders.set('x-mcp-quota-checked', '1');
  }

  let bodyBytes: ArrayBuffer | undefined;
  if (request.method !== 'GET' && request.method !== 'HEAD') {
    bodyBytes = await request.arrayBuffer();
    if (!forwardHeaders.has('content-type')) {
      forwardHeaders.set('content-type', 'application/json');
    }
  }

  const timeoutMs = Number(process.env.MCP_PROXY_TIMEOUT_MS) || DEFAULT_MCP_PROXY_TIMEOUT_MS;
  const timeoutSignal = AbortSignal.timeout(timeoutMs);
  const signal =
    typeof AbortSignal.any === 'function' && request.signal
      ? AbortSignal.any([request.signal, timeoutSignal])
      : timeoutSignal;

  let upstream: Response;
  try {
    upstream = await fetch(targetUrl, {
      method: request.method,
      headers: forwardHeaders,
      body: bodyBytes,
      signal,
    });
  } catch (err) {
    console.error(`[mcp-go-proxy] Failed forwarding ${request.method} ${targetPathname} to Go MCP:`, err);
    return mcpProxyError(502, 'MCP backend unavailable', { rpc: options.rpc, cors });
  }

  const responseHeaders = new Headers(cors);
  for (const name of PASSTHROUGH_RESPONSE_HEADERS) {
    const val = upstream.headers.get(name);
    if (val) {
      responseHeaders.set(name, val);
    }
  }

  const contentType = upstream.headers.get('content-type') || '';
  if (contentType.includes('text/event-stream') && upstream.body) {
    return new NextResponse(upstream.body, {
      status: upstream.status,
      headers: responseHeaders,
    });
  }

  const payload = await upstream.arrayBuffer();
  return new NextResponse(payload, {
    status: upstream.status,
    headers: responseHeaders,
  });
}
