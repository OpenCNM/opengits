package userinteraction

import (
	"encoding/json"
	"errors"
	"strings"
)

// RepoLifecycleEvent enumerates all authoritative Repository visibility/review state transitions.
type RepoLifecycleEvent string

const (
	RepoEventPublish        RepoLifecycleEvent = "PUBLISH"
	RepoEventUnpublish      RepoLifecycleEvent = "UNPUBLISH"
	RepoEventPromoteDefault RepoLifecycleEvent = "PROMOTE_DEFAULT"
	RepoEventSafetyDemote   RepoLifecycleEvent = "SAFETY_DEMOTE"
)

// RepoLifecycleSnapshot captures the minimal persisted state evaluated by transition guards.
type RepoLifecycleSnapshot struct {
	Edition      string
	IsPublic     bool
	ReviewStatus string
	ReviewLlm    []byte
	RepoProfile  []byte
}

// RepoTransitionSpec defines the guard and mandatory side-effect contract for a lifecycle event.
type RepoTransitionSpec struct {
	Event                   RepoLifecycleEvent
	ClearRelayNotifiedAt    bool
	ClearPublishedAt        bool
	ClearUnpublishCooldown  bool
	Guard                   func(s RepoLifecycleSnapshot) error
}

var repoTransitionTable = map[RepoLifecycleEvent]RepoTransitionSpec{
	RepoEventPublish: {
		Event:                  RepoEventPublish,
		ClearUnpublishCooldown: true,
		Guard: func(s RepoLifecycleSnapshot) error {
			return nil
		},
	},
	RepoEventUnpublish: {
		Event:                  RepoEventUnpublish,
		ClearRelayNotifiedAt:   true,
		ClearUnpublishCooldown: true,
		Guard: func(s RepoLifecycleSnapshot) error {
			if !s.IsPublic {
				return errors.New("repository is already private or not public")
			}
			return nil
		},
	},
	RepoEventPromoteDefault: {
		Event:                  RepoEventPromoteDefault,
		ClearUnpublishCooldown: true,
		Guard: func(s RepoLifecycleSnapshot) error {
			if strings.TrimSpace(s.Edition) == "" {
				return errors.New("repository is already the default edition")
			}
			if !s.IsPublic || s.ReviewStatus != "APPROVED" {
				return ErrPromoteNotApproved
			}
			if len(s.ReviewLlm) > 0 {
				var review struct {
					SafetyFlag bool `json:"safetyFlag"`
				}
				if err := json.Unmarshal(s.ReviewLlm, &review); err != nil {
					return ErrPromoteSafetyFlagged
				}
				if review.SafetyFlag {
					return ErrPromoteSafetyFlagged
				}
			}
			if len(s.RepoProfile) > 0 {
				var profile struct {
					LicenseBlocked bool `json:"licenseBlocked"`
				}
				if err := json.Unmarshal(s.RepoProfile, &profile); err != nil {
					return ErrPromoteLicenseBlocked
				}
				if profile.LicenseBlocked {
					return ErrPromoteLicenseBlocked
				}
			}
			return nil
		},
	},
	RepoEventSafetyDemote: {
		Event:                RepoEventSafetyDemote,
		ClearPublishedAt:     true,
		ClearRelayNotifiedAt: true,
		Guard: func(_ RepoLifecycleSnapshot) error {
			return nil
		},
	},
}

// ValidateRepoTransition checks whether a Repository snapshot is eligible for the requested lifecycle event.
func ValidateRepoTransition(event RepoLifecycleEvent, snapshot RepoLifecycleSnapshot) (RepoTransitionSpec, error) {
	spec, ok := repoTransitionTable[event]
	if !ok {
		return RepoTransitionSpec{}, errors.New("unknown repository lifecycle event")
	}
	if spec.Guard != nil {
		if err := spec.Guard(snapshot); err != nil {
			return RepoTransitionSpec{}, err
		}
	}
	return spec, nil
}
