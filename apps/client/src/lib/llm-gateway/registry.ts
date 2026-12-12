import type { LlmGatewayPurpose } from './types';
import { PEDAGOGY_AND_TRANSCRIPTION_PURPOSES } from './purposes-pedagogy';
import { OUTLINE_PURPOSES } from './purposes-outline';
import { WEBDOC_AND_DIAGRAM_PURPOSES } from './purposes-webdoc-and-diagrams';

// Wire sends purpose + variables + userId only; web owns prompts and Zod schemas as SSOT to prevent drift and prompt leakage.
const PURPOSES: Record<string, LlmGatewayPurpose> = {
  ...PEDAGOGY_AND_TRANSCRIPTION_PURPOSES,
  ...OUTLINE_PURPOSES,
  ...WEBDOC_AND_DIAGRAM_PURPOSES,
};

export function lookupLlmPurpose(purpose: string): LlmGatewayPurpose | null {
  return PURPOSES[purpose] ?? null;
}

export function registeredLlmPurposes(): string[] {
  return Object.keys(PURPOSES);
}

export type {
  MetaBriefState,
  MetaBriefInjection,
  MetaCompilerSpec,
  LlmGatewayPurpose,
  TeachingDepth,
} from './types';

export {
  teachingBriefSchema,
  normalizeTeachingBrief,
  parseSlotMenu,
  renderLessonPlan,
  curriculumBlueprintSchema,
  formatCurriculumBlueprint,
  type TeachingBriefStep,
  type TeachingBrief,
  type CurriculumBlueprint,
} from './meta-briefs';

export { conceptEdgesSchema } from './purposes-pedagogy';
