// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
)

// Compile-time check.
var _ domain.AgentWaker = (*WakeClient)(nil)

// WakeClient implements domain.AgentWaker against Hive's
// POST /v1/agents/{id}/wake (#workfort#1396).
type WakeClient struct {
	c *svcclient.Client
}

// NewWakeClient builds a WakeClient; cfg.Name defaults to "hive".
func NewWakeClient(cfg svcclient.Config) (*WakeClient, error) {
	if cfg.Name == "" {
		cfg.Name = "hive"
	}
	c, err := svcclient.New(cfg)
	if err != nil {
		return nil, err
	}
	return &WakeClient{c: c}, nil
}

// WakePath is the wake endpoint of agentID.
func WakePath(agentID string) string {
	return "/v1/agents/" + url.PathEscape(agentID) + "/wake"
}

// expectedStatuses are the wake statuses each HTTP status may carry.
var expectedStatuses = map[int][]domain.WakeStatus{
	http.StatusAccepted:            {domain.WakeStatusWaking},
	http.StatusOK:                  {domain.WakeStatusAlreadyRunning, domain.WakeStatusWaking},
	http.StatusConflict:            {domain.WakeStatusDisabled, domain.WakeStatusLocked, domain.WakeStatusHeld},
	http.StatusNotFound:            {domain.WakeStatusNotWakeable},
	http.StatusUnprocessableEntity: {domain.WakeStatusNotWakeable},
	http.StatusServiceUnavailable:  {domain.WakeStatusCapacityExceeded, domain.WakeStatusNexusUnavailable, domain.WakeStatusDriveAttached},
	http.StatusBadGateway:          {domain.WakeStatusNexusUnavailable, domain.WakeStatusDriveAttached},
}

// WakeAgent asks Hive to start req.AgentID. Every status of the contract is
// returned as a result with a nil error; anything else (transport failure,
// 401/403, an unknown status or a body without a known "status") is an error.
func (w *WakeClient) WakeAgent(ctx context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	if req.AgentID == "" {
		return domain.WakeAgentResult{}, fmt.Errorf("hive wake: agent ID is required: %w", domain.ErrValidation)
	}
	path := WakePath(req.AgentID)
	body := &hivev1.WakeAgentRequest{
		Reason: req.Reason, Channel: req.Channel, RequestedBy: req.RequestedBy,
	}
	if req.MessageID != 0 {
		body.MessageId = strconv.FormatInt(req.MessageID, 10)
	}
	code, data, err := w.c.PostJSONWithStatus(ctx, path, body)
	if err != nil {
		return domain.WakeAgentResult{}, err
	}
	allowed, known := expectedStatuses[code]
	var resp hivev1.WakeAgentResponse
	if !known || json.Unmarshal(data, &resp) != nil || !containsStatus(allowed, domain.WakeStatus(resp.Status)) {
		return domain.WakeAgentResult{HTTPStatus: code}, w.c.StatusError(path, code, data)
	}
	res := domain.WakeAgentResult{
		Status:     domain.WakeStatus(resp.Status),
		AgentID:    resp.AgentId,
		NexusVMID:  resp.NexusVmId,
		Recreated:  resp.GetRecreated(),
		Error:      resp.Error,
		HTTPStatus: code,
	}
	if res.AgentID == "" {
		res.AgentID = req.AgentID
	}
	if resp.RetryAfterSeconds > 0 {
		res.RetryAfter = time.Duration(resp.RetryAfterSeconds) * time.Second
	}
	return res, nil
}

func containsStatus(list []domain.WakeStatus, s domain.WakeStatus) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
