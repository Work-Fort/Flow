// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Remote devices (Scope Device Bridge): an instance's runtime config or a work
// item's "remote_devices" field (the item wins) asks Nexus for remote devices,
// such as an ADB phone on the requester's laptop, for the item's worker VM and
// for the item's Nexus jobs. Flow sends the selectors on VM and job create with
// the principal the worker runs as; Nexus resolves them, checks Hive's
// device:use, leases the device and releases it when the VM stops or the job
// exits. Flow makes no lease calls of its own and keeps no device state: it
// records the attach and the release in the audit log and the item's activity
// timeline.

// remoteDevicesField is the work item field (and runtime config key) holding
// the selectors.
const remoteDevicesField = "remote_devices"

// remoteDeviceActor authors the timeline entries of remote device leases.
const remoteDeviceActor = "system:flow"

// itemRemoteDevices returns the selectors that apply to an item, as written:
// the item's remote_devices field when it is set, else the runtime config's.
// An item field of [] turns the config's selectors off for the item.
func itemRemoteDevices(cfg runtimeInstanceConfig, item *domain.WorkItem) ([]domain.RemoteDeviceSelector, error) {
	if item != nil {
		if v, ok := decodeFieldsMap(item.Fields)[remoteDevicesField]; ok && v != nil {
			raw, err := json.Marshal(v)
			if err != nil {
				return nil, err
			}
			if s, isString := v.(string); isString {
				raw = []byte(s) // a JSON document set as a string field
			}
			var out []domain.RemoteDeviceSelector
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, fmt.Errorf("%w: work item field remote_devices must be a list of {kind, owner, serial}: %v", domain.ErrValidation, err)
			}
			return out, nil
		}
	}
	return cfg.RemoteDevices, nil
}

// workerPrincipal names the Hive agent an item's worker runs as: the instance's
// routing_agent, else its single worker_identity, else <repo>-dev. It is the
// rule of routingAgent, whether or not routing is on.
func workerPrincipal(cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, item *domain.WorkItem) string {
	if a := strings.TrimSpace(cfg.RoutingAgent); a != "" {
		return a
	}
	if len(cfg.WorkerIdentity) == 1 {
		if a := strings.TrimSpace(cfg.WorkerIdentity[0]); a != "" {
			return a
		}
	}
	if repo := workerRepo(cfg, inst, item); repo != "" {
		return repo + "-dev"
	}
	return ""
}

// resolveRemoteDevices returns the selectors that apply to an item with every
// owner resolved to an OIDC subject, and the principal they are leased for.
// Without selectors both are empty. An owner of "requester" is the item's
// requester field; it fails with ErrRemoteDeviceOwner when that is empty or
// the principal directory does not know it as a person.
func (s *Service) resolveRemoteDevices(ctx context.Context, cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, item *domain.WorkItem) ([]domain.RemoteDeviceSelector, string, error) {
	asked, err := itemRemoteDevices(cfg, item)
	if err != nil || len(asked) == 0 {
		return nil, "", err
	}
	principal := workerPrincipal(cfg, inst, item)
	if principal == "" {
		return nil, "", fmt.Errorf("%w: remote_devices need the agent the worker runs as; set routing_agent or worker_identity in the runtime config", domain.ErrValidation)
	}
	dir := s.listPrincipals(ctx)
	principal = resolvePrincipal(dir, principal, "agent")

	out := make([]domain.RemoteDeviceSelector, 0, len(asked))
	for i, sel := range asked {
		sel.Kind, sel.Owner, sel.Serial = strings.TrimSpace(sel.Kind), strings.TrimSpace(sel.Owner), strings.TrimSpace(sel.Serial)
		if sel.Kind == "" {
			return nil, "", fmt.Errorf("%w: remote_devices[%d] has no kind", domain.ErrValidation, i)
		}
		switch {
		case sel.Owner == "" || strings.EqualFold(sel.Owner, domain.RemoteDeviceOwnerRequester):
			requester := stringField(item.Fields, "requester")
			if requester == "" {
				return nil, "", fmt.Errorf("%w: remote_devices[%d] is for the requester, but the work item has no requester field", domain.ErrRemoteDeviceOwner, i)
			}
			subject, ok := userSubject(dir, requester)
			if !ok {
				return nil, "", fmt.Errorf("%w: remote_devices[%d]: requester %q is not a person Hive knows, so Flow cannot name the device owner", domain.ErrRemoteDeviceOwner, i, requester)
			}
			sel.Owner = subject
		default:
			// Already a subject, as the contract asks; a username Hive knows
			// is resolved as a courtesy.
			if subject, ok := userSubject(dir, sel.Owner); ok {
				sel.Owner = subject
			}
		}
		out = append(out, sel)
	}
	return out, principal, nil
}

