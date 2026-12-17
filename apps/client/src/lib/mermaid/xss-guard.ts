import { raw } from 'hast-util-raw';
import { defaultSchema, sanitize, type Schema } from 'hast-util-sanitize';
import { toHtml } from 'hast-util-to-html';
import type { Element, Root, RootContent } from 'hast';

// Parses inline HTML via full HTML5 AST + hast-util-sanitize before loose/antiscript Mermaid rendering and auto-quotes special labels.

export const DIAGRAM_HEAD_PATTERN =
  /(?:^|\n)\s*((?:graph(?:\s+[A-Za-z]{2})?|flowchart(?:\s+[A-Za-z]{2})?|sequenceDiagram|classDiagram(?:-v2)?|stateDiagram(?:-v2)?|erDiagram|gantt|pie(?:\s+title[^\n]*)?|gitGraph|mindmap|timeline|quadrantChart|architecture-beta|packet-beta|block-beta|sankey-beta|zenuml|C4Context|C4Container|C4Component|C4Dynamic|C4Deployment)(?!\s*[:：])[\s\S]*)/i;

const MERMAID_SANITIZE_SCHEMA: Schema = {
  ...defaultSchema,
  tagNames: ['b', 'strong', 'i', 'em', 'u', 's', 'del', 'code', 'pre', 'br', 'p', 'span', 'sub', 'sup', 'small', 'a', 'img', 'ul', 'ol', 'li'],
  protocols: {
    ...defaultSchema.protocols,
    href: ['http', 'https', 'mailto'],
    src: ['http', 'https'],
  },
};

function escapePossibleHtmlOpenings(text: string): string {
  // Preserve Mermaid arrows (--> / <|-- / ->>) verbatim while escaping '<' before tag-like names so decoded entities never re-form tags.
  return text.replace(/<(?=[a-zA-Z\/!?])/g, '&lt;');
}

function serializeSanitizedMermaidNode(node: RootContent | Root): string {
  if (node.type === 'text') {
    return escapePossibleHtmlOpenings(node.value);
  }
  if (node.type === 'element') {
    const el: Element = {
      ...node,
      children: (node.children ?? []) as Element['children'],
    };
    return toHtml(el, { quote: "'", characterReferences: { useShortestReferences: false } });
  }
  if ('children' in node && Array.isArray(node.children)) {
    return node.children.map((c) => serializeSanitizedMermaidNode(c)).join('');
  }
  return '';
}

export function stripMermaidDangerousHtml(input: string): string {
  if (!input) return input;
  const parsed = raw({
    type: 'root',
    children: [{ type: 'raw', value: input } as never],
  }) as Root;
  const cleaned = sanitize(parsed, MERMAID_SANITIZE_SCHEMA);
  return serializeSanitizedMermaidNode(cleaned);
}

