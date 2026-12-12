#!/usr/bin/env node
/**
 * API 路由强制 defineRoute 门禁（防止新建裸路由遗漏鉴权/能力声明/限流）
 *
 * 规则：apps/client/src/app/api/<...>/route.ts 必须通过 defineRoute(...) 声明处理器；
 * 仅协议型端点（OAuth / Webhook / SSE 流 / 内部网关 / MCP / 静态健康检查）允许登记在 RAW_ROUTE_ALLOWLIST。
 * 冻结只缩不涨：任何未登记的新裸路由直接阻断 CI。
 */
import fs from 'node:fs';
import path from 'node:path';

const ROOT_DIR = process.cwd();
const SRC_ROOT = path.join(ROOT_DIR, 'apps', 'client', 'src');
const API_ROOT = path.join(SRC_ROOT, 'app', 'api');

const RAW_ROUTE_ALLOWLIST = new Set([
  // OAuth 2.1 / RFC 8707 protocol endpoints (form/redirect/custom JSON semantics)
  'apps/client/src/app/api/auth/oauth/authorize/route.ts',
  'apps/client/src/app/api/auth/oauth/register/route.ts',
  'apps/client/src/app/api/auth/oauth/token/route.ts',
  // External HMAC Webhook & Internal Sidecar/Cron token-guarded endpoints
  'apps/client/src/app/api/webhooks/github/route.ts',
  'apps/client/src/app/api/tasks/publish-fanout-reconcile/route.ts',
  'apps/client/src/app/api/internal/auth/verify-session/route.ts',
  'apps/client/src/app/api/internal/job/import-reward/route.ts',
  'apps/client/src/app/api/internal/llm/generate/route.ts',
  'apps/client/src/app/api/internal/revalidate/route.ts',
  'apps/client/src/app/api/internal/scheduler/auto-update-once/route.ts',
  'apps/client/src/app/api/internal/scheduler/review-patrol/route.ts',
  // MCP JSON-RPC / Streamable HTTP & SSE streaming endpoints
  'apps/client/src/app/api/mcp/[owner]/[repo]/route.ts',
  'apps/client/src/app/api/mcp/active-clients/stream/route.ts',
  'apps/client/src/app/api/mcp/bookshelf/route.ts',
  'apps/client/src/app/api/mcp/bundle/[bundleId]/route.ts',
  'apps/client/src/app/api/mcp/hub/bundles/route.ts',
  'apps/client/src/app/api/mcp/hub/promotions/route.ts',
  'apps/client/src/app/api/mcp/hub/route.ts',
  'apps/client/src/app/api/mcp/open-docs/route.ts',
  'apps/client/src/app/api/ingest-jobs/[id]/events/route.ts',
  // Raw binary / text / CORS proxy / telemetry / health endpoints
  'apps/client/src/app/api/health/route.ts',
  'apps/client/src/app/api/assets/[owner]/[repo]/[...path]/route.ts',
  'apps/client/src/app/api/docs-content/[owner]/[repo]/[...slug]/route.ts',
  'apps/client/src/app/api/llms-txt/[owner]/[repo]/route.ts',
  'apps/client/src/app/api/repos/[owner]/[repo]/openapi/route.ts',
  'apps/client/src/app/api/search/index/[owner]/[repo]/route.ts',
  'apps/client/src/app/api/monitor/route.ts',
  'apps/client/src/app/api/scout/route.ts',
  'apps/client/src/app/api/telemetry/route.ts',
  'apps/client/src/app/api/translate-outline/route.ts',
]);

function walkRouteFiles(dir, out = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      walkRouteFiles(full, out);
    } else if (entry.name === 'route.ts') {
      out.push(full);
    }
  }
  return out;
}

const routeFiles = walkRouteFiles(API_ROOT);
const rawExportRe = /export\s+async\s+function\s+(GET|POST|PUT|PATCH|DELETE)\b/;

const violations = [];
let rawCount = 0;
let definedCount = 0;

for (const file of routeFiles) {
  const rel = path.relative(ROOT_DIR, file).replace(/\\/g, '/');
  const content = fs.readFileSync(file, 'utf-8');
  if (rawExportRe.test(content)) {
    rawCount++;
    if (!RAW_ROUTE_ALLOWLIST.has(rel)) {
      violations.push(rel);
    }
  } else {
    definedCount++;
  }
}

