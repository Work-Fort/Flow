// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/charmbracelet/log"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// nexusJobEvent is the part of a workfort.nexus.v1 job event Flow reads.
type nexusJobEvent interface {
	proto.Message
	GetJobId() string
	GetState() string
	GetLabels() map[string]string
	GetLinks() *nexusv1.JobLinks
}

// decodeNexusJobEvent reads a Nexus job webhook (Standard Webhooks body with
// workfort.nexus.v1 job data, #workfort#2000). It returns the event type
// also when the body can't be read; known reports whether Flow reads the
// type (other types are acknowledged and dropped).
func decodeNexusJobEvent(body []byte) (eventType string, data workflow.NexusEventData, known bool, err error) {
	var env struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return "", data, false, err
	}
	var m nexusJobEvent
	switch env.Type {
	case workflow.NexusEventSubmitted:
		m = &nexusv1.JobSubmitted{}
	case workflow.NexusEventStarted:
		m = &nexusv1.JobStarted{}
	case workflow.NexusEventStepFinished:
		m = &nexusv1.JobStepFinished{}
	case workflow.NexusEventArtifactsReady:
		m = &nexusv1.JobArtifactsReady{}
	case workflow.NexusEventFinished:
		m = &nexusv1.JobFinished{}
	default:
		return env.Type, data, false, nil
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return env.Type, data, true, errors.New("no data")
	}
	if err := wire.Unmarshal(env.Data, m); err != nil {
		return env.Type, data, true, err
	}
	data = workflow.NexusEventData{JobID: m.GetJobId(), State: m.GetState(), Labels: m.GetLabels()}
	if l := m.GetLinks(); l != nil {
		data.Links = map[string]string{}
		if l.GetApi() != "" {
			data.Links["api"] = l.GetApi()
		}
		if l.GetWeb() != "" {
			data.Links["web"] = l.GetWeb()
		}
	}
	switch e := m.(type) {
	case *nexusv1.JobFinished:
		data.Error, data.ErrorDetail = e.GetError(), e.GetErrorDetail()
		if r := e.GetSinkReceipt(); r != nil {
			data.SinkReceipt = &domain.NexusSinkReceipt{Type: r.GetType(), Ref: r.GetRef(), Digest: r.GetDigest()}
		}
	case *nexusv1.JobArtifactsReady:
		data.Commit = e.GetCommit()
		data.Artifacts = make([]domain.NexusArtifact, 0, len(e.GetArtifacts()))
		for _, a := range e.GetArtifacts() {
			data.Artifacts = append(data.Artifacts, domain.NexusArtifact{Name: a.GetName(), Bytes: a.GetBytes(), SHA256: a.GetSha256()})
		}
	}
	return env.Type, data, true, nil
}

// handleNexusHoldEvent applies a Nexus VM hold webhook (vm.held, vm.paused,
// vm.released). handled is false for any other event; ok is false when it
// already answered with an error. An event about a worker on a node that isn't
// approved is dropped, like one about such a job.
func handleNexusHoldEvent(ctx context.Context, w http.ResponseWriter, svc *workflow.Service, body []byte, webhookID string) (handled, ok bool) {
	var env struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil {
		return false, false
	}
	event, isVM := strings.CutPrefix(env.Type, "vm.")
	if isVM && (event == "stopped" || event == "deleted") {
		var ev nexusv1.VmEvent
		if len(env.Data) == 0 || wire.Unmarshal(env.Data, &ev) != nil {
			writeNexusWebhookError(w, http.StatusBadRequest, "body is not a Nexus VM event")
			return true, false
		}
		err := svc.NexusVMStopped(ctx, ev.GetVmId())
		if errors.Is(err, domain.ErrNexusBlocked) {
			log.Warn("nexus event ignored: the worker's server is not approved", "vm", ev.GetVmId(), "type", env.Type, "webhook_id", webhookID)
			return true, true
		}
		if err != nil {
			log.Error("nexus webhook: VM stop not applied", "webhook_id", webhookID, "type", env.Type, "err", err)
			writeNexusWebhookError(w, http.StatusInternalServerError, "event not stored")
			return true, false
		}
		return true, true
	}
	if !isVM || (event != "held" && event != "paused" && event != "released") {
		return false, false
	}
	var ev nexusv1.VmEvent
	if len(env.Data) == 0 || wire.Unmarshal(env.Data, &ev) != nil || ev.GetHold() == nil {
		writeNexusWebhookError(w, http.StatusBadRequest, "body is not a Nexus VM hold event")
		return true, false
	}
	_, err := svc.NexusHoldEvent(ctx, ev.GetVmId(), event, ev.GetHold())
	if errors.Is(err, domain.ErrNexusBlocked) {
		log.Warn("nexus event ignored: the worker's server is not approved", "vm", ev.GetVmId(), "type", env.Type, "webhook_id", webhookID)
		return true, true
	}
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		log.Error("nexus webhook: hold event not applied", "webhook_id", webhookID, "type", env.Type, "err", err)
		writeNexusWebhookError(w, http.StatusInternalServerError, "event not stored")
		return true, false
	}
	return true, true
}
