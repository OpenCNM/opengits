import { visit } from 'unist-util-visit';

export interface CodeFenceMetaInfo {
  filePath: string | null;
  hasSymbolAnchor: boolean;
}

export interface CodeFenceAnchorInfo {
  filePath: string | null;
  symbol: string | null;
  startLine: number | null;
  endLine: number | null;
}

const MARKDOWN_FILE_EXT_RE = /\.(?:md|markdown|mdx)$/i;
const PATH_LIKE_TOKEN_RE = /^(?:.*\/.*|.*\.[a-zA-Z0-9]{1,10})$/;
const PAREN_LINE_RANGE_RE = /\(L(\d+)(?:-L?(\d+))?\)/i;
const COLON_LINE_RANGE_RE = /:L?(\d+)(?:-L?(\d+))?$/i;

export function extractCodeFenceAnchor(meta?: string | null): CodeFenceAnchorInfo {
  if (!meta) {
    return { filePath: null, symbol: null, startLine: null, endLine: null };
  }
  let s = meta.trim();
  if (!s) {
    return { filePath: null, symbol: null, startLine: null, endLine: null };
  }
  if (s.startsWith('//') || s.startsWith('--')) {
    s = s.slice(2).trimStart();
  } else if (s.startsWith('#')) {
    s = s.slice(1).trimStart();
  }
  if (!s) {
    return { filePath: null, symbol: null, startLine: null, endLine: null };
  }

  let startLine: number | null = null;
  let endLine: number | null = null;
  const parenMatch = PAREN_LINE_RANGE_RE.exec(s);
  if (parenMatch) {
    const a = parseInt(parenMatch[1], 10);
    const b = parenMatch[2] ? parseInt(parenMatch[2], 10) : a;
    if (!Number.isNaN(a) && a > 0) {
      startLine = a;
      endLine = !Number.isNaN(b) && b >= a ? b : a;
    }
  }

  const firstWs = s.search(/\s/);
  let token = firstWs >= 0 ? s.slice(0, firstWs) : s;
  const keyMatch = /^(?:title|file|filename)=(.+)$/i.exec(token);
  if (keyMatch) {
    token = keyMatch[1];
  }
  token = token.replace(/^["'`]+|["'`]+$/g, '').trim();
  if (!token || token.includes('[') || token.includes(']')) {
    return { filePath: null, symbol: null, startLine: null, endLine: null };
  }

  let symbol: string | null = null;
  const hashIdx = token.indexOf('#');
  if (hashIdx >= 0) {
    if (hashIdx > 0 && hashIdx < token.length - 1) {
      const rawSym = token.slice(hashIdx + 1).replace(COLON_LINE_RANGE_RE, '').trim();
      if (rawSym) {
        symbol = rawSym;
      }
    }
    token = token.slice(0, hashIdx);
  }

  if (startLine === null) {
    const colonMatch = COLON_LINE_RANGE_RE.exec(token);
    if (colonMatch) {
      const a = parseInt(colonMatch[1], 10);
      const b = colonMatch[2] ? parseInt(colonMatch[2], 10) : a;
      if (!Number.isNaN(a) && a > 0) {
        startLine = a;
        endLine = !Number.isNaN(b) && b >= a ? b : a;
      }
    }
  }

  token = token.replace(COLON_LINE_RANGE_RE, '').replace(/^["'`]+|["'`]+$/g, '').trim();
  if (!token || !PATH_LIKE_TOKEN_RE.test(token)) {
    return { filePath: null, symbol: null, startLine: null, endLine: null };
  }

  return { filePath: token, symbol, startLine, endLine };
}

export function extractCodeFenceMeta(meta?: string | null): CodeFenceMetaInfo {
  if (!meta) {
    return { filePath: null, hasSymbolAnchor: false };
  }

  let s = meta.trim();
  if (!s) {
    return { filePath: null, hasSymbolAnchor: false };
  }

  if (s.startsWith('//') || s.startsWith('--')) {
    s = s.slice(2).trimStart();
  } else if (s.startsWith('#')) {
    s = s.slice(1).trimStart();
  }

  if (!s) {
    return { filePath: null, hasSymbolAnchor: false };
  }

  const firstWs = s.search(/\s/);
  let token = firstWs >= 0 ? s.slice(0, firstWs) : s;

  const keyMatch = /^(?:title|file|filename)=(.+)$/i.exec(token);
  if (keyMatch) {
    token = keyMatch[1];
  }

  token = token.replace(/^["'`]+|["'`]+$/g, '').trim();
  if (!token || token.includes('[') || token.includes(']')) {
    return { filePath: null, hasSymbolAnchor: false };
  }

  let hasSymbolAnchor = false;
  const hashIdx = token.indexOf('#');
  if (hashIdx >= 0) {
    if (hashIdx > 0 && hashIdx < token.length - 1) {
      hasSymbolAnchor = true;
    }
    token = token.slice(0, hashIdx);
  }

  token = token.replace(/:L?\d+(?:-L?\d+)?$/i, '').replace(/^["'`]+|["'`]+$/g, '').trim();

  if (!token || !PATH_LIKE_TOKEN_RE.test(token)) {
    return { filePath: null, hasSymbolAnchor: false };
  }

  return { filePath: token, hasSymbolAnchor };
}

export function isMarkdownFilePath(filePath?: string | null): boolean {
  if (!filePath) return false;
  return MARKDOWN_FILE_EXT_RE.test(filePath.trim());
}

// Projects fence file/symbol/line-range metadata to hProperties for zero-materialization drawer jump & language correction.
export function remarkCodeFenceMeta() {
  return (tree: unknown) => {
    visit(tree as Parameters<typeof visit>[0], 'code', (node: { meta?: string | null; data?: { hProperties?: Record<string, unknown> } }) => {
      const { filePath, hasSymbolAnchor } = extractCodeFenceMeta(node.meta);
      if (!filePath) return;
      const anchor = extractCodeFenceAnchor(node.meta);

      if (!node.data) node.data = {};
      const existing = node.data.hProperties ?? {};
      node.data.hProperties = {
        ...existing,
        'data-file': filePath,
        ...(hasSymbolAnchor ? { 'data-has-symbol': '1' } : {}),
        ...(anchor.symbol ? { 'data-symbol': anchor.symbol } : {}),
        ...(anchor.startLine ? { 'data-start-line': String(anchor.startLine) } : {}),
        ...(anchor.endLine ? { 'data-end-line': String(anchor.endLine) } : {}),
      };
    });
  };
}
