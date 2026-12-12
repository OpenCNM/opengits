import { lookup as dnsLookup } from 'node:dns/promises';
import net from 'node:net';
import { Agent, fetch as undiciFetch, type RequestInit as UndiciRequestInit } from 'undici';
import { ignoreBestEffort } from '@/lib/best-effort';
import { isPublicHttpEndpoint } from '@/lib/url-inspector';

export interface SafeFetchDnsEntry {
  address: string;
  family: number;
}

export interface SafeExternalFetchTestDeps {
  lookup?: (hostname: string) => Promise<SafeFetchDnsEntry[]>;
  allowLoopback?: boolean;
}

export interface SafeExternalFetchOptions extends RequestInit {
  maxRedirects?: number;
  timeoutMs?: number;
  _testDeps?: SafeExternalFetchTestDeps;
}

export class SafeExternalFetchError extends Error {
  readonly code: 'SSRF_BLOCKED' | 'TOO_MANY_REDIRECTS';
  constructor(code: 'SSRF_BLOCKED' | 'TOO_MANY_REDIRECTS', message: string) {
    super(message);
    this.name = 'SafeExternalFetchError';
    this.code = code;
  }
}

const REDIRECT_STATUSES = new Set([301, 302, 303, 307, 308]);

function isPrivateOrNonPublicIPv4Str(ip: string): boolean {
  const parts = ip.split('.');
  if (parts.length !== 4) return true;
  const nums = parts.map((p) => Number.parseInt(p, 10));
  if (nums.some((n) => !Number.isInteger(n) || n < 0 || n > 255)) return true;
  const val = ((nums[0] << 24) | (nums[1] << 16) | (nums[2] << 8) | nums[3]) >>> 0;
  if (val <= 0x00ffffff) return true; // 0.0.0.0/8
  if (val >= 0x0a000000 && val <= 0x0affffff) return true; // 10.0.0.0/8
  if (val >= 0x64400000 && val <= 0x647fffff) return true; // 100.64.0.0/10
  if (val >= 0x7f000000 && val <= 0x7fffffff) return true; // 127.0.0.0/8
  if (val >= 0xa9fe0000 && val <= 0xa9feffff) return true; // 169.254.0.0/16
  if (val >= 0xac100000 && val <= 0xac1fffff) return true; // 172.16.0.0/12
  if (val >= 0xc0000000 && val <= 0xc00000ff) return true; // 192.0.0.0/24
  if (val >= 0xc0000200 && val <= 0xc00002ff) return true; // 192.0.2.0/24
  if (val >= 0xc0586300 && val <= 0xc05863ff) return true; // 192.88.99.0/24
  if (val >= 0xc0a80000 && val <= 0xc0a8ffff) return true; // 192.168.0.0/16
  if (val >= 0xc6120000 && val <= 0xc613ffff) return true; // 198.18.0.0/15
  if (val >= 0xc6336400 && val <= 0xc63364ff) return true; // 198.51.100.0/24
  if (val >= 0xcb007100 && val <= 0xcb0071ff) return true; // 203.0.113.0/24
  if (val >= 0xe0000000) return true; // multicast & reserved
  return false;
}

function parseIPv4ToUint32(ip: string): number | null {
  const parts = ip.split('.');
  if (parts.length !== 4) return null;
  let value = 0;
  for (const part of parts) {
    if (!/^\d+$/.test(part)) return null;
    const n = Number(part);
    if (n < 0 || n > 255) return null;
    value = ((value << 8) | n) >>> 0;
  }
  return value;
}

function uint32ToIPv4Str(v: number): string {
  return `${(v >>> 24) & 0xff}.${(v >>> 16) & 0xff}.${(v >>> 8) & 0xff}.${v & 0xff}`;
}

function parseIPv6ToGroups(ip: string): number[] | null {
  const halves = ip.split('::');
  if (halves.length > 2) return null;

  const parsePart = (part: string): number[] | null => {
    if (!part) return [];
    const tokens = part.split(':');
    const out: number[] = [];
    for (let i = 0; i < tokens.length; i++) {
      const tok = tokens[i];
      if (tok.includes('.')) {
        if (i !== tokens.length - 1) return null;
        const v4 = parseIPv4ToUint32(tok);
        if (v4 === null) return null;
        out.push((v4 >>> 16) & 0xffff, v4 & 0xffff);
      } else {
        if (!/^[0-9a-f]{1,4}$/i.test(tok)) return null;
        out.push(Number.parseInt(tok, 16));
      }
    }
    return out;
  };

  const left = parsePart(halves[0]);
  if (!left) return null;
  if (halves.length === 1) {
    return left.length === 8 ? left : null;
  }
  const right = parsePart(halves[1]);
  if (!right) return null;
  const missing = 8 - (left.length + right.length);
  if (missing < 1) return null;
  return [...left, ...new Array<number>(missing).fill(0), ...right];
}

