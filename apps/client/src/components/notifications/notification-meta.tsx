import * as m from '@/paraglide/messages';
import {
  Bell,
  Gift,
  Award,
  GitMerge,
  FileText,
  Trophy,
  RefreshCw,
  Sparkles,
  BookOpen,
  Globe,
  AlertCircle,
  XCircle,
} from 'lucide-react';
import { NOTIFICATION_TYPES, type NotificationItem } from '@/lib/schemas/notification';

export interface NotificationPayload {
  owner?: string;
  repo?: string;
  path?: string;
  amount?: number;
  jobId?: string;
  reason?: string;
  error?: string;
  [key: string]: unknown;
}

const WARNING_NOTIFICATION_TYPES: ReadonlySet<string> = new Set([
  NOTIFICATION_TYPES.TRANSCRIPTION_FAILED,
  NOTIFICATION_TYPES.TUTORIAL_REJECTED,
]);

export function isWarningNotificationType(type: string): boolean {
  return WARNING_NOTIFICATION_TYPES.has(type);
}

export function notificationHref(item: NotificationItem): string | null {
  const payload = item.payload as NotificationPayload | null;
  if (!payload?.owner || !payload?.repo) return null;

  if (item.type === NOTIFICATION_TYPES.OFFICIAL_QUEUE_COMPLETED) {
    const edition = typeof payload.edition === 'string' && payload.edition.trim() ? payload.edition.trim() : '';
    return `/docs/${payload.owner}/${payload.repo}${edition ? `?edition=${encodeURIComponent(edition)}` : ''}`;
  }

  if (item.type === NOTIFICATION_TYPES.TUTORIAL_PUBLISHED) {
    const qParam = encodeURIComponent(payload.repo);
    const highlightParam = encodeURIComponent(`${payload.owner}/${payload.repo}`);
    return `/?q=${qParam}&highlight=${highlightParam}`;
  }

  const rawPath = (payload.path || payload.docPath) as string | undefined;
  if (rawPath && typeof rawPath === 'string' && rawPath.trim()) {
    const cleanPath = rawPath.replace(/^\/+/, '');
    const slug = cleanPath.replace(/\.(md|mdx|markdown)$/i, '');
    if (slug) {
      return `/docs/${payload.owner}/${payload.repo}/${slug}`;
    }
  }
  return `/docs/${payload.owner}/${payload.repo}`;
}

export function getNotificationMeta(type: string): { label: string; icon: React.ReactNode; isWarning: boolean } {
  const isWarning = isWarningNotificationType(type);
  switch (type) {
    case NOTIFICATION_TYPES.OFFICIAL_QUEUE_COMPLETED:
      return {
        label: m.notification_type_official_queue_completed(),
        icon: <Sparkles className="w-3.5 h-3.5 text-theme-primary" />,
        isWarning,
      };
    case NOTIFICATION_TYPES.TUTORIAL_PUBLISHED:
      return {
        label: m.notification_type_tutorial_published(),
        icon: <Globe className="w-3.5 h-3.5 text-theme-primary" />,
        isWarning,
      };
    case 'publish_gift':
      return {
        label: m.notification_type_publish_gift(),
        icon: <Gift className="w-3.5 h-3.5 text-theme-primary" />,
        isWarning,
      };
    case NOTIFICATION_TYPES.TRANSCRIPTION_REWARD:
      return {
        label: m.notification_type_transcription_reward(),
        icon: <Award className="w-3.5 h-3.5 text-theme-primary" />,
        isWarning,
      };
    case NOTIFICATION_TYPES.RELAY_OPEN:
      return {
        label: m.notification_type_relay_open(),
        icon: <GitMerge className="w-3.5 h-3.5 text-theme-primary" />,
        isWarning,
      };
    case NOTIFICATION_TYPES.CHAPTER_TRIAL_OPEN:
      return {
        label: m.notification_type_chapter_trial_open(),
        icon: <FileText className="w-3.5 h-3.5 text-theme-primary" />,
        isWarning,
      };
    case NOTIFICATION_TYPES.VERSION_WON:
      return {
        label: m.notification_type_version_won(),
        icon: <Trophy className="w-3.5 h-3.5 text-theme-primary" />,
        isWarning,
      };
    case 'version_displaced':
      return {
        label: m.notification_type_version_displaced(),
        icon: <RefreshCw className="w-3.5 h-3.5 text-theme-muted" />,
        isWarning,
      };
    case NOTIFICATION_TYPES.AUTO_SYNC_APPLIED:
      return {
        label: m.auto_sync_label(),
        icon: <Sparkles className="w-3.5 h-3.5 text-theme-primary" />,
        isWarning,
      };
    case NOTIFICATION_TYPES.TRANSCRIPTION_DONE:
    case 'tutorial_transcription_done':
      return {
        label: m.notification_type_tutorial_transcription_done(),
        icon: <BookOpen className="w-3.5 h-3.5 text-theme-primary" />,
        isWarning,
      };
    case NOTIFICATION_TYPES.TRANSCRIPTION_FAILED:
      return {
        label: m.notification_type_transcription_failed(),
        icon: <AlertCircle className="w-3.5 h-3.5 text-destructive" />,
        isWarning,
      };
    case NOTIFICATION_TYPES.TUTORIAL_REJECTED:
      return {
        label: m.notification_type_tutorial_rejected(),
        icon: <XCircle className="w-3.5 h-3.5 text-destructive" />,
        isWarning,
      };
    default:
      return {
        label: m.notifications_title(),
        icon: <Bell className="w-3.5 h-3.5 text-theme-muted" />,
        isWarning,
      };
  }
}
