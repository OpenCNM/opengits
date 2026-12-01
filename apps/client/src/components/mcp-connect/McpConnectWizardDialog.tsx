'use client';

import React, { useState, useEffect, useCallback, useMemo } from 'react';
import { AnimatedModal } from '@/components/ui/AnimatedModal';
import * as m from '@/paraglide/messages';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Tooltip, TooltipTrigger, TooltipPopup, TooltipProvider } from '@/components/ui/tooltip';
import { cn } from '@/lib/utils';
import {
  Copy,
  Check,
  KeyRound,
  BookOpen,
  Layers,
  Info,
  ChevronDown,
  Eye,
  EyeOff,
  RefreshCw,
  AlertTriangle,
  Globe,
} from 'lucide-react';
import { McpConnectDialogProps } from './types';
import { McpTokensManager } from '@/components/settings/McpTokensManager';
import { api, ApiClientError } from '@/lib/api/client';
import { useSafeSession } from '@/lib/useSafeSession';
import { requireAuth } from '@/lib/permissions/permission-gateway';
import { resolveShortLangBadge } from '@/lib/edition-languages';

import {
  type ClientType,
  CLIENT_LABEL_MAP,
  SUPPORTED_CLIENT_TYPES,
  getClientConfigJson,
  getClientAiPrompt,
  maskToken,
} from './mcp-client-configs';

import { useClipboard } from '@/hooks/useClipboard';
import { getClientOrigin } from '@/lib/url-utils';

interface SavedRepoItem {
  id: string;
  owner: string;
  repo: string;
  edition?: string;
  editionLabel?: string;
  summary?: string;
  models?: string[];
  translationCount?: number;
  translationLanguages?: string[];
  mcpStatus?: string;
  totalDocs?: number;
  processedDocs?: number;
  isProcessed?: boolean;
  progress?: number;
}

interface RepoScopeGroup {
  key: string;
  owner: string;
  repo: string;
  items: SavedRepoItem[];
}

function formatTranslationMeta(count?: number, langs?: string[]): { badge: string; detail: string } | null {
  if (!count || count <= 0) return null;
  const shortLangs = Array.from(
    new Set((langs ?? []).map((code) => resolveShortLangBadge(code)).filter(Boolean))
  );
  if (shortLangs.length === 0) {
    const fallback = m.mcp_scope_translations_badge({ count });
    return { badge: fallback, detail: fallback };
  }
  const visibleLangs =
    shortLangs.length <= 2
      ? shortLangs.join('/')
      : `${shortLangs.slice(0, 2).join('/')}/+${shortLangs.length - 2}`;
  return {
    badge: `${count} · ${visibleLangs}`,
    detail: m.mcp_scope_translations_detail({ count, langs: shortLangs.join(' / ') }),
  };
}

interface ActiveMcpToken {
  id?: string | null;
  token: string;
  name: string;
  prefix?: string | null;
}

