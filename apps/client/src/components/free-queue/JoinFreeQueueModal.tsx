'use client';

import React, { useEffect, useState } from 'react';
import { useRouter } from 'next/navigation';
import {
  AlertCircle,
  BookOpen,
  Compass,
  FolderTree,
  Globe,
  GraduationCap,
  ListChecks,
  Loader2,
  Microscope,
  Sparkles,
  X,
} from 'lucide-react';
import { AnimatedModal } from '@/components/ui/AnimatedModal';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { toastManager } from '@/components/ui/toast';
import { api } from '@/lib/api/client';
import { CUSTOM_EVENTS, SUPPORTED_LANGUAGES } from '@/lib/constants';
import { inspectGithubUrl } from '@/lib/url-inspector';
import { useModalStore } from '@/lib/stores/modal-store';
import { useLocale } from '@/lib/i18n/LocaleContext';
import {
  FREE_QUEUE_CUSTOM_PROMPT_MAX_CHARS,
  type FreeQueueDirectionKey,
  type SubmitFreeQueueResponseDTO,
} from '@/lib/schemas/free-queue';
import * as m from '@/paraglide/messages';

const DIRECTION_ITEMS: Array<{
  key: FreeQueueDirectionKey;
  icon: React.ComponentType<{ className?: string }>;
}> = [
  { key: 'overview', icon: Compass },
  { key: 'standard', icon: GraduationCap },
  { key: 'deep', icon: Microscope },
  { key: 'cheatsheet', icon: ListChecks },
  { key: 'custom', icon: Sparkles },
];

function directionLabel(key: FreeQueueDirectionKey): string {
  switch (key) {
    case 'overview':
      return m.free_queue_dir_overview();
    case 'deep':
      return m.free_queue_dir_deep();
    case 'cheatsheet':
      return m.free_queue_dir_cheatsheet();
    case 'custom':
      return m.free_queue_dir_custom();
    case 'standard':
    default:
      return m.free_queue_dir_standard();
  }
}

function directionTip(key: FreeQueueDirectionKey): string {
  switch (key) {
    case 'overview':
      return m.free_queue_dir_overview_tip();
    case 'deep':
      return m.free_queue_dir_deep_tip();
    case 'cheatsheet':
      return m.free_queue_dir_cheatsheet_tip();
    case 'custom':
      return m.free_queue_dir_custom_tip();
    case 'standard':
    default:
      return m.free_queue_dir_standard_tip();
  }
}