// userSubject returns the OIDC subject of the person who is v: a user whose
// principal is v, or the only user whose username is v (case-insensitively).
func userSubject(dir []domain.Principal, v string) (string, bool) {
	v = strings.TrimSpace(v)
	var match string
	n := 0
	for _, p := range dir {
		if p.Kind != "user" {
			continue
		}
		if p.Principal == v {
			return v, true
		}
		if strings.EqualFold(p.Username, v) {
			match = p.Principal
			n++
		}
	}
	return match, n == 1
}

// resolvePrincipal returns the principal of the only directory entry of kind
// whose principal or username is v, or v itself.
func resolvePrincipal(dir []domain.Principal, v, kind string) string {
	var match string
	n := 0
	for _, p := range dir {
		if p.Kind != kind {
			continue
		}
		if p.Principal == v {
			return v
		}
		if strings.EqualFold(p.Username, v) {
			match = p.Principal
			n++
		}
	}
	if n == 1 {
		return match
	}
	return v
}

// withRemoteDevices adds the item's resolved remote device selectors and the
// worker's principal to a worker spec that is about to be launched. A spec
// for an item without selectors is returned as it is.
func (s *Service) withRemoteDevices(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerSpec, error) {
	spec.RemoteDevices, spec.Principal = nil, ""
	item, inst, _, cfg, _, err := s.itemWorkerContext(ctx, spec.WorkItemID)
	if err != nil {
		return spec, err
	}
	devices, principal, err := s.resolveRemoteDevices(ctx, cfg, inst, item)
	if err != nil {
		return spec, err
	}
	spec.RemoteDevices, spec.Principal = devices, principal
	return spec, nil
}

// recordRemoteDeviceAttach records the leases Nexus reported for a worker VM
// (jobID empty) or a job, in the audit log and the item's timeline.
func (s *Service) recordRemoteDeviceAttach(ctx context.Context, inst *domain.WorkflowInstance, itemID, instanceID, jobID, vmName string, leases []domain.RemoteDeviceLease) {
	if len(leases) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	payload := map[string]any{"work_item_id": itemID, "remote_devices": leases}
	target := "worker VM " + vmName
	if jobID != "" {
		payload["job_id"], target = jobID, "Nexus job "+jobID
	} else {
		payload["vm_name"] = vmName
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventRemoteDeviceAttached, WorkflowID: instanceID, Payload: mustMarshalJSON(payload)})
	s.remoteDeviceComment(ctx, itemID, "📱 Remote device attached to "+target+": "+describeLeases(leases))
}

