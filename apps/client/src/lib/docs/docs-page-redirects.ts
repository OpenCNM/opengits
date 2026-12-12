import { prisma } from '@/lib/db';
import { findVisibleDoc } from '@/lib/docs-fetch';
import {
  resolveDocPathFromOutline,
  outlineNodeUrl,
  firstNavigableNode,
  docPathToSlug,
  type OutlineView,
} from '@/lib/outline-reader';
import { resolveEffectiveNavTree } from '@/lib/mcp/outline-projector';
import { applyContentLayerRead } from '@/lib/content-addressing';
import { findFirstNavFileUrl } from './docs-page-helpers';

export async function resolveLastReadRedirect(
  userId: string | null | undefined,
  repositoryId: string,
  owner: string,
  repo: string,
  editionQuery: string
): Promise<{ type: 'redirect'; url: string } | null> {
  if (!userId) return null;
  try {
    const userProgress = await prisma.userReadingProgress.findUnique({
      where: { userId_repositoryId: { userId, repositoryId } },
      select: { lastReadPath: true },
    });
    if (!userProgress?.lastReadPath) return null;

    let targetSlug = docPathToSlug(userProgress.lastReadPath);
    const lower = targetSlug.toLowerCase();
    if (lower === 'readme' || lower === 'index') {
      targetSlug = '';
    } else if (lower.endsWith('/readme')) {
      targetSlug = targetSlug.substring(0, targetSlug.length - 7);
    } else if (lower.endsWith('/index')) {
      targetSlug = targetSlug.substring(0, targetSlug.length - 6);
    }
    if (targetSlug) {
      return { type: 'redirect', url: `/docs/${owner}/${repo}/${targetSlug}${editionQuery}` };
    }
  } catch (e) {
    console.warn('[DocsPageLoader] Failed to fetch lastReadPath for redirect:', e);
  }
  return null;
}

export async function resolveRootNavRedirect(
  owner: string,
  repo: string,
  editionQuery: string,
  repository: { id: string; navTree?: any },
  outline: any
): Promise<{ type: 'redirect'; url: string } | null> {
  if (outline) {
    const firstNode = firstNavigableNode(outline);
    if (firstNode?.docPath) {
      return { type: 'redirect', url: `${outlineNodeUrl(owner, repo, firstNode.docPath)}${editionQuery}` };
    }
  }

  const fallbackNodes = await resolveEffectiveNavTree(repository.id, {
    owner,
    repo,
    outline,
    fallbackNavTree: repository.navTree,
  });
  if (fallbackNodes.length === 0) return null;

  const firstUrl = findFirstNavFileUrl(fallbackNodes, owner, repo);
  if (!firstUrl) return null;

  return { type: 'redirect', url: `${firstUrl}${editionQuery}` };
}

