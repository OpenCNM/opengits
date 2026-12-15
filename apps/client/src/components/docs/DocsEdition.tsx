'use client';

import React, { Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { DocsLayout } from 'fumadocs-ui/layouts/docs';
import {
  ArrowRight,
  Check,
  ChevronDown,
  ExternalLink,
  Languages,
  Layers,
  Loader2,
  Plus,
} from 'lucide-react';
import { Popover, PopoverTrigger, PopoverPopup } from '@/components/ui/popover';
import { toastManager } from '@/components/ui/toast';
import { api } from '@/lib/api/client';
import { resolveTranscriptionPreset } from '@/lib/transcription-presets';
import { resolveTutorialFocus } from '@/lib/tutorial-focus';
import {
  COMMON_TRANSLATION_LANGUAGE_CODES,
  TRANSLATABLE_LANGUAGES,
  groupEditionsByPedagogy,
  resolveShortLangBadge,
  type LanguageVariantEntry,
} from '@/lib/edition-languages';
import { isNativeWebDocMirror, resolveRepositoryDisplayName } from '@/lib/repository-origin';
import {
  EDITION_CREATED_EVENT,
  isByokMissingError,
  isTranslationCreationInFlight,
  pendingTranslationDockId,
  promptApiKeyForTranslation,
  requestEditionTranslation,
} from '@/lib/translate-edition-client';
import { useIngestQueueStore } from '@/lib/stores/ingest-queue-store';
import { useTutorialDockStore } from '@/lib/stores/transcription-dock-store';
import type { RepositoryEditionOption } from '@/lib/repository-resolver';
import { cn } from '@/lib/utils';
import * as m from '@/paraglide/messages';
import { formatChapterCount, formatWordCount } from '@/lib/format';

function formatShortDate(dateValue?: string | null): string {
  if (!dateValue) return '';
  const d = new Date(dateValue);
  if (Number.isNaN(d.getTime())) return '';
  return d.toISOString().slice(0, 10);
}

function appendEditionParam(url: string, edition: string): string {
  if (!edition || !url || url.startsWith('http')) return url;
  return url.includes('?') ? `${url}&edition=${encodeURIComponent(edition)}` : `${url}?edition=${encodeURIComponent(edition)}`;
}

function collectTreePageUrls(node: unknown, acc: string[] = []): string[] {
  if (!node || typeof node !== 'object') return acc;
  if (Array.isArray(node)) {
    for (const n of node) collectTreePageUrls(n, acc);
    return acc;
  }
  const rec = node as Record<string, unknown>;
  if (typeof rec.url === 'string') acc.push(rec.url);
  if (rec.index) collectTreePageUrls(rec.index, acc);
  if (rec.root) collectTreePageUrls(rec.root, acc);
  if (Array.isArray(rec.children)) collectTreePageUrls(rec.children, acc);
  return acc;
}

function normalizeEditionSlug(u: string): string {
  let decoded = u;
  try {
    decoded = decodeURIComponent(u);
  } catch {}
  return decoded.trim().toLowerCase().replace(/^\/+|\/+$/g, '').replace(/\.(md|mdx)$/i, '');
}

export function resolveEditionHref(params: {
  targetEdition: string;
  isDefault: boolean;
  pathname: string;
  owner: string;
  repo: string;
  tree: unknown;
}): string {
  const { targetEdition, isDefault, pathname, owner, repo, tree } = params;
  const fallback = isDefault
    ? pathname
    : appendEditionParam(pathname, targetEdition);

  const urls = collectTreePageUrls(tree);
  if (urls.length === 0) return fallback;

  const prefix = `/docs/${owner}/${repo}`.toLowerCase();
  const suffixOf = (u: string): string | null => {
    let decoded = u;
    try {
      decoded = decodeURIComponent(u);
    } catch {}
    return decoded.toLowerCase().startsWith(prefix)
      ? normalizeEditionSlug(decoded.slice(prefix.length))
      : null;
  };

  let decodedPathname = pathname;
  try {
    decodedPathname = decodeURIComponent(pathname);
  } catch {}

  const currentSlug = decodedPathname.toLowerCase().startsWith(prefix)
    ? normalizeEditionSlug(decodedPathname.slice(prefix.length))
    : null;

  if (currentSlug !== null) {
    const rootish = (s: string) => s === '' || s === 'readme' || s === 'index';
    const exists = urls.some((u) => {
      const s = suffixOf(u);
      return s !== null && (s === currentSlug || (rootish(s) && rootish(currentSlug)));
    });
    if (exists) return fallback;
  }

  const first = urls.map((u) => ({ u, s: suffixOf(u) })).find((x) => x.s !== null);
  const firstUrl = first?.u ?? urls[0];
  return isDefault ? firstUrl : appendEditionParam(firstUrl, targetEdition);
}

function rewriteTreeUrls(node: unknown, edition: string): unknown {
  if (!node || typeof node !== 'object') return node;
  if (Array.isArray(node)) return node.map((n) => rewriteTreeUrls(n, edition));
  const copy: Record<string, unknown> = { ...(node as Record<string, unknown>) };
  if (typeof copy.url === 'string') {
    copy.url = appendEditionParam(copy.url, edition);
  }
  if (copy.index) {
    copy.index = rewriteTreeUrls(copy.index, edition);
  }
  if (Array.isArray(copy.children)) {
    copy.children = rewriteTreeUrls(copy.children, edition);
  }
  if (copy.root) {
    copy.root = rewriteTreeUrls(copy.root, edition);
  }
  return copy;
}

interface EditionAwareDocsLayoutProps extends React.ComponentProps<typeof DocsLayout> {
  editionTrees?: Record<string, any>;
}

function DocsLayoutInner(props: EditionAwareDocsLayoutProps) {
  const { editionTrees, ...layoutProps } = props;
  const searchParams = useSearchParams();
  const router = useRouter();
  const edition = searchParams.get('edition') ?? '';
  const refreshedMissingTreeRef = useRef<string>('');
  const missingTree = Boolean(edition && editionTrees && !(edition in editionTrees));

  useEffect(() => {
    if (missingTree && refreshedMissingTreeRef.current !== edition) {
      refreshedMissingTreeRef.current = edition;
      router.refresh();
    }
  }, [missingTree, edition, router]);

  const currentTree = (editionTrees && editionTrees[edition]) || layoutProps.tree;
  const tree = useMemo(
    () => (edition ? rewriteTreeUrls(currentTree, edition) : currentTree),
    [currentTree, edition]
  );
  return <DocsLayout {...layoutProps} tree={tree} />;
}

export function EditionAwareDocsLayout(props: EditionAwareDocsLayoutProps) {
  const { editionTrees: _, ...fallbackProps } = props;
  return (
    <Suspense fallback={<DocsLayout {...fallbackProps} />}>
      <DocsLayoutInner {...props} />
    </Suspense>
  );
}

function extractFocusDocPath(pathname: string, owner: string, repo: string): string | undefined {
  let decoded = pathname;
  try {
    decoded = decodeURIComponent(pathname);
  } catch {}
  const prefix = `/docs/${owner}/${repo}`;
  if (!decoded.toLowerCase().startsWith(prefix.toLowerCase())) {
    return undefined;
  }
  const rest = decoded.slice(prefix.length).replace(/^\/+|\/+$/g, '');
  return rest.length > 0 ? rest : undefined;
}

function isOptionTranscribing(variant: LanguageVariantEntry<RepositoryEditionOption>): boolean {
  const total = variant.item.chapterCount ?? 0;
  const done = variant.item.processedDocsCount ?? 0;
  return total > 0 && done < total && (done > 0 || !variant.isOriginal);
}

function SwitcherInner({
  editions,
  owner,
  repo,
  editionTrees,
}: {
  editions: RepositoryEditionOption[];
  owner: string;
  repo: string;
  editionTrees?: Record<string, any>;
}) {
  const pathname = usePathname();
  const searchParams = useSearchParams();
  const router = useRouter();
  const storeOwner = useIngestQueueStore((s) => s.owner);
  const storeRepo = useIngestQueueStore((s) => s.repo);
  const storeEditions = useIngestQueueStore((s) => s.availableEditions);
  const refreshStatus = useIngestQueueStore((s) => s.refreshStatus);
  const upsertAvailableEdition = useIngestQueueStore((s) => s.upsertAvailableEdition);
  const dockTutorials = useTutorialDockStore((s) => s.tutorials);

  const [editionOpen, setEditionOpen] = useState(false);
  const [langOpen, setLangOpen] = useState(false);
  const [showAllLangs, setShowAllLangs] = useState(false);
  const [pendingTargetLang, setPendingTargetLang] = useState<string | null>(null);
  const [submittingLang, setSubmittingLang] = useState<string | null>(null);
  const [pendingAutoSwitch, setPendingAutoSwitch] = useState<{
    rootId: string;
    edition: string;
    focusDocumentId: string;
    langCode: string;
    shortLabel: string;
  } | null>(null);
  const latestPathnameRef = useRef(pathname);
  useEffect(() => {
    latestPathnameRef.current = pathname;
  }, [pathname]);

  const effectiveEditions = useMemo(() => {
    if (storeOwner !== owner || storeRepo !== repo || storeEditions.length === 0) {
      return editions;
    }
    const merged = new Map<string, RepositoryEditionOption>();
    for (const item of editions) merged.set(item.id, item);
    for (const live of storeEditions) {
      const prev = merged.get(live.id);
      merged.set(live.id, prev ? { ...prev, ...live } : live);
    }
    return Array.from(merged.values());
  }, [editions, storeEditions, storeOwner, storeRepo, owner, repo]);

  const currentEdition = searchParams.get('edition') ?? '';
  const groups = useMemo(() => groupEditionsByPedagogy(effectiveEditions), [effectiveEditions]);

  const activeOption = useMemo(
    () =>
      effectiveEditions.find((e) => e.edition === currentEdition) ||
      effectiveEditions.find((e) => e.isDefault) ||
      effectiveEditions[0],
    [effectiveEditions, currentEdition],
  );

  const activeGroup = useMemo(() => {
    if (!activeOption) return groups[0];
    return (
      groups.find((g) => g.variants.some((v) => v.item.id === activeOption.id)) ?? groups[0]
    );
  }, [groups, activeOption]);

  const activeVariant = useMemo(() => {
    if (!activeGroup) return undefined;
    return (
      activeGroup.variants.find((v) => v.item.id === activeOption?.id) ??
      activeGroup.variants[0]
    );
  }, [activeGroup, activeOption]);

  const canonicalVariant = useMemo(() => {
    if (!activeGroup) return undefined;
    return activeGroup.variants.find((v) => v.isOriginal) ?? activeGroup.variants[0];
  }, [activeGroup]);

  const remainingLanguages = useMemo(() => {
    if (!activeGroup) return [];
    const existingCodes = new Set(activeGroup.variants.map((v) => v.langCode.toLowerCase()));
    return TRANSLATABLE_LANGUAGES.filter((lang) => !existingCodes.has(lang.code.toLowerCase()));
  }, [activeGroup]);

  const visibleTargetLanguages = useMemo(() => {
    if (showAllLangs) return remainingLanguages;
    const common = remainingLanguages.filter((l) => COMMON_TRANSLATION_LANGUAGE_CODES.has(l.code));
    return common.length > 0 ? common : remainingLanguages;
  }, [remainingLanguages, showAllLangs]);

  const isCreatingLanguage = useCallback(
    (rootVariantId: string | undefined, langCode: string): boolean => {
      if (!rootVariantId) return false;
      const pendingId = pendingTranslationDockId(rootVariantId, langCode);
      return (
        isTranslationCreationInFlight(rootVariantId, langCode) ||
        dockTutorials.some((t) => t.id === pendingId && t.isCreating)
      );
    },
    [dockTutorials],
  );

  const canonicalId = canonicalVariant?.item.id;
  const hasAnyPendingCreation = useMemo(
    () =>
      canonicalId
        ? remainingLanguages.some((l) => isCreatingLanguage(canonicalId, l.code))
        : false,
    [canonicalId, remainingLanguages, isCreatingLanguage],
  );

  const hasActiveTranslationWork = useMemo(
    () =>
      Boolean(pendingAutoSwitch) ||
      Boolean(activeGroup?.variants.some(isOptionTranscribing)) ||
      hasAnyPendingCreation,
    [pendingAutoSwitch, activeGroup, hasAnyPendingCreation],
  );

  useEffect(() => {
    setShowAllLangs(false);
    setPendingAutoSwitch((prev) =>
      prev && prev.rootId === activeGroup?.rootId ? prev : null,
    );
  }, [activeGroup?.rootId]);

  useEffect(() => {
    if (pendingAutoSwitch && currentEdition === pendingAutoSwitch.edition) {
      setPendingAutoSwitch(null);
    }
  }, [currentEdition, pendingAutoSwitch]);

  useEffect(() => {
    const onEditionCreated = () => {
      void refreshStatus();
    };
    window.addEventListener(EDITION_CREATED_EVENT, onEditionCreated);
    return () => {
      window.removeEventListener(EDITION_CREATED_EVENT, onEditionCreated);
    };
  }, [refreshStatus]);

  useEffect(() => {
    if (!hasActiveTranslationWork) return;
    const timer = window.setInterval(() => {
      void refreshStatus();
    }, 3000);
    return () => window.clearInterval(timer);
  }, [hasActiveTranslationWork, refreshStatus]);

  useEffect(() => {
    if (!pendingAutoSwitch) return;
    let cancelled = false;

    const pollFocus = async () => {
      try {
        const res = await api.get<{
          status: string;
          errorMessage?: string | null;
        }>(`/api/documents/${pendingAutoSwitch.focusDocumentId}/status`, {
          toastOnError: false,
        });
        if (cancelled || !res) return;

        if (res.status === 'PROCESSED') {
          const completed = pendingAutoSwitch;
          setPendingAutoSwitch(null);
          const nextHref = resolveEditionHref({
            targetEdition: completed.edition,
            isDefault: false,
            pathname: latestPathnameRef.current,
            owner,
            repo,
            tree: editionTrees?.[completed.edition],
          });
          void refreshStatus();
          router.push(nextHref);
          router.refresh();
          return;
        }

        if (res.status === 'ERROR') {
          setPendingAutoSwitch(null);
          toastManager.add({
            type: 'error',
            title: m.toast_action_failed(),
            description: res.errorMessage ?? undefined,
          });
        }
      } catch (err) {
        console.warn('[DocsEdition] focus chapter status check skipped:', err);
      }
    };

    void pollFocus();
    const timer = window.setInterval(() => {
      void pollFocus();
    }, 1500);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [pendingAutoSwitch, editionTrees, owner, repo, refreshStatus, router]);

  if (!activeOption || !activeGroup || !activeVariant || !canonicalVariant) return null;

  const nativeMirror = isNativeWebDocMirror({
    owner,
    repo,
    edition: activeOption.edition,
    repoProfile: activeOption.repoProfile,
  });
  const hasProcessedSource = activeGroup.variants.some(
    (v) => (v.item.processedDocsCount ?? 0) > 0,
  );
  const canTranslate =
    !nativeMirror &&
    (activeGroup.variants.length > 1 || hasProcessedSource || hasAnyPendingCreation);

  if (groups.length <= 1 && !canTranslate) return null;

  const activeLang = activeVariant.langCode;
  const focusDocPath = extractFocusDocPath(pathname, owner, repo);
  const repoDisplayTitle = resolveRepositoryDisplayName({
    owner,
    repo,
    repoProfile: activeOption.repoProfile,
  });
  const hasMoreLanguages =
    !showAllLangs && remainingLanguages.length > visibleTargetLanguages.length;

  const editionTitle =
    canonicalVariant.item.label || activeOption.label || m.edition_label_standard();
  const showActiveSpinner = isOptionTranscribing(activeVariant) || hasAnyPendingCreation;

  const targetCreatingCode =
    submittingLang ||
    (pendingAutoSwitch?.rootId === activeGroup.rootId ? pendingAutoSwitch.langCode : null);
  const targetVariant = targetCreatingCode
    ? activeGroup.variants.find(
        (v) => v.langCode.toLowerCase() === targetCreatingCode.toLowerCase(),
      )
    : undefined;
  const targetDone = targetVariant?.item.processedDocsCount ?? 0;
  const targetTotal = targetVariant?.item.chapterCount ?? 0;

  const triggerTranslation = async (targetLanguage: string) => {
    if (submittingLang !== null) return;
    setSubmittingLang(targetLanguage);
    setLangOpen(false);
    try {
      const res = await requestEditionTranslation({
        owner,
        repo,
        repoDisplayTitle,
        sourceRepositoryId: canonicalVariant.item.id,
        targetLanguage,
        focusDocPath,
        estimatedChapterCount: activeOption.chapterCount || 1,
        seedDock: true,
      });

      const baseItem = canonicalVariant.item;
      upsertAvailableEdition({
        id: res.repositoryId,
        edition: res.edition,
        label: res.label || baseItem.label,
        presetId: baseItem.presetId,
        isDefault: false,
        branch: baseItem.branch,
        isPublic: baseItem.isPublic,
        transcriptionModels: baseItem.transcriptionModels,
        createdAt: new Date().toISOString(),
        updatedAt: new Date().toISOString(),
        chapterCount: res.chapterCount || baseItem.chapterCount,
        processedDocsCount: res.processedDocsCount,
        teachingDepth: baseItem.teachingDepth,
        relayEnabled: false,
        reviewPipeline: baseItem.reviewPipeline,
        reviewLlm: baseItem.reviewLlm,
        chapterTitles:
          res.chapterTitles.length > 0 ? res.chapterTitles : baseItem.chapterTitles,
        repoProfile:
          res.repoProfile ?? {
            ...(baseItem.repoProfile ?? {}),
            translationOfRepositoryId: baseItem.id,
            targetLanguage: res.targetLanguage,
            outputLanguage: res.targetLanguage,
          },
      });

      void refreshStatus();

      if (res.focusDocumentReady || !res.focusDocumentId) {
        const targetHref = resolveEditionHref({
          targetEdition: res.edition,
          isDefault: false,
          pathname: latestPathnameRef.current,
          owner,
          repo,
          tree: editionTrees?.[res.edition],
        });
        setPendingAutoSwitch(null);
        router.push(targetHref);
        router.refresh();
        return;
      }

      setPendingAutoSwitch({
        rootId: activeGroup.rootId,
        edition: res.edition,
        focusDocumentId: res.focusDocumentId,
        langCode: res.targetLanguage,
        shortLabel: resolveShortLangBadge(res.targetLanguage),
      });
      toastManager.add({
        type: 'success',
        title: m.edition_lang_started_auto_switch(),
      });
    } catch (err) {
      if (isByokMissingError(err)) {
        setLangOpen(false);
        promptApiKeyForTranslation(() => {
          void triggerTranslation(targetLanguage);
        });
        return;
      }
      toastManager.add({
        type: 'error',
        title: m.toast_action_failed(),
        description: err instanceof Error ? err.message : undefined,
      });
    } finally {
      setSubmittingLang(null);
    }
  };

  const handleEditionOpenChange = (nextOpen: boolean) => {
    setEditionOpen(nextOpen);
    if (nextOpen) {
      setLangOpen(false);
      void refreshStatus();
    }
  };

  const handleLangOpenChange = (nextOpen: boolean) => {
    setLangOpen(nextOpen);
    if (nextOpen) {
      setEditionOpen(false);
      void refreshStatus();
    } else {
      setPendingTargetLang(null);
    }
  };

  return (
    <div className="flex items-stretch w-full rounded-lg border border-theme-border/70 bg-theme-bg/50">
      {groups.length > 1 || !nativeMirror ? (
        <Popover open={editionOpen} onOpenChange={handleEditionOpenChange}>
          <PopoverTrigger
            type="button"
            className={cn(
              'flex-1 min-w-0 flex items-center justify-between gap-1.5 px-2.5 py-1.5 rounded-l-lg text-left hover:bg-theme-bg/90 transition-colors cursor-pointer group',
              !canTranslate && 'rounded-r-lg',
              editionOpen && 'bg-theme-bg text-theme-foreground',
            )}
            aria-label={`${m.edition_section_title()} · ${editionTitle}`}
            title={editionTitle}
          >
            <Layers className="size-3.5 text-theme-muted group-hover:text-theme-foreground shrink-0" />
            <span className="text-xs font-sans font-medium text-theme-foreground truncate flex-1">
              {editionTitle}
            </span>
            <ChevronDown
              className={cn(
                'size-3 text-theme-muted/80 group-hover:text-theme-foreground shrink-0 transition-transform',
                editionOpen && 'rotate-180',
              )}
            />
          </PopoverTrigger>

          <PopoverPopup
            side="bottom"
            align="start"
            sideOffset={6}
            viewportClassName="p-0"
            className="w-80 max-w-[calc(100vw-2rem)] rounded-xl bg-theme-bg border border-theme-border/80 shadow-xl p-0 overflow-hidden text-left z-[100] focus:outline-none"
          >
            <div className="p-1.5 space-y-1 max-h-80 overflow-y-auto custom-scrollbar">
              {groups.map((group) => {
                const ed =
                  group.variants.find((v) => v.langCode === activeLang)?.item ?? group.canonical;
                const displayTitle =
                  group.canonical.label || ed.label || m.edition_label_standard();
                const isActive = activeGroup.rootId === group.rootId;
                const chapterCount = ed.chapterCount ?? group.canonical.chapterCount ?? 0;
                const focus = resolveTutorialFocus({
                  repoProfile: ed.repoProfile ?? group.canonical.repoProfile,
                  reviewLlm: ed.reviewLlm ?? group.canonical.reviewLlm,
                  chapterTitles:
                    ed.chapterTitles && ed.chapterTitles.length > 0
                      ? ed.chapterTitles
                      : group.canonical.chapterTitles,
                });
                const preset = group.canonical.presetId
                  ? resolveTranscriptionPreset(group.canonical.presetId)
                  : null;
                const customAngle = focus.customAngle;
                const subtitle =
                  customAngle ||
                  focus.focusSummary ||
                  (focus.backbonePreview && focus.backbonePreview.titles.length > 0
                    ? focus.backbonePreview.titles.slice(0, 2).join(' → ')
                    : '') ||
                  preset?.description ||
                  '';

                const models =
                  (ed.transcriptionModels && ed.transcriptionModels.length > 0
                    ? ed.transcriptionModels
                    : group.canonical.transcriptionModels) ?? [];
                const dateStr = formatShortDate(
                  ed.updatedAt ||
                    ed.createdAt ||
                    group.canonical.updatedAt ||
                    group.canonical.createdAt,
                );
                const wordsStr = formatWordCount(ed.wordCount ?? group.canonical.wordCount);
                const metaParts: string[] = [];
                if (models.length > 0) metaParts.push(models.slice(0, 2).join(', '));
                if (dateStr) metaParts.push(dateStr);
                if (wordsStr) metaParts.push(wordsStr);
                const creator =
                  ed.creatorName?.trim() || group.canonical.creatorName?.trim();
                const isSelfCreator =
                  ed.isCurrentUserCreator ?? group.canonical.isCurrentUserCreator;
                if (creator && !isSelfCreator) metaParts.push(creator);
                if (group.variants.length > 1) {
                  metaParts.push(group.variants.map((v) => v.shortLabel).join('/'));
                }

                const href = resolveEditionHref({
                  targetEdition: ed.edition,
                  isDefault: ed.isDefault,
                  pathname,
                  owner,
                  repo,
                  tree: editionTrees?.[ed.edition],
                });

                return (
                  <Link
                    key={ed.id}
                    href={href}
                    onClick={() => setEditionOpen(false)}
                    className={cn(
                      'block rounded-lg px-2.5 py-2 transition-colors cursor-pointer',
                      isActive ? 'bg-theme-primary/10' : 'hover:bg-theme-surface',
                    )}
                  >
                    <div className="flex items-center gap-1.5 min-w-0">
                      <Check
                        className={cn(
                          'size-3.5 shrink-0 text-theme-primary',
                          !isActive && 'opacity-0',
                        )}
                      />
                      <span
                        className={cn(
                          'text-xs font-sans font-medium truncate',
                          isActive ? 'text-theme-primary font-semibold' : 'text-theme-foreground',
                        )}
                      >
                        {displayTitle}
                      </span>
                      {chapterCount > 0 && (
                        <span className="ml-auto text-micro font-sans text-theme-muted shrink-0">
                          {formatChapterCount(chapterCount)}
                        </span>
                      )}
                    </div>

                    {subtitle && (
                      <p
                        className="pl-5 text-micro text-theme-muted font-sans line-clamp-2 leading-snug mt-1"
                        title={subtitle}
                      >
                        {customAngle && (
                          <span className="inline-flex items-center px-1 py-0.5 mr-1 rounded bg-theme-primary/12 text-theme-primary font-semibold leading-none align-baseline">
                            {m.radar_angle_badge()}
                          </span>
                        )}
                        {subtitle}
                      </p>
                    )}

                    {metaParts.length > 0 && (
                      <p
                        className="pl-5 text-micro font-mono text-theme-muted/80 truncate mt-1"
                        title={metaParts.join(' · ')}
                      >
                        {metaParts.join(' · ')}
                      </p>
                    )}
                  </Link>
                );
              })}
            </div>

            {!nativeMirror && (
              <div className="border-t border-theme-border/60 p-1">
                <a
                  href={`/?import=${encodeURIComponent(`${owner}/${repo}`)}`}
                  target="_blank"
                  rel="noopener noreferrer"
                  onClick={() => setEditionOpen(false)}
                  className="flex items-center gap-2 w-full px-2 py-1.5 rounded-md text-xs font-sans text-theme-muted hover:text-theme-foreground hover:bg-theme-surface transition-colors cursor-pointer"
                >
                  <Plus className="size-3.5 shrink-0" />
                  <span>{m.edition_chips_custom_create()}</span>
                  <ExternalLink className="size-2.5 opacity-60 ml-auto shrink-0" />
                </a>
              </div>
            )}
          </PopoverPopup>
        </Popover>
      ) : (
        <div className="flex-1 min-w-0 flex items-center gap-1.5 px-2.5 py-1.5">
          <Layers className="size-3.5 text-theme-muted shrink-0" />
          <span className="text-xs font-sans font-medium text-theme-foreground truncate">
            {editionTitle}
          </span>
        </div>
      )}

      {canTranslate && (
        <>
          <div className="w-px self-stretch bg-theme-border/70 shrink-0" />
          <Popover open={langOpen} onOpenChange={handleLangOpenChange}>
            <PopoverTrigger
              type="button"
              className={cn(
                'inline-flex items-center gap-1 px-2.5 py-1.5 rounded-r-lg text-micro font-sans font-medium text-theme-muted hover:text-theme-foreground hover:bg-theme-bg/90 transition-colors cursor-pointer shrink-0',
                langOpen && 'bg-theme-bg text-theme-foreground',
              )}
              aria-label={`${m.edition_lang_switcher_label()} · ${activeVariant.nativeName}`}
              title={activeVariant.nativeName}
            >
              {targetCreatingCode ? (
                <>
                  <Loader2 className="size-3 animate-spin text-theme-primary shrink-0" />
                  <span className="text-theme-primary font-semibold">
                    {resolveShortLangBadge(targetCreatingCode)}
                    {targetTotal > 0 ? ` ${targetDone}/${targetTotal}` : ''}
                  </span>
                </>
              ) : (
                <>
                  {showActiveSpinner && (
                    <Loader2 className="size-3 animate-spin text-theme-primary shrink-0" />
                  )}
                  <span className="text-theme-foreground">{activeVariant.shortLabel}</span>
                </>
              )}
              <ChevronDown
                className={cn(
                  'size-3 opacity-75 shrink-0 transition-transform',
                  langOpen && 'rotate-180',
                )}
              />
            </PopoverTrigger>

            <PopoverPopup
              side="bottom"
              align="end"
              sideOffset={6}
              viewportClassName="p-0"
              className="w-64 max-w-[calc(100vw-2rem)] rounded-xl bg-theme-bg border border-theme-border/80 shadow-xl p-0 overflow-hidden text-left z-[100] focus:outline-none"
            >
              {activeGroup.variants.length === 1 ? (
                <div className="px-3 py-2 bg-theme-surface/50 text-micro font-sans text-theme-muted">
                  {m.edition_lang_only_single({
                    lang: activeVariant.nativeName,
                    count: activeVariant.item.chapterCount ?? 0,
                  })}
                </div>
              ) : (
                <>
                  <div className="px-3 py-1.5 border-b border-theme-border/50 bg-theme-surface/40 text-micro font-mono uppercase tracking-wider text-theme-muted">
                    {m.edition_lang_supported()}
                  </div>
                  <div className="p-1 space-y-0.5 max-h-48 overflow-y-auto custom-scrollbar">
                    {activeGroup.variants.map((v) => {
                      const total = v.item.chapterCount ?? 0;
                      const done = v.item.processedDocsCount ?? 0;
                      const isActive = v.item.id === activeVariant.item.id;
                      const translating = isOptionTranscribing(v);
                      const href = resolveEditionHref({
                        targetEdition: v.item.edition,
                        isDefault: v.item.isDefault,
                        pathname,
                        owner,
                        repo,
                        tree: editionTrees?.[v.item.edition],
                      });

                      return (
                        <Link
                          key={v.item.id}
                          href={href}
                          onClick={() => {
                            setPendingAutoSwitch(null);
                            setLangOpen(false);
                          }}
                          className={cn(
                            'flex items-center gap-1.5 px-2 py-1.5 rounded-md text-xs font-sans transition-colors cursor-pointer',
                            isActive
                              ? 'bg-theme-primary/10 text-theme-primary font-semibold'
                              : 'text-theme-foreground hover:bg-theme-surface',
                          )}
                        >
                          <Check
                            className={cn(
                              'size-3.5 shrink-0 text-theme-primary',
                              !isActive && 'opacity-0',
                            )}
                          />
                          <span className="truncate flex-1">{v.nativeName}</span>
                          {translating && (
                            <span className="inline-flex items-center gap-1 text-micro font-mono text-amber-500 shrink-0">
                              <Loader2 className="size-3 animate-spin" />
                              {done}/{total}
                            </span>
                          )}
                        </Link>
                      );
                    })}
                  </div>
                </>
              )}

              {remainingLanguages.length > 0 && (
                <div className="border-t border-theme-border/60 bg-theme-surface/30 p-2.5 space-y-2">
                  <div className="space-y-0.5">
                    <div className="flex items-center justify-between gap-2">
                      <p className="text-micro font-sans font-medium text-theme-foreground/85 flex items-center gap-1">
                        <Languages className="size-3 text-theme-primary shrink-0" />
                        <span>{m.edition_lang_add()}</span>
                      </p>
                      {hasMoreLanguages && (
                        <button
                          type="button"
                          onClick={() => setShowAllLangs(true)}
                          className="text-micro font-sans text-theme-primary hover:underline cursor-pointer shrink-0"
                        >
                          {m.edition_lang_more()}
                        </button>
                      )}
                    </div>
                    <p className="text-micro font-sans text-theme-muted leading-snug">
                      {m.edition_lang_byok_hint()}
                    </p>
                  </div>

                  <div className="flex flex-wrap gap-1.5">
                    {visibleTargetLanguages.map((lang) => {
                      const selected = pendingTargetLang === lang.code;
                      const creatingThisLang =
                        submittingLang === lang.code ||
                        pendingAutoSwitch?.langCode === lang.code ||
                        isCreatingLanguage(canonicalVariant.item.id, lang.code);
                      return (
                        <button
                          key={lang.code}
                          type="button"
                          disabled={submittingLang !== null || creatingThisLang}
                          onClick={() =>
                            setPendingTargetLang((prev) => (prev === lang.code ? null : lang.code))
                          }
                          className={cn(
                            'inline-flex items-center gap-1 h-6 px-2 rounded-md border text-micro font-sans transition-colors cursor-pointer disabled:opacity-50',
                            selected || creatingThisLang
                              ? 'bg-theme-primary/15 text-theme-primary border-theme-primary/50 font-semibold'
                              : 'bg-transparent hover:bg-theme-surface text-theme-muted hover:text-theme-foreground border-dashed border-theme-border/80 hover:border-theme-primary/40',
                          )}
                        >
                          {creatingThisLang ? (
                            <Loader2 className="size-2.5 animate-spin text-theme-primary shrink-0" />
                          ) : (
                            <Plus className="size-2.5 shrink-0 opacity-75" />
                          )}
                          <span>{lang.nativeName}</span>
                        </button>
                      );
                    })}
                  </div>

                  {pendingTargetLang && (() => {
                    const targetMeta = TRANSLATABLE_LANGUAGES.find((l) => l.code === pendingTargetLang);
                    const targetLabel = targetMeta?.nativeName ?? pendingTargetLang;
                    const isBusy =
                      submittingLang === pendingTargetLang ||
                      isCreatingLanguage(canonicalVariant.item.id, pendingTargetLang);
                    return (
                      <button
                        type="button"
                        disabled={submittingLang !== null || isBusy}
                        onClick={() => {
                          const target = pendingTargetLang;
                          setPendingTargetLang(null);
                          void triggerTranslation(target);
                        }}
                        className="w-full inline-flex items-center justify-center gap-1.5 h-7 px-2.5 rounded-lg bg-theme-primary hover:bg-theme-primary/90 text-theme-primary-fg text-micro font-sans font-semibold transition-all cursor-pointer disabled:opacity-60 shadow-2xs"
                      >
                        {isBusy ? (
                          <>
                            <Loader2 className="size-3 animate-spin shrink-0" />
                            <span>{m.edition_lang_creating()}</span>
                          </>
                        ) : (
                          <>
                            <span className="truncate">
                              {m.edition_lang_confirm_start({ lang: targetLabel })}
                            </span>
                            <ArrowRight className="size-3 shrink-0" />
                          </>
                        )}
                      </button>
                    );
                  })()}
                </div>
              )}
            </PopoverPopup>
          </Popover>
        </>
      )}
    </div>
  );
}

export function DocsEditionSwitcher({
  editions,
  owner,
  repo,
  editionTrees,
}: {
  editions: RepositoryEditionOption[];
  owner: string;
  repo: string;
  editionTrees?: Record<string, any>;
}) {
  if (!editions || editions.length === 0) return null;
  return (
    <Suspense fallback={null}>
      <SwitcherInner
        editions={editions}
        owner={owner}
        repo={repo}
        editionTrees={editionTrees}
      />
    </Suspense>
  );
}

function ModelBadgeInner({
  editions,
  fallbackModels,
}: {
  editions: RepositoryEditionOption[];
  fallbackModels: string[];
}) {
  const searchParams = useSearchParams();
  const currentEdition = searchParams.get('edition') ?? '';
  const storeEditions = useIngestQueueStore((s) => s.availableEditions);
  const effectiveEditions =
    storeEditions && storeEditions.length > editions.length ? storeEditions : editions;
  const activeOption =
    effectiveEditions.find((e) => e.edition === currentEdition) ||
    effectiveEditions.find((e) => e.isDefault) ||
    effectiveEditions[0];
  const isCurrentDefault = !currentEdition || Boolean(activeOption?.isDefault);
  const models =
    activeOption?.transcriptionModels && activeOption.transcriptionModels.length > 0
      ? activeOption.transcriptionModels
      : isCurrentDefault
      ? fallbackModels
      : [];

  if (!models || models.length === 0) return null;

  return (
    <p
      className="px-2 text-micro text-theme-muted font-mono truncate"
      title={m.dashboard_transcription_models({ models: models.join(', ') })}
    >
      {m.reader_model_provided_by({ model: models.join(', ') })}
    </p>
  );
}

export function DocsEditionModelBadge({
  editions,
  fallbackModels,
}: {
  editions: RepositoryEditionOption[];
  fallbackModels: string[];
}) {
  return (
    <Suspense
      fallback={
        fallbackModels.length > 0 ? (
          <p
            className="px-2 text-micro text-theme-muted font-mono truncate"
            title={m.dashboard_transcription_models({ models: fallbackModels.join(', ') })}
          >
            {m.reader_model_provided_by({ model: fallbackModels.join(', ') })}
          </p>
        ) : null
      }
    >
      <ModelBadgeInner editions={editions} fallbackModels={fallbackModels} />
    </Suspense>
  );
}