function isPublicIPv6Groups(g: number[]): boolean {
  const [g0, g1, g2, g3, g4, g5, g6, g7] = g;
  const embeddedV4 = ((g6 << 16) | g7) >>> 0;

  // ::/128 (unspecified) and ::1/128 (loopback)
  if (g0 === 0 && g1 === 0 && g2 === 0 && g3 === 0 && g4 === 0 && g5 === 0 && g6 === 0 && (g7 === 0 || g7 === 1)) {
    return false;
  }
  // ::ffff:0:0/96 (IPv4-mapped) — check embedded IPv4
  if (g0 === 0 && g1 === 0 && g2 === 0 && g3 === 0 && g4 === 0 && g5 === 0xffff) {
    return !isPrivateOrNonPublicIPv4Str(uint32ToIPv4Str(embeddedV4));
  }
  // ::ffff:0:0:0/96 (IPv4-translated / SIIT)
  if (g0 === 0 && g1 === 0 && g2 === 0 && g3 === 0 && g4 === 0xffff && g5 === 0) {
    return false;
  }
  // ::/96 (deprecated IPv4-compatible) — check embedded IPv4
  if (g0 === 0 && g1 === 0 && g2 === 0 && g3 === 0 && g4 === 0 && g5 === 0) {
    return !isPrivateOrNonPublicIPv4Str(uint32ToIPv4Str(embeddedV4));
  }
  // 64:ff9b::/96 (NAT64 well-known prefix) — check embedded IPv4
  if (g0 === 0x0064 && g1 === 0xff9b && g2 === 0 && g3 === 0 && g4 === 0 && g5 === 0) {
    return !isPrivateOrNonPublicIPv4Str(uint32ToIPv4Str(embeddedV4));
  }
  // 64:ff9b:1::/48 (NAT64 local-use)
  if (g0 === 0x0064 && g1 === 0xff9b && g2 === 0x0001) {
    return false;
  }
  // 100::/64 (discard-only)
  if (g0 === 0x0100 && g1 === 0 && g2 === 0 && g3 === 0) {
    return false;
  }
  // 2001:db8::/32 (documentation)
  if (g0 === 0x2001 && g1 === 0x0db8) {
    return false;
  }
  // 2002::/16 (6to4) — check embedded IPv4 in g1:g2
  if (g0 === 0x2002) {
    const v4From6to4 = ((g1 << 16) | g2) >>> 0;
    return !isPrivateOrNonPublicIPv4Str(uint32ToIPv4Str(v4From6to4));
  }
  // fc00::/7 (unique local), fe80::/10 (link-local), fec0::/10 (deprecated site-local), ff00::/8 (multicast)
  if ((g0 & 0xfe00) === 0xfc00) return false;
  if ((g0 & 0xffc0) === 0xfe80) return false;
  if ((g0 & 0xffc0) === 0xfec0) return false;
  if ((g0 & 0xff00) === 0xff00) return false;

  return true;
}

export function isPublicResolvedIP(rawIp: string): boolean {
  const clean = rawIp.trim().toLowerCase().replace(/^\[|\]$/g, '');
  const zoneIdx = clean.indexOf('%');
  const ipOnly = zoneIdx >= 0 ? clean.slice(0, zoneIdx) : clean;
  if (net.isIPv4(ipOnly)) {
    return !isPrivateOrNonPublicIPv4Str(ipOnly);
  }
  if (net.isIPv6(ipOnly)) {
    const groups = parseIPv6ToGroups(ipOnly);
    if (!groups) return false;
    return isPublicIPv6Groups(groups);
  }
  return false;
}

async function resolveAndPinAddress(
  targetUrl: string,
  testDeps?: SafeExternalFetchTestDeps
): Promise<SafeFetchDnsEntry> {
  const parsed = new URL(targetUrl);
  if (!testDeps?.allowLoopback && !isPublicHttpEndpoint(targetUrl)) {
    throw new SafeExternalFetchError(
      'SSRF_BLOCKED',
      `Blocked non-public or forbidden endpoint: ${parsed.hostname}`,
    );
  }
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
    throw new SafeExternalFetchError('SSRF_BLOCKED', `Blocked protocol: ${parsed.protocol}`);
  }

  const host = parsed.hostname.replace(/^\[|\]$/g, '');
  if (net.isIP(host)) {
    if (!testDeps?.allowLoopback && !isPublicResolvedIP(host)) {
      throw new SafeExternalFetchError('SSRF_BLOCKED', `Blocked non-public IP literal: ${host}`);
    }
    return { address: host, family: net.isIPv6(host) ? 6 : 4 };
  }

  const resolved = testDeps?.lookup
    ? await testDeps.lookup(host)
    : await dnsLookup(host, { all: true, verbatim: true });

  if (!resolved || resolved.length === 0) {
    throw new SafeExternalFetchError('SSRF_BLOCKED', `DNS resolved no addresses for ${host}`);
  }

  let chosen: SafeFetchDnsEntry | null = null;
  for (const entry of resolved) {
    if (!testDeps?.allowLoopback && !isPublicResolvedIP(entry.address)) {
      throw new SafeExternalFetchError(
        'SSRF_BLOCKED',
        `DNS resolved to private/loopback IP ${entry.address} for host ${host}`,
      );
    }
    if (!chosen || (chosen.family !== 4 && entry.family === 4)) {
      chosen = entry;
    }
  }
  return chosen ?? resolved[0];
}

