// SPDX-License-Identifier: Apache-2.0
package wiremap

import (
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
)

// AutoSwitchModeToProto converts a mode; an unknown one is UNSPECIFIED.
func AutoSwitchModeToProto(m domain.AutoSwitchMode) flowv1.AutoSwitchMode {
	switch m {
	case domain.AutoSwitchOff:
		return flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_OFF
	case domain.AutoSwitchDryRun:
		return flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_DRY_RUN
	case domain.AutoSwitchOn:
		return flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_ON
	}
	return flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_UNSPECIFIED
}

// autoSwitchModeFromProto converts a mode; an unknown one is empty, which no
// valid settings have.
func autoSwitchModeFromProto(m flowv1.AutoSwitchMode) domain.AutoSwitchMode {
	switch m {
	case flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_OFF:
		return domain.AutoSwitchOff
	case flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_DRY_RUN:
		return domain.AutoSwitchDryRun
	case flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_ON:
		return domain.AutoSwitchOn
	}
	return ""
}

// RuntimeSettingsToProto converts the stored state; how far it is applied is
// for the caller to add.
func RuntimeSettingsToProto(st *domain.RuntimeSettingsState) *flowv1.GetRuntimeSettingsResponse {
	return &flowv1.GetRuntimeSettingsResponse{
		Settings: &flowv1.RuntimeSettings{
			AutoSwitch:                AutoSwitchModeToProto(st.Settings.AutoSwitch),
			WakeController:            st.Settings.WakeController,
			AdvertiseNotificationPath: st.Settings.AdvertiseNotificationPath,
		},
		SavedRevision: st.Revision, Initialized: true, UpdatedAt: timestamppb.New(st.UpdatedAt), UpdatedBy: st.UpdatedBy,
	}
}

// RuntimeSettingsPatchFromProto converts a requested change.
func RuntimeSettingsPatchFromProto(req *flowv1.PatchRuntimeSettingsRequest) domain.RuntimeSettingsPatch {
	p := domain.RuntimeSettingsPatch{
		ExpectedRevision: req.GetExpectedRevision(), WakeController: req.WakeController, AdvertiseNotificationPath: req.AdvertiseNotificationPath,
	}
	if req.AutoSwitch != nil {
		m := autoSwitchModeFromProto(req.GetAutoSwitch())
		p.AutoSwitch = &m
	}
	return p
}
