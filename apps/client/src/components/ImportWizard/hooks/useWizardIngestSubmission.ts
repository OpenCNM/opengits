'use client';

import { useRef, useEffect, useCallback } from 'react';
import { toastManager } from '@/components/ui/toast';
import { STORAGE_KEYS, WEB_DOC_OWNER } from '@/lib/constants';
import { resolveCanonicalStylePackId } from '@/lib/style-pack/presets';
import { ENGINE_CONFIG } from '@/lib/config';
import { cancelWizardTranslation } from './useWizardTranslation';
import { subscribeImportJob, type ImportJobEventData, type ImportJobSubscription } from '@/lib/jobs/import-job-subscription';
import { ApiClientError } from '@/lib/api/client';
import { decodeStructuredDbError, type UpstreamErrorMeta } from '@/lib/llm-gateway/upstream-error';
import {
  submitIngestRequest,
  isTierRepoLimitError,
  persistLastImportJob,
  type IngestJobResponse,
} from '@/lib/import-wizard/run-ingest-job';
import {
  useImportWizardStore,
  wizardSetters,
  createWizardResetPatch,
  wizardFlow,
  getWizardCloseAction,
  type WizardScoutData,
} from '@/lib/stores/import-wizard-store';
import { requireApiKey, hasConfiguredApiKey } from '@/lib/api-key-guard';
import { safeGetJSON, safeRemove } from '@/lib/storage-utils';
import {
  canonicalizeOutline,
  clearWorkbenchDraft,
  type WorkbenchDraftOutlineCategory,
} from '@/lib/import-wizard/draft-storage';
import { useModelProviderStore } from '@/lib/stores/model-provider-store';
import * as m from '@/paraglide/messages';
import { seedDockTutorial, syncDockTutorialFromFacts } from '@/lib/stores/dock-sync';
import { useTutorialDockStore } from '@/lib/stores/transcription-dock-store';
import { resolveRepositoryDisplayName } from '@/lib/repository-resolver';
import type { WebDocScopeParams } from '@/lib/schemas/webdoc-topology';

export interface WebDocSubmitParams {
  maxPages: number;
  isPublic: boolean;
  scope?: WebDocScopeParams;
}

function nonEmptyString(val: unknown): string | undefined {
  if (typeof val !== 'string') return undefined;
  const trimmed = val.trim();
  return trimmed.length > 0 ? trimmed : undefined;
}

export function resolveScoutMacroTopology(
  scoutData: WizardScoutData | { macroTopology?: unknown; courseTree?: unknown } | null | undefined
): unknown {
  if (!scoutData) return undefined;
  if (scoutData.macroTopology != null) return scoutData.macroTopology;
  if (scoutData.courseTree && typeof scoutData.courseTree === 'object') {
    const nested = (scoutData.courseTree as { macroTopology?: unknown }).macroTopology;
    if (nested != null) return nested;
  }
  return undefined;
}

export interface BuildGithubIngestPayloadInput {
  url: string;
  scoutData: WizardScoutData | null;
  effectivePrefixFilter: string;
  selectedPrefix: string;
  menuStyle: string;
  targetLanguage: string;
  customPrompt: string;
  transcriptionPreset: string;
  stylePackId?: string;
  activeModel: string;
  effectiveCreateEdition: boolean;
  editionLabel: string;
  aiCondensation: string;
  teachingDepth: string;
  isPublic: boolean;
  resolvedCategory: string;
  resolvedTags: string[];
  effectiveOutline: WorkbenchDraftOutlineCategory[];
  versionLabel: string;
  customExtensions: string[];
  resolvedFocusSummary?: string;
  resolvedIntentMode?: string;
  resolvedDraftOutline: unknown;
}

