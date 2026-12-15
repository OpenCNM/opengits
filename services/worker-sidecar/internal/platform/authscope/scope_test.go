package authscope

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsPlatformAdminAndCanMutateRepo(t *testing.T) {
	t.Run("subscription tiers never grant admin access", func(t *testing.T) {
		tests := []struct {
			name string
			role string
			want bool
		}{
			{name: "ADMIN allowed", role: "ADMIN", want: true},
			{name: "SUPER_ADMIN allowed", role: "SUPER_ADMIN", want: true},
			{name: "USER denied", role: "USER", want: false},
			{name: "ENTERPRISE string denied", role: "ENTERPRISE", want: false},
			{name: "empty denied", role: "", want: false},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				assert.Equal(t, tc.want, IsPlatformAdmin(tc.role))
			})
		}
	})

	t.Run("repo mutation ownership matrix", func(t *testing.T) {
		tests := []struct {
			name             string
			actorUserID      string
			role             string
			hasImporter      bool
			earliestImporter string
			isPublic         bool
			isSoleOwner      bool
			want             bool
		}{
			{
				name:             "anonymous denied",
				actorUserID:      "",
				role:             "ADMIN",
				hasImporter:      true,
				earliestImporter: "u1",
				isPublic:         true,
				want:             false,
			},
			{
				name:             "non-importer member on public repo denied",
				actorUserID:      "u2",
				role:             "USER",
				hasImporter:      true,
				earliestImporter: "u1",
				isPublic:         true,
				isSoleOwner:      true,
				want:             false,
			},
			{
				name:             "earliest importer on public repo allowed",
				actorUserID:      "u1",
				role:             "USER",
				hasImporter:      true,
				earliestImporter: "u1",
				isPublic:         true,
				want:             true,
			},
			{
				name:        "non-importer without import record on public repo denied",
				actorUserID: "u1",
				role:        "USER",
				hasImporter: false,
				isPublic:    true,
				isSoleOwner: true,
				want:        false,
			},
			{
				name:        "sole personal owner on private repo without import record allowed",
				actorUserID: "u1",
				role:        "USER",
				hasImporter: false,
				isPublic:    false,
				isSoleOwner: true,
				want:        true,
			},
			{
				name:        "shared private repo without import record denied",
				actorUserID: "u1",
				role:        "USER",
				hasImporter: false,
				isPublic:    false,
				isSoleOwner: false,
				want:        false,
			},
			{
				name:             "platform admin override allowed",
				actorUserID:      "admin-1",
				role:             "SUPER_ADMIN",
				hasImporter:      true,
				earliestImporter: "u1",
				isPublic:         false,
				want:             true,
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got := CanMutateRepo(
					tc.actorUserID,
					tc.role,
					tc.hasImporter,
					tc.earliestImporter,
					tc.isPublic,
					tc.isSoleOwner,
				)
				assert.Equal(t, tc.want, got)
			})
		}
	})
}
