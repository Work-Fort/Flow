// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"github.com/Work-Fort/Flow/internal/autoswitch"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// Hive's auto switch endpoints (#hive#859).
const (
	AutoSwitchAgentsPath = "/v1/auto-switch/agents"
	AutoSwitchPath       = "/v1/auto-switch"
)

// RolloutPath is the status of one account rollout.
func RolloutPath(id string) string { return "/v1/account-rollouts/" + url.PathEscape(id) }

// AutoSwitchClient implements autoswitch.Switcher against Hive.
type AutoSwitchClient struct {
	c *svcclient.Client
}

var _ autoswitch.Switcher = (*AutoSwitchClient)(nil)

// NewAutoSwitchClient builds an AutoSwitchClient; cfg.Name defaults to "hive".
func NewAutoSwitchClient(cfg svcclient.Config) (*AutoSwitchClient, error) {
	if cfg.Name == "" {
		cfg.Name = "hive"
	}
	c, err := svcclient.New(cfg)
	if err != nil {
		return nil, err
	}
	return &AutoSwitchClient{c: c}, nil
}

// autoSwitchAgents is written by hand until Proto has the message (wi_fe20e18a).
type autoSwitchAgents struct {
	Agents []struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Account   string `json:"account"`
		Model     string `json:"model"`
		Switching bool   `json:"switching"`
		OffList   bool   `json:"off_list"`
		Accounts  []struct {
			Account string `json:"account"`
			Model   string `json:"model"`
			Usable  *bool  `json:"usable"`
		} `json:"accounts"`
	} `json:"agents"`
}

// ListAutoSwitchAgents reads GET /v1/auto-switch/agents. An account without
// a usable flag counts as usable; an agent without off_list (an older Hive) is
// not off its list.
func (h *AutoSwitchClient) ListAutoSwitchAgents(ctx context.Context) ([]autoswitch.Agent, error) {
	var r autoSwitchAgents
	if err := h.get(ctx, AutoSwitchAgentsPath, &r); err != nil {
		return nil, err
	}
	out := make([]autoswitch.Agent, 0, len(r.Agents))
	for _, a := range r.Agents {
		ag := autoswitch.Agent{ID: a.ID, Name: a.Name, Account: a.Account, Model: a.Model, Switching: a.Switching, OffList: a.OffList}
		for _, c := range a.Accounts {
			ag.Accounts = append(ag.Accounts, autoswitch.Choice{Account: c.Account, Model: c.Model, Usable: c.Usable == nil || *c.Usable})
		}
		out = append(out, ag)
	}
	return out, nil
}

type autoSwitchRequest struct {
	Account string   `json:"account"`
	Model   string   `json:"model,omitempty"`
	Agents  []string `json:"agents"`
}

// StartSwitch calls POST /v1/auto-switch. 409 means another rollout runs.
func (h *AutoSwitchClient) StartSwitch(ctx context.Context, account, model string, agents []string) (string, error) {
	code, data, err := h.c.PostJSONWithStatus(ctx, AutoSwitchPath, autoSwitchRequest{Account: account, Model: model, Agents: agents})
	if err != nil {
		return "", err
	}
	switch {
	case code == http.StatusConflict:
		return "", autoswitch.ErrBusy
	case code < 200 || code > 299:
		return "", h.c.StatusError(AutoSwitchPath, code, data)
	}
	var r struct {
		ID        string `json:"id"`
		RolloutID string `json:"rollout_id"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return "", fmt.Errorf("hive %s: %w", AutoSwitchPath, err)
	}
	id := r.RolloutID
	if id == "" {
		id = r.ID
	}
	if id == "" {
		return "", fmt.Errorf("hive %s: answer without a rollout ID", AutoSwitchPath)
	}
	return id, nil
}

// SwitchFinished reads the rollout's state (#hive#867): running, paused and
// cancelling are still running; done, cancelled and failed are over. An auto
// rollout never pauses: it skips a failed agent and ends done, so Flow then
// reads each agent's account to see who moved.
func (h *AutoSwitchClient) SwitchFinished(ctx context.Context, id string) (bool, error) {
	var r struct {
		State  string `json:"state"`
		Status string `json:"status"`
	}
	if err := h.get(ctx, RolloutPath(id), &r); err != nil {
		return false, err
	}
	st := r.State
	if st == "" {
		st = r.Status
	}
	switch st {
	case "":
		return false, fmt.Errorf("hive %s: answer without a state", RolloutPath(id))
	case "running", "paused", "cancelling":
		return false, nil
	default:
		return true, nil
	}
}

func (h *AutoSwitchClient) get(ctx context.Context, path string, out any) error {
	code, _, data, err := h.c.GetWithStatus(ctx, path, nil)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return h.c.StatusError(path, code, data)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("hive %s: %w", path, err)
	}
	return nil
}
