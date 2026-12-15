import { defineRoute, ok } from '@/lib/api/server/define-route';
import { ApiError } from '@/lib/api/server/api-error';
import { verifyDocumentMutationAccess } from '@/lib/auth-utils';
import { enqueueTranscription } from '@/lib/transcription-queue';

export const POST = defineRoute<{ documentId: string }>({
  scope: 'POST /api/transcription/[documentId]/resume',
  auth: 'user',
  capability: 'doc:write',
  handler: async ({ params, userId }) => {
    const auth = await verifyDocumentMutationAccess(params.documentId, userId);
    if (!auth.found) {
      throw ApiError.notFound('Document not found', { code: 'DOCUMENT_NOT_FOUND' });
    }
    if (!auth.allowed) {
      throw ApiError.forbidden('Insufficient permissions', { code: 'FORBIDDEN' });
    }

    const result = await enqueueTranscription(params.documentId, userId);
    return ok({ result });
  },
});
