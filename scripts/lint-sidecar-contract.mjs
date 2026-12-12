#!/usr/bin/env node
/**
 * Next.js ↔ Go Sidecar RPC 契约门禁（路径 + 请求入参 + 响应出参 三向校验）
 *
 * 1. 自动扫描 Go sidecar (services/worker-sidecar/internal/**) 所有 HandleFunc 路由注册；
 * 2. 自动解析各 Go handler 的请求结构体（httpx.ReadJSON / json.NewDecoder）与 2xx 响应结构（WriteJSON）；
 * 3. 自动扫描 apps/client/src/** 所有 callSidecar*<ResponseType>('/v1/...', { ... }) 调用路径、入参键与出参类型键；
 * 4. 校验：
 *    a) 每条 TS 调用路径都在 Go 侧存在真实路由；
 *    b) 凡能静态解析到 Go 请求 struct 的路由，TS 传入的每个顶层字面量字段名都必须存在于 Go struct 的 json tag 中；
 *    c) 凡能静态解析到 Go 2xx 响应字段的路由，TS 内联泛型响应类型声明的每个顶层字段都必须存在于 Go 响应字段中。
 */
import fs from 'node:fs';
import path from 'node:path';

const ROOT_DIR = process.cwd();
const GO_ROOT = path.join(ROOT_DIR, 'services', 'worker-sidecar', 'internal');
const TS_ROOT = path.join(ROOT_DIR, 'apps', 'client', 'src');

function walkFiles(dir, extFilter, out = []) {
  if (!fs.existsSync(dir)) return out;
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (entry.name.startsWith('.') || entry.name === 'node_modules') continue;
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      walkFiles(full, extFilter, out);
    } else if (extFilter(entry.name)) {
      out.push(full);
    }
  }
  return out;
}

function extractBalancedBlock(text, openIdx, openChar = '{', closeChar = '}') {
  let depth = 0;
  let inStr = null;
  let escaped = false;
  for (let i = openIdx; i < text.length; i++) {
    const ch = text[i];
    if (inStr) {
      if (escaped) {
        escaped = false;
      } else if (ch === '\\' && inStr !== '`') {
        escaped = true;
      } else if (ch === inStr) {
        inStr = null;
      }
      continue;
    }
    if (ch === '"' || ch === "'" || ch === '`') {
      inStr = ch;
      continue;
    }
    if (ch === openChar) depth++;
    else if (ch === closeChar) {
      depth--;
      if (depth === 0) return text.slice(openIdx, i + 1);
    }
  }
  return null;
}