function buildPinnedAgent(pinned: SafeFetchDnsEntry): Agent {
  // Bind the TCP socket directly to the pre-verified IP so DNS rebinding between check and connect cannot occur.
  return new Agent({
    keepAliveTimeout: 500,
    keepAliveMaxTimeout: 500,
    connect: {
      lookup: (_hostname, opts, cb) => {
        if (opts && (opts as { all?: boolean }).all) {
          cb(null, [{ address: pinned.address, family: pinned.family as 4 | 6 }]);
          return;
        }
        cb(null, pinned.address, pinned.family);
      },
    },
  });
}

// Performs outbound fetch with connect-time DNS pinning and manual per-hop redirect SSRF validation.
export async function safeExternalFetch(
  input: string | URL | Request,
  options: SafeExternalFetchOptions = {}
): Promise<Response> {
  const { maxRedirects = 5, timeoutMs, _testDeps, ...restInit } = options;

  let currentUrl: string;
  let method: string;
  let headers: Headers;
  let body: BodyInit | null | undefined;
  let signal = restInit.signal;

  if (input instanceof Request) {
    currentUrl = input.url;
    method = (restInit.method ?? input.method).toUpperCase();
    headers = new Headers(input.headers);
    if (restInit.headers) {
      new Headers(restInit.headers).forEach((v, k) => headers.set(k, v));
    }
    body = restInit.body ?? (input.body ? ((await input.arrayBuffer()) as unknown as BodyInit) : undefined);
    signal = signal ?? input.signal;
  } else {
    currentUrl = typeof input === 'string' ? input : input.toString();
    method = (restInit.method ?? 'GET').toUpperCase();
    headers = new Headers(restInit.headers);
    body = restInit.body;
  }

  const effectiveSignal =
    signal ?? (timeoutMs && timeoutMs > 0 ? AbortSignal.timeout(timeoutMs) : undefined);

  for (let hop = 0; hop <= maxRedirects; hop++) {
    const pinned = await resolveAndPinAddress(currentUrl, _testDeps);
    const dispatcher = buildPinnedAgent(pinned);

    const fetchInit: UndiciRequestInit = {
      method,
      headers,
      redirect: 'manual',
      dispatcher,
      ...(body !== undefined && body !== null && method !== 'GET' && method !== 'HEAD' ? { body: body as never } : {}),
      ...(effectiveSignal ? { signal: effectiveSignal } : {}),
    };

    let res: Awaited<ReturnType<typeof undiciFetch>>;
    try {
      res = await undiciFetch(currentUrl, fetchInit);
    } catch (err) {
      void dispatcher.destroy().catch(ignoreBestEffort);
      throw err;
    }
    if (REDIRECT_STATUSES.has(res.status)) {
      const loc = res.headers.get('location');
      await res.body?.cancel().catch(ignoreBestEffort);
      void dispatcher.close().catch(ignoreBestEffort);
      if (!loc) {
        return res as unknown as Response;
      }
      if (hop >= maxRedirects) {
        throw new SafeExternalFetchError(
          'TOO_MANY_REDIRECTS',
          `Exceeded max redirects (${maxRedirects})`,
        );
      }
      const prevUrl = new URL(currentUrl);
      const nextUrl = new URL(loc, prevUrl);
      if (prevUrl.protocol === 'https:' && nextUrl.protocol === 'http:') {
        throw new SafeExternalFetchError(
          'SSRF_BLOCKED',
          `Blocked HTTPS downgrade redirect to ${nextUrl.toString()}`,
        );
      }
      if (res.status === 303 || ((res.status === 301 || res.status === 302) && method === 'POST')) {
        method = 'GET';
        body = undefined;
        headers.delete('content-type');
        headers.delete('content-length');
      }
      if (!prevUrl.origin || nextUrl.origin !== prevUrl.origin) {
        headers.delete('authorization');
        headers.delete('x-api-key');
        headers.delete('cookie');
      }
      currentUrl = nextUrl.toString();
      continue;
    }

    // Wrap response so callers get standard Response semantics; short keepAlive drains dispatcher cleanly.
    return res as unknown as Response;
  }

  throw new SafeExternalFetchError('TOO_MANY_REDIRECTS', `Exceeded max redirects (${maxRedirects})`);
}