export function sanitizeMermaid(rawText: string): string {
  if (!rawText) return '';
  let cleaned = rawText.trim();

  cleaned = cleaned.replace(/<think(?:ing)?>[\s\S]*?<\/think(?:ing)?>/gi, '').trim();
  cleaned = cleaned.replace(/<thought>[\s\S]*?<\/thought>/gi, '').trim();

  cleaned = cleaned.replace(/^```(?:mermaid)?\s*\n?/i, '');
  cleaned = cleaned.replace(/\n?```\s*$/i, '');

  const match = cleaned.match(DIAGRAM_HEAD_PATTERN);
  if (match) {
    cleaned = match[1];
  }

  cleaned = cleaned.replace(/\s*```$/, '');

  cleaned = cleaned
    .replace(/（/g, '(')
    .replace(/）/g, ')')
    .replace(/【/g, '[')
    .replace(/】/g, ']')
    .replace(/[“”]/g, '"');

  return normalizeMermaidDiagramType(stripMermaidDangerousHtml(cleaned.trim()));
}

const STATE_HEADER_RE = /^\s*stateDiagram(?:-v2)?\b/i;
const DIRECTION_LINE_RE = /^\s*direction\s+(TD|TB|BT|RL|LR)\s*$/i;
const FLOWCHART_PIPE_EDGE_RE = /(?:-->|--->|-\.->|==>|---)\s*\|[^|\n]+\|/;
// Matches flowchart inline node shape declarations at statement/edge boundaries (excludes [*] and ": func()").
const FLOWCHART_NODE_DECL_RE = /(?:^|(?:-->|--->|-\.->|==>|---|\|)\s*)[A-Za-z_][A-Za-z0-9_.-]*\s*(?:\[[^\]]+\]|\{[^}]+\}|\([^)]+\))/;
const STATE_NOTE_START_RE = /^note\s+(?:right|left)\s+of\b/i;
const STATE_KEYWORD_RE = /^state\s+/i;
const STATE_STEREOTYPE_RE = /<<(?:fork|join|choice)>>/i;
const MERMAID_DIRECTIVE_RE = /^(?:direction|style|classDef|class|linkStyle|click|end)\b/i;
const SUBGRAPH_START_RE = /^subgraph\b/i;

function stripMermaidDoubleQuotes(line: string): string {
  if (!line.includes('"')) return line;
  let out = '';
  let inQuote = false;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (inQuote) {
      if (ch === '\\' && i + 1 < line.length) {
        i++;
        continue;
      }
      if (ch === '"') {
        inQuote = false;
        out += '"';
      }
      continue;
    }
    out += ch;
    if (ch === '"') {
      inQuote = true;
    }
  }
  return out;
}

function hasSingleColonToken(s: string): boolean {
  for (let i = 0; i < s.length; i++) {
    if (s[i] !== ':') continue;
    const prevColon = i > 0 && s[i - 1] === ':';
    const nextColon = i + 1 < s.length && s[i + 1] === ':';
    if (!prevColon && !nextColon) return true;
  }
  return false;
}

/** Rewrites a mislabeled stateDiagram(-v2) header to flowchart when the body uses exclusively flowchart grammar. */
export function normalizeMermaidDiagramType(code: string): string {
  if (!code || !code.trim()) return code;
  const lines = code.split('\n');
  let headerIdx = -1;
  for (let i = 0; i < lines.length; i++) {
    const trim = lines[i].trim();
    if (!trim || trim.startsWith('%%')) continue;
    headerIdx = i;
    break;
  }
  if (headerIdx < 0 || !STATE_HEADER_RE.test(lines[headerIdx].trim())) {
    return code;
  }

  let topDirection = '';
  let topDirectionIdx = -1;
  let hasFlowchart = false;
  let hasStateOnly = false;
  let inNoteBlock = false;
  let braceDepth = 0;

  for (let i = headerIdx + 1; i < lines.length; i++) {
    const trim = lines[i].trim();
    if (inNoteBlock) {
      if (trim.toLowerCase() === 'end note') {
        inNoteBlock = false;
      }
      continue;
    }
    if (!trim || trim.startsWith('%%')) continue;

    const dirMatch = trim.match(DIRECTION_LINE_RE);
    if (dirMatch) {
      if (braceDepth === 0 && !topDirection) {
        topDirection = dirMatch[1].toUpperCase();
        topDirectionIdx = i;
      }
      continue;
    }
    if (STATE_NOTE_START_RE.test(trim)) {
      hasStateOnly = true;
      if (!trim.includes(':')) inNoteBlock = true;
      continue;
    }
    if (STATE_KEYWORD_RE.test(trim)) {
      hasStateOnly = true;
      if (trim.endsWith('{')) braceDepth++;
      continue;
    }
    if (trim === '}') {
      hasStateOnly = true;
      if (braceDepth > 0) braceDepth--;
      continue;
    }
    if (trim === '--' || trim.includes('[*]') || STATE_STEREOTYPE_RE.test(trim)) {
      hasStateOnly = true;
      continue;
    }
    if (MERMAID_DIRECTIVE_RE.test(trim)) continue;

    const unquoted = stripMermaidDoubleQuotes(trim);
    if (
      SUBGRAPH_START_RE.test(unquoted) ||
      FLOWCHART_PIPE_EDGE_RE.test(unquoted) ||
      FLOWCHART_NODE_DECL_RE.test(unquoted)
    ) {
      hasFlowchart = true;
    }
    if (hasSingleColonToken(unquoted)) {
      hasStateOnly = true;
    }
  }

  if (!hasFlowchart || hasStateOnly) return code;

  const dir = topDirection || 'TD';
  const indentMatch = lines[headerIdx].match(/^[ \t]*/);
  const indent = indentMatch ? indentMatch[0] : '';
  lines[headerIdx] = `${indent}flowchart ${dir}`;
  if (topDirectionIdx >= 0) {
    lines.splice(topDirectionIdx, 1);
  }
  return lines.join('\n');
}

interface DelimPair {
  open: string;
  close: string;
}

const MERMAID_DELIM_PAIRS: DelimPair[] = [
  { open: '(((', close: ')))' },
  { open: '[(', close: ')]' },
  { open: '([', close: '])' },
  { open: '[[', close: ']]' },
  { open: '{{', close: '}}' },
  { open: '((', close: '))' },
  { open: '[/', close: '/]' },
  { open: '[\\', close: '\\]' },
  { open: '[/', close: '\\]' },
  { open: '[\\', close: '/]' },
  { open: '[', close: ']' },
  { open: '(', close: ')' },
  { open: '{', close: '}' },
];

function findClosingDelimiter(str: string, start: number, closeDelim: string): number {
  let cur = start;
  let parenDepth = 0;
  let bracketDepth = 0;
  let braceDepth = 0;

  while (cur < str.length) {
    if (str[cur] === '\\') {
      cur += 2;
      continue;
    }

    if (parenDepth === 0 && bracketDepth === 0 && braceDepth === 0) {
      if (str.startsWith(closeDelim, cur)) {
        return cur;
      }
    }

    const ch = str[cur];
    if (ch === '(') parenDepth++;
    else if (ch === ')') {
      if (parenDepth > 0) parenDepth--;
    } else if (ch === '[') bracketDepth++;
    else if (ch === ']') {
      if (bracketDepth > 0) bracketDepth--;
    } else if (ch === '{') braceDepth++;
    else if (ch === '}') {
      if (braceDepth > 0) braceDepth--;
    }

    cur++;
  }

  return -1;
}

export function ensureQuotedMermaidLabels(code: string): string {
  if (!code) return '';
  const lines = code.split('\n');
  const processedLines = lines.map((line) => {
    const trimmed = line.trim();
    if (!trimmed || trimmed.startsWith('%%')) return line;
    if (
      /^(?:graph|flowchart|sequenceDiagram|classDiagram|stateDiagram|erDiagram|gantt|pie|gitGraph|mindmap|timeline|direction|style|classDef|class|linkStyle|click|end)\b/i.test(
        trimmed
      )
    ) {
      return line;
    }

    let modified = line;

    if (/^(\s*subgraph\s+[A-Za-z0-9_-]+\s*\[)\s*([^"\]]+?)\s*(\])/i.test(modified)) {
      modified = modified.replace(
        /^(\s*subgraph\s+[A-Za-z0-9_-]+\s*\[)\s*([^"\]]+?)\s*(\])/i,
        (_, p1, p2, p3) => {
          const content = p2.trim();
          if (/[:\(\)\[\]{}"',]/.test(content)) {
            return `${p1}"${content.replace(/"/g, '\\"')}"${p3}`;
          }
          return `${p1}${p2}${p3}`;
        }
      );
    }

    modified = modified.replace(/(\|)\s*([^"\|\r\n]+?)\s*(\|)/g, (match, p1, content, p3) => {
      const trimmedContent = content.trim();
      if (trimmedContent.startsWith('"') && trimmedContent.endsWith('"')) return match;
      if (/[:\(\)\[\]{}"',]/.test(trimmedContent)) {
        return `${p1}"${trimmedContent.replace(/"/g, '\\"')}"${p3}`;
      }
      return match;
    });

    let result = '';
    let i = 0;
    while (i < modified.length) {
      const idMatch = modified.slice(i).match(/^([A-Za-z0-9_.-]+)\s*/);
      if (idMatch && (i === 0 || /[\s\-\->=~;&|]/.test(modified[i - 1]))) {
        const idStr = idMatch[1];
        if (idStr.toLowerCase() !== 'subgraph') {
          const afterIdIdx = i + idMatch[0].length;
          let matchedPair: DelimPair | null = null;
          for (const pair of MERMAID_DELIM_PAIRS) {
            if (modified.startsWith(pair.open, afterIdIdx)) {
              matchedPair = pair;
              break;
            }
          }

          if (matchedPair) {
            const contentStart = afterIdIdx + matchedPair.open.length;
            let closeIdx = -1;

            if (modified[contentStart] === '"') {
              let q = contentStart + 1;
              while (q < modified.length) {
                if (modified[q] === '\\') {
                  q += 2;
                  continue;
                }
                if (modified[q] === '"') break;
                q++;
              }
              if (q < modified.length) {
                const afterQuote = modified.indexOf(matchedPair.close, q + 1);
                if (afterQuote !== -1) {
                  closeIdx = afterQuote;
                }
              }
            }

            if (closeIdx === -1) {
              closeIdx = findClosingDelimiter(modified, contentStart, matchedPair.close);
            }

            if (closeIdx !== -1) {
              const rawContent = modified.slice(contentStart, closeIdx);
              const trimmedContent = rawContent.trim();
              let quotedContent = rawContent;
              if (!trimmedContent.startsWith('"') || !trimmedContent.endsWith('"')) {
                if (/[:\(\)\[\]{}"',]/.test(trimmedContent)) {
                  quotedContent = `"${trimmedContent.replace(/"/g, '\\"')}"`;
                }
              }
              result += idMatch[0] + matchedPair.open + quotedContent + matchedPair.close;
              i = closeIdx + matchedPair.close.length;
              continue;
            }
          }
        }
      }

      result += modified[i];
      i++;
    }

    return result;
  });

  return processedLines.join('\n');
}

