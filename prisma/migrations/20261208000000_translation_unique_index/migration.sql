ALTER TABLE "Repository" ADD COLUMN IF NOT EXISTS "translationRootId" TEXT;
ALTER TABLE "Repository" ADD COLUMN IF NOT EXISTS "targetLanguage" TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS "idx_repository_translation_root_lang"
  ON "Repository" ("translationRootId", "targetLanguage")
  WHERE "translationRootId" IS NOT NULL;