export function buildGithubIngestPayload(input: BuildGithubIngestPayloadInput) {
  const { scoutData } = input;
  const macroTopology = resolveScoutMacroTopology(scoutData);
  const rawBookBrief = scoutData ? (scoutData as { bookBrief?: unknown }).bookBrief : undefined;
  const bookBrief =
    rawBookBrief && typeof rawBookBrief === 'object' && !Array.isArray(rawBookBrief)
      ? (rawBookBrief as Record<string, unknown>)
      : undefined;
  const effectiveStylePackId = resolveCanonicalStylePackId(
    input.stylePackId,
    input.transcriptionPreset,
  );
  return {
    owner: scoutData?.owner,
    repo: scoutData?.repo,
    repoUrl: input.url,
    branch: scoutData?.branch || ENGINE_CONFIG.defaultBranch,
    prefixFilter: input.effectivePrefixFilter,
    prefix: input.selectedPrefix,
    useAi: input.menuStyle === 'ai',
    menuStyle: input.menuStyle,
    targetLanguage: input.targetLanguage,
    customPrompt: input.customPrompt,
    transcriptionPreset: input.transcriptionPreset,
    ...(effectiveStylePackId ? { stylePackId: effectiveStylePackId } : {}),
    model: input.activeModel || undefined,
    transcriptionModel: input.activeModel || undefined,
    createEdition: input.effectiveCreateEdition,
    editionLabel: input.editionLabel?.trim() || undefined,
    aiCondensation: input.aiCondensation,
    teachingDepth: input.teachingDepth,
    isPublic: input.isPublic,
    category: input.resolvedCategory,
    tags: input.resolvedTags,
    customOutline: input.effectiveOutline,
    versionLabel: input.versionLabel,
    customExtensions: input.customExtensions,
    starCount: scoutData?.starCount,
    profile: scoutData?.profile,
    versions: scoutData?.versions,
    currentSha: scoutData?.currentSha,
    ...(macroTopology !== undefined ? { macroTopology } : {}),
    ...(bookBrief ? { bookBrief } : {}),
    ...(input.resolvedFocusSummary ? { focusSummary: input.resolvedFocusSummary } : {}),
    ...(input.resolvedIntentMode ? { intentMode: input.resolvedIntentMode } : {}),
    draftOutline: input.resolvedDraftOutline,
  };
}

const DIRTY_METADATA_REFRESH_TIMEOUT_MS = 8_000;

async function refreshMetadataForDirtyOutline(input: {
  owner: string;
  repo: string;
  outline: WorkbenchDraftOutlineCategory[];
  targetLanguage?: string;
  customPrompt?: string;
  prefix?: string;
  intentMode?: string;
  parentSignal?: AbortSignal;
}): Promise<{ category?: string; tags?: string[]; focusSummary?: string } | null> {
  if (input.outline.length === 0) return null;
  const controller = new AbortController();
  const onParentAbort = () => controller.abort();
  if (input.parentSignal?.aborted) return null;
  input.parentSignal?.addEventListener('abort', onParentAbort, { once: true });
  const timer = setTimeout(() => controller.abort(), DIRTY_METADATA_REFRESH_TIMEOUT_MS);

  try {
    const res = await fetch('/api/scout/repo-metadata', {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      signal: controller.signal,
      body: JSON.stringify({
        owner: input.owner,
        repo: input.repo,
        chapters: input.outline.slice(0, 30).map((ch) => ({
          name: typeof ch.name === 'string' ? ch.name.slice(0, 120) : undefined,
          summary: typeof ch.summary === 'string' ? ch.summary.slice(0, 400) : undefined,
          files: (ch.files ?? []).slice(0, 8).map((f) => ({ path: f.path })),
        })),
        ...(input.targetLanguage ? { targetLanguage: input.targetLanguage } : {}),
        ...(input.customPrompt ? { customPrompt: input.customPrompt } : {}),
        ...(input.prefix ? { prefix: input.prefix } : {}),
        ...(input.intentMode ? { intentMode: input.intentMode } : {}),
      }),
    });
    if (!res.ok) return null;
    const json = await res.json();
    const meta = (
      (json?.data ?? json) as {
        metadata?: { category?: string; tags?: string[]; focusSummary?: string } | null;
      }
    )?.metadata;
    if (!meta || (!meta.category && !meta.focusSummary && !meta.tags?.length)) {
      return null;
    }
    return meta;
  } catch {
    return null;
  } finally {
    clearTimeout(timer);
    input.parentSignal?.removeEventListener('abort', onParentAbort);
  }
}