// recordRemoteDeviceRelease records the release of the devices leased to an
// item's worker VM (jobID empty) or to one of its jobs, once: Nexus released
// them when the VM stopped or the job exited. Nothing is recorded when no
// attach is on record or its release already is.
func (s *Service) recordRemoteDeviceRelease(ctx context.Context, inst *domain.WorkflowInstance, itemID, instanceID, jobID string) {
	ctx = context.WithoutCancel(ctx)
	// last returns the latest event of typ for the item and job, if any.
	last := func(typ domain.AuditEventType) (*domain.AuditEvent, map[string]any, error) {
		events, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: instanceID, EventType: string(typ)})
		if err != nil {
			return nil, nil, err
		}
		for i := len(events) - 1; i >= 0; i-- {
			var p map[string]any
			if json.Unmarshal(events[i].Payload, &p) != nil || p["work_item_id"] != itemID {
				continue
			}
			if j, _ := p["job_id"].(string); j == jobID {
				return events[i], p, nil
			}
		}
		return nil, nil, nil
	}
	att, attached, err := last(domain.AuditEventRemoteDeviceAttached)
	if err == nil && att != nil {
		var rel *domain.AuditEvent
		if rel, _, err = last(domain.AuditEventRemoteDeviceReleased); err == nil && rel != nil && !rel.OccurredAt.Before(att.OccurredAt) {
			return // already recorded
		}
	}
	if err != nil {
		log.Warn("remote device release not recorded: audit history", "work_item", itemID, "err", err)
		return
	}
	if att == nil {
		return
	}
	payload := map[string]any{"work_item_id": itemID, "remote_devices": attached["remote_devices"]}
	target := "worker VM"
	if jobID != "" {
		payload["job_id"], target = jobID, "Nexus job "+jobID
	} else if vm, _ := attached["vm_name"].(string); vm != "" {
		payload["vm_name"], target = vm, "worker VM "+vm
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventRemoteDeviceReleased, WorkflowID: instanceID, Payload: mustMarshalJSON(payload)})
	var leases []domain.RemoteDeviceLease
	if raw, err := json.Marshal(attached["remote_devices"]); err == nil {
		_ = json.Unmarshal(raw, &leases)
	}
	s.remoteDeviceComment(ctx, itemID, "📱 Remote device released from "+target+": "+describeLeases(leases))
}

func (s *Service) remoteDeviceComment(ctx context.Context, itemID, body string) {
	if _, _, err := s.CreateComment(ctx, CreateCommentRequest{
		WorkItemID: itemID, AuthorPrincipal: remoteDeviceActor, AuthorDisplayName: "Workflows",
		Body: body, Kind: domain.CommentKindSystem,
	}); err != nil && !errors.Is(err, domain.ErrNotFound) {
		log.Warn("remote device timeline entry not recorded", "work_item", itemID, "err", err)
	}
}

// describeLeases is a one-line description of leases for the timeline.
func describeLeases(leases []domain.RemoteDeviceLease) string {
	if len(leases) == 0 {
		return "(no details from Nexus)"
	}
	parts := make([]string, 0, len(leases))
	for _, l := range leases {
		d := l.Kind
		if l.Label != "" {
			d += " " + l.Label
		}
		if l.Serial != "" {
			d += " (" + l.Serial + ")"
		}
		if l.LeaseID != "" {
			d += ", lease " + l.LeaseID
		}
		parts = append(parts, strings.TrimSpace(d))
	}
	return strings.Join(parts, "; ")
}

// withJobRemoteDevices adds remote device selectors and the principal to a
// Nexus job document that does not name its own. A job document that sets
// remote_devices itself is sent as written.
func withJobRemoteDevices(spec json.RawMessage, devices []domain.RemoteDeviceSelector, principal string) (json.RawMessage, error) {
	if len(devices) == 0 || len(spec) == 0 {
		return spec, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(spec, &doc); err != nil {
		return nil, err
	}
	if _, ok := doc[remoteDevicesField]; ok {
		return spec, nil
	}
	doc[remoteDevicesField] = devices
	if _, ok := doc["principal"]; !ok && principal != "" {
		doc["principal"] = principal
	}
	return json.Marshal(doc)
}

// jobRemoteDevices returns the remote device selectors of a job document.
func jobRemoteDevices(spec json.RawMessage) []domain.RemoteDeviceSelector {
	if len(spec) == 0 {
		return nil
	}
	var doc struct {
		RemoteDevices []domain.RemoteDeviceSelector `json:"remote_devices"`
	}
	if json.Unmarshal(spec, &doc) != nil {
		return nil
	}
	return doc.RemoteDevices
}

// jobRemoteDeviceError maps a failed submit of a job that asked for remote
// devices to the remote device errors: 404 is no matching device and 403 a
// denied device:use. (A 409 is told apart from an existing job ID by reading
// the job.)
func jobRemoteDeviceError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, domain.ErrNotFound):
		return fmt.Errorf("%w: %s", domain.ErrRemoteDeviceNotFound, err.Error())
	case errors.Is(err, domain.ErrPermissionDenied):
		return fmt.Errorf("%w: %s", domain.ErrRemoteDeviceDenied, err.Error())
	}
	return err
}