export async function resolveDocumentBySlug(params: {
  repository: any;
  owner: string;
  repo: string;
  slug?: string[];
  rawPath: string;
  initialRelativePath: string;
  userId?: string | null;
  getOutline: () => Promise<OutlineView | null>;
}): Promise<{ doc: any | null; relativePath: string }> {
  const { repository, owner, repo, slug, rawPath, userId, getOutline } = params;
  let relativePath = params.initialRelativePath;
  const repoWhere = { id: repository.id };
  let doc: any = null;

  if (!rawPath) {
    const outline = await getOutline();
    const outlineRootPath = outline ? resolveDocPathFromOutline(outline, '') : null;
    const rootCandidates = [
      outlineRootPath,
      'README.md',
      'index.md',
      'README.mdx',
      'index.mdx',
      'readme.md',
      'index.markdown',
      'README.markdown',
    ].filter((p): p is string => Boolean(p));

    doc = await findVisibleDoc(repoWhere, rootCandidates, userId ?? undefined);
    if (doc) {
      relativePath = doc.path;
    }
  } else {
    doc = await findVisibleDoc(repoWhere, [relativePath, rawPath], userId ?? undefined);

    if (!doc && relativePath.endsWith('.md')) {
      const basePath = relativePath.slice(0, -3);
      const candidatePaths = ['.mdx', '.rst', '.adoc', '.tex', '.txt', '.markdown'].map((ext) => `${basePath}${ext}`);
      doc = await findVisibleDoc(repoWhere, candidatePaths, userId ?? undefined);
    }
    if (!doc && slug && slug.length > 0) {
      const slugPrefix = slug.join('/');
      const slugCandidates = [
        `${slugPrefix}/README.md`,
        `${slugPrefix}/README.mdx`,
        `${slugPrefix}/index.md`,
        `${slugPrefix}/index.mdx`,
      ];
      doc = await findVisibleDoc(repoWhere, slugCandidates, userId ?? undefined);
    }

    if (!doc) {
      const outline = await getOutline();
      if (outline) {
        const matchedPath = resolveDocPathFromOutline(outline, rawPath);
        if (matchedPath) {
          doc = await findVisibleDoc(repoWhere, [matchedPath], userId ?? undefined);
        }
      }
    }

    if (!doc) {
      const outline = await getOutline();
      const navNodes = await resolveEffectiveNavTree(repository.id, {
        owner,
        repo,
        outline,
        fallbackNavTree: repository.navTree,
      });
      if (navNodes.length > 0) {
        const findNavNode = (nodes: any[]): any | null => {
          for (const node of nodes) {
            if (!node) continue;
            if (node.url && (node.url.endsWith(`/${rawPath}`) || node.name === rawPath)) {
              return node;
            }
            if (node.children) {
              const found = findNavNode(node.children);
              if (found) return found;
            }
          }
          return null;
        };
        const matchedNode = findNavNode(navNodes);
        if (matchedNode && matchedNode.path) {
          doc = await findVisibleDoc(repoWhere, [matchedNode.path], userId ?? undefined);
        }
      }
    }
  }

  if (doc) {
    doc = applyContentLayerRead(doc);
  }
  return { doc, relativePath };
}

export async function resolveMissingDocRedirect(params: {
  owner: string;
  repo: string;
  slug?: string[];
  rawPath: string;
  editionQuery: string;
  repository: any;
  userId?: string | null;
  getOutline: () => Promise<OutlineView | null>;
}): Promise<{ type: 'redirect'; url: string } | null> {
  const { owner, repo, slug, rawPath, editionQuery, repository, userId, getOutline } = params;
  const outline = await getOutline();

  if (!slug || slug.length === 0) {
    const redirect = await resolveRootNavRedirect(owner, repo, editionQuery, repository, outline);
    const currentRequestedPath = `/docs/${owner}/${repo}${editionQuery}`.toLowerCase();
    const redirectLower = (redirect?.url || '').toLowerCase();
    if (
      redirect &&
      redirectLower !== currentRequestedPath &&
      redirectLower !== `${currentRequestedPath}/index` &&
      redirectLower !== `${currentRequestedPath}/readme`
    ) {
      return redirect;
    }
  }

  const currentRequestedPath = `/docs/${owner}/${repo}${rawPath ? `/${rawPath}` : ''}${editionQuery}`;
  if (editionQuery) {
    const redirect = await resolveRootNavRedirect(owner, repo, editionQuery, repository, outline);
    if (redirect && redirect.url !== currentRequestedPath) {
      return redirect;
    }
    return null;
  }

  // Prefix match only: suffix wildcards bypass B-tree indexes and cause false cross-edition redirects.
  const rawSlug = Array.isArray(slug) ? slug.join('/') : (slug || '');
  const otherEditionDoc = rawSlug
    ? await prisma.document.findFirst({
        where: {
          repository: {
            owner: { equals: owner, mode: 'insensitive' },
            repo: { equals: repo, mode: 'insensitive' },
            OR: [
              { isPublic: true },
              ...(userId ? [{ savedRepos: { some: { userId } } }] : []),
            ],
          },
          OR: [
            { path: rawSlug },
            { path: `${rawSlug}.md` },
            { path: `${rawSlug}.mdx` },
          ],
        },
        select: { id: true },
      })
    : null;
  if (otherEditionDoc) {
    const redirect = await resolveRootNavRedirect(owner, repo, '', repository, outline);
    if (redirect && redirect.url !== currentRequestedPath) {
      return redirect;
    }
  }

  return null;
}
