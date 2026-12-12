import { visit, SKIP } from 'unist-util-visit';
import type { Root, Parent, Node } from 'mdast';
import type { Element, Root as HastRoot } from 'hast';
import { sanitize, type Schema } from 'hast-util-sanitize';
import { isUnknownComponentName } from './known-mdx-components';

const TAG_ALIASES: Record<string, string> = {
  'codeblock': 'CodeGroup',
  'code-block': 'CodeGroup',
  'codeblockitem': 'CodeGroupItem',
  'code-block-item': 'CodeGroupItem',
  'codegroup.item': 'CodeGroupItem',
  'cardgroup': 'CardGroup',
  'card-group': 'CardGroup',
  'card.group': 'CardGroup',
  'card': 'Card',
  'accordiongroup': 'AccordionGroup',
  'accordion-group': 'AccordionGroup',
  'accordion.group': 'AccordionGroup',
  'accordion': 'Accordion',
};

const JS_RESERVED_KEYWORDS = new Set(['true', 'false', 'null', 'undefined', 'this']);

export function remarkStripEsm() {
  return (tree: Root) => {
    visit(tree, 'mdxjsEsm', (node: any, index: number | undefined, parent: Parent | undefined) => {
      if (parent && Array.isArray(parent.children) && typeof index === 'number') {
        const val = typeof node.value === 'string' ? node.value.trim() : '';
        if (val.startsWith('import') || /\bimport\s*[({\w'"*]/.test(val)) {
          parent.children.splice(index, 1);
          return [SKIP, index];
        }
      }
    });
  };
}

export function remarkTagNormalizer() {
  return (tree: Root) => {
    visit(tree, ['mdxJsxFlowElement', 'mdxJsxTextElement'], (node: any) => {
      if (!node.name || typeof node.name !== 'string') return;
      const lowerName = node.name.toLowerCase();
      if (TAG_ALIASES[lowerName]) {
        node.name = TAG_ALIASES[lowerName];
      }
    });
  };
}

export function remarkSafeBraces() {
  return (tree: Root) => {
    visit(tree, ['mdxTextExpression', 'mdxFlowExpression'], (node: any, index: number | undefined, parent: any) => {
      if (!node.value) return;
      const val = node.value.trim();

      if (val.startsWith('/*') && val.endsWith('*/')) {
        if (parent && Array.isArray(parent.children) && typeof index === 'number') {
          parent.children.splice(index, 1);
          return [SKIP, index];
        }
        node.type = 'text';
        node.value = '';
        return;
      }

      if (/^[a-zA-Z_$][a-zA-Z0-9_$]*$/.test(val) && !JS_RESERVED_KEYWORDS.has(val)) {
        node.type = 'mdxJsxTextElement';
        node.name = 'DynamicVar';
        node.attributes = [
          {
            type: 'mdxJsxAttribute',
            name: 'name',
            value: val,
          },
        ];
        node.children = [];
        return;
      }

      node.type = 'text';
      node.value = `{${node.value}}`;
    });
  };
}

export function rehypeStripStyle() {
  return (tree: HastRoot) => {
    visit(tree, 'element', (node: Element) => {
      if (node.properties && node.properties.style !== undefined) {
        delete node.properties.style;
      }
    });
  };
}

// Vault-protects MDX JSX/expression nodes across hast-util-sanitize (which otherwise drops unknown node types), then filters on* / pseudo-protocols and rewrites unknown components.

const MDX_PROTECTED_TYPES = new Set([
  'mdxjsEsm',
  'mdxFlowExpression',
  'mdxTextExpression',
  'mdxJsxFlowElement',
  'mdxJsxTextElement',
]);

interface VaultTokens {
  open: string;
  close: string;
  splitRe: RegExp;
  matchRe: RegExp;
}

let vaultSeq = 0;

function createVaultTokens(): VaultTokens {
  vaultSeq = (vaultSeq + 1) % Number.MAX_SAFE_INTEGER;
  const nonce = `${vaultSeq}_${Math.random().toString(36).slice(2, 10)}`;
  const open = `\uE000MDX_V_${nonce}_`;
  const close = `\uE001MDX_V_END_${nonce}`;
  return {
    open,
    close,
    splitRe: new RegExp(`(${open}\\d+${close})`),
    matchRe: new RegExp(`^${open}(\\d+)${close}$`),
  };
}

interface HastLikeNode {
  type: string;
  children?: HastLikeNode[];
  attributes?: Array<{ type?: string; name?: string; value?: unknown }>;
  name?: string;
  value?: string;
  [key: string]: unknown;
}

function isProtectedMdxNode(node: any): boolean {
  return MDX_PROTECTED_TYPES.has(node.type);
}

const URL_ATTR_NAMES = new Set([
  'href', 'src', 'data', 'xlinkhref', 'formaction', 'action', 'poster',
]);

function safeFromCodePoint(code: number): string {
  return Number.isInteger(code) && code >= 0 && code <= 0x10ffff ? String.fromCodePoint(code) : '';
}

function normalizeProtocolCandidate(raw: string): string {
  // Decode numeric HTML entities and strip whitespace/control chars before scheme checking.
  const unescaped = raw
    .replace(/&#x([0-9a-f]+);?/gi, (_, hex) => safeFromCodePoint(Number.parseInt(hex, 16)))
    .replace(/&#([0-9]+);?/g, (_, dec) => safeFromCodePoint(Number.parseInt(dec, 10)));
  return unescaped.replace(/[\u0000-\u0020]+/g, '').toLowerCase();
}

function isDangerousUriValue(raw: string): boolean {
  const normalized = normalizeProtocolCandidate(raw);
  return (
    normalized.startsWith('javascript:') ||
    normalized.startsWith('vbscript:') ||
    normalized.startsWith('data:')
  );
}

function filterMdxJsxAttributes(node: any): void {
  if (!Array.isArray(node.attributes)) return;
  node.attributes = node.attributes.filter((attr: any) => {
    if (!attr || typeof attr.type !== 'string') return false;
    // Drop JSX attribute spreads ({...props}) that cannot be statically checked.
    if (attr.type === 'mdxJsxExpressionAttribute') return false;
    if (attr.type !== 'mdxJsxAttribute' || typeof attr.name !== 'string') return true;
    const lowerAttr = attr.name.toLowerCase();
    if (/^on[a-z]+$/.test(lowerAttr) || lowerAttr === 'dangerouslysetinnerhtml' || lowerAttr === 'style' || lowerAttr === 'srcdoc') {
      return false;
    }
    if (URL_ATTR_NAMES.has(lowerAttr)) {
      if (typeof attr.value === 'string') {
        if (isDangerousUriValue(attr.value)) return false;
      } else if (attr.value !== null && attr.value !== undefined) {
        // Fail-closed: drop JSX expression values on URL attributes since string concatenation/escapes bypass static regexes.
        return false;
      }
    }
    return true;
  });
}

const FORBIDDEN_JSX_TAGS = new Set(['script', 'iframe', 'object', 'embed', 'style', 'form', 'base', 'meta']);

// Capture sanitize() return value because hast-util-sanitize builds a new tree instead of mutating in place.
function sanitizeSubtreePreservingMdx(rootNode: HastLikeNode, schema: Schema): HastLikeNode {
  const vault: HastLikeNode[] = [];
  const tokens = createVaultTokens();
  collectIntoVault(rootNode, vault, schema, tokens);
  const cleaned = sanitize(rootNode as unknown as HastRoot, schema) as unknown as HastLikeNode;
  restoreFromVault(cleaned, vault, tokens, new WeakSet<object>());
  return cleaned;
}

function collectIntoVault(node: any, vault: any[], schema: Schema, tokens: VaultTokens): any {
  if (!node || !Array.isArray(node.children)) return node;
  node.children = node.children.map((child: any) => {
    if (!child) return child;
    if (isProtectedMdxNode(child)) {
      if (child.type === 'mdxJsxFlowElement' || child.type === 'mdxJsxTextElement') {
        const lowerName = typeof child.name === 'string' ? child.name.toLowerCase() : '';
        if (FORBIDDEN_JSX_TAGS.has(lowerName)) {
          return { type: 'text', value: '' };
        }
        filterMdxJsxAttributes(child);
        if (Array.isArray(child.children) && child.children.length > 0) {
          const innerRoot: HastLikeNode = { type: 'root', children: child.children };
          const cleanedInner = sanitizeSubtreePreservingMdx(innerRoot, schema);
          child.children = cleanedInner.children ?? [];
        }
      }
      if (typeof child.name === 'string' && isUnknownComponentName(child.name)) {
        child.name = 'UnknownMdxComponent';
      }
      const idx = vault.length;
      vault.push(child);
      return { type: 'text', value: `${tokens.open}${idx}${tokens.close}` };
    }
    collectIntoVault(child, vault, schema, tokens);
    return child;
  });
  return node;
}

function restoreFromVault(node: any, vault: any[], tokens: VaultTokens, visited: WeakSet<object>): void {
  if (!node || typeof node !== 'object' || visited.has(node) || !Array.isArray(node.children)) return;
  visited.add(node);
  const newChildren: any[] = [];
  for (const child of node.children) {
    if (!child) continue;
    if (child.type === 'text' && typeof child.value === 'string' && child.value.includes(tokens.open)) {
      const parts = child.value.split(tokens.splitRe);
      for (const token of parts) {
        if (!token) continue;
        const m = token.match(tokens.matchRe);
        if (m) {
          const original = vault[Number(m[1])];
          if (original) {
            restoreFromVault(original, vault, tokens, visited);
            newChildren.push(original);
            continue;
          }
        }
        newChildren.push({ type: 'text', value: token });
      }
      continue;
    }
    restoreFromVault(child, vault, tokens, visited);
    newChildren.push(child);
  }
  node.children = newChildren;
}

export function rehypeSanitizePreservingMdx(schema: Schema) {
  return (tree: HastRoot) => {
    const cleaned = sanitizeSubtreePreservingMdx(tree as unknown as HastLikeNode, schema);
    tree.children = (cleaned.children ?? []) as HastRoot['children'];
    return tree;
  };
}