function extractSseErrorMeta(data: ImportJobEventData): UpstreamErrorMeta {
  const decoded = decodeStructuredDbError(
    typeof data.message === 'string' ? data.message : undefined
  );
  const code = nonEmptyString(data.code) ?? decoded?.code;
  const provider = nonEmptyString(data.provider) ?? decoded?.provider;
  const model = nonEmptyString(data.model) ?? decoded?.model;
  const upstreamStatus =
    typeof data.upstreamStatus === 'number' && Number.isFinite(data.upstreamStatus)
      ? data.upstreamStatus
      : decoded?.upstreamStatus;
  const upstreamCode = nonEmptyString(data.upstreamCode) ?? decoded?.upstreamCode;
  const upstreamMessage =
    nonEmptyString(data.upstreamMessage) ??
    decoded?.upstreamMessage ??
    (decoded ? undefined : nonEmptyString(data.message));

  return {
    ...(code ? { code } : {}),
    ...(provider ? { provider } : {}),
    ...(model ? { model } : {}),
    ...(upstreamStatus !== undefined ? { upstreamStatus } : {}),
    ...(upstreamCode ? { upstreamCode } : {}),
    ...(upstreamMessage ? { upstreamMessage } : {}),
  };
}

function buildIngestErrorMeta(err: unknown): UpstreamErrorMeta {
  if (err instanceof ApiClientError) {
    const decoded =
      decodeStructuredDbError(err.detail) ?? decodeStructuredDbError(err.message);
    const code =
      err.meta?.code ??
      decoded?.code ??
      (err.code && err.code !== 'HTTP_ERROR' ? err.code : undefined);
    const provider = err.meta?.provider ?? decoded?.provider;
    const model = err.meta?.model ?? decoded?.model;
    const upstreamStatus =
      err.meta?.upstreamStatus ??
      decoded?.upstreamStatus ??
      (err.status >= 400 ? err.status : undefined);
    const upstreamCode = err.meta?.upstreamCode ?? decoded?.upstreamCode;
    const upstreamMessage =
      err.meta?.upstreamMessage ??
      decoded?.upstreamMessage ??
      (decoded
        ? undefined
        : nonEmptyString(err.detail) ?? nonEmptyString(err.message));

    return {
      ...(code ? { code } : {}),
      ...(provider ? { provider } : {}),
      ...(model ? { model } : {}),
      ...(upstreamStatus !== undefined ? { upstreamStatus } : {}),
      ...(upstreamCode ? { upstreamCode } : {}),
      ...(upstreamMessage ? { upstreamMessage } : {}),
    };
  }

  const rawMsg = err instanceof Error ? err.message : String(err ?? '');
  const decoded = decodeStructuredDbError(rawMsg);
  if (decoded) return decoded;

  const cleanMsg = nonEmptyString(rawMsg);
  return cleanMsg ? { upstreamMessage: cleanMsg } : {};
}

