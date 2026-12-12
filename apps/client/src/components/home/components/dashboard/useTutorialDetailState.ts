'use client';

import React, { useState } from 'react';
import { useRouter } from 'next/navigation';
import type { EditionChip } from '@/lib/home-data';
import { isNativeWebDocMirror } from '@/lib/repository-origin';
import { isWebDocRepository, resolveLocalizedRepoDescription, resolveRepositoryDisplayName } from '@/lib/repository-resolver';
import { useLocale } from '@/lib/i18n/LocaleContext';
import { getLocalizedCategory } from './DashboardCategoryChips';
import { normalizeCategory, UNTAGGED_CATEGORIES, WEB_DOC_PREFIX } from '@/lib/constants';
import { ENGINE_CONFIG } from '@/lib/config';
import { resolveEditionChipDisplayLabel } from '@/lib/edition';
import { resolveTutorialFocus } from '@/lib/tutorial-focus';
import { toastManager } from '@/components/ui/toast';
import { api } from '@/lib/api/client';
import { useUserCreditsStore } from '@/lib/stores/user-credits-store';
import { useTutorialDockStore } from '@/lib/stores/transcription-dock-store';
import { EDITION_CREATED_EVENT } from '@/lib/translate-edition-client';
import { ignoreBestEffort } from '@/lib/best-effort';
import { isTranslatedEdition } from '@/lib/edition-languages';
import * as m from '@/paraglide/messages';
import {
  buildScopeBadges,
  formatFocusText,
  mergeRawEditionsWithBase,
  type TutorialDetailDialogProps,
} from './tutorial-detail-helpers';

