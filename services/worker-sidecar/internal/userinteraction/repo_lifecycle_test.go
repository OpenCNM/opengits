package userinteraction

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateRepoTransition(t *testing.T) {
	cases := []struct {
		name      string
		event     RepoLifecycleEvent
		snapshot  RepoLifecycleSnapshot
		wantErr   error
		wantAny   bool
		wantClear bool
	}{
		{
			name:  "unpublish public repo clears relayNotifiedAt",
			event: RepoEventUnpublish,
			snapshot: RepoLifecycleSnapshot{
				IsPublic:     true,
				ReviewStatus: "APPROVED",
			},
			wantClear: true,
		},
		{
			name:  "unpublish private repo rejected",
			event: RepoEventUnpublish,
			snapshot: RepoLifecycleSnapshot{
				IsPublic: false,
			},
			wantAny: true,
		},
		{
			name:  "promote approved public custom edition succeeds",
			event: RepoEventPromoteDefault,
			snapshot: RepoLifecycleSnapshot{
				Edition:      "deep-dive",
				IsPublic:     true,
				ReviewStatus: "APPROVED",
				ReviewLlm:    []byte(`{"safetyFlag":false}`),
				RepoProfile:  []byte(`{"licenseBlocked":false}`),
			},
		},
		{
			name:  "promote unpublished edition rejected",
			event: RepoEventPromoteDefault,
			snapshot: RepoLifecycleSnapshot{
				Edition:      "deep-dive",
				IsPublic:     false,
				ReviewStatus: "APPROVED",
			},
			wantErr: ErrPromoteNotApproved,
		},
		{
			name:  "promote safety-flagged edition rejected",
			event: RepoEventPromoteDefault,
			snapshot: RepoLifecycleSnapshot{
				Edition:      "deep-dive",
				IsPublic:     true,
				ReviewStatus: "APPROVED",
				ReviewLlm:    []byte(`{"safetyFlag":true}`),
			},
			wantErr: ErrPromoteSafetyFlagged,
		},
		{
			name:  "promote license-blocked edition rejected",
			event: RepoEventPromoteDefault,
			snapshot: RepoLifecycleSnapshot{
				Edition:      "deep-dive",
				IsPublic:     true,
				ReviewStatus: "APPROVED",
				RepoProfile:  []byte(`{"licenseBlocked":true}`),
			},
			wantErr: ErrPromoteLicenseBlocked,
		},
		{
			name:  "safety demote always clears publishedAt and relayNotifiedAt",
			event: RepoEventSafetyDemote,
			snapshot: RepoLifecycleSnapshot{
				IsPublic:     true,
				ReviewStatus: "APPROVED",
			},
			wantClear: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := ValidateRepoTransition(tc.event, tc.snapshot)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			if tc.wantAny {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantClear, spec.ClearRelayNotifiedAt)
		})
	}
}
