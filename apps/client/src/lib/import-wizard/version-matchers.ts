export interface ScoutVersionLike {
  prefix: string;
  totalFiles?: number;
  isOversized?: boolean;
  role?: string;
  lang?: string | null;
}

export interface VersionMatchContext {
  filePath?: string | null;
  ingestMode?: string | null;
  teachingFocus?: 'code' | 'docs' | null;
}

const stripTrailingSlash = (p: string): string => p.replace(/\/$/, '');
const DOCS_PREFIX_RE = /^(?:docs?|documentation|guides?|manual|wiki|handbook)(?:\/|$)/i;

function isDocsPrefix(prefix: string): boolean {
  const clean = prefix.replace(/^\/+|\/+$/g, '');
  return clean !== '' && DOCS_PREFIX_RE.test(clean);
}

function isCodeFirstMatchContext(ctx?: VersionMatchContext): boolean {
  return (
    ctx?.teachingFocus === 'code' ||
    ctx?.ingestMode === 'hybrid' ||
    ctx?.ingestMode === 'code_only'
  );
}

export function byExplicitPath(versions: ScoutVersionLike[], ctx: VersionMatchContext): ScoutVersionLike | null {
  if (!ctx.filePath) return null;
  const normPath = stripTrailingSlash(ctx.filePath);
  if (!normPath) return null;
  return (
    versions.find((v) => {
      const normV = stripTrailingSlash(v.prefix);
      if (normV === normPath) return true;
      if (!normV) return false;
      return normV.endsWith(normPath) || normPath.endsWith(normV);
    }) ?? null
  );
}

export function byPrimaryRole(
  versions: ScoutVersionLike[],
  ctx?: VersionMatchContext
): ScoutVersionLike | null {
  if (!isCodeFirstMatchContext(ctx)) {
    return versions.find((v) => v.role === 'primary') ?? null;
  }

  const nonDocsPrimary = versions.find((v) => v.role === 'primary' && !isDocsPrefix(v.prefix));
  if (nonDocsPrimary) return nonDocsPrimary;

  const hasDocsPrimary = versions.some((v) => v.role === 'primary' && isDocsPrefix(v.prefix));
  if (hasDocsPrimary) {
    return versions.find((v) => v.prefix === '' || v.prefix === '/') ?? null;
  }

  return null;
}

export const VERSION_MATCHERS: Array<(versions: ScoutVersionLike[], ctx: VersionMatchContext) => ScoutVersionLike | null> = [
  byExplicitPath,
  byPrimaryRole,
];

export function fallbackPrefix(filePath?: string | null): string {
  if (filePath) {
    return filePath.endsWith('/') ? filePath : filePath + '/';
  }
  return '';
}

export function matchScoutVersion(
  versions: ScoutVersionLike[],
  ctx: VersionMatchContext
): ScoutVersionLike | null {
  for (const matcher of VERSION_MATCHERS) {
    const matched = matcher(versions, ctx);
    if (matched) return matched;
  }
  return null;
}
