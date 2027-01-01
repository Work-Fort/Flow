// SPDX-License-Identifier: Apache-2.0
package wiremap

import (
	"bytes"
	"encoding/json"
	"strings"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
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
	set := nexusSettingsToProto(st.Settings.Nexus)
	set.AutoSwitch = AutoSwitchModeToProto(st.Settings.AutoSwitch)
	set.WakeController = st.Settings.WakeController
	set.AdvertiseNotificationPath = st.Settings.AdvertiseNotificationPath
	set.WorkerTimeoutSeconds = &st.Settings.WorkerTimeoutSeconds // always there, also 0
	return &flowv1.GetRuntimeSettingsResponse{
		Settings:      set,
		SavedRevision: st.Revision, Initialized: true, UpdatedAt: timestamppb.New(st.UpdatedAt), UpdatedBy: st.UpdatedBy,
	}
}

// nexusSettingsToProto returns settings with only those for Nexus.
func nexusSettingsToProto(n domain.NexusSettings) *flowv1.RuntimeSettings {
	out := &flowv1.RuntimeSettings{
		NexusVmImage: n.VMImage, NexusNetwork: n.Network, NexusWorkerShares: n.WorkerShares, NexusUrls: n.URLs, DefaultNexusJobsUrl: n.DefaultJobsURL,
	}
	for _, d := range n.ScopedJobsURLs {
		out.ScopedNexusJobsUrls = append(out.ScopedNexusJobsUrls, &flowv1.NexusJobDestination{Url: d.URL, Scopes: d.Scopes})
	}
	for _, id := range n.WebhookSubscriptions {
		out.NexusWebhookSubscriptions = append(out.NexusWebhookSubscriptions, &flowv1.NexusWebhookSubscription{SubscriptionId: id})
	}
	return out
}

// SettingJSON is a setting with its value in ProtoJSON.
type SettingJSON struct {
	Name  string
	Value json.RawMessage
}

// NexusSettingsJSON returns every setting for Nexus, the empty ones too, in the
// order of the message. None of them can hold a secret.
func NexusSettingsJSON(n domain.NexusSettings) []SettingJSON {
	msg := nexusSettingsToProto(n)
	all := fieldsJSON(msg)
	var out []SettingJSON
	fields := msg.ProtoReflect().Descriptor().Fields()
	for i := range fields.Len() {
		if name := string(fields.Get(i).Name()); strings.Contains(name, "nexus") {
			out = append(out, SettingJSON{name, all[name]})
		}
	}
	return out
}

// fieldsJSON returns the fields of m in ProtoJSON, in one spelling.
func fieldsJSON(m proto.Message) map[string]json.RawMessage {
	raw, err := protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}.Marshal(m)
	if err != nil {
		return nil // only for text that is not UTF-8
	}
	var compact bytes.Buffer // protojson varies its spaces
	var out map[string]json.RawMessage
	if json.Compact(&compact, raw) != nil || json.Unmarshal(compact.Bytes(), &out) != nil {
		return nil
	}
	return out
}

func nexusOrigins(list []domain.TrustedNexusOrigin) []*flowv1.TrustedNexusOrigin {
	var out []*flowv1.TrustedNexusOrigin
	for _, o := range list {
		out = append(out, &flowv1.TrustedNexusOrigin{Url: o.URL, Credential: flowv1.NexusCredential(o.Credential), Purpose: flowv1.NexusPurpose(o.Purpose)}) //nolint:gosec // small enums
	}
	return out
}

// NexusOriginsJSON returns the approvals in ProtoJSON, for the audit trail.
func NexusOriginsJSON(list []domain.TrustedNexusOrigin) json.RawMessage {
	return fieldsJSON(&flowv1.GetTrustedNexusOriginsResponse{Origins: nexusOrigins(list)})["origins"]
}

func nexusCredentials(list []domain.NexusCredential) []flowv1.NexusCredential {
	var out []flowv1.NexusCredential
	for _, c := range list {
		out = append(out, flowv1.NexusCredential(c)) //nolint:gosec // a small enum
	}
	return out
}

