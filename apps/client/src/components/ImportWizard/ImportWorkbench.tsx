'use client';

import React, { useCallback, useEffect, useRef, useState } from 'react';
import { useRouter } from 'next/navigation';
import { ArrowLeft, FolderTree, Loader2, Sparkles } from 'lucide-react';
import { Skeleton } from '@/components/ui/skeleton';
import { ENGINE_CONFIG } from '@/lib/config';
import { resolveGenerativeLanguage } from '@/lib/constants';
import { getLocale } from '@/paraglide/runtime.js';
import { useImportWizardStore, wizardFlow, wizardSetters } from '@/lib/stores/import-wizard-store';
import { useModalStore } from '@/lib/stores/modal-store';
import { useImportWizard } from './ImportWizardContext';
import { useImportJourneyTracker } from '@/hooks/useImportJourneyTracker';
import { mergeTreeCoursesToSingleOutline } from '@/engine/tree-batch-utils';
import { trackEvent } from '@/lib/telemetry/beacon';
import { ignoreBestEffort } from '@/lib/best-effort';
import { buildImportedTutorialHref } from '@/lib/import-wizard/navigation';
import {
  resolveUpstreamErrorPresentation,
  type UpstreamErrorPresentation,
} from '@/lib/llm-gateway/upstream-error-ui';
import { UpstreamErrorNotice } from '@/components/common/UpstreamErrorNotice';
import { WorkbenchOutlineEditor } from './workbench/WorkbenchOutlineEditor';
import { WorkbenchDirectoryPicker } from './workbench/WorkbenchDirectoryPicker';
import { WorkbenchReorganizeBar } from './workbench/WorkbenchReorganizeBar';
import { ReorganizeCustomComposer } from './workbench/ReorganizeCustomComposer';
import { WorkbenchMetadataBar } from './workbench/editor/WorkbenchMetadataBar';
import { type LearnerArchetype, type ReorganizeOptions } from './workbench/workbench-reorganize-config';
import { WorkbenchStep3Executing } from './workbench/WorkbenchStep3Executing';
import { WorkbenchTranscriptionSettings } from './workbench/WorkbenchTranscriptionSettings';
import { OutlineErrorCard } from './common/OutlineErrorCard';

type OutlinePresetId = 'standard' | 'deep' | 'cheatsheet' | 'faithful';
const OUTLINE_PRESET_IDS = new Set<string>(['standard', 'deep', 'cheatsheet', 'faithful']);

function toOutlinePreset(preset?: string): OutlinePresetId | undefined {
  return preset && OUTLINE_PRESET_IDS.has(preset) ? (preset as OutlinePresetId) : undefined;
}
import { useWorkbenchDraft } from './hooks/useWorkbenchDraft';
import * as m from '@/paraglide/messages';

const INACTIVITY_TIMEOUT_MS = 45_000;

const PREP_POLL_MAX = 45;

