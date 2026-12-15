import {
  TIER_LIMITS,
  DEFAULT_TIER,
  TIER_RANK,
  ADMIN_ROLES,
  type GeneratedUserTier,
  type GeneratedTierLimit,
} from '@/lib/generated/contracts';

type UserTier = GeneratedUserTier;
export type PlanTier = UserTier;
type TierLimit = GeneratedTierLimit;

export { TIER_LIMITS };

function isUserTier(value: string): value is UserTier {
  return value in TIER_LIMITS;
}
export const isPlanTier = isUserTier;

export function tierLimitsOf(tier: string | null | undefined): TierLimit {
  const t = tier && isUserTier(tier) ? tier : DEFAULT_TIER;
  return TIER_LIMITS[t];
}

export function isAdminRole(role: string | null | undefined): boolean {
  return !!role && ADMIN_ROLES.has(role);
}

// Authorization checks must inspect role only; commercial billing tier never grants privileges.
export function isPlatformAdmin(role: string | null | undefined): boolean {
  return isAdminRole(role);
}

export function meetsTierRequirement(
  userTier: string | null | undefined,
  requiredTier: string | null | undefined,
  isAdmin = false
): boolean {
  if (isAdmin) return true;
  const required = requiredTier ?? DEFAULT_TIER;
  if (!(required in TIER_RANK)) return true;
  return (TIER_RANK[userTier ?? DEFAULT_TIER] ?? 0) >= TIER_RANK[required];
}
