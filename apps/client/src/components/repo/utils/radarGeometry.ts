import * as m from '@/paraglide/messages';

export interface RadarAxis {
  key: string;
  label: string;
  description: string;
  comment?: string;
  value: number | null;
  direction?: 'north' | 'east' | 'south' | 'west';
}

export const AXES_ORDER = [
  'depth',
  'codeFidelity',
  'pedagogy',
  'coverage',
] as const;

export type AxisKey = (typeof AXES_ORDER)[number];

export function getAxisConfig(): Record<
  AxisKey,
  { label: string; description: string; direction: 'north' | 'east' | 'south' | 'west' }
> {
  return {
    depth: {
      label: m.radar_axis_depth(),
      description: m.radar_axis_depth_desc(),
      direction: 'north',
    },
    codeFidelity: {
      label: m.radar_axis_code_fidelity(),
      description: m.radar_axis_code_fidelity_desc(),
      direction: 'east',
    },
    pedagogy: {
      label: m.radar_axis_pedagogy(),
      description: m.radar_axis_pedagogy_desc(),
      direction: 'south',
    },
    coverage: {
      label: m.radar_axis_coverage(),
      description: m.radar_axis_coverage_desc(),
      direction: 'west',
    },
  };
}