export default function JoinFreeQueueModal() {
  const { locale } = useLocale();
  const router = useRouter();
  const isOpen = useModalStore((s) => s.freeQueueJoinOpen);
  const options = useModalStore((s) => s.freeQueueJoinOptions);
  const closeModal = useModalStore((s) => s.closeFreeQueueJoinModal);

  const [mounted, setMounted] = useState(false);
  const [repoUrl, setRepoUrl] = useState('');
  const [targetLanguage, setTargetLanguage] = useState<string>(locale || 'zh-CN');
  const [directionKey, setDirectionKey] = useState<FreeQueueDirectionKey>('standard');
  const [customPrompt, setCustomPrompt] = useState('');
  const [prefixFilter, setPrefixFilter] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);

  useEffect(() => {
    setMounted(true);
  }, []);

  useEffect(() => {
    if (!isOpen) return;
    setRepoUrl(options?.initialRepoUrl || '');
    setTargetLanguage(options?.initialLanguage || locale || 'zh-CN');
    setDirectionKey(options?.initialDirection || (options?.initialCustomPrompt ? 'custom' : 'standard'));
    setCustomPrompt(options?.initialCustomPrompt || '');
    setPrefixFilter('');
    setErrorMsg(null);
  }, [isOpen, options, locale]);

  if (!mounted) return null;

  const trimmedUrl = repoUrl.trim();
  const urlCheck = trimmedUrl ? inspectGithubUrl(trimmedUrl) : null;
  const isGithubValid = Boolean(
    urlCheck && urlCheck.isValid && urlCheck.resourceType !== 'web-doc' && urlCheck.owner && urlCheck.repo
  );
  const canSubmit =
    !submitting &&
    isGithubValid &&
    (directionKey !== 'custom' || customPrompt.trim().length > 0);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!trimmedUrl || !isGithubValid) {
      setErrorMsg(m.free_queue_err_invalid_github_url());
      return;
    }
    if (directionKey === 'custom' && !customPrompt.trim()) {
      setErrorMsg(m.free_queue_err_custom_prompt_required());
      return;
    }

    setSubmitting(true);
    setErrorMsg(null);
    try {
      const res = await api.post<SubmitFreeQueueResponseDTO>(
        '/api/free-queue',
        {
          repoUrl: trimmedUrl,
          targetLanguage,
          directionKey,
          customPrompt: directionKey === 'custom' ? customPrompt.trim() : '',
          prefixFilter: prefixFilter.trim(),
        },
        { onUnauthorized: 'throw' }
      );

      if (res.action === 'coalesced') {
        toastManager.add({
          type: 'info',
          title: m.free_queue_coalesced_title(),
          description: res.voteAdded
            ? m.free_queue_coalesced_desc()
            : m.free_queue_coalesced_already_desc(),
        });
      } else {
        toastManager.add({
          type: 'success',
          title: m.free_queue_submit_success(),
          description: m.free_queue_submit_success_desc(),
        });
      }

      if (typeof window !== 'undefined') {
        window.dispatchEvent(
          new CustomEvent(CUSTOM_EVENTS.FREE_QUEUE_UPDATED, {
            detail: { itemId: res.item.id },
          })
        );
      }

      options?.onSubmitted?.(res.item.id);
      closeModal();
      router.push(`/?tab=free-queue&queueId=${encodeURIComponent(res.item.id)}`);
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : m.free_queue_err_submit_failed();
      setErrorMsg(msg);
      toastManager.add({
        type: 'error',
        title: m.toast_action_failed(),
        description: msg,
      });
    } finally {
      setSubmitting(false);
    }
  };

  const selectedLangObj = SUPPORTED_LANGUAGES.find((l) => l.code === targetLanguage);
  const selectedLangLabel = selectedLangObj?.nativeName || selectedLangObj?.name || targetLanguage;

  return (
    <AnimatedModal
      isOpen={isOpen}
      onClose={closeModal}
      size="md"
      showHeader={false}
      bodyClassName="flex flex-col"
    >
      <div className="flex items-center justify-between px-6 py-4 border-b border-theme-border/50 bg-theme-bg/60 shrink-0 select-none gap-4">
        <div className="flex items-center gap-2.5 min-w-0">
          <span className="flex items-center justify-center w-8 h-8 rounded-xl bg-theme-primary/10 text-theme-primary shrink-0">
            <BookOpen className="w-4 h-4" />
          </span>
          <div className="min-w-0">
            <h2 className="text-sm font-semibold text-theme-foreground font-sans leading-tight">
              {m.free_queue_modal_title()}
            </h2>
            <p className="text-xs text-theme-muted font-sans mt-0.5 leading-snug">
              {m.free_queue_modal_subtitle()}
            </p>
          </div>
        </div>
        <button
          type="button"
          onClick={closeModal}
          aria-label={m.common_close()}
          className="w-7 h-7 rounded-lg flex items-center justify-center text-theme-muted hover:text-theme-foreground hover:bg-theme-surface transition-colors cursor-pointer shrink-0"
        >
          <X className="w-3.5 h-3.5" />
        </button>
      </div>

      <form onSubmit={handleSubmit} className="flex flex-col">
        <div className="p-5 space-y-4">
          <div className="space-y-1.5">
            <label className="text-xs font-medium text-theme-foreground font-sans block">
              {m.free_queue_repo_label()}
            </label>
            <input
              type="text"
              value={repoUrl}
              onChange={(e) => {
                setRepoUrl(e.target.value);
                if (errorMsg) setErrorMsg(null);
              }}
              placeholder={m.free_queue_repo_placeholder()}
              disabled={submitting}
              className="w-full px-3.5 py-2.5 bg-theme-surface border border-theme-border rounded-xl text-xs font-mono text-theme-foreground focus:outline-none focus:border-theme-primary transition-colors placeholder:text-theme-muted/60"
            />
            {trimmedUrl && !isGithubValid && (
              <p className="text-caption text-amber-600 dark:text-amber-400">
                {m.free_queue_err_invalid_github_url()}
              </p>
            )}
          </div>

          <div className="flex items-center justify-between px-3.5 py-2 bg-theme-surface/80 border border-theme-border/70 rounded-xl">
            <div className="flex items-center gap-2">
              <Globe className="w-3.5 h-3.5 text-theme-primary shrink-0" />
              <span className="text-xs font-medium text-theme-foreground font-sans">
                {m.language_preference()}
              </span>
            </div>
            <Select
              value={targetLanguage}
              onValueChange={(val) => {
                if (val) setTargetLanguage(val);
              }}
              disabled={submitting}
            >
              <SelectTrigger className="w-auto h-7 px-2.5 text-xs font-medium text-theme-primary bg-theme-bg border border-theme-border/60 rounded-lg cursor-pointer">
                <SelectValue>{selectedLangLabel}</SelectValue>
              </SelectTrigger>
              <SelectContent className="bg-theme-surface border border-theme-border max-h-60 z-[130]">
                {SUPPORTED_LANGUAGES.filter((l) => l.code !== 'none').map((lang) => (
                  <SelectItem key={lang.code} value={lang.code} className="text-xs cursor-pointer">
                    {lang.nativeName || lang.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          <div className="space-y-2">
            <label className="text-xs font-medium text-theme-foreground font-sans block">
              {m.free_queue_direction_label()}
            </label>
            <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
              {DIRECTION_ITEMS.map(({ key, icon: Icon }) => {
                const active = directionKey === key;
                return (
                  <button
                    key={key}
                    type="button"
                    disabled={submitting}
                    onClick={() => {
                      setDirectionKey(key);
                      if (errorMsg) setErrorMsg(null);
                    }}
                    className={`p-2.5 rounded-xl border text-left transition-all cursor-pointer select-none ${
                      active
                        ? 'bg-theme-primary/10 border-theme-primary/60 text-theme-foreground shadow-2xs'
                        : 'bg-theme-surface/70 border-theme-border/70 text-theme-muted hover:text-theme-foreground hover:border-theme-border'
                    }`}
                  >
                    <div className="flex items-center gap-1.5 text-xs font-semibold">
                      <Icon className={`w-3.5 h-3.5 shrink-0 ${active ? 'text-theme-primary' : 'text-theme-muted'}`} />
                      <span className="truncate">{directionLabel(key)}</span>
                    </div>
                    <p className="text-micro text-theme-muted mt-1 leading-snug line-clamp-2">
                      {directionTip(key)}
                    </p>
                  </button>
                );
              })}
            </div>

            {directionKey === 'custom' && (
              <div className="pt-1 space-y-1">
                <textarea
                  value={customPrompt}
                  onChange={(e) => {
                    setCustomPrompt(e.target.value.slice(0, FREE_QUEUE_CUSTOM_PROMPT_MAX_CHARS));
                    if (errorMsg) setErrorMsg(null);
                  }}
                  rows={3}
                  disabled={submitting}
                  placeholder={m.free_queue_custom_placeholder()}
                  className="w-full px-3 py-2 bg-theme-surface border border-theme-border rounded-xl text-xs font-sans text-theme-foreground focus:outline-none focus:border-theme-primary resize-none placeholder:text-theme-muted/60"
                />
                <div className="text-right text-micro font-mono text-theme-muted">
                  {customPrompt.length} / {FREE_QUEUE_CUSTOM_PROMPT_MAX_CHARS}
                </div>
              </div>
            )}
          </div>

          <div className="space-y-1">
            <label className="text-xs font-medium text-theme-muted font-sans flex items-center gap-1.5">
              <FolderTree className="w-3.5 h-3.5 shrink-0" />
              <span>{m.free_queue_prefix_label()}</span>
            </label>
            <input
              type="text"
              value={prefixFilter}
              onChange={(e) => setPrefixFilter(e.target.value)}
              disabled={submitting}
              placeholder={m.free_queue_prefix_placeholder()}
              className="w-full px-3 py-2 bg-theme-surface border border-theme-border rounded-xl text-xs font-mono text-theme-foreground focus:outline-none focus:border-theme-primary placeholder:text-theme-muted/50"
            />
          </div>

          {errorMsg && (
            <div className="flex items-start gap-2 rounded-xl border border-rose-500/30 bg-rose-500/10 px-3 py-2 text-xs text-rose-600 dark:text-rose-400">
              <AlertCircle className="w-4 h-4 shrink-0 mt-0.5" />
              <span>{errorMsg}</span>
            </div>
          )}
        </div>

        <div className="px-5 py-3.5 border-t border-theme-border/60 bg-theme-surface/30 flex items-center justify-between gap-3">
          <button
            type="button"
            onClick={closeModal}
            disabled={submitting}
            className="text-xs text-theme-muted hover:text-theme-foreground transition-colors px-2.5 py-1.5 rounded-lg cursor-pointer"
          >
            {m.common_cancel()}
          </button>

          <button
            type="submit"
            disabled={!canSubmit}
            className="px-4 py-2 rounded-xl bg-theme-primary text-theme-primary-fg font-semibold text-xs flex items-center gap-1.5 transition-all hover:opacity-90 shadow-sm cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed"
          >
            {submitting ? (
              <>
                <Loader2 className="w-3.5 h-3.5 animate-spin" />
                <span>{m.free_queue_submitting()}</span>
              </>
            ) : (
              <>
                <Sparkles className="w-3.5 h-3.5" />
                <span>{m.free_queue_submit_btn()}</span>
              </>
            )}
          </button>
        </div>
      </form>
    </AnimatedModal>
  );
}
