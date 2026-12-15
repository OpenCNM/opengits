-- Speed up MCP document-scoped concept lookups (buildGraphPositionText) and
-- trigram-indexed concept enrichment matching without sequential table scans.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE INDEX IF NOT EXISTS "TutorialConceptNode_repositoryId_documentId_idx"
  ON "TutorialConceptNode"("repositoryId", "documentId");

CREATE INDEX IF NOT EXISTS "TutorialConceptNode_conceptName_trgm_idx"
  ON "TutorialConceptNode" USING GIN ("conceptName" gin_trgm_ops);

CREATE INDEX IF NOT EXISTS "TutorialConceptNode_canonicalName_trgm_idx"
  ON "TutorialConceptNode" USING GIN ("canonicalName" gin_trgm_ops);

CREATE INDEX IF NOT EXISTS "TutorialConceptNode_summary_trgm_idx"
  ON "TutorialConceptNode" USING GIN ("summary" gin_trgm_ops);