// 1. Parse all Go structs (pkgDir::StructName -> { fields: Set<string>, embeds: string[] })
function collectGoStructs(goFiles) {
  const structs = new Map();
  const structDeclRe = /type\s+([A-Za-z_]\w*)\s+struct\s*\{/g;
  const jsonTagRe = /`[^`]*json:"([^",]+)(?:,[^"]*)?"[^`]*`/;

  for (const file of goFiles) {
    const pkgDir = path.dirname(file);
    const content = fs.readFileSync(file, 'utf-8');
    for (const m of content.matchAll(structDeclRe)) {
      const name = m[1];
      const braceIdx = m.index + m[0].length - 1;
      const body = extractBalancedBlock(content, braceIdx);
      if (!body) continue;

      const fields = new Set();
      const embeds = [];
      for (const rawLine of body.slice(1, -1).split('\n')) {
        const line = rawLine.replace(/\/\/.*/, '').trim();
        if (!line) continue;
        const tagMatch = line.match(jsonTagRe);
        if (tagMatch) {
          const jsonKey = tagMatch[1].trim();
          if (jsonKey && jsonKey !== '-') fields.add(jsonKey);
          continue;
        }
        // Check embedded struct (single identifier or pkg.Type without json tag)
        const embedMatch = line.match(/^\*?([A-Za-z_]\w*(?:\.[A-Za-z_]\w*)?)$/);
        if (embedMatch) {
          embeds.push(embedMatch[1]);
        }
      }
      structs.set(`${pkgDir}::${name}`, { fields, embeds, pkgDir });
    }
  }

  // Resolve embedded struct fields within same package or unique name across repo.
  const byShortName = new Map();
  for (const [key, val] of structs) {
    const shortName = key.split('::')[1];
    if (!byShortName.has(shortName)) byShortName.set(shortName, []);
    byShortName.get(shortName).push(val);
  }

  function resolveFields(entry, visited = new Set()) {
    if (!entry || visited.has(entry)) return new Set();
    visited.add(entry);
    const out = new Set(entry.fields);
    for (const emb of entry.embeds) {
      const short = emb.includes('.') ? emb.split('.')[1] : emb;
      const samePkg = structs.get(`${entry.pkgDir}::${short}`);
      if (samePkg) {
        for (const f of resolveFields(samePkg, visited)) out.add(f);
      } else {
        const candidates = byShortName.get(short) ?? [];
        if (candidates.length === 1) {
          for (const f of resolveFields(candidates[0], visited)) out.add(f);
        }
      }
    }
    return out;
  }

  const resolved = new Map();
  for (const [key, entry] of structs) {
    resolved.set(key, resolveFields(entry));
  }
  return { resolved, byShortName, resolveFields };
}

// 2. Map Go handler method name -> resolved request struct JSON fields.
function collectGoHandlerRequestFields(goFiles, structIndex) {
  const handlerFields = new Map(); // methodName -> Set<string> | null (null = dynamic/ambiguous)
  const funcRe = /func\s+(?:\([^)]+\)\s+)?([A-Za-z_]\w*)\s*\(\s*w\s+http\.ResponseWriter\s*,\s*r\s+\*http\.Request\s*\)\s*\{/g;

  for (const file of goFiles) {
    const pkgDir = path.dirname(file);
    const content = fs.readFileSync(file, 'utf-8');
    for (const m of content.matchAll(funcRe)) {
      const fnName = m[1];
      const braceIdx = m.index + m[0].length - 1;
      const body = extractBalancedBlock(content, braceIdx);
      if (!body) continue;

      // Match `var req TypeName` + `ReadJSON(..., &req` or `Decode(&req`
      let fields = null;
      const varDeclRe = /var\s+([a-zA-Z_]\w*)\s+(?:([a-zA-Z_]\w*)\.)?([A-Za-z_]\w*)\b/g;
      for (const vm of body.matchAll(varDeclRe)) {
        const varName = vm[1];
        const typeName = vm[3];
        if (typeName === 'map' || typeName === 'any') continue;
        const usedInDecode =
          new RegExp(`ReadJSON\\([^)]*&${varName}\\b`).test(body) ||
          new RegExp(`Decode\\(\\s*&${varName}\\b`).test(body);
        if (!usedInDecode) continue;

        const samePkg = structIndex.resolved.get(`${pkgDir}::${typeName}`);
        if (samePkg && samePkg.size > 0) {
          fields = samePkg;
          break;
        }
        const candidates = structIndex.byShortName.get(typeName) ?? [];
        if (candidates.length === 1) {
          const r = structIndex.resolveFields(candidates[0]);
          if (r.size > 0) {
            fields = r;
            break;
          }
        }
      }

      // Also match inline anonymous struct `var req struct { ... }`
      if (!fields) {
        const inlineRe = /var\s+([a-zA-Z_]\w*)\s+struct\s*\{/g;
        for (const im of body.matchAll(inlineRe)) {
          const varName = im[1];
          const usedInDecode =
            new RegExp(`ReadJSON\\([^)]*&${varName}\\b`).test(body) ||
            new RegExp(`Decode\\(\\s*&${varName}\\b`).test(body);
          if (!usedInDecode) continue;
          const sBody = extractBalancedBlock(body, im.index + im[0].length - 1);
          if (!sBody) continue;
          const set = new Set();
          for (const tm of sBody.matchAll(/json:"([^",]+)(?:,[^"]*)?"/g)) {
            if (tm[1] && tm[1] !== '-') set.add(tm[1]);
          }
          if (set.size > 0) {
            fields = set;
            break;
          }
        }
      }

      if (fields) {
        if (handlerFields.has(fnName)) {
          // Ambiguous handler name across multiple packages: union their field sets to avoid false positives.
          const merged = new Set([...handlerFields.get(fnName), ...fields]);
          handlerFields.set(fnName, merged);
        } else {
          handlerFields.set(fnName, fields);
        }
      }
    }
  }
  return handlerFields;
}

function resolveStructFieldsByName(pkgDir, typeName, structIndex) {
  const samePkg = structIndex.resolved.get(`${pkgDir}::${typeName}`);
  if (samePkg && samePkg.size > 0) return samePkg;
  const candidates = structIndex.byShortName.get(typeName) ?? [];
  if (candidates.length === 1) {
    const r = structIndex.resolveFields(candidates[0]);
    if (r.size > 0) return r;
  }
  return null;
}

// 2b. Map Go handler method name -> resolved 2xx response JSON fields (null if opaque/dynamic).
function collectGoHandlerResponseFields(goFiles, structIndex) {
  const handlerResponses = new Map();
  const funcRe = /func\s+(?:\([^)]+\)\s+)?([A-Za-z_]\w*)\s*\(\s*w\s+http\.ResponseWriter\s*,\s*r\s+\*http\.Request\s*\)\s*\{/g;
  const writeJsonRe = /\bWriteJSON\(\s*w\s*,\s*(?:http\.StatusOK|http\.StatusCreated|http\.StatusAccepted|200|201|202)\s*,/g;

  for (const file of goFiles) {
    const pkgDir = path.dirname(file);
    const content = fs.readFileSync(file, 'utf-8');
    for (const m of content.matchAll(funcRe)) {
      const fnName = m[1];
      const braceIdx = m.index + m[0].length - 1;
      const body = extractBalancedBlock(content, braceIdx);
      if (!body) continue;

      // Track local typed variables inside handler: `var x Type`, `x := Type{`, `x := &Type{`, `x := map[string]any{`
      const localVarTypes = new Map(); // varName -> Set<string>
      for (const vm of body.matchAll(/\bvar\s+([a-zA-Z_]\w*)\s+\*?(?:[a-zA-Z_]\w*\.)?([A-Za-z_]\w*)\b/g)) {
        const resolved = resolveStructFieldsByName(pkgDir, vm[2], structIndex);
        if (resolved) localVarTypes.set(vm[1], resolved);
      }
      for (const sm of body.matchAll(/\b([a-zA-Z_]\w*)\s*:=\s*&?(?:[a-zA-Z_]\w*\.)?([A-Za-z_]\w*)\s*\{/g)) {
        const resolved = resolveStructFieldsByName(pkgDir, sm[2], structIndex);
        if (resolved) localVarTypes.set(sm[1], resolved);
      }
      for (const mm of body.matchAll(/\b([a-zA-Z_]\w*)\s*:=\s*map\[string\](?:any|interface\{\})\s*\{/g)) {
        const mapBlock = extractBalancedBlock(body, mm.index + mm[0].length - 1);
        if (mapBlock) {
          const keys = extractTopLevelGoMapKeys(mapBlock);
          if (keys) localVarTypes.set(mm[1], keys);
        }
      }

      let merged = null;
      let opaque = false;
      for (const wm of body.matchAll(writeJsonRe)) {
        let idx = wm.index + wm[0].length;
        while (idx < body.length && /\s/.test(body[idx])) idx++;
        const rest = body.slice(idx);

        let exprFields = null;
        const mapMatch = rest.match(/^map\[string\](?:any|interface\{\})\s*\{/);
        const structLitMatch = rest.match(/^&?(?:[a-zA-Z_]\w*\.)?([A-Za-z_]\w*)\s*\{/);
        const varMatch = rest.match(/^&?([a-zA-Z_]\w*)\s*\)/);

        if (mapMatch) {
          const mapBlock = extractBalancedBlock(body, idx + mapMatch[0].length - 1);
          if (mapBlock) exprFields = extractTopLevelGoMapKeys(mapBlock);
        } else if (structLitMatch) {
          exprFields = resolveStructFieldsByName(pkgDir, structLitMatch[1], structIndex);
        } else if (varMatch) {
          exprFields = localVarTypes.get(varMatch[1]) ?? null;
        }

        if (!exprFields || exprFields.size === 0) {
          opaque = true;
          break;
        }
        if (!merged) merged = new Set();
        for (const f of exprFields) merged.add(f);
      }

      if (!opaque && merged && merged.size > 0) {
        if (handlerResponses.has(fnName)) {
          const prev = handlerResponses.get(fnName);
          if (prev === null) continue;
          handlerResponses.set(fnName, new Set([...prev, ...merged]));
        } else {
          handlerResponses.set(fnName, merged);
        }
      } else if (opaque) {
        handlerResponses.set(fnName, null);
      }
    }
  }
  return handlerResponses;
}

function extractTopLevelGoMapKeys(mapLiteral) {
  const keys = new Set();
  const inner = mapLiteral.slice(1, -1);
  let i = 0;
  let depthParen = 0;
  let depthBracket = 0;
  let depthBrace = 0;
  let inStr = null;
  let escaped = false;
  let atKeyStart = true;

  while (i < inner.length) {
    if (atKeyStart && depthParen === 0 && depthBracket === 0 && depthBrace === 0) {
      while (i < inner.length && /\s/.test(inner[i])) i++;
      if (i >= inner.length) break;
      if (inner[i] === '"') {
        let j = i + 1;
        while (j < inner.length && inner[j] !== '"') {
          if (inner[j] === '\\') j++;
          j++;
        }
        const key = inner.slice(i + 1, j);
        let k = j + 1;
        while (k < inner.length && /\s/.test(inner[k])) k++;
        if (inner[k] === ':') {
          keys.add(key);
          i = k + 1;
          atKeyStart = false;
          continue;
        }
      }
      atKeyStart = false;
    }
    const ch = inner[i];
    if (inStr) {
      if (escaped) escaped = false;
      else if (ch === '\\' && inStr !== '`') escaped = true;
      else if (ch === inStr) inStr = null;
      i++;
      continue;
    }
    if (ch === '"' || ch === "'" || ch === '`') {
      inStr = ch;
      i++;
      continue;
    }
    if (ch === '(') depthParen++;
    else if (ch === ')') depthParen--;
    else if (ch === '[') depthBracket++;
    else if (ch === ']') depthBracket--;
    else if (ch === '{') depthBrace++;
    else if (ch === '}') depthBrace--;
    else if (ch === ',' && depthParen === 0 && depthBracket === 0 && depthBrace === 0) {
      atKeyStart = true;
    }
    i++;
  }
  return keys;
}

// Extract top-level property keys from an inline TS object type `{ a: string; b?: number }`.
function extractInlineTsTypeKeys(typeBlock) {
  const inner = typeBlock.slice(1, -1);
  // Skip index signatures or mapped types to avoid false positives.
  if (/\[\s*[a-zA-Z_$][\w$]*\s*(?::|in\b)/.test(inner)) return null;
  const keys = [];
  let i = 0;
  let depthParen = 0;
  let depthBracket = 0;
  let depthBrace = 0;
  let depthAngle = 0;
  let inStr = null;
  let escaped = false;
  let atPropStart = true;

  while (i < inner.length) {
    if (atPropStart && depthParen === 0 && depthBracket === 0 && depthBrace === 0 && depthAngle === 0) {
      while (i < inner.length && /\s/.test(inner[i])) i++;
      if (i >= inner.length) break;
      const m = inner.slice(i).match(/^(?:readonly\s+)?(['"]?)([A-Za-z_$][\w$]*)\1\s*\??\s*:/);
      if (m) {
        keys.push(m[2]);
        i += m[0].length;
        atPropStart = false;
        continue;
      }
      atPropStart = false;
    }
    const ch = inner[i];
    if (inStr) {
      if (escaped) escaped = false;
      else if (ch === '\\' && inStr !== '`') escaped = true;
      else if (ch === inStr) inStr = null;
      i++;
      continue;
    }
    if (ch === '"' || ch === "'" || ch === '`') {
      inStr = ch;
      i++;
      continue;
    }
    if (ch === '(') depthParen++;
    else if (ch === ')') depthParen--;
    else if (ch === '[') depthBracket++;
    else if (ch === ']') depthBracket--;
    else if (ch === '{') depthBrace++;
    else if (ch === '}') depthBrace--;
    else if (ch === '<') depthAngle++;
    else if (ch === '>' && inner[i - 1] !== '=') depthAngle = Math.max(0, depthAngle - 1);
    else if ((ch === ';' || ch === ',') && depthParen === 0 && depthBracket === 0 && depthBrace === 0 && depthAngle === 0) {
      atPropStart = true;
    }
    i++;
  }
  return keys.length > 0 ? keys : null;
}

// 3. Collect registered Go HTTP routes.
function collectGoRoutes(goFiles, handlerFields, handlerResponses) {
  const routes = [];
  const routeRe = /\.HandleFunc\(\s*"(?:GET|POST|PUT|PATCH|DELETE)?\s*(\/[^"\s]+)"\s*,\s*([^)]+)\)/g;

  for (const file of goFiles) {
    const content = fs.readFileSync(file, 'utf-8');
    for (const m of content.matchAll(routeRe)) {
      const rawPattern = m[1];
      const handlerExpr = m[2].trim();
      const regexSrc =
        '^' +
        rawPattern
          .replace(/[.*+?^${}()|[\]\\]/g, (ch) => (ch === '{' || ch === '}' ? ch : `\\${ch}`))
          .replace(/\{[^}]+\}/g, '[^/]+') +
        '$';

      // Extract trailing method identifier from `s.internal(h.HandleFoo)` or `h.HandleFoo`
      const methodMatch = handlerExpr.match(/\.([A-Za-z_]\w*)\s*\)*$/);
      const handlerName = methodMatch ? methodMatch[1] : null;
      const allowedFields = handlerName ? (handlerFields.get(handlerName) ?? null) : null;
      const responseFields = handlerName ? (handlerResponses.get(handlerName) ?? null) : null;

      routes.push({
        pattern: rawPattern,
        regex: new RegExp(regexSrc),
        handlerName,
        allowedFields,
        responseFields,
        file: path.relative(ROOT_DIR, file),
      });
    }
  }
  return routes;
}

// Extract top-level literal property keys from a JS/TS object literal `{ a: 1, b, 'c': 2, ...spread }`.
function extractTopLevelObjectKeys(objLiteral) {
  const keys = [];
  const inner = objLiteral.slice(1, -1);
  let i = 0;
  let depthParen = 0;
  let depthBracket = 0;
  let depthBrace = 0;
  let inStr = null;
  let escaped = false;
  let atKeyStart = true;

  const skipWs = () => {
    while (i < inner.length && /\s/.test(inner[i])) i++;
  };

  while (i < inner.length) {
    if (atKeyStart && depthParen === 0 && depthBracket === 0 && depthBrace === 0) {
      skipWs();
      if (i >= inner.length) break;
      if (inner.startsWith('...', i)) {
        atKeyStart = false;
        i += 3;
        continue;
      }
      // Quoted key
      if (inner[i] === "'" || inner[i] === '"') {
        const q = inner[i];
        let j = i + 1;
        while (j < inner.length && inner[j] !== q) {
          if (inner[j] === '\\') j++;
          j++;
        }
        const key = inner.slice(i + 1, j);
        let k = j + 1;
        while (k < inner.length && /\s/.test(inner[k])) k++;
        if (inner[k] === ':') {
          keys.push(key);
          i = k + 1;
          atKeyStart = false;
          continue;
        }
      }
      // Identifier key (`foo:` or shorthand `foo,` / `foo}`)
      const idMatch = inner.slice(i).match(/^([A-Za-z_$][\w$]*)\s*(:|,|$)/);
      if (idMatch) {
        keys.push(idMatch[1]);
        i += idMatch[0].length;
        atKeyStart = idMatch[2] === ',';
        continue;
      }
      atKeyStart = false;
    }

    const ch = inner[i];
    if (inStr) {
      if (escaped) escaped = false;
      else if (ch === '\\' && inStr !== '`') escaped = true;
      else if (ch === inStr) inStr = null;
      i++;
      continue;
    }
    if (ch === '"' || ch === "'" || ch === '`') {
      inStr = ch;
      i++;
      continue;
    }
    if (ch === '(') depthParen++;
    else if (ch === ')') depthParen--;
    else if (ch === '[') depthBracket++;
    else if (ch === ']') depthBracket--;
    else if (ch === '{') depthBrace++;
    else if (ch === '}') depthBrace--;
    else if (ch === ',' && depthParen === 0 && depthBracket === 0 && depthBrace === 0) {
      atKeyStart = true;
    }
    i++;
  }
  return keys;
}

// 4. Collect TS callSidecar*('/v1/...', { ... }) invocations.
function collectTsSidecarCalls() {
  const calls = [];
  const tsFiles = walkFiles(TS_ROOT, (n) => (n.endsWith('.ts') || n.endsWith('.tsx')) && !n.endsWith('.test.ts'));
  const callRe = /\bcallSidecar(?:Get|Raw|Post)?\s*(?:<[\s\S]*?>)?\s*\(\s*(['"`])(\/v1\/[^'"`]+)\1/g;

  for (const file of tsFiles) {
    const raw = fs.readFileSync(file, 'utf-8');
    const cleaned = raw
      .replace(/\/\*[\s\S]*?\*\//g, (m) => m.replace(/[^\n]/g, ' '))
      .replace(/\/\/.*/g, '');

    for (const m of cleaned.matchAll(callRe)) {
      const literal = m[2];
      const noQuery = literal.split('?')[0];
      const normalized = noQuery.replace(/\$\{[^}]+\}/g, '__param__');
      const line = cleaned.slice(0, m.index).split('\n').length;

      // Inspect 2nd argument: if it is a direct inline `{ ... }` object literal, extract its top-level keys.
      let payloadKeys = null;
      let cursor = m.index + m[0].length;
      while (cursor < cleaned.length && /\s/.test(cleaned[cursor])) cursor++;
      if (cleaned[cursor] === ',') {
        cursor++;
        while (cursor < cleaned.length && /\s/.test(cleaned[cursor])) cursor++;
        if (cleaned[cursor] === '{') {
          const objBlock = extractBalancedBlock(cleaned, cursor);
          if (objBlock) {
            payloadKeys = extractTopLevelObjectKeys(objBlock);
          }
        }
      }

      // Inspect optional inline generic type `<{ foo: string; bar?: number }>`
      let responseKeys = null;
      const callHeader = m[0];
      const angleStart = callHeader.indexOf('<');
      if (angleStart !== -1) {
        const genericBlock = extractBalancedBlock(cleaned, m.index + angleStart, '<', '>');
        if (genericBlock) {
          const innerType = genericBlock.slice(1, -1).trim();
          if (innerType.startsWith('{') && innerType.endsWith('}')) {
            responseKeys = extractInlineTsTypeKeys(innerType);
          }
        }
      }

      calls.push({
        rawPath: literal,
        normalizedPath: normalized,
        payloadKeys,
        responseKeys,
        file: path.relative(ROOT_DIR, file),
        line,
      });
    }
  }
  return calls;
}

const goFiles = walkFiles(GO_ROOT, (n) => n.endsWith('.go') && !n.endsWith('_test.go'));
const structIndex = collectGoStructs(goFiles);
const handlerFields = collectGoHandlerRequestFields(goFiles, structIndex);
const handlerResponses = collectGoHandlerResponseFields(goFiles, structIndex);
const goRoutes = collectGoRoutes(goFiles, handlerFields, handlerResponses);
const tsCalls = collectTsSidecarCalls();

const pathViolations = [];
const fieldViolations = [];
const responseViolations = [];
const matchedRoutes = new Set();
let checkedPayloads = 0;
let checkedResponses = 0;

for (const call of tsCalls) {
  const hit = goRoutes.find((r) => r.regex.test(call.normalizedPath));
  if (!hit) {
    pathViolations.push({
      file: call.file,
      line: call.line,
      path: call.rawPath,
      reason: 'No matching route registered in Go sidecar HandleFunc',
    });
    continue;
  }
  matchedRoutes.add(hit.pattern);

  if (call.payloadKeys && call.payloadKeys.length > 0 && hit.allowedFields) {
    checkedPayloads++;
    for (const key of call.payloadKeys) {
      if (!hit.allowedFields.has(key)) {
        fieldViolations.push({
          file: call.file,
          line: call.line,
          path: call.rawPath,
          key,
          handlerName: hit.handlerName,
        });
      }
    }
  }

  if (call.responseKeys && call.responseKeys.length > 0 && hit.responseFields) {
    checkedResponses++;
    for (const key of call.responseKeys) {
      if (!hit.responseFields.has(key)) {
        responseViolations.push({
          file: call.file,
          line: call.line,
          path: call.rawPath,
          key,
          handlerName: hit.handlerName,
        });
      }
    }
  }
}

console.log(
  `\n🔌 [Sidecar Contract Linter] Go 路由 ${goRoutes.length} 条 ↔ TS callSidecar 调用 ${tsCalls.length} 处（入参校验 ${checkedPayloads} 处 · 出参校验 ${checkedResponses} 处）...`
);

if (pathViolations.length > 0) {
  console.error(`\n❌ 检出 ${pathViolations.length} 处未在 Go Sidecar 注册的 RPC 路径：\n`);
  for (const v of pathViolations) {
    console.error(`  ${v.file}:${v.line}  ${v.path}`);
  }
}

if (fieldViolations.length > 0) {
  console.error(`\n❌ 检出 ${fieldViolations.length} 处 TS 请求字段未在 Go Request Struct json tag 中定义（将被静默忽略）：\n`);
  for (const v of fieldViolations) {
    console.error(`  ${v.file}:${v.line}  ${v.path}  未知字段 "${v.key}" (Go handler: ${v.handlerName})`);
  }
}

if (responseViolations.length > 0) {
  console.error(`\n❌ 检出 ${responseViolations.length} 处 TS 期望响应字段未在 Go Handler 2xx 响应中定义（运行时将为 undefined）：\n`);
  for (const v of responseViolations) {
    console.error(`  ${v.file}:${v.line}  ${v.path}  未知响应字段 "${v.key}" (Go handler: ${v.handlerName})`);
  }
}

if (pathViolations.length > 0 || fieldViolations.length > 0 || responseViolations.length > 0) {
  console.error('\n处置：修正 TS 调用路径/入参/出参字段名，或在 Go Sidecar 对应 Handler 补齐对应 json 字段。\n');
  process.exit(1);
}

console.log(
  `✅ Sidecar RPC 契约对齐：${tsCalls.length} 处路径全部命中（${matchedRoutes.size} 条唯一端点），${checkedPayloads} 处入参 + ${checkedResponses} 处出参 100% 命中 Go 定义。\n`
);