export function McpConnectWizardDialog({
  isOpen,
  onClose,
  owner,
  repo,
}: McpConnectDialogProps) {
  const [activeClient, setActiveClient] = useState<ClientType>('cursor');
  const [savedRepos, setSavedRepos] = useState<SavedRepoItem[]>([]);
  const [disabledMcpRepoIds, setDisabledMcpRepoIds] = useState<string[]>([]);
  const [isTokensExpanded, setIsTokensExpanded] = useState(false);
  const [activeToken, setActiveToken] = useState<ActiveMcpToken | null>(null);
  const [isLoadingToken, setIsLoadingToken] = useState(false);
  const [isCreatingToken, setIsCreatingToken] = useState(false);
  const [tokenError, setTokenError] = useState<string | null>(null);
  const [createdJustNow, setCreatedJustNow] = useState(false);
  const [copyNeedsRetry, setCopyNeedsRetry] = useState(false);
  const [tokensRefreshTrigger, setTokensRefreshTrigger] = useState(0);
  const [showPlainToken, setShowPlainToken] = useState(false);
  const [collapsedGroups, setCollapsedGroups] = useState<Record<string, boolean>>({});

  const { copy, isCopied } = useClipboard({ showToast: false });
  const aiPromptCopied = isCopied('ai-prompt');
  const { data: session, status: sessionStatus } = useSafeSession();
  const isAuthenticated = sessionStatus === 'authenticated' && Boolean(session?.user);

  const isGlobalHub = !owner || owner === 'bookshelf' || owner === 'global' || owner === 'hub';
  const origin = getClientOrigin();

  const fetchDefaultToken = useCallback(async () => {
    setIsLoadingToken(true);
    setTokenError(null);
    try {
      const res = await api.get<{
        id?: string | null;
        token?: string | null;
        name?: string | null;
        prefix?: string | null;
      }>('/api/mcp/tokens/default', {
        onUnauthorized: 'throw',
        skipDedup: true,
      });

      if (res?.token) {
        setActiveToken({
          id: res.id ?? null,
          token: res.token,
          name: res.name || 'Default',
          prefix: res.prefix ?? null,
        });
      } else {
        setActiveToken(null);
      }
    } catch (err) {
      setActiveToken(null);
      if (err instanceof ApiClientError && (err.status === 401 || err.status === 403)) {
        return;
      }
      setTokenError(err instanceof Error && err.message ? err.message : m.mcp_token_load_error_hint());
    } finally {
      setIsLoadingToken(false);
    }
  }, []);

  useEffect(() => {
    if (!aiPromptCopied) {
      setCreatedJustNow(false);
    }
  }, [aiPromptCopied]);

  useEffect(() => {
    if (!isOpen) {
      setShowPlainToken(false);
      setTokenError(null);
      setCreatedJustNow(false);
      setCopyNeedsRetry(false);
      return;
    }

    if (!isAuthenticated) {
      setSavedRepos([]);
      setDisabledMcpRepoIds([]);
      setActiveToken(null);
      return;
    }

    api
      .get<{ savedRepositories?: SavedRepoItem[]; disabledMcpRepoIds?: string[] }>('/api/user/preferences', {
        onUnauthorized: 'throw',
      })
      .then((prefData) => {
        setSavedRepos(prefData?.savedRepositories ?? []);
        setDisabledMcpRepoIds(prefData?.disabledMcpRepoIds ?? []);
      })
      .catch((err) => {
        if (!(err instanceof ApiClientError && (err.status === 401 || err.status === 403))) {
          console.error('Failed to load MCP repo preferences:', err);
        }
      });

    void fetchDefaultToken();
  }, [isOpen, isAuthenticated, fetchDefaultToken]);

  const endpointUrl = isGlobalHub
    ? `${origin}/api/mcp/hub`
    : `${origin}/api/mcp/${owner}/${repo}`;

  const createAndCopyDefaultToken = async () => {
    setIsCreatingToken(true);
    try {
      const res = await api.post<{
        id?: string | null;
        token?: string | null;
        name?: string | null;
        prefix?: string | null;
      }>('/api/mcp/tokens/default', undefined, {
        onUnauthorized: 'throw',
      });

      if (!res?.token) {
        throw new Error(m.mcp_token_load_error_hint());
      }

      const nextToken: ActiveMcpToken = {
        id: res.id ?? null,
        token: res.token,
        name: res.name || 'Default',
        prefix: res.prefix ?? null,
      };
      setActiveToken(nextToken);
      setTokensRefreshTrigger((prev) => prev + 1);

      const copied = await copy(
        getClientAiPrompt(activeClient, endpointUrl, nextToken.token),
        'ai-prompt'
      );
      if (copied) {
        setCreatedJustNow(true);
        setCopyNeedsRetry(false);
      } else {
        setCreatedJustNow(false);
        setCopyNeedsRetry(true);
      }
    } catch (err) {
      if (err instanceof ApiClientError && (err.status === 401 || err.status === 403)) {
        requireAuth(() => void createAndCopyDefaultToken());
        return;
      }
      if (err instanceof ApiClientError && err.code === 'MAX_TOKENS_EXCEEDED') {
        setIsTokensExpanded(true);
      }
      setTokenError(err instanceof Error && err.message ? err.message : m.toast_action_failed());
    } finally {
      setIsCreatingToken(false);
    }
  };

  const handlePrimaryCopyAction = async () => {
    if (isLoadingToken || isCreatingToken) return;
    setTokenError(null);

    if (activeToken?.token) {
      const wasRetryAfterCreate = copyNeedsRetry;
      const copied = await copy(
        getClientAiPrompt(activeClient, endpointUrl, activeToken.token),
        'ai-prompt'
      );
      if (copied) {
        setCopyNeedsRetry(false);
        if (wasRetryAfterCreate) {
          setCreatedJustNow(true);
        }
      }
      return;
    }

    if (!isAuthenticated) {
      requireAuth(() => void createAndCopyDefaultToken());
      return;
    }

    await createAndCopyDefaultToken();
  };

  const handleToggleRepoMcp = async (repoId: string, enable: boolean) => {
    const newDisabled = enable
      ? disabledMcpRepoIds.filter((id) => id !== repoId)
      : [...disabledMcpRepoIds, repoId];

    setDisabledMcpRepoIds(newDisabled);

    try {
      await api.post('/api/user/preferences', { disabledMcpRepoIds: newDisabled });
    } catch (e) {
      console.error('Failed to save MCP repo preferences:', e);
    }
  };

  const defaultToken = activeToken?.token ?? null;
  const displayToken = defaultToken
    ? (showPlainToken ? defaultToken : maskToken(defaultToken))
    : undefined;
  const displaySnippet = getClientConfigJson(activeClient, endpointUrl, displayToken);

  const handlePreCopy = (e: React.ClipboardEvent<HTMLPreElement>) => {
    if (!defaultToken || showPlainToken) return;
    const selection = window.getSelection()?.toString();
    if (selection) {
      const masked = maskToken(defaultToken);
      if (selection.includes(masked)) {
        e.preventDefault();
        const unmaskedSelection = selection.replaceAll(masked, defaultToken);
        e.clipboardData.setData('text/plain', unmaskedSelection);
      }
    }
  };

  const isRepoConnected = useCallback(
    (r: SavedRepoItem) =>
      Boolean(r.isProcessed) &&
      !disabledMcpRepoIds.includes(r.id) &&
      !disabledMcpRepoIds.includes(`${r.owner}/${r.repo}`),
    [disabledMcpRepoIds]
  );

  const connectedRepos = useMemo(
    () => savedRepos.filter((r) => isRepoConnected(r)),
    [savedRepos, isRepoConnected]
  );

  const repoGroups = useMemo<RepoScopeGroup[]>(() => {
    const groups: RepoScopeGroup[] = [];
    const byKey = new Map<string, RepoScopeGroup>();
    for (const item of savedRepos) {
      const key = `${item.owner.toLowerCase()}/${item.repo.toLowerCase()}`;
      const existing = byKey.get(key);
      if (existing) {
        existing.items.push(item);
      } else {
        const next: RepoScopeGroup = {
          key,
          owner: item.owner,
          repo: item.repo,
          items: [item],
        };
        byKey.set(key, next);
        groups.push(next);
      }
    }
    return groups;
  }, [savedRepos]);

  const toggleGroupCollapsed = (groupKey: string) => {
    setCollapsedGroups((prev) => ({ ...prev, [groupKey]: !prev[groupKey] }));
  };

  const renderScopeRow = (r: SavedRepoItem, isGroupedChild: boolean) => {
    const isConnected = isRepoConnected(r);
    const isIncomplete = !r.isProcessed;
    const progress = r.progress ?? 0;
    const translationMeta = formatTranslationMeta(r.translationCount, r.translationLanguages);
    const models = (r.models ?? []).map((entry) => entry.trim()).filter(Boolean);
    const modelShort =
      models.length === 0
        ? ''
        : models.length === 1
          ? models[0]
          : `${models[0]} +${models.length - 1}`;
    const totalDocs = r.totalDocs ?? 0;
    const processedDocs = r.processedDocs ?? 0;
    const chapterShort =
      totalDocs > 0
        ? r.isProcessed
          ? m.mcp_scope_chapters_short({ count: totalDocs })
          : m.mcp_scope_chapters_progress_short({ done: processedDocs, total: totalDocs })
        : '';
    const inlineEditionLabel = !isGroupedChild ? (r.editionLabel?.trim() ?? '') : '';
    const inlinePrefix = [modelShort, chapterShort].filter(Boolean).join(' · ');
    const hasSecondaryMeta = Boolean(inlineEditionLabel || inlinePrefix);
    const summary = r.summary?.trim() ?? '';
    const primaryLabel = isGroupedChild
      ? r.editionLabel || m.mcp_scope_base_edition()
      : `${r.owner}/${r.repo}`;
    const fullHeader = r.editionLabel
      ? `${r.owner}/${r.repo} · ${r.editionLabel}`
      : `${r.owner}/${r.repo}`;
    const docHref = r.edition
      ? `/docs/${r.owner}/${r.repo}?edition=${encodeURIComponent(r.edition)}`
      : `/docs/${r.owner}/${r.repo}`;

    return (
      <div
        key={r.id}
        className={cn(
          'transition-colors',
          isGroupedChild
            ? 'pl-4 pr-2.5 py-2 hover:bg-theme-surface/40'
            : 'px-2.5 py-2 rounded-lg border border-transparent hover:border-theme-border/60 hover:bg-theme-surface/50'
        )}
      >
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-1.5 min-w-0 flex-1">
            {isConnected ? (
              <span className="w-2 h-2 rounded-full bg-emerald-500 shrink-0" />
            ) : isIncomplete ? (
              <span className="w-2 h-2 rounded-full bg-amber-500 shrink-0" />
            ) : (
              <span className="w-2 h-2 rounded-full bg-theme-muted/50 shrink-0" />
            )}

            <span
              className={cn(
                'truncate',
                isGroupedChild ? 'font-sans text-xs font-semibold' : 'font-mono text-xs sm:text-sm',
                isConnected
                  ? isGroupedChild
                    ? 'text-theme-foreground'
                    : 'font-medium text-theme-foreground'
                  : 'text-theme-muted'
              )}
            >
              {primaryLabel}
            </span>

            {translationMeta && (
              <span className="inline-flex items-center gap-1 text-micro font-sans px-1.5 py-0.5 rounded border font-medium shrink-0 bg-sky-500/10 text-sky-700 dark:text-sky-300 border-sky-500/25">
                <Globe className="w-2.5 h-2.5 text-sky-600 dark:text-sky-400 shrink-0" aria-hidden="true" />
                <span>{translationMeta.badge}</span>
              </span>
            )}

            {isIncomplete && (
              <span className="text-micro font-mono px-1.5 py-0.5 rounded bg-amber-500/10 text-amber-600 font-medium border border-amber-500/20 shrink-0">
                {progress > 0 ? `${progress}%` : m.status_queued()}
              </span>
            )}
          </div>

          {isConnected ? (
            <button
              type="button"
              onClick={() => handleToggleRepoMcp(r.id, false)}
              className="text-xs px-2 py-0.5 rounded border border-theme-border/60 text-theme-muted hover:text-rose-600 hover:border-rose-500/40 hover:bg-rose-500/5 transition-all cursor-pointer shrink-0 font-medium focus-visible:outline-2 focus-visible:outline-theme-primary/60 focus-visible:-outline-offset-2"
            >
              {m.mcp_action_disconnect()}
            </button>
          ) : isIncomplete ? (
            <a
              href={docHref}
              target="_blank"
              rel="noreferrer"
              className="text-xs px-2 py-0.5 rounded border border-theme-border/40 text-theme-muted hover:text-theme-foreground transition-colors shrink-0 font-medium focus-visible:outline-2 focus-visible:outline-theme-primary/60 focus-visible:-outline-offset-2"
            >
              {m.common_view()}
            </a>
          ) : (
            <button
              type="button"
              onClick={() => handleToggleRepoMcp(r.id, true)}
              className="text-xs px-2 py-0.5 rounded border border-theme-primary/40 text-theme-primary hover:bg-theme-primary/10 transition-all cursor-pointer shrink-0 font-medium focus-visible:outline-2 focus-visible:outline-theme-primary/60 focus-visible:-outline-offset-2"
            >
              {m.mcp_action_connect()}
            </button>
          )}
        </div>

        {(hasSecondaryMeta || summary) && (
          <div className="mt-1 pl-3.5 min-w-0">
            <Tooltip>
              <TooltipTrigger
                type="button"
                className="w-full min-w-0 flex items-center gap-1.5 text-left text-micro leading-snug text-theme-muted cursor-default rounded-xs focus-visible:outline-2 focus-visible:outline-theme-primary/60 focus-visible:-outline-offset-2"
              >
                {inlineEditionLabel && (
                  <span className="font-sans text-theme-foreground/80 shrink-0">{inlineEditionLabel}</span>
                )}
                {inlineEditionLabel && inlinePrefix && (
                  <span className="text-theme-border shrink-0" aria-hidden="true">·</span>
                )}
                {inlinePrefix && (
                  <span className="font-mono text-theme-muted shrink-0">{inlinePrefix}</span>
                )}
                {hasSecondaryMeta && summary && (
                  <span className="text-theme-border shrink-0" aria-hidden="true">·</span>
                )}
                {summary && (
                  <span className="font-sans text-theme-muted overflow-hidden text-ellipsis whitespace-nowrap min-w-0 flex-1">
                    {summary}
                  </span>
                )}
              </TooltipTrigger>
              <TooltipPopup
                side="left"
                align="center"
                sideOffset={8}
                className="max-w-xs rounded-xl border border-theme-border bg-theme-surface p-3 text-theme-foreground shadow-lg space-y-1.5 font-sans"
              >
                <div
                  aria-hidden="true"
                  className="font-mono text-xs font-semibold text-theme-foreground break-words"
                >
                  {fullHeader}
                </div>
                {summary && (
                  <p className="text-xs text-theme-foreground/90 leading-relaxed whitespace-normal">
                    {summary}
                  </p>
                )}
                {(models.length > 0 || totalDocs > 0 || translationMeta) && (
                  <div className="pt-1.5 border-t border-theme-border/40 flex flex-wrap items-center gap-x-2.5 gap-y-1 text-micro font-mono text-theme-muted">
                    {models.length > 0 && <span>{models.join(', ')}</span>}
                    {totalDocs > 0 && <span>{m.common_count_chapters({ count: totalDocs })}</span>}
                    {translationMeta && (
                      <span className="text-sky-700 dark:text-sky-300 font-sans font-medium">
                        {translationMeta.detail}
                      </span>
                    )}
                  </div>
                )}
              </TooltipPopup>
            </Tooltip>
          </div>
        )}
      </div>
    );
  };

  return (
    <AnimatedModal
      isOpen={isOpen}
      onClose={onClose}
      size="5xl"
      icon={<Layers className="w-4 h-4" />}
      title={isGlobalHub ? m.dialog_mcp_connect_title() : m.mcp_connect_repo_title({ repo })}
      subtitle={m.mcp_connect_desc()}
      bodyClassName="p-5 sm:p-6 space-y-4 max-h-[85vh]"
    >

        <Alert
          variant="default"
          className="border border-theme-border/70 bg-theme-surface/50 px-4 py-2.5 rounded-xl flex items-center gap-2.5 text-sm text-theme-muted font-sans"
        >
          <Info className="w-4 h-4 text-theme-primary shrink-0" />
          <AlertDescription className="text-sm text-theme-muted font-sans leading-normal">
            {m.mcp_connect_banner_hint()}
          </AlertDescription>
        </Alert>

        <div className="rounded-xl border border-theme-border/60 bg-theme-surface/30 px-3.5 py-2.5 space-y-1.5">
          <div className="text-xs font-semibold text-theme-foreground">
            {m.mcp_tools_strip_title()}
          </div>
          <div className="grid grid-cols-2 sm:grid-cols-4 gap-2">
            {[
              { name: 'browse', desc: m.mcp_tool_browse_desc() },
              { name: 'search', desc: m.mcp_tool_search_desc() },
              { name: 'read', desc: m.mcp_tool_read_desc() },
              { name: 'read_code', desc: m.mcp_tool_read_code_desc() },
            ].map((tool) => (
              <div
                key={tool.name}
                className="flex flex-col gap-0.5 px-2.5 py-1.5 rounded-lg bg-theme-bg border border-theme-border/70 min-w-0"
              >
                <span className="text-xs font-mono font-semibold text-theme-primary truncate">
                  {tool.name}
                </span>
                <span className="text-micro text-theme-muted font-sans truncate">
                  {tool.desc}
                </span>
              </div>
            ))}
          </div>
        </div>

        <div className="grid grid-cols-1 md:grid-cols-12 gap-5 items-stretch">
          <div className="md:col-span-6 flex flex-col">
            <div className="p-4 rounded-xl border border-theme-border/60 bg-theme-surface/30 flex-1 flex flex-col justify-between space-y-3">
              <div className="space-y-1.5">
                <div className="flex items-center justify-between text-sm text-theme-muted gap-2">
                  <span className="font-semibold text-theme-foreground">{m.mcp_client_config_heading()}</span>
                  {activeToken && (
                    <span
                      className="inline-flex items-center gap-1 px-2 py-0.5 rounded-md text-xs font-mono bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 border border-emerald-500/20 truncate max-w-[220px]"
                      title={`${activeToken.name} (${maskToken(activeToken.token)})`}
                    >
                      <KeyRound className="w-3 h-3 shrink-0" />
                      <span className="truncate">{m.mcp_active_token_badge({ name: activeToken.name })}</span>
                    </span>
                  )}
                </div>
                <div className="flex items-center h-9 p-1 bg-theme-bg border border-theme-border/70 rounded-xl gap-1">
                  {SUPPORTED_CLIENT_TYPES.map((type) => {
                    const isActive = activeClient === type;
                    const label = CLIENT_LABEL_MAP[type];
                    return (
                      <button
                        key={type}
                        type="button"
                        onClick={() => setActiveClient(type)}
                        title={label}
                        className={cn(
                          'flex-1 h-7 min-w-0 px-1.5 sm:px-2 flex items-center justify-center text-xs sm:text-sm rounded-lg transition-all duration-150 cursor-pointer select-none font-medium text-center',
                          isActive
                            ? 'bg-theme-surface text-theme-foreground font-semibold shadow-xs border border-theme-border/80'
                            : 'text-theme-muted hover:text-theme-foreground hover:bg-theme-surface/50 border border-transparent'
                        )}
                      >
                        <span className="truncate whitespace-nowrap">{label}</span>
                      </button>
                    );
                  })}
                </div>
              </div>

                <div className="relative rounded-lg bg-theme-bg border border-theme-border/70 p-3 flex-1 min-h-[140px]">
                  <pre
                    onCopy={handlePreCopy}
                    className="text-xs font-mono text-theme-foreground/90 overflow-x-auto custom-scrollbar whitespace-pre leading-relaxed pr-8"
                  >
                    {displaySnippet}
                  </pre>
                  {defaultToken && (
                    <button
                      type="button"
                      onClick={() => setShowPlainToken((prev) => !prev)}
                      className="absolute top-2 right-2 p-1.5 rounded-md bg-theme-surface/80 hover:bg-theme-surface text-theme-muted hover:text-theme-foreground border border-theme-border/40 transition-all cursor-pointer shadow-2xs"
                      title={showPlainToken ? m.tokens_hide_plain() : m.common_view()}
                      aria-label={showPlainToken ? m.tokens_hide_plain() : m.common_view()}
                    >
                      {showPlainToken ? (
                        <EyeOff className="w-4 h-4" />
                      ) : (
                        <Eye className="w-4 h-4" />
                      )}
                    </button>
                  )}
                </div>

                <div className="space-y-1.5 pt-0.5">
                  <button
                    type="button"
                    disabled={isLoadingToken || isCreatingToken}
                    onClick={() => void handlePrimaryCopyAction()}
                    className={cn(
                      'w-full flex items-center justify-center gap-2 py-2 px-3.5 rounded-lg border text-sm font-medium transition-all cursor-pointer shadow-2xs disabled:opacity-60 disabled:cursor-not-allowed',
                      copyNeedsRetry
                        ? 'border-emerald-500/50 bg-emerald-500/15 hover:bg-emerald-500/20 text-emerald-600 dark:text-emerald-400'
                        : 'border-theme-primary/40 bg-theme-primary/10 hover:bg-theme-primary/20 text-theme-primary'
                    )}
                  >
                    {isCreatingToken ? (
                      <>
                        <RefreshCw className="w-4 h-4 animate-spin" />
                        <span>{m.mcp_creating_token_and_copying()}</span>
                      </>
                    ) : isLoadingToken ? (
                      <>
                        <RefreshCw className="w-4 h-4 animate-spin" />
                        <span>{m.common_loading()}</span>
                      </>
                    ) : aiPromptCopied ? (
                      <>
                        <Check className="w-4 h-4 text-emerald-600" />
                        <span className="text-emerald-600">
                          {createdJustNow
                            ? m.mcp_token_created_and_copied()
                            : m.common_copied()}
                        </span>
                      </>
                    ) : copyNeedsRetry ? (
                      <>
                        <Copy className="w-4 h-4" />
                        <span>{m.mcp_token_ready_click_copy()}</span>
                      </>
                    ) : defaultToken ? (
                      <>
                        <Copy className="w-4 h-4" />
                        <span>{m.mcp_copy_config_with_token()}</span>
                      </>
                    ) : (
                      <>
                        <KeyRound className="w-4 h-4" />
                        <span>{m.mcp_create_token_and_copy()}</span>
                      </>
                    )}
                  </button>
                  <p className="text-xs text-theme-muted text-center flex items-center justify-center gap-1.5 pt-0.5">
                    {tokenError ? (
                      <>
                        <AlertTriangle className="w-3.5 h-3.5 text-theme-accent shrink-0" />
                        <span className="text-theme-accent">{tokenError}</span>
                      </>
                    ) : isLoadingToken ? (
                      <span>{m.common_loading()}</span>
                    ) : defaultToken ? (
                      <>
                        <Check className="w-3.5 h-3.5 text-emerald-600 shrink-0" />
                        <span>{m.mcp_token_included_hint()}</span>
                      </>
                    ) : (
                      <span>{m.mcp_no_token_auto_create_hint()}</span>
                    )}
                  </p>
                </div>
            </div>
          </div>

          <div className="md:col-span-6 flex flex-col">
            <div className="p-4 rounded-xl border border-theme-border/60 bg-theme-surface/30 flex-1 flex flex-col space-y-2.5">
              <div className="flex items-center justify-between text-sm border-b border-theme-border/40 pb-2">
                <div className="flex items-center gap-1.5 font-semibold text-theme-foreground">
                  <BookOpen className="w-4 h-4 text-theme-primary shrink-0" />
                  <span>{m.mcp_scope_heading()}</span>
                </div>
                <span
                  className={cn(
                    'text-xs font-mono px-2 py-0.5 rounded font-medium border transition-colors',
                    connectedRepos.length > 0
                      ? 'text-emerald-600 bg-emerald-500/10 border-emerald-500/20'
                      : 'text-theme-muted bg-theme-surface border-theme-border/40'
                  )}
                >
                  {m.mcp_connected_count_badge({ connected: connectedRepos.length, total: savedRepos.length })}
                </span>
              </div>

              {savedRepos.length > 0 ? (
                <TooltipProvider delay={200}>
                  <div className="space-y-1.5 max-h-[320px] overflow-y-auto custom-scrollbar pr-1 flex-1">
                    {repoGroups.map((group) => {
                      if (group.items.length === 1) {
                        return renderScopeRow(group.items[0], false);
                      }
                      const isCollapsed = Boolean(collapsedGroups[group.key]);
                      const groupConnectedCount = group.items.filter((item) => isRepoConnected(item)).length;
                      return (
                        <div
                          key={group.key}
                          className="rounded-lg border border-theme-border/60 bg-theme-bg/50 overflow-hidden"
                        >
                          <button
                            type="button"
                            aria-expanded={!isCollapsed}
                            onClick={() => toggleGroupCollapsed(group.key)}
                            className="w-full px-2.5 py-1.5 bg-theme-surface/40 hover:bg-theme-surface/70 transition-colors flex items-center justify-between gap-2 cursor-pointer text-left focus-visible:outline-2 focus-visible:outline-theme-primary/60 focus-visible:-outline-offset-2"
                          >
                            <div className="flex items-center gap-1.5 min-w-0">
                              <ChevronDown
                                className={cn(
                                  'w-3.5 h-3.5 text-theme-muted transition-transform duration-150 shrink-0',
                                  isCollapsed && '-rotate-90'
                                )}
                                aria-hidden="true"
                              />
                              <span className="font-mono text-xs sm:text-sm font-semibold text-theme-foreground truncate">
                                {group.owner}/{group.repo}
                              </span>
                              <span className="text-micro font-sans px-1.5 py-0.5 rounded bg-theme-surface border border-theme-border/60 text-theme-muted font-medium shrink-0">
                                {m.dashboard_editions_count({ count: group.items.length })}
                              </span>
                            </div>
                            <span className="inline-flex items-center gap-1.5 text-micro font-mono text-theme-muted shrink-0">
                              <span
                                className={cn(
                                  'w-1.5 h-1.5 rounded-full',
                                  groupConnectedCount > 0 ? 'bg-emerald-500' : 'bg-theme-muted/50'
                                )}
                              />
                              <span>
                                {groupConnectedCount}/{group.items.length}
                              </span>
                            </span>
                          </button>
                          {!isCollapsed && (
                            <div className="divide-y divide-theme-border/35">
                              {group.items.map((item) => renderScopeRow(item, true))}
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                </TooltipProvider>
              ) : (
                <div className="text-center py-8 space-y-1">
                  <p className="text-sm font-medium text-theme-foreground">{m.empty_no_data()}</p>
                  <p className="text-xs text-theme-muted leading-relaxed">
                    {m.mcp_empty_bookshelf_hint()}
                  </p>
                </div>
              )}
            </div>
          </div>
        </div>

        {isTokensExpanded && (
          <div className="pt-3 border-t border-theme-border/40 space-y-3">
            <McpTokensManager
              isModal={true}
              refreshTrigger={tokensRefreshTrigger}
              onTokenCreated={(created) => {
                setActiveToken({
                  id: created.id ?? null,
                  token: created.plainToken,
                  name: created.name,
                  prefix: created.prefix,
                });
                setTokenError(null);
                setCopyNeedsRetry(false);
              }}
              onTokenRevoked={() => {
                setCreatedJustNow(false);
                setCopyNeedsRetry(false);
                void fetchDefaultToken();
              }}
            />
          </div>
        )}

        <div className="pt-2 flex items-center justify-between border-t border-theme-border/40 gap-3">
          <button
            type="button"
            onClick={() => {
              if (!isTokensExpanded && !isAuthenticated) {
                requireAuth(() => setIsTokensExpanded(true));
                return;
              }
              setIsTokensExpanded((prev) => !prev);
            }}
            className={cn(
              "flex items-center gap-1.5 px-3 py-1.5 text-xs font-serif rounded-md border transition-all cursor-pointer",
              isTokensExpanded
                ? "bg-theme-surface border-theme-primary/60 text-theme-primary font-medium shadow-2xs"
                : "border-theme-border hover:border-theme-primary/60 text-theme-foreground hover:text-theme-primary"
            )}
          >
            <KeyRound className="w-3.5 h-3.5" />
            <span>{isTokensExpanded ? m.mcp_collapse_tokens() : m.mcp_manage_tokens()}</span>
            <ChevronDown className={cn("w-3.5 h-3.5 transition-transform duration-200", isTokensExpanded && "rotate-180")} />
          </button>

          <button
            type="button"
            onClick={onClose}
            className="flex items-center gap-1.5 px-4 py-1.5 text-xs font-serif rounded-md bg-theme-foreground text-theme-bg font-bold hover:opacity-90 transition-all cursor-pointer shadow-2xs"
          >
            <span>{m.common_close()}</span>
          </button>
        </div>
      </AnimatedModal>
  );
}

export default McpConnectWizardDialog;
