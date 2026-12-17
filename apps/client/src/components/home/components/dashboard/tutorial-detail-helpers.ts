import type { DisplayRepo, EditionChip } from '@/lib/home-data';
import type { EditionSaveTarget } from '@/lib/home/shelf-projection';
import type { RepoScoreRadarScopeBadge } from '@/components/repo/RepoScoreRadar';
import type { TutorialFocusProjection } from '@/lib/tutorial-focus';
import { ENGINE_CONFIG } from '@/lib/config';
import * as m from '@/paraglide/messages';

export interface TutorialDetailDialogProps {
  repo: DisplayRepo | null;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  editions?: EditionChip[];
  activeEdition?: string;
  onEditionSavedChange?: (chip: EditionChip, isSaved: boolean) => void;
  onCreateEdition?: (owner: string, repo: string) => void;
  onDeleted?: (chipId: string) => void;
  onPromoted?: (chip: EditionChip) => void;
  canManage?: boolean;
  onCheckUpdate?: (repo: DisplayRepo, targetEdition?: EditionChip) => Promise<void> | void;
  checkingRepoId?: string | null;
  onOpenUpdateDialog?: (target: { owner: string; repo: string; branch?: string; edition?: string }) => void;
  onOpenRelayWorkbench?: (repo: DisplayRepo) => void;
  onToggleSave?: (
    repo: DisplayRepo,
    autoFollow?: boolean,
    targetEdition?: EditionSaveTarget
  ) => Promise<void> | void;
  onToggleFavorite?: (repo: DisplayRepo) => Promise<void> | void;
  onStartImport?: (url?: string) => void;
  onSelectTab?: (tab: 'all' | 'trending' | 'review' | 'favorites') => void;
  onSearchTag?: (tag: string) => void;
}

export function formatDate(dateValue?: Date | string | null): string {
  if (!dateValue) return '—';
  const d = new Date(dateValue);
  if (isNaN(d.getTime())) return '—';
  return d.toISOString().slice(0, 10);
}

export function formatFocusText(focus: TutorialFocusProjection): string | undefined {
  if (focus.focusSummary) return focus.focusSummary;
  if (!focus.backbonePreview) return undefined;
  const joined = focus.backbonePreview.titles.join(' → ');
  if (focus.backbonePreview.totalCount > focus.backbonePreview.titles.length) {
    return m.tutorial_focus_backbone_more({
      titles: joined,
      count: focus.backbonePreview.totalCount,
    });
  }
  return m.tutorial_focus_backbone_all({ titles: joined });
}

export function resolveScopeBadge(focus: TutorialFocusProjection): RepoScoreRadarScopeBadge | null {
  if (focus.scopeKind === 'web_doc') return null;
  if (focus.scopeKind === 'thematic') {
    // Only show a scope pill when a concrete subdirectory path was scoped; bare "专题定制" is redundant
    // with the style spectrum and custom-angle section directly below.
    if (!focus.scopePath) return null;
    return {
      key: 'scope',
      label: m.tutorial_scope_thematic_path({ path: focus.scopePath }),
      highlight: true,
    };
  }
  if (focus.scopeKind === 'subdir' && focus.scopePath) {
    return {
      key: 'scope',
      label: m.tutorial_scope_subdir({ path: focus.scopePath }),
      highlight: true,
    };
  }
  return {
    key: 'scope',
    label: m.tutorial_scope_full_repo(),
  };
}

