// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// An operator opts an existing instance into worker VMs by PATCHing its
// integration configs. The list is a replacement, so the current entries are
// sent back with the new "runtime" one.
func TestInstance_AddRuntimeConfigToExisting(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	type instance struct {
		ID                 string           `json:"id"`
		IntegrationConfigs []map[string]any `json:"integration_configs"`
	}
	var inst instance
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc",
		"team_id":     "team-eng",
		"name":        "pilot",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "acme/app"}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}

	cfgs := append(slices.Clone(inst.IntegrationConfigs), map[string]any{
		"adapter_type": "runtime", "config": map[string]any{"allow_live_master": false},
	})
	if status, body, err := c.PatchJSON("/v1/instances/"+inst.ID, map[string]any{"integration_configs": cfgs}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("patch instance: status=%d body=%s err=%v", status, body, err)
	}

	var got instance
	if status, body, err := c.GetJSON("/v1/instances/"+inst.ID, &got); err != nil || status != http.StatusOK {
		t.Fatalf("get instance: status=%d body=%s err=%v", status, body, err)
	}
	var types []string
	for _, ic := range got.IntegrationConfigs {
		types = append(types, ic["adapter_type"].(string))
	}
	slices.Sort(types)
	if !slices.Equal(types, []string{"combine", "runtime"}) {
		t.Fatalf("adapter types = %v, want [combine runtime]", types)
	}
}
