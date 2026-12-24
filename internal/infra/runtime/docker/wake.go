// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Compile-time check: in local mode the Driver wakes persistent agents.
var _ domain.AgentWaker = (*Driver)(nil)

// Persistent agent containers are named agentContainerPrefix+<agent ID> or
// carry labelAgent=<agent ID>. Ephemeral workers (labelWorkItem) are never
// woken.
const (
	agentContainerPrefix = "workfort-agent-"
	labelAgent           = "dev.workfort.agent"
)

// agentContainer is the part of an engine inspection that waking needs.
type agentContainer struct {
	ID    string `json:"Id"`
	State struct {
		Running bool `json:"Running"`
	} `json:"State"`
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	Mounts []struct {
		Name        string `json:"Name"`
		Destination string `json:"Destination"`
	} `json:"Mounts"`
}

func (c agentContainer) worker() bool {
	_, ok := c.Config.Labels[labelWorkItem]
	return ok
}

// WakeAgent starts the stopped persistent container of req.AgentID. An agent
// without a container is not wakeable; that is a result, not an error.
func (d *Driver) WakeAgent(ctx context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	notWakeable := domain.WakeAgentResult{AgentID: req.AgentID, Status: domain.WakeStatusNotWakeable, Error: "no persistent container"}
	if !workItemIDRe.MatchString(req.AgentID) {
		notWakeable.Error = "agent ID is not a valid container name"
		return notWakeable, nil
	}
	c, err := d.findAgentContainer(ctx, req.AgentID)
	if err != nil {
		return domain.WakeAgentResult{}, err
	}
	if c == nil {
		return notWakeable, nil
	}
	res := domain.WakeAgentResult{AgentID: req.AgentID, NexusVMID: c.ID, Status: domain.WakeStatusAlreadyRunning}
	if c.State.Running {
		return res, nil
	}
	if err := d.engine.post(ctx, "/containers/"+c.ID+"/start", nil, nil, nil); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return notWakeable, nil
		}
		return domain.WakeAgentResult{}, fmt.Errorf("start agent container %s: %w", c.ID, err)
	}
	res.Status = domain.WakeStatusWaking
	return res, nil
}

// findAgentContainer returns agentID's persistent container, or nil when it
// has none.
func (d *Driver) findAgentContainer(ctx context.Context, agentID string) (*agentContainer, error) {
	inspect := func(ref string) (*agentContainer, error) {
		var c agentContainer
		if err := d.engine.get(ctx, "/containers/"+ref+"/json", nil, &c); err != nil {
			if errors.Is(err, domain.ErrNotFound) {
				return nil, nil
			}
			return nil, fmt.Errorf("inspect agent container %s: %w", ref, err)
		}
		if c.worker() {
			return nil, nil
		}
		return &c, nil
	}
	if c, err := inspect(agentContainerPrefix + agentID); c != nil || err != nil {
		return c, err
	}
	filters, _ := json.Marshal(map[string][]string{"label": {labelAgent + "=" + agentID}})
	var list []struct {
		ID     string            `json:"Id"`
		Labels map[string]string `json:"Labels"`
	}
	if err := d.engine.get(ctx, "/containers/json", url.Values{"all": {"1"}, "filters": {string(filters)}}, &list); err != nil {
		return nil, fmt.Errorf("list agent containers: %w", err)
	}
	for _, l := range list {
		if _, worker := l.Labels[labelWorkItem]; !worker {
			return inspect(l.ID)
		}
	}
	return nil, nil
}