export function useWizardIngestSubmission(locale?: string) {
  const isOpen = useImportWizardStore((s) => s.isOpen);

  const {
    setIsOpen,
    setStep,
    setUrl,
    setCreateEdition,
    setLogs,
    setIngestFailed,
    setIngestError,
    setIngestSuccessInfo,
    setShowConfirmCloseDialog,
    setShowIngestAbortDialog,
    setEmptyCategoriesCount,
    setShowEmptyCategoryDialog,
    setIsSubmitting,
    setSubmittedJobId,
  } = wizardSetters;

  const streamAliveRef = useRef(false);
  const abortControllerRef = useRef<AbortController | null>(null);
  const jobSubRef = useRef<ImportJobSubscription | null>(null);
  const lastWebDocParamsRef = useRef<WebDocSubmitParams | null>(null);

  useEffect(() => {
    return () => {
      jobSubRef.current?.stop();
      jobSubRef.current = null;
      if (abortControllerRef.current) {
        abortControllerRef.current.abort();
        abortControllerRef.current = null;
      }
    };
  }, []);

  const resetWizard = useCallback(() => {
    setShowConfirmCloseDialog(false);
    setShowIngestAbortDialog(false);
    cancelWizardTranslation();
    const midStream = streamAliveRef.current;
    if (abortControllerRef.current) {
      abortControllerRef.current.abort();
      abortControllerRef.current = null;
    }

    const { step, ingestSuccessInfo, submittedJobId, repoPreExisted, scoutData } = useImportWizardStore.getState();
    if (
      step === 3 &&
      !ingestSuccessInfo &&
      !submittedJobId &&
      !midStream &&
      !repoPreExisted &&
      scoutData?.owner &&
      scoutData?.repo
    ) {
      fetch(
        `/api/repos?owner=${encodeURIComponent(scoutData.owner)}&repo=${encodeURIComponent(
          scoutData.repo
        )}&global=true`,
        {
          method: 'DELETE',
        }
      ).catch((err) => {
        console.warn('[useWizardIngestSubmission] cleanup DELETE repo failed:', err);
      });
    }

    useImportWizardStore.setState(createWizardResetPatch(locale));
  }, [locale, setShowConfirmCloseDialog, setShowIngestAbortDialog]);

  const openWizard = useCallback(() => {
    const { isOpen, step, submittedJobId } = useImportWizardStore.getState();
    if (!isOpen && !submittedJobId && step !== 1) {
      resetWizard();
    }
    setStep(1);
    setIsOpen(true);
  }, [setIsOpen, setStep, resetWizard]);

  const openWizardForEdition = useCallback((owner: string, repo: string) => {
    if (owner.toLowerCase() === WEB_DOC_OWNER) return;
    setUrl(`https://github.com/${owner}/${repo}`);
    setCreateEdition(true);
    wizardFlow.openAtInput();
  }, [setCreateEdition, setUrl]);

  const handleCloseRequest = () => {
    const action = getWizardCloseAction(useImportWizardStore.getState());
    if (action === 'confirm-dirty') {
      setShowConfirmCloseDialog(true);
      return;
    }
    if (action === 'confirm-abort') {
      setShowIngestAbortDialog(true);
      return;
    }
    resetWizard();
  };

  const followImportJob = (
    jobId: string,
    meta: { owner: string; repo: string; landingPath?: string; edition?: string; mode?: 'github' | 'web' }
  ) => {
    return new Promise<void>((resolve, reject) => {
      let settled = false;
      const isWebMode = meta.mode === 'web' || meta.owner === WEB_DOC_OWNER;
      const finishOk = () => {
        if (settled) return;
        settled = true;
        streamAliveRef.current = false;
        setLogs((prev) => [...prev, 'Ingestion pipeline completed successfully.']);
        setIngestSuccessInfo({
          owner: meta.owner,
          repo: meta.repo,
          landingPath: meta.landingPath,
          edition: meta.edition,
        });
        if (isWebMode) {
          const existingDock = useTutorialDockStore.getState().getTutorial(`${meta.owner}/${meta.repo}`);
          if (existingDock) {
            syncDockTutorialFromFacts(existingDock, {
              dockStatus: 'PROCESSED',
              completedChapters: existingDock.totalChapters > 0 ? existingDock.totalChapters : 1,
              totalChapters: existingDock.totalChapters > 0 ? existingDock.totalChapters : 1,
              activeChapterTitle: null,
              activeDocPath: null,
            });
          }
        }
        toastManager.add({
          type: 'success',
          title: isWebMode ? m.import_ingest_web_success_title() : m.import_ingest_success_title(),
          description: isWebMode ? m.import_ingest_web_success_desc() : m.import_ingest_success_desc(),
        });
        resolve();
      };
      const finishErr = (message: string, errMeta?: UpstreamErrorMeta) => {
        if (settled) return;
        settled = true;
        streamAliveRef.current = false;
        if (errMeta && Object.keys(errMeta).length > 0) {
          reject(
            new ApiClientError(errMeta.upstreamStatus ?? 500, message, {
              code: errMeta.code,
              meta: errMeta,
            })
          );
          return;
        }
        reject(new Error(message));
      };
      const finishAbort = () => {
        if (settled) return;
        settled = true;
        streamAliveRef.current = false;
        const err = new Error(m.import_job_aborted());
        err.name = 'AbortError';
        reject(err);
      };

      jobSubRef.current?.stop();
      jobSubRef.current = subscribeImportJob(
        jobId,
        {
          onEvent: (data) => {
            if (data.type === 'log') {
              setLogs((prev) => {
                const msg = String(data.message ?? '');
                if (prev.length >= 500) {
                  return [...prev.slice(-499), msg];
                }
                return [...prev, msg];
              });
            } else if (data.type === 'progress') {
              const speed = String(data.speedFormatted || data.speed || '');
              const percent = typeof data.percent === 'number' ? data.percent.toFixed(1) : '';
              const file = String(data.currentFile || '');
              const prefix = m.import_stage_loading_archive();
              const msg = data.message
                ? String(data.message)
                : `${prefix} ${speed}${percent ? ` (${percent}%)` : ''}${file && file !== 'cached' ? ` · ${file}` : ''}`;
              setLogs((prev) => {
                if (prev.length > 0 && (prev[prev.length - 1].startsWith(prefix) || prev[prev.length - 1].startsWith('[2/5] 装载归档:'))) {
                  const copy = [...prev];
                  copy[copy.length - 1] = msg;
                  return copy;
                }
                if (prev.length >= 500) {
                  return [...prev.slice(-499), msg];
                }
                return [...prev, msg];
              });
            } else if (data.type === 'done') {
              finishOk();
            } else if (data.type === 'error') {
              const sseMeta = extractSseErrorMeta(data);
              finishErr(
                sseMeta.upstreamMessage || String(data.message || m.import_job_backend_failed()),
                sseMeta
              );
            }
          },
          onClose: (reason) => {
            if (reason === 'aborted') finishAbort();
            else if (reason === 'gone') finishErr(m.import_job_gone());
          },
        },
        abortControllerRef.current?.signal
      );
    });
  };

  const handleIngestFailure = useCallback(
    (e: unknown) => {
      streamAliveRef.current = false;
      setIsSubmitting(false);
      if (e instanceof Error && e.name === 'AbortError') {
        const abortMsg = e.message || m.import_job_aborted();
        setLogs((prev) => [...prev, `[ERROR] ${abortMsg}`]);
        toastManager.add({ type: 'error', title: m.import_failed_title(), description: abortMsg });
        return;
      }
      const meta = buildIngestErrorMeta(e);
      const errMsg =
        meta.upstreamMessage ||
        (e instanceof ApiClientError && e.detail
          ? `${e.message}（${e.detail}）`
          : e instanceof Error
            ? e.message
            : String(e || m.import_job_backend_failed()));
      setLogs((prev) => [...prev, `[ERROR] ${errMsg}`]);
      toastManager.add({ type: 'error', title: m.import_failed_title(), description: errMsg });
      setIngestError(meta);
      setIngestFailed(true);
    },
    [setIngestError, setIngestFailed, setIsSubmitting, setLogs]
  );

  useEffect(() => {
    if (!isOpen) return;
    const saved = safeGetJSON<{ jobId: string; owner: string; repo: string } | null>(
      STORAGE_KEYS.LAST_IMPORT_JOB,
      null
    );
    if (!saved?.jobId) return;

    let cancelled = false;
    void (async () => {
      try {
        const res = await fetch(`/api/ingest-jobs/${saved.jobId}?since=-1`, { cache: 'no-store' });
        if (!res.ok) {
          safeRemove(STORAGE_KEYS.LAST_IMPORT_JOB);
          return;
        }
        const snapshot = await res.json();
        const status: string | undefined = snapshot?.job?.status;
        if (status === 'QUEUED' || status === 'RUNNING') {
          if (cancelled) return;
          setStep(3);
          setIngestFailed(false);
          setIngestError(null);
          streamAliveRef.current = true;
          abortControllerRef.current = new AbortController();
          setLogs((prev) => [
            ...prev,
            m.ingest_resume_running_job({ repo: `${saved.owner}/${saved.repo}` }),
          ]);
          try {
            await followImportJob(saved.jobId, {
              owner: saved.owner,
              repo: saved.repo,
              mode: saved.owner === WEB_DOC_OWNER ? 'web' : 'github',
            });
          } catch (followErr) {
            console.error('[WizardIngest] Resumed import job failed:', followErr);
            if (!cancelled) {
              handleIngestFailure(followErr);
            }
          }
        } else {
          safeRemove(STORAGE_KEYS.LAST_IMPORT_JOB);
        }
      } catch {}
    })();
    return () => {
      cancelled = true;
    };
  }, [isOpen]);

  const executeIngestion = async (overrideParams?: {
    outline?: any[];
  }) => {
    if (!hasConfiguredApiKey()) {
      const wiz = useImportWizardStore.getState();
      const initDir = wiz.customPrompt?.trim()
        ? 'custom'
        : wiz.teachingDepth === 'overview'
        ? 'overview'
        : wiz.teachingDepth === 'deep'
        ? 'deep'
        : wiz.transcriptionPreset === 'cheatsheet'
        ? 'cheatsheet'
        : 'standard';
      requireApiKey(
        () => {
          executeIngestion(overrideParams);
        },
        m.apikey_continue_transcribe(),
        {
          enableFreeQueue: true,
          repoUrl: wiz.url?.trim() || undefined,
          initialLanguage: wiz.targetLanguage || undefined,
          initialDirection: initDir,
          initialCustomPrompt: wiz.customPrompt || undefined,
        }
      );
      return;
    }

    const {
      url,
      scoutData,
      targetLanguage,
      customPrompt,
      transcriptionPreset,
      stylePackId,
      aiCondensation,
      teachingDepth,
      category,
      customOutline,
      importScopeMode,
      targetLandingPath,
      selectedPrefix,
      menuStyle,
      createEdition,
      repoPreExisted,
      editionLabel,
      isPublic,
      selectedTags,
      versionLabel,
      customExtensions,
      draftOutline,
      isOutlineDirty,
    } = useImportWizardStore.getState();

    setStep(3);
    setIsSubmitting(true);
    setSubmittedJobId(null);
    setLogs([]);
    setIngestFailed(false);
    setIngestError(null);
    streamAliveRef.current = true;

    try {
      if (
        scoutData?.owner &&
        scoutData?.repo &&
        typeof window !== 'undefined' &&
        window.localStorage
      ) {
        window.localStorage.setItem(
          `ingest-config-${scoutData.owner}/${scoutData.repo}`,
          JSON.stringify({
            targetLanguage,
            customPrompt,
            transcriptionPreset,
            stylePackId,
            aiCondensation,
            teachingDepth,
          })
        );
      }
    } catch {}

    try {
      const finalCategoryName = (category && category !== 'custom') ? category : 'Others';
      const rawOutline = overrideParams?.outline || customOutline;
      const effectiveOutline = canonicalizeOutline(rawOutline);
      const effectivePrefixFilter =
        importScopeMode === 'single_doc' && targetLandingPath
          ? targetLandingPath
          : selectedPrefix;

      if (abortControllerRef.current) abortControllerRef.current.abort();
      abortControllerRef.current = new AbortController();

      const userProviders = useModelProviderStore.getState().userProviders;
      const configuredProviders = userProviders.filter(
        (p) => Boolean(p.hasApiKey || p.apiKey) && p.models.length > 0
      );
      const activeProvider =
        configuredProviders.find((p) => p.isActive) || configuredProviders[0];
      const activeModel =
        activeProvider?.selectedModel || activeProvider?.models[0] || '';

      const effectiveCreateEdition = Boolean(createEdition || repoPreExisted);

      const baseDraftObj =
        draftOutline && typeof draftOutline === 'object' && !Array.isArray(draftOutline)
          ? (draftOutline as Record<string, unknown>)
          : undefined;
      const baseDraftIntentMode = nonEmptyString(baseDraftObj?.intentMode);

      let resolvedDraftOutline: unknown = draftOutline;
      let resolvedCategory = finalCategoryName;
      let resolvedTags = selectedTags;

      // Refresh stale metadata on user-edited outlines without dropping prior focusSummary on transient failure.
      if (isOutlineDirty && scoutData?.owner && scoutData?.repo && effectiveOutline.length > 0) {
        const refreshed = await refreshMetadataForDirtyOutline({
          owner: scoutData.owner,
          repo: scoutData.repo,
          outline: effectiveOutline,
          targetLanguage,
          customPrompt: nonEmptyString(customPrompt),
          prefix: nonEmptyString(effectivePrefixFilter),
          intentMode: baseDraftIntentMode,
          parentSignal: abortControllerRef.current.signal,
        });
        if (abortControllerRef.current.signal.aborted) {
          return;
        }
        if (refreshed) {
          resolvedDraftOutline = {
            ...(baseDraftObj ?? {}),
            ...(refreshed.category ? { category: refreshed.category, tags: refreshed.tags ?? [] } : {}),
            ...(nonEmptyString(refreshed.focusSummary) ? { focusSummary: nonEmptyString(refreshed.focusSummary) } : {}),
          };
          if (resolvedCategory === 'Others' && refreshed.category) {
            resolvedCategory = refreshed.category;
          }
          if ((!resolvedTags || resolvedTags.length === 0) && Array.isArray(refreshed.tags) && refreshed.tags.length > 0) {
            resolvedTags = refreshed.tags;
          }
        }
      }

      const resolvedDraftObj =
        resolvedDraftOutline && typeof resolvedDraftOutline === 'object' && !Array.isArray(resolvedDraftOutline)
          ? (resolvedDraftOutline as Record<string, unknown>)
          : undefined;
      const resolvedFocusSummary = nonEmptyString(resolvedDraftObj?.focusSummary);
      const resolvedIntentMode =
        nonEmptyString(resolvedDraftObj?.intentMode) ??
        (nonEmptyString(effectivePrefixFilter) || nonEmptyString(customPrompt) ? 'thematic_slice' : undefined);

      const basePayload = buildGithubIngestPayload({
        url,
        scoutData,
        effectivePrefixFilter,
        selectedPrefix,
        menuStyle,
        targetLanguage,
        customPrompt,
        transcriptionPreset,
        stylePackId,
        activeModel,
        effectiveCreateEdition,
        editionLabel,
        aiCondensation,
        teachingDepth,
        isPublic,
        resolvedCategory,
        resolvedTags,
        effectiveOutline,
        versionLabel,
        customExtensions,
        resolvedFocusSummary,
        resolvedIntentMode,
        resolvedDraftOutline,
      });

      const submitOne = async (overrides: Record<string, unknown>): Promise<IngestJobResponse> => {
        try {
          return await submitIngestRequest('/api/ingest', { ...basePayload, ...overrides }, {
            signal: abortControllerRef.current!.signal,
          });
        } catch (err) {
          if (isTierRepoLimitError(err)) {
            throw new Error(err.message || m.import_repo_limit_reached());
          }
          throw err;
        }
      };

      let created: IngestJobResponse;
      try {
        created = await submitOne({});
      } catch (err) {
        if (
          !effectiveCreateEdition &&
          err instanceof ApiClientError &&
          err.status === 409 &&
          err.code === 'CONFLICT'
        ) {
          useImportWizardStore.setState({ repoPreExisted: true, createEdition: true });
          created = await submitOne({ createEdition: true });
        } else {
          throw err;
        }
      }

      if (!created?.jobId) {
        throw new Error(m.import_ingest_no_job_id({ status: 202 }));
      }

      wizardFlow.handoffToIngest(created.jobId);
      if (scoutData?.owner && scoutData?.repo) {
        clearWorkbenchDraft(scoutData.owner, scoutData.repo);
      }

      const resolvedEdition = (created as any).edition || '';
      persistLastImportJob({
        jobId: created.jobId,
        owner: scoutData?.owner || 'owner',
        repo: scoutData?.repo || 'repo',
        edition: resolvedEdition,
      });

      const tutOwner = scoutData?.owner || 'owner';
      const tutRepo = scoutData?.repo || 'repo';
      const tutEdition = resolvedEdition || null;
      const dockId = tutEdition ? `${tutOwner}/${tutRepo}:${tutEdition}` : `${tutOwner}/${tutRepo}`;
      const totalChapters = effectiveOutline.reduce((sum: number, cat: any) => sum + (cat.files?.length || 0), 0);
      seedDockTutorial({
        id: dockId,
        owner: tutOwner,
        repo: tutRepo,
        edition: tutEdition,
        title: resolveRepositoryDisplayName({ owner: tutOwner, repo: tutRepo, repoProfile: scoutData?.profile }) || tutRepo,
        url: `/docs/${tutOwner}/${tutRepo}${tutEdition ? `?edition=${encodeURIComponent(tutEdition)}` : ''}`,
        status: 'QUEUED',
        startedAt: Date.now(),
        completedChapters: 0,
        totalChapters: totalChapters > 0 ? totalChapters : 1,
        updatedAt: Date.now(),
      });

      await followImportJob(created.jobId, {
        owner: scoutData?.owner || 'owner',
        repo: scoutData?.repo || 'repo',
        landingPath: targetLandingPath || undefined,
        edition: resolvedEdition || undefined,
      });
    } catch (e: unknown) {
      console.error('[WizardIngest] GitHub ingestion failed:', e);
      handleIngestFailure(e);
    }

  };

  const handleIngest = async () => {
    return executeIngestion();
  };

  const submitWebDocImport = async (params: WebDocSubmitParams) => {
    const { url } = useImportWizardStore.getState();
    if (!url) return;
    lastWebDocParamsRef.current = params;
    if (!hasConfiguredApiKey()) {
      requireApiKey(() => {
        submitWebDocImport(params);
      }, m.apikey_continue_import());
      return;
    }

    setStep(3);
    setIsSubmitting(true);
    setSubmittedJobId(null);
    setLogs([]);
    setIngestFailed(false);
    setIngestError(null);
    streamAliveRef.current = true;

    const jobOwner = WEB_DOC_OWNER;
    let jobRepo = '';
    try {
      if (abortControllerRef.current) abortControllerRef.current.abort();
      abortControllerRef.current = new AbortController();

      let created: {
        reused?: boolean;
        repositoryId?: string;
        owner?: string;
        repo?: string;
        jobId?: string;
      };
      try {
        created = await submitIngestRequest(
          '/api/ingest/web-doc',
          {
            url,
            maxPages: params.maxPages,
            isPublic: params.isPublic,
            ...(params.scope ?? { scopeMode: '', primaryDocPrefix: '', allowedPrefixes: [], moduleTabs: [] }),
          },
          { signal: abortControllerRef.current.signal }
        );
      } catch (err) {
        if (isTierRepoLimitError(err)) {
          throw new Error(err.message || m.import_repo_limit_reached());
        }
        throw err;
      }

      if (created?.reused) {
        streamAliveRef.current = false;
        setIsSubmitting(false);
        setIngestSuccessInfo({ owner: 'web-docs', repo: created.repo || '' });
        toastManager.add({
          type: 'success',
          title: m.import_doclib_ready_title(),
          description: m.import_doclib_ready_desc(),
        });
        return;
      }

      if (!created?.jobId) {
        throw new Error(m.import_ingest_no_job_id({ status: 202 }));
      }

      try {
        const u = new URL(url);
        jobRepo = u.hostname.replace(/[^a-z0-9_-]/gi, '-').toLowerCase();
      } catch {}

      wizardFlow.handoffToIngest(created.jobId);
      persistLastImportJob({
        jobId: created.jobId,
        owner: jobOwner,
        repo: jobRepo,
      });

      seedDockTutorial({
        id: `${jobOwner}/${jobRepo}`,
        owner: jobOwner,
        repo: jobRepo,
        edition: null,
        title: jobRepo,
        url: `/docs/${jobOwner}/${jobRepo}`,
        status: 'QUEUED',
        startedAt: Date.now(),
        completedChapters: 0,
        totalChapters: 1,
        updatedAt: Date.now(),
      });

      await followImportJob(created.jobId, { owner: jobOwner, repo: jobRepo, mode: 'web' });
    } catch (e: unknown) {
      console.error('[WizardIngest] WebDoc ingestion failed:', e);
      handleIngestFailure(e);
    }

  };

  const retryWebDocImport = async () => {
    const last = lastWebDocParamsRef.current;
    if (!last) {
      wizardFlow.goToStepWithSubStep(1, 'web_confirm');
      return;
    }
    await submitWebDocImport(last);
  };

  const validateOutline = () => {
    const { customOutline } = useImportWizardStore.getState();
    if (!customOutline || customOutline.length === 0) {
      toastManager.add({
        type: 'warning',
        title: m.import_outline_empty_title(),
        description: m.import_outline_empty_desc(),
      });
      return false;
    }
    if (customOutline.some((cat) => !cat.name || !cat.name.trim())) {
      toastManager.add({
        type: 'warning',
        title: m.import_chapter_name_empty_title(),
        description: m.import_chapter_name_empty_desc(),
      });
      return false;
    }

    const emptyCats = customOutline.filter((cat) => !cat.files || cat.files.length === 0);
    if (emptyCats.length > 0) {
      setEmptyCategoriesCount(emptyCats.length);
      setShowEmptyCategoryDialog(true);
      return false;
    }

    const totalFiles = customOutline.reduce((sum, cat) => sum + (cat.files?.length || 0), 0);
    if (totalFiles === 0) {
      toastManager.add({
        type: 'warning',
        title: m.import_outline_empty_title(),
        description: m.import_outline_empty_desc(),
      });
      return false;
    }

    return true;
  };

  return {
    openWizard,
    openWizardForEdition,
    handleCloseRequest,
    resetWizard,
    executeIngestion,
    handleIngest,
    submitWebDocImport,
    retryWebDocImport,
    validateOutline,
  };
}
