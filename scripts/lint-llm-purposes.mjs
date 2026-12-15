#!/usr/bin/env node
/**
 * 跨 TS/Go LLM Gateway Purpose & Prompt Preset 契约门禁
 *
 * 验证三项不变量（防 AI 改名/漏删导致运行时静默报错）：
 * 1. apps/client/src/lib/llm-gateway/purposes-*.ts 中无重复 purpose key；
 * 2. 所有 TS metaPurpose 与 Go LLM 网关调用（Complete/Generate/Stream/RepairPurpose/*Purpose const）
 *    100% 命中已注册的 purpose；
 * 3. llm-gateway/purposes-*.ts 中所有 PromptRegistry.getCompiledPrompt('...') key
 *    100% 命中 apps/client/src/lib/prompt-presets.ts。
 */
import fs from 'node:fs';
import path from 'node:path';

const ROOT = process.cwd();
const GATEWAY_DIR = path.join(ROOT, 'apps', 'client', 'src', 'lib', 'llm-gateway');
const PRESETS_FILE = path.join(ROOT, 'apps', 'client', 'src', 'lib', 'prompt-presets.ts');
const GO_INTERNAL_DIR = path.join(ROOT, 'services', 'worker-sidecar', 'internal');

function walkFiles(dir, predicate, out = []) {
  if (!fs.existsSync(dir)) return out;
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      walkFiles(full, predicate, out);
    } else if (predicate(entry.name, full)) {
      out.push(full);
    }
  }
  return out;
}

// 1. Collect registered purposes from purposes-*.ts
const purposeFiles = fs
  .readdirSync(GATEWAY_DIR)
  .filter((f) => f.startsWith('purposes-') && f.endsWith('.ts'))
  .sort()
  .map((f) => path.join(GATEWAY_DIR, f));

const registeredPurposes = new Map(); // purpose -> file
const errors = [];

for (const file of purposeFiles) {
  const rel = path.relative(ROOT, file);
  const src = fs.readFileSync(file, 'utf-8');
  // Match top-level keys inside `export const ...PURPOSES: Record<string, LlmGatewayPurpose> = {`
  for (const m of src.matchAll(/^  ([a-z][a-z0-9_]+): \{\n    kind: '(?:structured|text)'/gm)) {
    const key = m[1];
    if (registeredPurposes.has(key)) {
      errors.push(`重复注册的 LLM purpose "${key}": ${registeredPurposes.get(key)} 与 ${rel}`);
    } else {
      registeredPurposes.set(key, rel);
    }
  }
}

if (registeredPurposes.size === 0) {
  console.error('❌ [LLM Purpose Linter] 未在 llm-gateway/purposes-*.ts 中解析到任何 purpose 定义！');
  process.exit(1);
}

// 2. Collect prompt preset keys and their {{placeholder}} sets from prompt-presets.ts
const presetSrc = fs.readFileSync(PRESETS_FILE, 'utf-8');
const presetKeys = new Set();
const presetPlaceholders = new Map(); // key -> Set<placeholder>
const presetKeyMatches = [...presetSrc.matchAll(/key:\s*['"]([a-z][a-z0-9_]+)['"]/g)];
for (let i = 0; i < presetKeyMatches.length; i++) {
  const key = presetKeyMatches[i][1];
  presetKeys.add(key);
  const start = presetKeyMatches[i].index;
  const end = i + 1 < presetKeyMatches.length ? presetKeyMatches[i + 1].index : presetSrc.length;
  const block = presetSrc.slice(start, end);
  const placeholders = new Set();
  for (const pm of block.matchAll(/\{\{\s*([a-zA-Z0-9_]+)\s*\}\}/g)) {
    placeholders.add(pm[1]);
  }
  presetPlaceholders.set(key, placeholders);
}

let promptRefsChecked = 0;
let metaPurposeRefsChecked = 0;

for (const file of purposeFiles) {
  const rel = path.relative(ROOT, file);
  const src = fs.readFileSync(file, 'utf-8');

  for (const m of src.matchAll(/PromptRegistry\.getCompiledPrompt\(\s*['"]([a-z][a-z0-9_]+)['"](?:\s*,\s*\{([\s\S]*?)\})?/g)) {
    const presetKey = m[1];
    promptRefsChecked++;
    if (!presetKeys.has(presetKey)) {
      errors.push(`${rel}: PromptRegistry.getCompiledPrompt('${presetKey}') 未在 prompt-presets.ts 中定义`);
      continue;
    }
    const argObj = m[2];
    if (argObj) {
      const passedKeys = [];
      for (const km of argObj.matchAll(/(?:^|\n)\s{6,14}([a-zA-Z][a-zA-Z0-9_]*)\s*(?::|,|$)/g)) {
        passedKeys.push(km[1]);
      }
      const templatePhs = presetPlaceholders.get(presetKey) ?? new Set();
      if (passedKeys.length > 0 && !passedKeys.some((k) => templatePhs.has(k))) {
        errors.push(
          `${rel}: PromptRegistry.getCompiledPrompt('${presetKey}') 传入变量 [${passedKeys.join(', ')}]，但 prompt-presets.ts 模板未消费其中任何一个 {{placeholder}}`
        );
      }
    }
  }

  for (const m of src.matchAll(/metaPurpose:\s*['"]([a-z][a-z0-9_]+)['"]/g)) {
    metaPurposeRefsChecked++;
    if (!registeredPurposes.has(m[1])) {
      errors.push(`${rel}: metaPurpose '${m[1]}' 未在 LLM Gateway 注册表中定义`);
    }
  }
}

// 3. Scan Go production files for LLM Gateway purpose calls
const goFiles = walkFiles(
  GO_INTERNAL_DIR,
  (name) => name.endsWith('.go') && !name.endsWith('_test.go')
);

const goCallPatterns = [
  /\b(?:Complete|Generate|Stream)\(\s*[^,]+,\s*"([a-z][a-z0-9_]+)"/g,
  /\bRepairPurpose:\s*"([a-z][a-z0-9_]+)"/g,
  /\bconst\s+\w*Purpose\s*=\s*"([a-z][a-z0-9_]+)"/g,
];

let goPurposeRefsChecked = 0;
for (const file of goFiles) {
  const rel = path.relative(ROOT, file);
  const src = fs.readFileSync(file, 'utf-8');
  for (const rx of goCallPatterns) {
    for (const m of src.matchAll(rx)) {
      const purpose = m[1];
      goPurposeRefsChecked++;
      if (!registeredPurposes.has(purpose)) {
        errors.push(`${rel}: Go LLM Gateway 调用 "${purpose}" 未在 TS llm-gateway 注册表中定义`);
      }
    }
  }
}

if (errors.length > 0) {
  console.error(`\n❌ [LLM Purpose Linter] 发现 ${errors.length} 处契约漂移：\n`);
  for (const e of errors) console.error(`  - ${e}`);
  console.error('');
  process.exit(1);
}

console.log(
  `✅ [LLM Purpose Linter PASS] ${registeredPurposes.size} 个已注册 purpose · ${goPurposeRefsChecked} 处 Go 调用 · ${metaPurposeRefsChecked} 处 metaPurpose · ${promptRefsChecked} 处 Prompt Preset 100% 对齐。`
);
