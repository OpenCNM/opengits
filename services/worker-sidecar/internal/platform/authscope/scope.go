package authscope

import (
	"strings"

	"github.com/opengits/worker-sidecar/internal/platform/contracts"
)

// AccessScope carries the caller's verified identity into Go data-plane stores
// so every read query enforces Repository visibility in SQL rather than trusting upstream pre-checks.
type AccessScope struct {
	ViewerUserID *string `json:"viewerUserId,omitempty"`
}

// FromPtr constructs an AccessScope from an optional userId pointer, treating blank strings as anonymous.
func FromPtr(userID *string) AccessScope {
	if userID == nil {
		return AccessScope{}
	}
	trimmed := strings.TrimSpace(*userID)
	if trimmed == "" {
		return AccessScope{}
	}
	return AccessScope{ViewerUserID: &trimmed}
}

// Resolve merges an explicit AccessScope with a fallback userId field.
func Resolve(scope *AccessScope, fallbackUserID *string) AccessScope {
	if scope != nil {
		if normalized := FromPtr(scope.ViewerUserID); normalized.ViewerUserID != nil {
			return normalized
		}
	}
	return FromPtr(fallbackUserID)
}

// ViewerID returns the trimmed viewer userId, or "" for anonymous access.
func (s AccessScope) ViewerID() string {
	if s.ViewerUserID == nil {
		return ""
	}
	return strings.TrimSpace(*s.ViewerUserID)
}

// IsPlatformAdmin reports whether role grants platform-wide administrative privilege.
// Subscription tiers (e.g. ENTERPRISE) never grant administrative bypass.
func IsPlatformAdmin(role string) bool {
	return contracts.IsAdminRole(role)
}

// CanMutateRepo mirrors TS verifyRepoMutationAccess so Go write routes enforce the same ownership contract.
func CanMutateRepo(actorUserID, role string, hasImporter bool, earliestImporterUserID string, isPublic, isSolePersonalOwner bool) bool {
	actor := strings.TrimSpace(actorUserID)
	if actor == "" {
		return false
	}
	if IsPlatformAdmin(role) {
		return true
	}
	if hasImporter {
		return earliestImporterUserID == actor
	}
	if isPublic {
		return false
	}
	return isSolePersonalOwner
}