if (violations.length > 0) {
  console.error(`\n❌ [API Route Linter] 检出 ${violations.length} 个未登记的裸 API 路由（未使用 defineRoute）：\n`);
  for (const v of violations) console.error(`  - ${v}`);
  console.error(
    '\n处置：请使用 defineRoute({ scope, auth, capability, ... }) 封装路由；仅协议/流式端点可在 scripts/lint-api-routes.mjs 登记。\n'
  );
  process.exit(1);
}

// 2. Build Next.js App Router regex table & validate all frontend /api/... call literals.
function routeFileToRegex(file) {
  const relDir = path.relative(API_ROOT, path.dirname(file)).replace(/\\/g, '/');
  const segments = relDir ? relDir.split('/') : [];
  let pattern = '^/api';
  for (const seg of segments) {
    if (seg.startsWith('[[...') && seg.endsWith(']]')) {
      pattern += '(?:/.*)?';
    } else if (seg.startsWith('[...') && seg.endsWith(']')) {
      pattern += '/.+';
    } else if (seg.startsWith('[') && seg.endsWith(']')) {
      pattern += '/[^/]+';
    } else {
      pattern += '/' + seg.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    }
  }
  pattern += '$';
  return new RegExp(pattern);
}

const routeRegexes = routeFiles.map(routeFileToRegex);

function walkSourceFiles(dir, out = []) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (entry.name.startsWith('.') || entry.name === 'node_modules' || entry.name === 'paraglide') continue;
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      walkSourceFiles(full, out);
    } else if (
      (entry.name.endsWith('.ts') || entry.name.endsWith('.tsx')) &&
      !entry.name.endsWith('.test.ts') &&
      !entry.name.endsWith('.d.ts')
    ) {
      out.push(full);
    }
  }
  return out;
}

const clientApiCallRe =
  /\b(?:fetch|apiFetch|apiGet|apiPost|apiPut|apiPatch|apiDelete|sendBeacon|EventSource)\s*(?:<[\s\S]*?>)?\s*\(\s*(['"`])(\/api\/[^'"`]+)\1/g;

const danglingApiCalls = [];
let checkedClientCalls = 0;

for (const file of walkSourceFiles(SRC_ROOT)) {
  const rel = path.relative(ROOT_DIR, file).replace(/\\/g, '/');
  const raw = fs.readFileSync(file, 'utf-8');
  const cleaned = raw
    .replace(/\/\*[\s\S]*?\*\//g, (m) => m.replace(/[^\n]/g, ' '))
    .replace(/\/\/.*/g, '');

  for (const m of cleaned.matchAll(clientApiCallRe)) {
    const literal = m[2];
    // Skip dynamic prefix expressions like `/api/${dynamicPath}` where the first segment itself is dynamic.
    const noQuery = literal.split('?')[0].replace(/([^/])\$\{[^}]+\}$/, '$1');
    if (noQuery.startsWith('/api/${')) continue;
    const normalized = noQuery.replace(/\$\{[^}]+\}/g, '__param__').replace(/\/+$/, '');
    checkedClientCalls++;
    const hit = routeRegexes.some((rx) => rx.test(normalized));
    if (!hit) {
      const line = cleaned.slice(0, m.index).split('\n').length;
      danglingApiCalls.push({ file: rel, line, literal });
    }
  }
}

if (danglingApiCalls.length > 0) {
  console.error(`\n❌ [API Route Linter] 检出 ${danglingApiCalls.length} 处前端 /api/... 调用未命中任何真实 route.ts：\n`);
  for (const d of danglingApiCalls) {
    console.error(`  - ${d.file}:${d.line}  ${d.literal}`);
  }
  console.error('\n处置：修正前端调用路径，或补齐对应的 apps/client/src/app/api/**/route.ts。\n');
  process.exit(1);
}

console.log(
  `✅ [API Route Linter PASS] ${definedCount} 个 defineRoute 路由 + ${rawCount}/${RAW_ROUTE_ALLOWLIST.size} 个已登记协议裸路由 · ${checkedClientCalls} 处前端 /api 调用 100% 命中真实 route.ts。`
);
