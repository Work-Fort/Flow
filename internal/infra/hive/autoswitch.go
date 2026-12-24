// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"

	"github.com/Work-Fort/Flow/internal/autoswitch"
	"github.com/Work-Fort/Flow/internal/feedlog"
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

// ListAutoSwitchAgents reads GET /v1/auto-switch/agents. An account without
// a usable flag (an older Hive) counts as usable; its reason decides nothing,
// because Hive may send one for a usable account too. An agent without
// off_list is not off its list. An answer that doesn't match the Proto type is
// logged without its values and refused as a whole.
func (h *AutoSwitchClient) ListAutoSwitchAgents(ctx context.Context) ([]autoswitch.Agent, error) {
	code, _, data, err := h.c.GetWithStatus(ctx, AutoSwitchAgentsPath, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, h.c.StatusError(AutoSwitchAgentsPath, code, data)
	}
	var r hivev1.ListAutoSwitchAgentsResponse
	if err := svcclient.Decode(data, &r); err != nil {
		feedlog.Unparsed(feedlog.HiveAutoSwitchAgents, "", err)
		return nil, fmt.Errorf("hive %s: %s", AutoSwitchAgentsPath, feedlog.Redact(err))
	}
	out := make([]autoswitch.Agent, 0, len(r.GetAgents()))
	for _, a := range r.GetAgents() {
		ag := autoswitch.Agent{
			ID: a.GetId(), Name: a.GetName(), Account: a.GetAccount(), Model: a.GetModel(),
			Switching: a.GetSwitching(), OffList: a.GetOffList(),
		}
		for _, c := range a.GetAccounts() {
			ag.Accounts = append(ag.Accounts, autoswitch.Choice{
				Account: c.GetAccount(), Model: c.GetModel(), Usable: c.Usable == nil || c.GetUsable(),
			})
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
	var r hivev1.StartAutoSwitchResponse
	if err := svcclient.Decode(data, &r); err != nil {
		return "", fmt.Errorf("hive %s: %w", AutoSwitchPath, err)
	}
	if r.GetId() == "" {
		return "", fmt.Errorf("hive %s: answer without a rollout ID", AutoSwitchPath)
	}
	return r.GetId(), nil
}

// SwitchFinished reads the rollout's state (#hive#867): running, paused and
// cancelling are still running; done, cancelled and failed are over. An auto
// rollout never pauses: it skips a failed agent and ends done, so Flow then
// reads each agent's account to see who moved.
func (h *AutoSwitchClient) SwitchFinished(ctx context.Context, id string) (bool, error) {
	var r hivev1.AccountRollout
	if err := h.get(ctx, RolloutPath(id), &r); err != nil {
		return false, err
	}
	switch r.GetState() {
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
	if err := svcclient.Decode(data, out); err != nil {
		return fmt.Errorf("hive %s: %w", path, err)
	}
	return nil
}
