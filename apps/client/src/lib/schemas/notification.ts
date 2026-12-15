import { z } from 'zod';
import { NOTIFICATION_TYPE } from '@/lib/generated/contracts';

export const NOTIFICATION_TYPES = NOTIFICATION_TYPE;

export type NotificationType = (typeof NOTIFICATION_TYPES)[keyof typeof NOTIFICATION_TYPES];

export const NotificationItemSchema = z.object({
  id: z.string(),
  type: z.string(),
  title: z.string(),
  body: z.string().nullable(),
  payload: z.unknown().nullable(),
  readAt: z.date().nullable(),
  createdAt: z.date(),
});

export type NotificationItem = z.infer<typeof NotificationItemSchema>;

export const MarkNotificationsReadSchema = z.object({
  ids: z.array(z.string()).optional(),
  all: z.boolean().optional(),
});

export type MarkNotificationsReadInput = z.infer<typeof MarkNotificationsReadSchema>;