// NexusBlockedUse describes a server that Flow may not contact for purpose.
func NexusBlockedUse(url string, purpose domain.NexusPurpose, missing []domain.NexusCredential, references uint32) *flowv1.NexusBlockedUse {
	return &flowv1.NexusBlockedUse{Url: url, Purpose: flowv1.NexusPurpose(purpose), MissingApprovals: nexusCredentials(missing), BlockedReferences: references} //nolint:gosec // a small enum
}

// NexusOriginsToProto converts the stored approvals and the credentials in use.
func NexusOriginsToProto(st *domain.NexusOriginsState, uses domain.NexusCredentials, blocked []*flowv1.NexusBlockedUse) *flowv1.GetTrustedNexusOriginsResponse {
	out := &flowv1.GetTrustedNexusOriginsResponse{
		Origins: nexusOrigins(st.Origins), Revision: st.Revision, UpdatedAt: timestamppb.New(st.UpdatedAt), UpdatedBy: st.UpdatedBy, Blocked: blocked,
	}
	for _, p := range domain.NexusPurposes {
		out.CredentialsInUse = append(out.CredentialsInUse, &flowv1.NexusCredentialUse{Purpose: flowv1.NexusPurpose(p), Credentials: nexusCredentials(uses[p])}) //nolint:gosec // a small enum
	}
	return out
}

// NexusOriginsPatchFromProto converts a requested change of the approvals.
func NexusOriginsPatchFromProto(req *flowv1.PatchTrustedNexusOriginsRequest) domain.NexusOriginsPatch {
	list := func(in []*flowv1.TrustedNexusOrigin) (out []domain.TrustedNexusOrigin) {
		for _, o := range in {
			out = append(out, domain.TrustedNexusOrigin{URL: o.GetUrl(), Credential: domain.NexusCredential(o.GetCredential()), Purpose: domain.NexusPurpose(o.GetPurpose())})
		}
		return out
	}
	return domain.NexusOriginsPatch{ExpectedRevision: req.GetExpectedRevision(), Add: list(req.GetAdd()), Remove: list(req.GetRemove())}
}

// RuntimeSettingsPatchFromProto converts a requested change.
func RuntimeSettingsPatchFromProto(req *flowv1.PatchRuntimeSettingsRequest) domain.RuntimeSettingsPatch {
	p := domain.RuntimeSettingsPatch{
		ExpectedRevision: req.GetExpectedRevision(), WakeController: req.WakeController, AdvertiseNotificationPath: req.AdvertiseNotificationPath,
		WorkerTimeoutSeconds: req.WorkerTimeoutSeconds,
	}
	if req.AutoSwitch != nil {
		m := autoSwitchModeFromProto(req.GetAutoSwitch())
		p.AutoSwitch = &m
	}
	p.NexusVMImage, p.NexusNetwork, p.DefaultNexusJobsURL = req.NexusVmImage, req.NexusNetwork, req.DefaultNexusJobsUrl
	// A list that is there but empty clears the setting.
	if l := req.GetNexusWorkerShares(); l != nil {
		p.NexusWorkerShares = &l.Shares
	}
	if l := req.GetNexusUrls(); l != nil {
		p.NexusURLs = &l.Urls
	}
	if l := req.GetScopedNexusJobsUrls(); l != nil {
		list := []domain.NexusJobDestination{}
		for _, d := range l.GetDestinations() {
			list = append(list, domain.NexusJobDestination{URL: d.GetUrl(), Scopes: d.GetScopes()})
		}
		p.ScopedNexusJobsURLs = &list
	}
	if l := req.GetNexusWebhookSubscriptions(); l != nil {
		list := []string{}
		for _, s := range l.GetSubscriptions() {
			list = append(list, s.GetSubscriptionId())
		}
		p.NexusWebhookSubscriptions = &list
	}
	return p
}