export function useTutorialDetailState(props: TutorialDetailDialogProps) {
  const {
    repo,
    open,
    onOpenChange,
    editions,
    activeEdition,
    onEditionSavedChange,
    onDeleted,
    onPromoted,
    canManage,
    checkingRepoId,
    onToggleSave,
  } = props;

  const { locale } = useLocale();
  const [selectedEditionKey, setSelectedEditionKey] = useState<string | null>(null);
  const userCredits = useUserCreditsStore((s) => s.data);
  const fetchCredits = useUserCreditsStore((s) => s.fetchCredits);
  const [trendingRecommendations, setTrendingRecommendations] = useState<
    Array<{ owner: string; repo: string; description: string; stars: number; language: string }>
  >([]);
  const [showInsufficientGuidance, setShowInsufficientGuidance] = useState(false);
  const [showConfirmJoin, setShowConfirmJoin] = useState(false);
  const [autoFollow, setAutoFollow] = useState(true);
  const [isSaving, setIsSaving] = useState(false);
  const saveLockRef = React.useRef(false);
  const [isReReviewing, setIsReReviewing] = useState(false);
  const [localReviewLlm, setLocalReviewLlm] = useState<Record<string, any>>({});
  const [localReReviewRemaining, setLocalReReviewRemaining] = useState<Record<string, number>>({});
  const [localReviewHistory, setLocalReviewHistory] = useState<Record<string, any[]>>({});

  React.useEffect(() => {
    if (!open) return;
    fetchCredits();

    api.get<{ recommendations: Array<{ owner: string; repo: string; description: string; stars: number; language: string }> }>(
      '/api/repos/trending-recommendations'
    )
      .then((res) => {
        if (res?.recommendations) setTrendingRecommendations(res.recommendations);
      })
      .catch((err) => {
        console.warn('[TutorialDetailDialog] failed to fetch trending recommendations:', err);
      });
  }, [open, fetchCredits]);

  const [liveEditions, setLiveEditions] = useState<EditionChip[] | null>(null);
  const [liveTitlesByEdition, setLiveTitlesByEdition] = useState<Record<string, string[]>>({});
  const [showOutlinePreview, setShowOutlinePreview] = useState(false);

  React.useEffect(() => {
    setSelectedEditionKey(null);
    setShowInsufficientGuidance(false);
    setShowConfirmJoin(false);
    setLiveEditions(null);
    setLiveTitlesByEdition({});
    setShowOutlinePreview(false);
    setIsReReviewing(false);
    setLocalReviewLlm({});
    setLocalReReviewRemaining({});
    saveLockRef.current = false;
    setIsSaving(false);
  }, [repo?.id, open]);

  const syncLiveEditionsFromServer = React.useCallback(() => {
    if (!repo) return;
    api
      .get<{ editions?: any[]; documents?: any[] }>(`/api/ingest-status/${repo.owner}/${repo.repo}`)
      .then((res) => {
        const rawEditions = res?.editions;
        const titlesMap: Record<string, string[]> = {};
        if (Array.isArray(rawEditions)) {
          for (const e of rawEditions) {
            if (Array.isArray(e?.chapterTitles) && e.chapterTitles.length > 0) {
              titlesMap[e.edition ?? ''] = e.chapterTitles.filter(
                (t: unknown): t is string => typeof t === 'string' && t.trim().length > 0,
              );
            }
          }
        }
        const docTitles = Array.isArray(res?.documents)
          ? res.documents
              .map((d: any) => (typeof d?.title === 'string' ? d.title.trim() : ''))
              .filter(Boolean)
          : [];
        const baseKey = repo.edition ?? '';
        if ((!titlesMap[baseKey] || titlesMap[baseKey].length === 0) && docTitles.length > 0) {
          titlesMap[baseKey] = docTitles;
        }
        if (Object.keys(titlesMap).length > 0) {
          setLiveTitlesByEdition((prev) => ({ ...prev, ...titlesMap }));
        }

        if (Array.isArray(rawEditions) && rawEditions.length > 0) {
          const baseSeed =
            editions && editions.length > 0 ? editions : repo.editionGroup?.editions || [];
          setLiveEditions((prev) => {
            const seed = prev && prev.length > 0 ? prev : baseSeed;
            return mergeRawEditionsWithBase(rawEditions, seed, repo);
          });
        }
      })
      .catch(ignoreBestEffort);
  }, [repo, editions]);

  const dockTutorials = useTutorialDockStore((s) => s.tutorials);

  React.useEffect(() => {
    if (!open || !repo) return;
    syncLiveEditionsFromServer();
  }, [open, repo, syncLiveEditionsFromServer]);

  React.useEffect(() => {
    if (!open || !repo || typeof window === 'undefined') return;
    const handler = (evt: Event) => {
      const detail = (evt as CustomEvent<{ owner?: string; repo?: string }>).detail;
      if (
        detail?.owner?.toLowerCase() === repo.owner.toLowerCase() &&
        detail?.repo?.toLowerCase() === repo.repo.toLowerCase()
      ) {
        syncLiveEditionsFromServer();
      }
    };
    window.addEventListener(EDITION_CREATED_EVENT, handler);
    return () => window.removeEventListener(EDITION_CREATED_EVENT, handler);
  }, [open, repo, syncLiveEditionsFromServer]);

  const activePollBase =
    liveEditions && liveEditions.length > 0
      ? liveEditions
      : editions && editions.length > 0
        ? editions
        : repo?.editionGroup?.editions;
  const hasPendingCreationInDock = Boolean(
    open &&
      repo &&
      dockTutorials.some(
        (t) =>
          t.isCreating &&
          t.owner.toLowerCase() === repo.owner.toLowerCase() &&
          t.repo.toLowerCase() === repo.repo.toLowerCase(),
      ),
  );
  const hasOngoingTranslation = Boolean(
    open &&
      repo &&
      (hasPendingCreationInDock ||
        activePollBase?.some((e) => {
          const total = e.chapterCount ?? 0;
          const done = e.processedDocsCount ?? 0;
          return (
            total > 0 &&
            done < total &&
            !e.relayEnabled &&
            (done > 0 || isTranslatedEdition(e.repoProfile))
          );
        })),
  );

  React.useEffect(() => {
    if (!hasOngoingTranslation) return;
    const timer = setInterval(() => {
      syncLiveEditionsFromServer();
    }, 4000);
    return () => clearInterval(timer);
  }, [hasOngoingTranslation, syncLiveEditionsFromServer]);

  if (!repo) return null;

  const propEditions = editions && editions.length > 0 ? editions : repo.editionGroup?.editions;
  const savedByIdFromProps = new Map<string, boolean>();
  if (propEditions) {
    for (const e of propEditions) {
      savedByIdFromProps.set(e.id, Boolean(e.isSaved));
    }
  }
  const effectiveEditions =
    liveEditions && liveEditions.length > 0
      ? liveEditions.map((e) => ({
          ...e,
          isSaved: savedByIdFromProps.get(e.id) ?? e.isSaved,
        }))
      : propEditions || editions;

  const isWebDoc = isWebDocRepository(repo);
  const cleanTitle = resolveRepositoryDisplayName(repo);
  const localizedDescription = resolveLocalizedRepoDescription(repo, locale);

  const originUrl = isWebDoc
    ? (repo.repoProfile?.originalUrl || `https://${repo.repo.replace(new RegExp(`^${WEB_DOC_PREFIX}`), '')}`)
    : `https://github.com/${repo.owner}/${repo.repo}`;

  const docSlug = repo.lastReadPath ? repo.lastReadPath.replace(/\.mdx?$/, '') : '';
  const docUrl = `/docs/${repo.owner}/${repo.repo}${docSlug ? '/' + docSlug : ''}`;

  const normalizedRepoCategory = normalizeCategory(repo.category);
  const categoryLabel = getLocalizedCategory(repo.category || '');
  const showCategoryTag = Boolean(repo.category)
    && !UNTAGGED_CATEGORIES.has(normalizedRepoCategory)
    && !isWebDoc;

  const activeKey =
    selectedEditionKey ??
    activeEdition ??
    (repo.edition !== undefined && repo.edition !== null
      ? repo.edition
      : (effectiveEditions && effectiveEditions.length > 0 ? effectiveEditions[0]?.edition : ''));

  const selectedChip =
    effectiveEditions && effectiveEditions.length > 0
      ? (effectiveEditions.find((e) => e.edition === activeKey) ?? effectiveEditions[0])
      : null;
  const isNativeMirror = isNativeWebDocMirror({
    ...repo,
    edition: selectedChip ? selectedChip.edition : repo.edition,
  });

  const commitSha = repo.gitSha || repo.importedSha;
  const repoBranch = repo.branch || ENGINE_CONFIG.defaultBranch;
  const repoCommitSha = commitSha;
  const repoHasUpdate = Boolean(repo.hasUpdate || repo.hasUpstreamUpdate);
  const isCheckingRepo = checkingRepoId === repo.id;

  const effectiveBranch = selectedChip?.branch || repo.branch || ENGINE_CONFIG.defaultBranch;
  const effectiveCommitSha = selectedChip?.gitSha || selectedChip?.importedSha || commitSha;
  const effectiveHasUpdate = Boolean(
    selectedChip ? selectedChip.hasUpdate : repoHasUpdate
  );
  const effectiveDate =
    selectedChip?.updatedAt || selectedChip?.createdAt || repo.updatedAt || repo.createdAt;
  const isCheckingCurrent =
    checkingRepoId === (selectedChip?.id || repo.id);

  const effectiveChapterCount = selectedChip?.chapterCount ?? (repo.chapterCount || repo.processedDocsCount || repo.repoProfile?.pageCount || '—');
  const effectiveProgress = selectedChip ? (selectedChip.progress ?? 0) : (repo.progress || 0);
  const effectiveModels =
    (selectedChip?.transcriptionModels && selectedChip.transcriptionModels.length > 0)
      ? selectedChip.transcriptionModels
      : (repo.transcriptionModels || []);
  const effectiveTokens = selectedChip?.transcriptionTokens ?? repo.transcriptionTokens ?? 0;
  const effectiveDocUrl = selectedChip?.docUrl || docUrl;

  const effectiveEditionLabel = selectedChip
    ? resolveEditionChipDisplayLabel(selectedChip)
    : '';

  const isSelectedFullyTranscribed = selectedChip
    ? (typeof selectedChip.isFullyTranscribed === 'boolean'
        ? selectedChip.isFullyTranscribed
        : (selectedChip.chapterCount > 0 && selectedChip.processedDocsCount >= selectedChip.chapterCount))
    : Boolean(repo.isFullyTranscribed || (repo.chapterCount > 0 && repo.processedDocsCount >= repo.chapterCount));

  const effectiveProcessedDocsCount = selectedChip
    ? (selectedChip.processedDocsCount ?? 0)
    : (repo.processedDocsCount ?? 0);

  const effectiveChapterTotal = typeof effectiveChapterCount === 'number'
    ? effectiveChapterCount
    : (selectedChip?.chapterCount ?? repo.chapterCount ?? 0);

  const effectiveTranscriptionPercent = effectiveChapterTotal > 0
    ? Math.min(100, Math.round((effectiveProcessedDocsCount / effectiveChapterTotal) * 100))
    : 0;

  const effectiveRelay = isSelectedFullyTranscribed
    ? null
    : selectedChip
      ? (selectedChip.relay ?? ((selectedChip.isDefault || selectedChip.id === repo.id) ? (repo.relay ?? null) : null))
      : (!repo.isFullyTranscribed && repo.relay ? repo.relay : null);

  const effectiveRelayEnabled = isSelectedFullyTranscribed
    ? false
    : selectedChip
      ? (selectedChip.relayEnabled ?? ((selectedChip.isDefault || selectedChip.id === repo.id) ? Boolean(repo.relayEnabled) : false))
      : Boolean(repo.relayEnabled);

  const isRelayInProgress = Boolean(
    !isSelectedFullyTranscribed && (effectiveRelayEnabled || effectiveRelay) && effectiveRelay && effectiveRelay.done < effectiveRelay.total
  );

  const effectiveRelayRepo = (!selectedChip || selectedChip.id === repo.id)
    ? {
        ...repo,
        relay: effectiveRelay,
        relayEnabled: effectiveRelayEnabled,
        isFullyTranscribed: isSelectedFullyTranscribed,
      }
    : {
        ...repo,
        id: selectedChip.id,
        edition: selectedChip.edition,
        branch: selectedChip.branch || repo.branch,
        relay: effectiveRelay,
        relayEnabled: effectiveRelayEnabled,
        chapterCount: selectedChip.chapterCount,
        processedDocsCount: selectedChip.processedDocsCount,
        isFullyTranscribed: isSelectedFullyTranscribed,
      };

  const rawStars =
    repo.starCount ??
    repo.stargazersCount ??
    repo.stargazers_count ??
    repo.repoProfile?.starCount ??
    repo.repoProfile?.stargazersCount ??
    repo.repoProfile?.stars ??
    repo.repoProfile?.stargazers_count;

  const isDefaultSelected = !selectedChip || selectedChip.isDefault || selectedChip.id === repo.id;
  const targetEditionKey = selectedChip?.edition ?? repo.edition ?? '';
  const activeReviewPipeline = isSelectedFullyTranscribed
    ? ((selectedChip?.reviewPipeline ?? (isDefaultSelected ? repo.reviewPipeline : null)) as any)
    : null;
  const activeReviewLlm = isSelectedFullyTranscribed
    ? ((localReviewLlm[targetEditionKey] ?? selectedChip?.reviewLlm ?? (isDefaultSelected ? repo.reviewLlm : null)) as any)
    : null;

  const activeReReviewRemaining =
    localReReviewRemaining[targetEditionKey] ??
    selectedChip?.reviewAppealsRemaining ??
    (repo.repoProfile as any)?.reviewAppealsRemaining ??
    3;

  const targetProfile = (
    selectedChip
      ? (selectedChip.repoProfile !== undefined
          ? selectedChip.repoProfile
          : isDefaultSelected
            ? repo.repoProfile
            : undefined)
      : repo.repoProfile
  ) as Record<string, unknown> | undefined;
  const initialHistory = Array.isArray(targetProfile?.reviewHistory) ? (targetProfile.reviewHistory as any[]) : [];
  const activeReviewHistory = localReviewHistory[targetEditionKey] ?? initialHistory;

  const activeChapterTitles =
    (selectedChip?.chapterTitles && selectedChip.chapterTitles.length > 0
      ? selectedChip.chapterTitles
      : undefined) ??
    (liveTitlesByEdition[targetEditionKey] && liveTitlesByEdition[targetEditionKey].length > 0
      ? liveTitlesByEdition[targetEditionKey]
      : undefined) ??
    (isDefaultSelected && repo.chapterTitles && repo.chapterTitles.length > 0
      ? repo.chapterTitles
      : undefined) ??
    [];

  const activeFocus = resolveTutorialFocus({
    repoProfile: targetProfile,
    reviewLlm: activeReviewLlm,
    chapterTitles: activeChapterTitles,
    isWebDoc,
  });
  const formattedFocusSummary = formatFocusText(activeFocus);
  const scopeBadges = buildScopeBadges(activeFocus);

  const handleReReview = async () => {
    if (isReReviewing || activeReReviewRemaining <= 0) return;
    setIsReReviewing(true);
    try {
      const res = await api.post<{
        success: boolean;
        reviewLlm: any;
        reviewAppealsRemaining: number;
        overallScore: number;
        historyItem?: any;
        message: string;
      }>('/api/repos/re-review', {
        repositoryId: selectedChip?.id ?? repo.id,
        owner: repo.owner,
        repo: repo.repo,
        edition: selectedChip?.edition ?? repo.edition ?? '',
      });
      if (res?.reviewLlm) {
        setLocalReviewLlm((prev) => ({ ...prev, [targetEditionKey]: res.reviewLlm }));
        setLocalReReviewRemaining((prev) => ({ ...prev, [targetEditionKey]: res.reviewAppealsRemaining }));
        if (res.historyItem) {
          setLocalReviewHistory((prev) => ({
            ...prev,
            [targetEditionKey]: [res.historyItem, ...(prev[targetEditionKey] || initialHistory)],
          }));
        }
        toastManager.add({ type: 'success', title: res.message || m.tutorial_re_review_success() });
      }
    } catch (err: any) {
      toastManager.add({ type: 'error', title: err?.message || m.tutorial_re_review_failed() });
    } finally {
      setIsReReviewing(false);
    }
  };

  const isMaintainer = Boolean(canManage ?? repo.canManage);
  const handleReReviewClick = () => {
    if (!isMaintainer) {
      toastManager.add({
        type: 'error',
        title: m.tutorial_re_review_permission(),
      });
      return;
    }
    handleReReview();
  };

  const rawLlmScore = activeReviewLlm?.unavailable ? null : (activeReviewLlm?.overallScore as number | null | undefined);
  const normLlmScore = rawLlmScore != null ? (rawLlmScore <= 10 && rawLlmScore > 0 ? Math.round(rawLlmScore * 10) : Math.round(rawLlmScore)) : null;
  const pipeTotal = typeof activeReviewPipeline?.total === 'number' && activeReviewPipeline.total > 0 ? Math.round(activeReviewPipeline.total) : null;
  const activeEditionScore = isSelectedFullyTranscribed
    ? (normLlmScore ?? pipeTotal ?? (isDefaultSelected && typeof repo.recScore === 'number' ? Math.round(repo.recScore) : undefined))
    : undefined;

  const highlight = isSelectedFullyTranscribed ? (activeReviewLlm?.coreHighlight || activeReviewLlm?.summary) : undefined;
  const audience = isSelectedFullyTranscribed ? activeReviewLlm?.targetAudience : undefined;

  const activeTargetIsSaved = selectedChip ? Boolean(selectedChip.isSaved) : Boolean(repo.isSaved);
  const activeTargetLabel = selectedChip
    ? resolveEditionChipDisplayLabel(selectedChip)
    : (effectiveEditionLabel || '');
  const fee = selectedChip ? (selectedChip.shelfFeeEstimate ?? 0) : (repo.shelfFeeEstimate ?? 0);
  const userBalance = userCredits?.creditBalance ?? 0;
  const hasEnoughBalance = userBalance >= fee;
  const gap = Math.max(0, fee - userBalance);
  const remainingChapters = Math.max(
    1,
    (effectiveRelay?.total ?? (typeof effectiveChapterCount === 'number' ? effectiveChapterCount : repo.chapterCount) ?? 1) -
      (effectiveRelay?.done ?? selectedChip?.processedDocsCount ?? repo.processedDocsCount ?? 0)
  );

  const selectEditionKey = (key: string | null) => {
    setSelectedEditionKey(key);
    setShowInsufficientGuidance(false);
    setShowConfirmJoin(false);
  };

  const handleToggleSaveClick = async () => {
    if (!repo || !onToggleSave || activeTargetIsSaved || isSaving || saveLockRef.current) return;
    saveLockRef.current = true;
    setIsSaving(true);
    try {
      const target = selectedChip
        ? { id: selectedChip.id, isSaved: selectedChip.isSaved, edition: selectedChip.edition }
        : undefined;
      await onToggleSave(repo, autoFollow, target);
      if (selectedChip) {
        setLiveEditions((prev) =>
          prev ? prev.map((e) => (e.id === selectedChip.id ? { ...e, isSaved: true } : e)) : prev
        );
      }
    } finally {
      saveLockRef.current = false;
      setIsSaving(false);
    }
  };

  return {
    repo,
    locale,
    activeKey,
    activeFocus,
    liveTitlesByEdition,
    setLiveEditions,
    setLiveTitlesByEdition,
    syncLiveEditionsFromServer,
    saveLockRef,
    setSelectedEditionKey: selectEditionKey,
    trendingRecommendations,
    showInsufficientGuidance,
    setShowInsufficientGuidance,
    showConfirmJoin,
    setShowConfirmJoin,
    autoFollow,
    setAutoFollow,
    isSaving,
    isReReviewing,
    showOutlinePreview,
    setShowOutlinePreview,
    effectiveEditions,
    isWebDoc,
    cleanTitle,
    localizedDescription,
    originUrl,
    docUrl,
    categoryLabel,
    showCategoryTag,
    selectedChip,
    isNativeMirror,
    repoBranch,
    repoCommitSha,
    repoHasUpdate,
    isCheckingRepo,
    effectiveBranch,
    effectiveCommitSha,
    effectiveHasUpdate,
    effectiveDate,
    isCheckingCurrent,
    effectiveChapterCount,
    effectiveProgress,
    effectiveModels,
    effectiveTokens,
    effectiveDocUrl,
    effectiveEditionLabel,
    isSelectedFullyTranscribed,
    effectiveProcessedDocsCount,
    effectiveChapterTotal,
    effectiveTranscriptionPercent,
    effectiveRelay,
    effectiveRelayEnabled,
    isRelayInProgress,
    effectiveRelayRepo,
    rawStars,
    activeReviewPipeline,
    activeReviewLlm,
    activeReReviewRemaining,
    activeReviewHistory,
    activeChapterTitles,
    formattedFocusSummary,
    scopeBadges,
    isMaintainer,
    activeEditionScore,
    highlight,
    audience,
    activeTargetIsSaved,
    activeTargetLabel,
    fee,
    userBalance,
    hasEnoughBalance,
    gap,
    remainingChapters,
    handleReReviewClick,
    handleToggleSaveClick,
  };
}
