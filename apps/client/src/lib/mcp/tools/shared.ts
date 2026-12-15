export interface RepoContext {
  owner: string;
  repo: string;
  repository: any;
  targetVersionLabel?: string;
  edition?: string;
  editionLabel?: string;
  editionSiblingCount?: number;
  // Surface fallback warning when requested edition/version fell back to base.
  isFallback?: boolean;
  requestedEdition?: string;
}

export function fallbackWarning(ctx: RepoContext): string {
  if (!ctx.isFallback) return '';
  const requested = ctx.requestedEdition
    ? `"${ctx.requestedEdition}"`
    : 'the requested edition/version';
  const served =
    ctx.edition && ctx.edition !== ''
      ? `edition "${ctx.editionLabel || ctx.edition}"`
      : 'the BASE edition';
  return `⚠ Edition fallback: requested ${requested} was not found; results below come from ${served}. Use browse to discover available editions.\n\n`;
}

// renderToolResult injects fallbackWarning centrally at position 0 while preserving per-tool segment formatting.
export interface ToolResult {
  preamble?: string;
  header: string;
  body: string;
  footer?: string;
  isError?: boolean;
}

export function renderToolResult(result: ToolResult, ctx?: RepoContext | null): string {
  const warn = ctx ? fallbackWarning(ctx) : '';
  return `${warn}${result.preamble ?? ''}${result.header}${result.body}${result.footer ?? ''}`;
}
