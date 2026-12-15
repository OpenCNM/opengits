import { z } from 'zod';

export const OFFICIAL_QUEUE_CURATOR_ID = 'system-official-curator';
export const OFFICIAL_QUEUE_CURATOR_EMAIL = 'official-curator@opengits.local';
export const OFFICIAL_QUEUE_CURATOR_NAME = 'OpenGits Official';

export const OFFICIAL_QUEUE_STATUS = {
  WAITING: 'WAITING',
  CANCELLED: 'CANCELLED',
  OUTLINE_RUNNING: 'OUTLINE_RUNNING',
  INGEST_RUNNING: 'INGEST_RUNNING',
  TRANSCRIBING: 'TRANSCRIBING',
  PARTIAL_HOLD: 'PARTIAL_HOLD',
  REJECTED: 'REJECTED',
  COMPLETED: 'COMPLETED',
} as const;

export type OfficialQueueStatus =
  (typeof OFFICIAL_QUEUE_STATUS)[keyof typeof OFFICIAL_QUEUE_STATUS];

export const OFFICIAL_QUEUE_PROCESSING_STATUSES: readonly OfficialQueueStatus[] = [
  OFFICIAL_QUEUE_STATUS.OUTLINE_RUNNING,
  OFFICIAL_QUEUE_STATUS.INGEST_RUNNING,
  OFFICIAL_QUEUE_STATUS.TRANSCRIBING,
  OFFICIAL_QUEUE_STATUS.PARTIAL_HOLD,
];

export const FREE_QUEUE_DIRECTIONS = [
  'overview',
  'standard',
  'deep',
  'cheatsheet',
  'custom',
] as const;

export type FreeQueueDirectionKey = (typeof FREE_QUEUE_DIRECTIONS)[number];

export const FREE_QUEUE_CUSTOM_PROMPT_MAX_CHARS = 500;
export const FREE_QUEUE_PREFIX_MAX_CHARS = 200;

export const SubmitFreeQueueSchema = z
  .object({
    repoUrl: z.string().trim().min(1, '请输入 GitHub 仓库地址').max(500),
    targetLanguage: z.string().trim().min(2).max(20).default('zh-CN'),
    directionKey: z.enum(FREE_QUEUE_DIRECTIONS).default('standard'),
    customPrompt: z
      .string()
      .max(FREE_QUEUE_CUSTOM_PROMPT_MAX_CHARS, '自定义角度最多 500 字')
      .optional()
      .default(''),
    prefixFilter: z
      .string()
      .max(FREE_QUEUE_PREFIX_MAX_CHARS, '子目录路径过长')
      .optional()
      .default(''),
  })
  .superRefine((val, ctx) => {
    if (val.directionKey === 'custom' && !val.customPrompt.trim()) {
      ctx.addIssue({
        code: z.ZodIssueCode.custom,
        path: ['customPrompt'],
        message: '选择“自定义角度”时请填写你希望聚焦的教程方向',
      });
    }
  });

export type SubmitFreeQueueInput = z.infer<typeof SubmitFreeQueueSchema>;

export interface FreeQueueRequesterSummary {
  id: string;
  name: string | null;
  image: string | null;
}

export interface FreeQueueItemDTO {
  id: string;
  owner: string;
  repo: string;
  branch: string;
  prefixFilter: string;
  targetLanguage: string;
  directionKey: FreeQueueDirectionKey;
  teachingDepth: string;
  transcriptionPreset: string;
  customPrompt: string;
  starCount: number;
  description: string | null;
  descriptionZh: string | null;
  descriptionEn: string | null;
  voteCount: number;
  status: OfficialQueueStatus;
  rank: number | null;
  isTopCandidate: boolean;
  hasVoted: boolean;
  isMine: boolean;
  isOfficial: boolean;
  canWithdraw: boolean;
  progressStep: string | null;
  processedChapters: number;
  totalChapters: number;
  outlineAttempts: number;
  healerAttempts: number;
  lastError: string | null;
  batchDate: string | null;
  docUrl: string | null;
  requester: FreeQueueRequesterSummary;
  createdAt: string;
  claimedAt: string | null;
  finishedAt: string | null;
}

export interface FreeQueueQuotaDTO {
  usedToday: number;
  limitPerDay: number;
  canSubmitToday: boolean;
  activeMyRequestId: string | null;
}

export interface FreeQueueScheduleDTO {
  nextRunAt: string;
  remainingMs: number;
  batchSize: number;
  pickHour: number;
  timezone: 'Asia/Shanghai';
}

export interface FreeQueueBoardDTO {
  waiting: FreeQueueItemDTO[];
  processing: FreeQueueItemDTO[];
  completed: FreeQueueItemDTO[];
  waitingCount: number;
  processingCount: number;
  completedCount: number;
  quota: FreeQueueQuotaDTO;
  schedule: FreeQueueScheduleDTO;
}

export interface SubmitFreeQueueResponseDTO {
  action: 'created' | 'coalesced';
  voteAdded: boolean;
  item: FreeQueueItemDTO;
  quota: FreeQueueQuotaDTO;
}

export interface ToggleFreeQueueVoteResponseDTO {
  requestId: string;
  hasVoted: boolean;
  voteCount: number;
}

export interface WithdrawFreeQueueResponseDTO {
  requestId: string;
  status: OfficialQueueStatus;
  quota: FreeQueueQuotaDTO;
}