export function ImportWorkbench() {
  const isOpen = useImportWizardStore((s) => s.isOpen);
  const step = useImportWizardStore((s) => s.step);
  const subStep = useImportWizardStore((s) => s.subStep);
  const url = useImportWizardStore((s) => s.url);
  const loading = useImportWizardStore((s) => s.loading);
  const prefixLoading = useImportWizardStore((s) => s.prefixLoading);
  const scoutData = useImportWizardStore((s) => s.scoutData);
  const ingestSuccessInfo = useImportWizardStore((s) => s.ingestSuccessInfo);
  const ingestFailed = useImportWizardStore((s) => s.ingestFailed);
  const ingestError = useImportWizardStore((s) => s.ingestError);
  const scoutError = useImportWizardStore((s) => s.scoutError);
  const draftOutline = useImportWizardStore((s) => s.draftOutline);
  const draftLoading = useImportWizardStore((s) => s.draftLoading);
  const isGiantScope = useImportWizardStore((s) => s.isGiantScope);
  const selectedPrefix = useImportWizardStore((s) => s.selectedPrefix);
  const targetLanguage = useImportWizardStore((s) => s.targetLanguage);
  const generativeLanguage = resolveGenerativeLanguage(targetLanguage as string, getLocale());
  const customOutline = useImportWizardStore((s) => s.customOutline);
  const importMode = useImportWizardStore((s) => s.importMode);
  const excludedPaths = useImportWizardStore((s) => s.excludedPaths);
  const customPrompt = useImportWizardStore((s) => s.customPrompt);
  const teachingDepth = useImportWizardStore((s) => s.teachingDepth);
  const transcriptionPreset = useImportWizardStore((s) => s.transcriptionPreset);

  const { setStep, setSubStep } = wizardSetters;

  const {
    handleIngest,
    validateOutline,
    resetWizard,
    retryWebDocImport,
    handleCloseRequest,
  } = useImportWizard();

  const {
    hasRecoverableDraft,
    recoverableDraftTimeText,
    handleRecoverDraft,
    handleDiscardDraft,
  } = useWorkbenchDraft();

  const router = useRouter();

  useImportJourneyTracker({
    isOpen,
    step,
    subStep,
    url,
    loading,
    prefixLoading,
    scoutData,
    ingestSuccessInfo,
    ingestFailed,
    scoutError,
  });

  const isExecuting = step === 3;

  const [isGeneratingOutline, setIsGeneratingOutline] = useState(false);
  const [hasCompletedGen, setHasCompletedGen] = useState(false);
  const [rateLimitRetrying, setRateLimitRetrying] = useState(false);
  const [prepHint, setPrepHint] = useState<string | null>(null);
  const [outlineGenError, setOutlineGenError] = useState<string | null>(null);
  const [outlineErrorInfo, setOutlineErrorInfo] = useState<UpstreamErrorPresentation | null>(null);
  const [isOffline, setIsOffline] = useState(false);

  const triggeredKeyRef = useRef<string>('');
  const activeReqIdRef = useRef<number>(0);
  const currentKeyRef = useRef<string>('');
  const retryTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const abortControllerRef = useRef<AbortController | null>(null);
  const isGeneratingRef = useRef(false);
  isGeneratingRef.current = isGeneratingOutline;

  const currentTargetKey = `${scoutData?.owner || ''}/${scoutData?.repo || ''}@${(scoutData?.currentSha as string) || (scoutData?.branch as string) || 'HEAD'}@${selectedPrefix || '/'}`;
  useEffect(() => {
    if (step === 2 && currentKeyRef.current !== currentTargetKey) {
      currentKeyRef.current = currentTargetKey;
      triggeredKeyRef.current = '';
      setIsGeneratingOutline(false);
      setHasCompletedGen(false);
      setRateLimitRetrying(false);
      setOutlineGenError(null);
      setOutlineErrorInfo(null);
      wizardSetters.setOutlineGenError(null);
    }
  }, [step, currentTargetKey]);

  const parseOutlineError = useCallback((rawError: unknown, offline?: boolean): UpstreamErrorPresentation => {
    return resolveUpstreamErrorPresentation(rawError, {
      offline,
      fallbackTitle: m.import_outline_error_title(),
      fallbackDesc: m.import_outline_error_desc(),
    });
  }, []);

  useEffect(() => {
    if (typeof window === 'undefined') return;
    setIsOffline(!navigator.onLine);

    const handleOnline = () => {
      setIsOffline(false);
    };

    const handleOffline = () => {
      setIsOffline(true);
      if (isGeneratingRef.current) {
        if (abortControllerRef.current) {
          abortControllerRef.current.abort();
        }
        const offlineInfo = parseOutlineError(null, true);
        setOutlineGenError(offlineInfo.description);
        setOutlineErrorInfo(offlineInfo);
        wizardSetters.setOutlineGenError(offlineInfo.description);
        setIsGeneratingOutline(false);
        wizardSetters.setDraftLoading(false);
        setHasCompletedGen(true);
      }
    };

    window.addEventListener('online', handleOnline);
    window.addEventListener('offline', handleOffline);
    return () => {
      window.removeEventListener('online', handleOnline);
      window.removeEventListener('offline', handleOffline);
    };
  }, [parseOutlineError]);

  useEffect(() => {
    return () => {
      if (retryTimeoutRef.current) {
        clearTimeout(retryTimeoutRef.current);
      }
      if (abortControllerRef.current) {
        abortControllerRef.current.abort();
      }
      triggeredKeyRef.current = '';
    };
  }, []);

  const handleRestart = useCallback(() => {
    activeReqIdRef.current++;
    if (abortControllerRef.current) {
      abortControllerRef.current.abort();
    }
    if (retryTimeoutRef.current) {
      clearTimeout(retryTimeoutRef.current);
      retryTimeoutRef.current = null;
    }
    setOutlineGenError(null);
    setPrepHint(null);
    setOutlineErrorInfo(null);
    wizardSetters.setOutlineGenError(null);
    setIsGeneratingOutline(false);
    wizardSetters.setDraftLoading(false);
    setHasCompletedGen(false);
    triggeredKeyRef.current = '';
    currentKeyRef.current = '';
    wizardFlow.goBackToScope();
  }, []);

  const fetchRepoMetadata = useCallback(
    async (
      chapters: Array<{ name?: string; summary?: string; files?: Array<{ path?: string } | string> }>,
      stats: { files?: number; allFiles?: number } | undefined,
      reqId: number,
      scope?: {
        targetLanguage?: string;
        customPrompt?: string;
        prefix?: string;
        intentMode?: string;
      }
    ) => {
      if (!scoutData?.owner || !scoutData?.repo) return;
      try {
        const res = await fetch('/api/scout/repo-metadata', {
          method: 'POST',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({
            owner: scoutData.owner,
            repo: scoutData.repo,
            chapters: chapters.map((ch) => ({
              name: ch.name,
              summary: ch.summary,
              files: (ch.files ?? []).slice(0, 8).map((f) => (typeof f === 'string' ? f : { path: f.path })),
            })),
            stats,
            ...(scope?.targetLanguage ? { targetLanguage: scope.targetLanguage } : {}),
            ...(scope?.customPrompt ? { customPrompt: scope.customPrompt } : {}),
            ...(scope?.prefix ? { prefix: scope.prefix } : {}),
            ...(scope?.intentMode ? { intentMode: scope.intentMode } : {}),
          }),
        });
        if (!res.ok) return;
        const json = await res.json();
        if (activeReqIdRef.current !== reqId) return;
        const metadata = (
          (json.data ?? json) as {
            metadata?: { category?: string; tags?: string[]; focusSummary?: string } | null;
          }
        )?.metadata;
        if (metadata?.category || metadata?.focusSummary) {
          const prev = (useImportWizardStore.getState().draftOutline ?? {}) as Record<string, unknown>;
          wizardSetters.setDraftOutline({
            ...prev,
            ...(metadata.category ? { category: metadata.category, tags: metadata.tags ?? [] } : {}),
            ...(metadata.focusSummary ? { focusSummary: metadata.focusSummary } : {}),
          });
        }
      } catch {
        ignoreBestEffort();
      }
    },
    [scoutData?.owner, scoutData?.repo]
  );

  const generateTreeOutline = useCallback(async (options?: {
    customPrompt?: string;
    pacing?: 'compact' | 'normal' | 'detailed';
    learnerArchetype?: LearnerArchetype;
    transcriptionPreset?: OutlinePresetId;
    retryCount?: number;
    prepPoll?: number;
    retry?: boolean;
  }) => {
    if (!scoutData?.owner || !scoutData?.repo) {
      const errMsg = m.import_outline_error_desc();
      setOutlineGenError(errMsg);
      setOutlineErrorInfo(parseOutlineError(errMsg));
      wizardSetters.setOutlineGenError(errMsg);
      setHasCompletedGen(true);
      return;
    }
    const sha = (scoutData.currentSha as string) || (scoutData.branch as string) || 'HEAD';

    const reqId = ++activeReqIdRef.current;

    if (abortControllerRef.current) {
      abortControllerRef.current.abort();
    }
    const controller = new AbortController();
    abortControllerRef.current = controller;

    let isDeadConnection = false;
    let inactivityTimer: NodeJS.Timeout | null = null;
    const resetInactivityTimer = () => {
      if (inactivityTimer) clearTimeout(inactivityTimer);
      inactivityTimer = setTimeout(() => {
        isDeadConnection = true;
        controller.abort();
      }, INACTIVITY_TIMEOUT_MS);
    };
    resetInactivityTimer();

    const currentRetry = options?.retryCount ?? 0;
    setIsGeneratingOutline(true);
    setHasCompletedGen(false);
    wizardSetters.setDraftLoading(true);
    setOutlineGenError(null);
    setOutlineErrorInfo(null);
    wizardSetters.setOutlineGenError(null);

    const promptToSend = options?.customPrompt !== undefined ? options.customPrompt : customPrompt;
    if (options?.customPrompt !== undefined) {
      wizardSetters.setCustomPrompt(options.customPrompt);
    }

    type OutlineChapterInput = {
      title?: string;
      name?: string;
      partTitle?: string;
      files?: Array<string | { path?: string }>;
    };
    const currentOutlineSnapshot = useImportWizardStore.getState().customOutline as OutlineChapterInput[];
    const previousOutlinePayload =
      promptToSend?.trim() && Array.isArray(currentOutlineSnapshot) && currentOutlineSnapshot.length > 0
        ? currentOutlineSnapshot
            .slice(0, 20)
            .map((ch: OutlineChapterInput, idx: number) => {
              const title = String(ch?.title || ch?.name || '').trim().slice(0, 200);
              if (!title) return null;
              const partTitle = ch?.partTitle ? String(ch.partTitle).trim().slice(0, 120) : undefined;
              const files = Array.isArray(ch?.files)
                ? ch.files
                    .map((f: string | { path?: string }) =>
                      (typeof f === 'string' ? f : String(f?.path || '')).trim().slice(0, 300),
                    )
                    .filter(Boolean)
                    .slice(0, 5)
                : [];
              return {
                index: idx + 1,
                ...(partTitle ? { partTitle } : {}),
                title,
                ...(files.length > 0 ? { files } : {}),
              };
            })
            .filter((item): item is NonNullable<typeof item> => item !== null)
        : undefined;

    const latestStoreState = useImportWizardStore.getState();
    const effectiveTeachingDepth = latestStoreState.teachingDepth || teachingDepth;
    const effectiveTranscriptionPreset =
      options?.transcriptionPreset ?? toOutlinePreset(latestStoreState.transcriptionPreset || transcriptionPreset);

    let willRetry = false;
    let isAborted = false;
    try {
      const res = await fetch('/api/scout/tree-outline', {
        method: 'POST',
        headers: {
          'Accept': 'text/event-stream',
          'Content-Type': 'application/json',
        },
        signal: controller.signal,
        body: JSON.stringify({
          owner: scoutData.owner,
          repo: scoutData.repo,
          sha,
          targetLanguage: generativeLanguage,
          prefix: (selectedPrefix as string) || undefined,
          excludedPaths: excludedPaths.length > 0 ? excludedPaths : undefined,
          customPrompt: promptToSend || undefined,
          previousOutline:
            previousOutlinePayload && previousOutlinePayload.length > 0
              ? previousOutlinePayload
              : undefined,
          pacing: options?.pacing || undefined,
          teachingDepth: effectiveTeachingDepth || undefined,
          learnerArchetype: options?.learnerArchetype || undefined,
          transcriptionPreset: effectiveTranscriptionPreset || undefined,
          retry: options?.retry || undefined,
        }),
      });

      if (activeReqIdRef.current !== reqId) return;

      if (!res.ok) {
        let rawText = '';
        try {
          rawText = await res.text();
        } catch {
        }
        let errJson: { error?: string; code?: string; detail?: string } | null = null;
        try {
          const parsed = JSON.parse(rawText);
          if (parsed && typeof parsed === 'object') errJson = parsed;
        } catch {
        }
        const message = errJson?.detail || errJson?.error || rawText.slice(0, 240) || `HTTP ${res.status}`;
        const err = new Error(message) as Error & {
          status?: number;
          code?: string;
          isRateLimit?: boolean;
          upstreamMessage?: string;
        };
        err.status = res.status;
        if (errJson?.code) err.code = errJson.code;
        if (errJson?.detail) err.upstreamMessage = errJson.detail;
        const isQuotaCap = err.code === 'UPSTREAM_QUOTA_EXCEEDED';
        if (
          !isQuotaCap &&
          (res.status === 429 ||
            err.code === 'RATE_LIMITED' ||
            /rate limit|ratelimit|throttling|toomanyrequests|速率限制|请求频率|并发超限|429/i.test(message))
        ) {
          err.isRateLimit = true;
        }
        throw err;
      }

      const contentType = res.headers.get('content-type') || '';
      let data: any = null;

      if (contentType.includes('text/event-stream') && res.body) {
        const reader = res.body.getReader();
        const decoder = new TextDecoder();
        let buffer = '';
        let currentEvent = '';
        let currentData = '';

        const dispatchEvent = () => {
          if (!currentEvent && !currentData) return;
          if (currentEvent === 'step') {
            try {
              const stepObj = JSON.parse(currentData);
              if (stepObj.title && stepObj.detail) {
                setPrepHint(`${stepObj.title}: ${stepObj.detail}`);
              } else if (stepObj.detail) {
                setPrepHint(stepObj.detail);
              }
            } catch {
            }
          } else if (currentEvent === 'complete') {
            try {
              const parsed = JSON.parse(currentData);
              data = parsed.data ?? parsed;
            } catch (e) {
              throw new Error(`Failed to parse complete data: ${String(e)}`);
            }
          } else if (currentEvent === 'error') {
            try {
              const errObj = JSON.parse(currentData);
              const streamErr = new Error(errObj.message || 'Stream error') as Error & {
                isRateLimit?: boolean;
                status?: number;
                code?: string;
                provider?: string;
                model?: string;
                upstreamStatus?: number;
                upstreamCode?: string;
                upstreamMessage?: string;
              };
              if (errObj.code === 'RATE_LIMITED' || (errObj.status === 429 && errObj.code !== 'UPSTREAM_QUOTA_EXCEEDED')) {
                streamErr.isRateLimit = true;
                streamErr.status = 429;
              }
              if (errObj.code) streamErr.code = errObj.code;
              if (typeof errObj.status === 'number') streamErr.status = errObj.status;
              if (errObj.provider) streamErr.provider = errObj.provider;
              if (errObj.model) streamErr.model = errObj.model;
              if (typeof errObj.upstreamStatus === 'number') streamErr.upstreamStatus = errObj.upstreamStatus;
              if (errObj.upstreamCode) streamErr.upstreamCode = errObj.upstreamCode;
              if (errObj.upstreamMessage) streamErr.upstreamMessage = errObj.upstreamMessage;
              throw streamErr;
            } catch (e) {
              if (e instanceof Error && e.message !== 'Stream error') throw e;
              throw new Error(currentData || 'Stream error');
            }
          }
          currentEvent = '';
          currentData = '';
        };

        const processLine = (line: string) => {
          const trimmed = line.trim();
          if (!trimmed) {
            dispatchEvent();
            return;
          }

          if (line.startsWith(':')) {
            resetInactivityTimer();
            return;
          }

          if (line.startsWith('event:')) {
            let val = line.slice(6);
            if (val.startsWith(' ')) val = val.slice(1);
            currentEvent = val.trim();
          } else if (line.startsWith('data:')) {
            let val = line.slice(5);
            if (val.startsWith(' ')) val = val.slice(1);
            currentData = currentData ? currentData + '\n' + val : val;
          }
        };

        try {
          while (true) {
            const { done, value } = await reader.read();
            if (done) {
              buffer += decoder.decode();
              if (buffer.trim()) {
                processLine(buffer);
              }
              break;
            }
            resetInactivityTimer();

            buffer += decoder.decode(value, { stream: true });
            const lines = buffer.split(/\r?\n/);
            buffer = lines.pop() ?? '';

            for (const line of lines) {
              processLine(line);
            }
          }
          dispatchEvent();

          if (!data) {
            throw new Error(m.import_outline_stream_interrupted());
          }
        } finally {
          try {
            await reader.cancel();
          } catch {
          }
          reader.releaseLock();
        }
      } else {
        const json = await res.json();
        if (activeReqIdRef.current !== reqId) return;
        data = json.data ?? json;
      }

      if (activeReqIdRef.current !== reqId) return;

      if (data.preparing) {
        const pollCount = options?.prepPoll ?? 0;
        if (pollCount >= PREP_POLL_MAX) {
          throw new Error(m.import_prep_timeout());
        }
        willRetry = true;
        setPrepHint(data.detail || m.import_prep_hint_default());
        if (retryTimeoutRef.current) clearTimeout(retryTimeoutRef.current);
        retryTimeoutRef.current = setTimeout(() => {
          void generateTreeOutline({ ...options, prepPoll: pollCount + 1 });
        }, Math.min(Math.max(data.retryAfterMs ?? 8000, 3000), 30000));
        return;
      }
      setPrepHint(null);

      setRateLimitRetrying(false);

      if (data.resolvedSha && (!scoutData.currentSha || scoutData.currentSha !== data.resolvedSha)) {
        useImportWizardStore.setState((s) => ({
          scoutData: s.scoutData ? { ...s.scoutData, currentSha: data.resolvedSha } : s.scoutData,
        }));
      }

      if (data.courseTree || data.macroTopology || data.bookBrief) {
        useImportWizardStore.setState((s) => ({
          scoutData: s.scoutData ? {
            ...s.scoutData,
            courseTree: data.courseTree ?? (s.scoutData as any)?.courseTree,
            macroTopology: data.macroTopology ?? (s.scoutData as any)?.macroTopology,
            // A fresh outline owns the brief: absent means the new angle produced none, so a previous angle's
            // brief must not survive into the next ingest.
            bookBrief: data.bookBrief,
          } : s.scoutData,
        }));
      }

      let chaptersToSet = data.chapters ?? [];
      if (data.depth === 2 && data.courseTree) {
        const tree = data.courseTree;
        const allCourses = [
          ...(tree.overviewCourse ? [tree.overviewCourse] : []),
          ...(tree.subCourses || []),
        ];
        chaptersToSet = mergeTreeCoursesToSingleOutline(allCourses);
      }

      if (!chaptersToSet || chaptersToSet.length === 0) {
        const errMsg = m.import_outline_error_desc();
        setOutlineGenError(errMsg);
        wizardSetters.setOutlineGenError(errMsg);
      } else {
        wizardSetters.setCustomOutline(chaptersToSet);
        if (Array.isArray(data.excludedFiles)) {
          wizardSetters.setOutlineExcluded(data.excludedFiles);
        }
        const detectedIntentMode =
          typeof data.stats?.diagnostics?.intentMode === 'string'
            ? data.stats.diagnostics.intentMode
            : undefined;
        const rawPrevDraft = useImportWizardStore.getState().draftOutline;
        if (detectedIntentMode || (rawPrevDraft && typeof rawPrevDraft === 'object')) {
          const prevDraft = (rawPrevDraft && typeof rawPrevDraft === 'object' ? rawPrevDraft : {}) as Record<string, unknown>;
          wizardSetters.setDraftOutline({
            ...prevDraft,
            ...(detectedIntentMode ? { intentMode: detectedIntentMode } : { intentMode: undefined }),
            focusSummary: undefined,
          });
        }
        void fetchRepoMetadata(chaptersToSet, data.stats, reqId, {
          targetLanguage: generativeLanguage,
          customPrompt: promptToSend || undefined,
          prefix: (selectedPrefix as string) || undefined,
          intentMode: detectedIntentMode,
        });
      }
      wizardSetters.setIsOutlineDirty(false);

      trackEvent({
        eventType: 'OUTLINE_TREE_GENERATED',
        duration: data.stats?.durationMs,
        metadata: {
          depth: data.depth,
          chapters: data.chapters?.length ?? 0,
          files: data.stats?.files,
        },
      });
    } catch (err: any) {
      if (err?.name === 'AbortError') {
        if (!isDeadConnection) {
          isAborted = true;
          return;
        }
        console.warn('Tree outline request timed out after inactivity');
      }

      if (activeReqIdRef.current !== reqId) return;

      const msg = String(err?.message || err);
      const isQuotaCap = err?.code === 'UPSTREAM_QUOTA_EXCEEDED';
      const isRateLimit =
        !isQuotaCap &&
        (Boolean(err?.isRateLimit) ||
          err?.code === 'RATE_LIMITED' ||
          err?.status === 429 ||
          err?.statusCode === 429 ||
          /rate limit|ratelimit|throttling|toomanyrequests|速率限制|请求频率|并发超限|429/i.test(msg));

      if (isRateLimit && currentRetry < 1) {
        willRetry = true;
        setRateLimitRetrying(true);
        setOutlineGenError(null);
        wizardSetters.setOutlineGenError(null);
        if (retryTimeoutRef.current) clearTimeout(retryTimeoutRef.current);
        retryTimeoutRef.current = setTimeout(() => {
          void generateTreeOutline({ ...options, retryCount: currentRetry + 1 });
        }, 1500);
        return;
      }

      setRateLimitRetrying(false);
      setPrepHint(null);
      console.warn('Tree outline generation failed:', err);
      const parsed = parseOutlineError(err);
      setOutlineGenError(parsed.upstreamMessage || parsed.description);
      setOutlineErrorInfo(parsed);
      wizardSetters.setOutlineGenError(parsed.upstreamMessage || parsed.description);
    } finally {
      if (inactivityTimer) clearTimeout(inactivityTimer);
      if (activeReqIdRef.current === reqId) {
        if (isAborted) {
          setIsGeneratingOutline(false);
          wizardSetters.setDraftLoading(false);
          setHasCompletedGen(true);
          triggeredKeyRef.current = '';
        } else if (!willRetry) {
          setIsGeneratingOutline(false);
          wizardSetters.setDraftLoading(false);
          setHasCompletedGen(true);
        }
      }
    }
  }, [scoutData, targetLanguage, generativeLanguage, selectedPrefix, excludedPaths, customPrompt, teachingDepth, transcriptionPreset, parseOutlineError, fetchRepoMetadata]);

  const [previousSnapshot, setPreviousSnapshot] = useState<{
    outline: typeof customOutline;
    prompt: string;
  } | null>(null);
  const pendingPromptRef = useRef<string | null>(null);

  const handleReorganizeOutline = useCallback((options: ReorganizeOptions) => {
    if (customOutline.length > 0) {
      setPreviousSnapshot({
        outline: customOutline,
        prompt: useImportWizardStore.getState().customPrompt,
      });
    }
    void generateTreeOutline(options);
  }, [customOutline, generateTreeOutline]);

  const handleUndoReorganize = useCallback(() => {
    if (!previousSnapshot || previousSnapshot.outline.length === 0) return;
    wizardSetters.setCustomOutline(previousSnapshot.outline);
    wizardSetters.setCustomPrompt(previousSnapshot.prompt);
    setPreviousSnapshot(null);
  }, [previousSnapshot]);

  useEffect(() => {
    if (
      step === 2 &&
      !isExecuting &&
      !loading &&
      !prefixLoading &&
      Boolean(scoutData?.owner && scoutData?.repo) &&
      customOutline.length === 0 &&
      !isGeneratingRef.current &&
      triggeredKeyRef.current !== currentTargetKey
    ) {
      triggeredKeyRef.current = currentTargetKey;
      setHasCompletedGen(false);
      void generateTreeOutline();
    }
  }, [step, isExecuting, loading, prefixLoading, scoutData?.owner, scoutData?.repo, customOutline.length, currentTargetKey, generateTreeOutline]);

  useEffect(() => {
    if (
      step !== 2 ||
      isExecuting ||
      loading ||
      prefixLoading ||
      isGeneratingOutline ||
      !scoutData?.owner ||
      !scoutData?.repo ||
      customOutline.length > 0 ||
      outlineGenError
    ) {
      return;
    }
    const timer = setTimeout(() => {
      triggeredKeyRef.current = '';
      void generateTreeOutline();
    }, 15_000);
    return () => clearTimeout(timer);
  }, [step, isExecuting, loading, prefixLoading, isGeneratingOutline, scoutData?.owner, scoutData?.repo, customOutline.length, outlineGenError, generateTreeOutline]);

  if (!isExecuting && (prefixLoading || loading || !scoutData)) {
    return (
      <div className="flex-1 min-h-0 flex flex-col space-y-3 p-6 animate-in fade-in duration-300">
        <div className="flex flex-wrap items-center justify-between gap-3 shrink-0 p-3 bg-theme-bg border border-theme-border rounded-xl shadow-2xs">
          <div className="flex items-center gap-4">
            <Skeleton className="h-7 w-48 rounded-md" />
            <Skeleton className="h-7 w-36 rounded-md" />
          </div>
          <Skeleton className="h-7 w-24 rounded-lg" />
        </div>
      </div>
    );
  }

  const handleStartIngestSubmit = () => {
    const pending = pendingPromptRef.current?.trim();
    if (pending && pending !== useImportWizardStore.getState().customPrompt.trim()) {
      wizardSetters.setCustomPrompt(pending);
    }
    if (validateOutline()) {
      handleIngest();
    }
  };

  const handleGoToTutorial = () => {
    if (!ingestSuccessInfo) return;
    const targetUrl = buildImportedTutorialHref(ingestSuccessInfo);
    resetWizard();
    router.push(targetUrl);
  };

  const handleGoToShelf = () => {
    resetWizard();
    router.push('/?tab=my-shelf');
  };

  return (
    <div className="flex flex-col animate-in fade-in duration-300 flex-1 min-h-0">
      {!isExecuting && hasRecoverableDraft && (
        <div className="flex items-center justify-between gap-3 px-5 py-2 border-b border-amber-500/25 bg-amber-500/10 text-amber-700 dark:text-amber-300 text-xs shrink-0 animate-in fade-in duration-200">
          <div className="flex items-center gap-2 min-w-0">
            <span className="font-serif font-medium truncate">
              {m.import_draft_detected({ time: recoverableDraftTimeText })}
            </span>
          </div>
          <div className="flex items-center gap-2 shrink-0">
            <button
              type="button"
              onClick={handleRecoverDraft}
              className="px-2.5 py-1 bg-amber-600 hover:bg-amber-700 text-white font-serif font-bold text-xs rounded-md transition-colors shadow-2xs cursor-pointer"
            >
              {m.import_draft_recover()}
            </button>
            <button
              type="button"
              onClick={handleDiscardDraft}
              className="px-2 py-1 text-theme-muted hover:text-theme-foreground font-serif text-xs transition-colors cursor-pointer"
            >
              {m.import_draft_discard()}
            </button>
          </div>
        </div>
      )}

      {!isExecuting ? (
        (isGeneratingOutline || draftLoading || (!hasCompletedGen && !outlineGenError && customOutline.length === 0)) ? (
          <div className="flex-1 min-h-0 flex flex-col p-6">
            <div className="flex-1 min-h-0 flex flex-col items-center justify-center p-8 bg-theme-bg border border-theme-border/80 rounded-xl shadow-2xs text-center space-y-4 animate-in fade-in duration-200">
              <div className="p-3.5 rounded-full bg-theme-surface border border-theme-border text-theme-foreground">
                <Loader2 size={26} className="animate-spin text-theme-primary" />
              </div>
              <div className="space-y-2 max-w-md">
                <h3 className="text-sm font-semibold text-theme-foreground">
                  {rateLimitRetrying
                    ? m.import_outline_rate_limit_queue()
                    : m.import_outline_planning()}
                </h3>
                {(prepHint || excludedPaths.length > 0) && (
                  <div className="pt-1 flex flex-wrap items-center justify-center gap-2 text-xs text-theme-muted/80 animate-in fade-in duration-200">
                    {prepHint && <span>{prepHint}</span>}
                    {prepHint && excludedPaths.length > 0 && (
                      <span className="text-theme-border select-none">·</span>
                    )}
                    {excludedPaths.length > 0 && (
                      <span>
                        {m.import_outline_excluded_auxiliary({ count: excludedPaths.length })}
                      </span>
                    )}
                  </div>
                )}
              </div>
            </div>
          </div>
        ) : outlineGenError && customOutline.length === 0 ? (
          <div className="flex-1 min-h-0 flex flex-col p-6">
            <OutlineErrorCard
              isOffline={isOffline}
              error={
                outlineErrorInfo ??
                resolveUpstreamErrorPresentation(outlineGenError, {
                  offline: isOffline,
                  fallbackTitle: m.import_outline_error_title(),
                  fallbackDesc: m.import_outline_error_desc(),
                })
              }
              onRestart={handleRestart}
              onRetry={() => {
                triggeredKeyRef.current = '';
                void generateTreeOutline({ retry: true });
              }}
              onOpenApiKeyModal={() => {
                useModalStore.getState().openApiKeyModal({
                  contextText:
                    outlineErrorInfo?.code === 'KEY_DECRYPT_FAILED'
                      ? m.toast_key_decrypt_failed_desc()
                      : m.toast_missing_api_key(),
                  onCompleted: () => {
                    triggeredKeyRef.current = '';
                    void generateTreeOutline({ retry: true });
                  },
                });
              }}
              onOpenPreferencesModal={() => {
                useModalStore.getState().openPreferencesModal('llm');
              }}
              onModelSwitched={() => {
                triggeredKeyRef.current = '';
                void generateTreeOutline({ retry: true });
              }}
            />
          </div>
        ) : customOutline.length === 0 ? (
          <div className="flex-1 min-h-0 flex flex-col p-6">
            <div className="flex-1 min-h-0 flex flex-col items-center justify-center p-8 bg-theme-bg border border-theme-border rounded-xl shadow-2xs text-center min-h-[380px] space-y-4 animate-in fade-in duration-200">
              <div className="p-3 rounded-full bg-theme-surface border border-theme-border text-theme-muted">
                <FolderTree size={30} className="text-theme-primary" />
              </div>
              <div className="space-y-1.5 max-w-md">
                <h3 className="text-sm font-semibold text-theme-foreground font-sans">
                  {m.import_outline_incomplete_title()}
                </h3>
                <p className="text-xs text-theme-muted leading-relaxed">
                  {m.import_outline_incomplete_desc()}
                </p>
              </div>
              <div className="flex items-center gap-3 pt-2">
                <button
                  type="button"
                  onClick={handleRestart}
                  className="flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-theme-border text-xs text-theme-muted hover:text-theme-foreground hover:bg-theme-surface transition-all cursor-pointer"
                >
                  <ArrowLeft size={13} />
                  <span>{m.scout_feedback_back_to_edit()}</span>
                </button>
                <button
                  type="button"
                  onClick={() => {
                    triggeredKeyRef.current = '';
                    setHasCompletedGen(false);
                    void generateTreeOutline();
                  }}
                  className="flex items-center gap-1.5 px-3 py-1.5 rounded-lg bg-theme-primary text-theme-primary-fg text-xs font-medium hover:opacity-90 transition-all cursor-pointer shadow-2xs"
                >
                  <Sparkles size={13} />
                  <span>{m.ingest_regenerate()}</span>
                </button>
              </div>
            </div>
          </div>
        ) : (
          <div className="flex-1 min-h-0 flex flex-col lg:flex-row overflow-hidden">
            <aside className="w-full lg:w-[340px] xl:w-[360px] shrink-0 border-b lg:border-b-0 lg:border-r border-theme-border/60 bg-theme-surface/30 flex flex-col min-h-0 max-h-[45vh] lg:max-h-none">
              <div className="flex-1 min-h-0 overflow-y-auto custom-scrollbar p-5 space-y-5">
                <div className="space-y-3">
                  <ReorganizeCustomComposer
                    disabled={isGeneratingOutline}
                    canUndoReorganize={Boolean(previousSnapshot && previousSnapshot.outline.length > 0)}
                    onUndoReorganize={handleUndoReorganize}
                    onReorganize={handleReorganizeOutline}
                    onPendingPromptChange={(draft) => {
                      pendingPromptRef.current = draft;
                    }}
                  />
                  <WorkbenchReorganizeBar
                    onReorganize={handleReorganizeOutline}
                    disabled={isGeneratingOutline}
                  />
                </div>

                <div className="h-px bg-theme-border/50" />

                <WorkbenchDirectoryPicker
                  disabled={isGeneratingOutline || isExecuting}
                  onDirectoryApplied={() => {
                    setPreviousSnapshot(null);
                    triggeredKeyRef.current = '';
                  }}
                />

                <WorkbenchTranscriptionSettings
                  onPresetSelect={(nextPreset, prevPreset) => {
                    if (nextPreset === prevPreset || isExecuting || !scoutData?.owner || !scoutData?.repo) {
                      return;
                    }
                    if (nextPreset !== 'cheatsheet' && prevPreset !== 'cheatsheet') {
                      return;
                    }
                    if (customOutline.length > 0) {
                      setPreviousSnapshot({
                        outline: customOutline,
                        prompt: useImportWizardStore.getState().customPrompt,
                      });
                    }
                    const nextId = toOutlinePreset(nextPreset);
                    void generateTreeOutline(nextId ? { transcriptionPreset: nextId } : undefined);
                  }}
                />

                <WorkbenchMetadataBar />
              </div>

              <div className="p-4 border-t border-theme-border/60 bg-theme-bg/80 shrink-0">
                <button
                  type="button"
                  onClick={handleStartIngestSubmit}
                  disabled={isGeneratingOutline}
                  className="w-full py-2.5 px-4 bg-theme-primary hover:opacity-90 text-theme-primary-fg font-serif font-bold tracking-[0.08em] rounded-xl transition-all flex items-center justify-center gap-2 text-xs shadow-sm cursor-pointer active:scale-[0.98] disabled:opacity-50"
                >
                  <Sparkles size={13} className="shrink-0" />
                  <span>{m.import_workbench_start_btn()}</span>
                </button>
              </div>
            </aside>

            <WorkbenchOutlineEditor />
          </div>
        )
      ) : (
        <div className="flex-1 min-h-0 flex flex-col space-y-4">
          {ingestFailed && !ingestSuccessInfo && (() => {
            const ingestPresentation = resolveUpstreamErrorPresentation(ingestError ?? null, {
              offline: isOffline,
              fallbackTitle: m.import_workbench_failed_title(),
              fallbackDesc: m.import_workbench_failed_desc(),
            });
            const retryFn = importMode === 'web' ? retryWebDocImport : handleIngest;
            return (
              <UpstreamErrorNotice
                variant="banner"
                isOffline={isOffline}
                error={ingestPresentation}
                onRetry={retryFn}
                retryLabel={m.import_workbench_retry()}
                onModelSwitched={retryFn}
                onOpenPreferencesModal={() => {
                  useModalStore.getState().openPreferencesModal('llm');
                }}
                onOpenApiKeyModal={() => {
                  useModalStore.getState().openApiKeyModal({
                    contextText:
                      ingestPresentation.code === 'KEY_DECRYPT_FAILED'
                        ? m.toast_key_decrypt_failed_desc()
                        : m.toast_missing_api_key(),
                    onCompleted: () => {
                      void retryFn();
                    },
                  });
                }}
                extraActions={
                  <>
                    <button
                      type="button"
                      onClick={() => {
                        if (importMode === 'web') {
                          wizardFlow.goBackToScope();
                        } else {
                          wizardFlow.goToStep(2);
                        }
                      }}
                      className="inline-flex items-center justify-center gap-1.5 text-xs font-medium border border-theme-border text-theme-muted hover:text-theme-foreground hover:bg-theme-surface transition-all cursor-pointer font-serif px-3.5 py-1.5 rounded-lg"
                    >
                      {m.scout_feedback_back_to_edit()}
                    </button>
                    <button
                      type="button"
                      onClick={handleCloseRequest}
                      className="inline-flex items-center justify-center gap-1.5 text-xs font-medium border border-theme-border text-theme-muted hover:text-rose-600 hover:bg-theme-surface transition-all cursor-pointer font-serif px-3.5 py-1.5 rounded-lg"
                    >
                      {m.common_close()}
                    </button>
                  </>
                }
              />
            );
          })()}

          <WorkbenchStep3Executing onGoToTutorial={handleGoToTutorial} onGoToShelf={handleGoToShelf} />
        </div>
      )}
    </div>
  );
}
