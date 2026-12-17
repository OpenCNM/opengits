import { z } from 'zod';
import { IMPORT_JOB_STATUS, type ImportJobStatus } from '@/lib/generated/contracts';

export { IMPORT_JOB_STATUS, type ImportJobStatus };

export function isTerminalJobStatus(status: string): boolean {
  return status === IMPORT_JOB_STATUS.COMPLETED || status === IMPORT_JOB_STATUS.FAILED;
}

export const IMPORT_JOB_EVENT_TYPES = ['log', 'done', 'error'] as const;

export const ImportJobEventSchema = z.object({
  seq: z.number().int().nonnegative(),
  type: z.enum(IMPORT_JOB_EVENT_TYPES),
  payload: z.record(z.string(), z.unknown()).nullable().optional(),
  createdAt: z.string(),
});

export const ImportJobSnapshotSchema = z.object({
  job: z.object({
    id: z.string(),
    owner: z.string(),
    repo: z.string(),
    branch: z.string(),
    edition: z.string(),
    status: z.string(),
    error: z.string().nullable(),
    finishedAt: z.string().nullable(),
    lastSeq: z.number().int(),
    progressInfo: z.record(z.string(), z.unknown()).nullable().optional(),
  }),
  events: z.array(ImportJobEventSchema),
  queuePosition: z.number().int().nonnegative().nullable().optional(),
});

export type ImportJobEventDTO = z.infer<typeof ImportJobEventSchema>;
export type ImportJobSnapshotDTO = z.infer<typeof ImportJobSnapshotSchema>;

export const ImportJobCreatedSchema = z.object({
  jobId: z.string(),
});

export const ImportPublicationIntentSchema = z.object({
  kind: z.enum(['repo', 'web-doc', 'web-sync']).optional(),
  publishRequested: z.boolean().default(false),
});

export const MacroTopologyNodeSchema = z.object({
  id: z.string().min(1),
  path: z.string(),
  name: z.string(),
  subtitle: z.string().optional(),
  role: z.string().optional(),
  fileCount: z.number().finite().nonnegative(),
  loc: z.number().finite().nonnegative(),
  hotness: z.number().finite().nonnegative(),
  topExports: z
    .array(z.string())
    .nullable()
    .transform((val) => val ?? undefined)
    .optional(),
  primaryLang: z.string().optional(),
});

export const MacroTopologyEdgeSchema = z.object({
  from: z.string().min(1),
  to: z.string().min(1),
  weight: z.number().finite().nonnegative(),
  symbols: z
    .array(z.string())
    .nullable()
    .transform((val) => val ?? undefined)
    .optional(),
  label: z.string().optional(),
});

export const MacroTopologySchema = z
  .object({
    scope: z.string().optional().default(''),
    scale: z.number().int().nonnegative().optional().default(1),
    strategy: z.string().optional().default(''),
    nodes: z
      .array(MacroTopologyNodeSchema)
      .nullable()
      .optional()
      .transform((val) => val ?? []),
    edges: z
      .array(MacroTopologyEdgeSchema)
      .nullable()
      .optional()
      .transform((val) => val ?? []),
    rawMermaid: z.string().optional().default(''),
    mermaid: z.string().optional().default(''),
    summary: z.string().optional(),
  })
  .refine(
    (mt) => mt.nodes.length > 0 || mt.mermaid.trim().length > 0 || mt.rawMermaid.trim().length > 0,
    { message: 'macroTopology must include nodes or mermaid content' }
  );

export type MacroTopologyNodeDTO = z.infer<typeof MacroTopologyNodeSchema>;
export type MacroTopologyEdgeDTO = z.infer<typeof MacroTopologyEdgeSchema>;
export type MacroTopologyDTO = z.infer<typeof MacroTopologySchema>;

export function parseMacroTopologyInput(
  raw: unknown
): { ok: true; data: MacroTopologyDTO | undefined } | { ok: false; detail: string } {
  if (raw === undefined || raw === null) {
    return { ok: true, data: undefined };
  }
  const parsed = MacroTopologySchema.safeParse(raw);
  if (!parsed.success) {
    return {
      ok: false,
      detail: `Invalid macroTopology: ${parsed.error.issues[0]?.message ?? 'malformed object'}`,
    };
  }
  return { ok: true, data: parsed.data };
}
