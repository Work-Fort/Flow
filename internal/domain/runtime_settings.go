// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// AutoSwitchMode is the stored form of the auto switch's mode.
type AutoSwitchMode string

// Modes of the auto switch.
const (
	AutoSwitchOff    AutoSwitchMode = "off"
	AutoSwitchDryRun AutoSwitchMode = "dry-run"
	AutoSwitchOn     AutoSwitchMode = "on"
)

// RuntimeSettings are the settings that an operator can change while Flow runs.
type RuntimeSettings struct {
	AutoSwitch                AutoSwitchMode
	WakeController            bool
	AdvertiseNotificationPath bool
}

// Validate refuses a mode that Flow doesn't know.
func (s RuntimeSettings) Validate() error {
	switch s.AutoSwitch {
	case AutoSwitchOff, AutoSwitchDryRun, AutoSwitchOn:
		return nil
	}
	return fmt.Errorf("%w: auto_switch must be off, dry-run or on", ErrValidation)
}

// RuntimeSettingsState is what the database holds.
type RuntimeSettingsState struct {
	Settings RuntimeSettings
	// Revision is 1 for the seed, and every change adds 1.
	Revision  uint64
	UpdatedAt time.Time
	// UpdatedBy is empty for the seed.
	UpdatedBy string
}

// RuntimeSettingsPatch is a requested change. Nil leaves a setting as it is.
type RuntimeSettingsPatch struct {
	ExpectedRevision          uint64
	AutoSwitch                *AutoSwitchMode
	WakeController            *bool
	AdvertiseNotificationPath *bool
}

// ErrStaleRevision means that a change doesn't name the current revision.
var ErrStaleRevision = errors.New("expected_revision is missing or is not the saved revision; read the settings again")

// Apply returns the settings after p. The revision is checked first.
func (p RuntimeSettingsPatch) Apply(cur RuntimeSettingsState) (RuntimeSettings, error) {
	next := cur.Settings
	if p.ExpectedRevision == 0 || p.ExpectedRevision != cur.Revision {
		return next, ErrStaleRevision
	}
	if p.AutoSwitch != nil {
		next.AutoSwitch = *p.AutoSwitch
	}
	if p.WakeController != nil {
		next.WakeController = *p.WakeController
	}
	if p.AdvertiseNotificationPath != nil {
		next.AdvertiseNotificationPath = *p.AdvertiseNotificationPath
	}
	return next, next.Validate()
}

// RuntimeSettingsUpdate is a change to store together with its audit event.
type RuntimeSettingsUpdate struct {
	Settings  RuntimeSettings
	UpdatedAt time.Time
	UpdatedBy string
	Audit     *AuditEvent
}

// RuntimeSettingsStore keeps the runtime settings, one record for all of Flow.
type RuntimeSettingsStore interface {
	// GetRuntimeSettings returns ErrNotFound until the settings are seeded.
	GetRuntimeSettings(ctx context.Context) (*RuntimeSettingsState, error)
	// SeedRuntimeSettings stores s as revision 1 unless the settings were seeded
	// before, whatever their values are, and reports whether it did.
	SeedRuntimeSettings(ctx context.Context, s RuntimeSettings, at time.Time) (bool, error)
	// ChangeRuntimeSettings calls decide with the current state and stores what
	// it returns as the next revision, with the audit event, in one transaction
	// that no other change can overlap. Nothing is stored if decide returns nil
	// or an error. It returns the state afterwards and the event it stored, if any.
	ChangeRuntimeSettings(ctx context.Context, decide func(cur RuntimeSettingsState) (*RuntimeSettingsUpdate, error)) (*RuntimeSettingsState, *AuditEvent, error)
}