export function buildScopeBadges(focus: TutorialFocusProjection): RepoScoreRadarScopeBadge[] {
  if (focus.scopeKind === 'web_doc') return [];
  const scopeBadge = resolveScopeBadge(focus);

  let perspectiveBadge: RepoScoreRadarScopeBadge;
  if (focus.presetKey === 'analogy') {
    perspectiveBadge = { key: 'perspective', label: m.tutorial_perspective_analogy(), highlight: true };
  } else if (focus.presetKey === 'cheatsheet') {
    perspectiveBadge = { key: 'perspective', label: m.tutorial_perspective_cheatsheet(), highlight: true };
  } else if (focus.presetKey === 'faithful') {
    perspectiveBadge = { key: 'perspective', label: m.tutorial_perspective_faithful() };
  } else if (focus.depthKey === 'deep') {
    perspectiveBadge = { key: 'perspective', label: m.tutorial_perspective_deep(), highlight: true };
  } else if (focus.depthKey === 'overview') {
    perspectiveBadge = { key: 'perspective', label: m.tutorial_perspective_overview() };
  } else {
    perspectiveBadge = { key: 'perspective', label: m.tutorial_perspective_standard() };
  }

  return scopeBadge ? [scopeBadge, perspectiveBadge] : [perspectiveBadge];
}

export function mergeRawEditionsWithBase(
  rawEditions: any[],
  baseList: EditionChip[],
  repo: DisplayRepo,
): EditionChip[] {
  const byId = new Map(baseList.map((e) => [e.id, e]));
  const byEdition = new Map(baseList.map((e) => [e.edition ?? '', e]));
  return rawEditions.map((e) => {
    const prev = byId.get(e.id) ?? byEdition.get(e.edition ?? '');
    const chapterCount = e.chapterCount ?? prev?.chapterCount ?? (repo.chapterCount || 0);
    const processedDocsCount =
      e.processedDocsCount ?? prev?.processedDocsCount ?? (repo.processedDocsCount || 0);
    return {
      id: e.id,
      edition: e.edition ?? '',
      label:
        e.label ||
        prev?.label ||
        (e.edition ? `${m.edition_label_custom()} ${e.edition}` : m.edition_label_standard()),
      presetId: e.presetId ?? prev?.presetId ?? null,
      isDefault: Boolean(e.isDefault || !e.edition),
      isSaved: prev?.isSaved ?? e.isSaved ?? false,
      branch: e.branch || prev?.branch || repo.branch || ENGINE_CONFIG.defaultBranch,
      docUrl:
        prev?.docUrl ||
        `/docs/${repo.owner}/${repo.repo}${e.edition ? `?edition=${encodeURIComponent(e.edition)}` : ''}`,
      transcriptionModels: e.transcriptionModels || prev?.transcriptionModels || [],
      transcriptionTokens: prev?.transcriptionTokens ?? e.transcriptionTokens,
      chapterCount,
      processedDocsCount,
      progress: prev?.progress ?? e.progress ?? 0,
      shelfFeeEstimate: prev?.shelfFeeEstimate ?? e.shelfFeeEstimate,
      gitSha: prev?.gitSha ?? e.gitSha,
      importedSha: prev?.importedSha ?? e.importedSha,
      hasUpdate: prev?.hasUpdate ?? e.hasUpdate,
      canManage: prev?.canManage ?? e.canManage,
      createdAt: e.createdAt ?? prev?.createdAt,
      updatedAt: e.updatedAt ?? prev?.updatedAt,
      relayEnabled: e.relayEnabled ?? prev?.relayEnabled ?? false,
      isFullyTranscribed:
        e.isFullyTranscribed ?? (chapterCount > 0 && processedDocsCount >= chapterCount),
      relay: e.relay ?? prev?.relay ?? null,
      reviewPipeline: e.reviewPipeline ?? prev?.reviewPipeline ?? null,
      reviewLlm: e.reviewLlm ?? prev?.reviewLlm ?? null,
      reviewAppealsRemaining: e.reviewAppealsRemaining ?? prev?.reviewAppealsRemaining ?? 3,
      repoProfile: e.repoProfile ?? prev?.repoProfile ?? null,
      chapterTitles:
        Array.isArray(e.chapterTitles) && e.chapterTitles.length > 0
          ? e.chapterTitles
          : (prev?.chapterTitles ?? []),
    };
  });
}
