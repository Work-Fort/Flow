// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// Compile-time check.
var _ domain.AgentWakeSpecSource = (*WakeSpecClient)(nil)

// WakeSpecClient reads agents' wake specs from Hive's
// GET /v1/agents/{id}/wake-spec.
type WakeSpecClient struct {
	c *svcclient.Client
}

// NewWakeSpecClient builds a WakeSpecClient; cfg.Name defaults to "hive".
func NewWakeSpecClient(cfg svcclient.Config) (*WakeSpecClient, error) {
	if cfg.Name == "" {
		cfg.Name = "hive"
	}
	c, err := svcclient.New(cfg)
	if err != nil {
		return nil, err
	}
	return &WakeSpecClient{c: c}, nil
}

// WakeSpecPath is the wake spec endpoint of agentID.
func WakeSpecPath(agentID string) string {
	return "/v1/agents/" + url.PathEscape(agentID) + "/wake-spec"
}

// GetAgentWakeSpec implements domain.AgentWakeSpecSource. A 404 (no such agent,
// or no spec) is a nil spec; an empty or null body too.
func (w *WakeSpecClient) GetAgentWakeSpec(ctx context.Context, agentID string) (*domain.AgentWakeSpec, error) {
	if agentID == "" {
		return nil, fmt.Errorf("hive wake spec: agent ID is required: %w", domain.ErrValidation)
	}
	path := WakeSpecPath(agentID)
	code, _, data, err := w.c.GetWithStatus(ctx, path, nil)
	if err != nil {
		return nil, err
	}
	if code == http.StatusNotFound {
		return nil, nil
	}
	if code != http.StatusOK {
		return nil, w.c.StatusError(path, code, data)
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return nil, nil
	}
	var spec hivev1.WakeSpec
	if err := svcclient.Decode(data, &spec); err != nil {
		return nil, fmt.Errorf("decode hive wake spec of %s: %w", agentID, err)
	}
	return &domain.AgentWakeSpec{
		StateDrive: spec.GetStateDrive(), SecretsDrive: spec.GetSecretsDrive(), SecretsDriveReadOnly: spec.GetSecretsDriveReadOnly(),
		Shares: spec.GetShares(), Cores: int(spec.GetCores()), MemoryGiB: int(spec.GetMemoryGib()), RunsAs: spec.GetRunsAs(),
		Env: spec.GetEnv(), RestartPolicy: spec.GetRestartPolicy(),
		MaxIdleMinutes: int(spec.GetMaxIdleMinutes()), MaxDurationMinutes: int(spec.GetMaxDurationMinutes()),
	}, nil
}
