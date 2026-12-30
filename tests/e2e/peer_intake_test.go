// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// An issue of another fort goes from the daemon's login and policy to one work
// item, over a restart, and only this fort decides about it.
func TestPeerIntake(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"), harness.WithEnvExtraArgs("--fort-id", "fort_local"))
	t.Cleanup(func() { env.Cleanup(t) })
	as := func(name string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
	}
	admin, dev, peer, other := as("kazw"), as("dev"), as("peer-a"), as("peer-b")
	grant := func(peerCapability string) {
		t.Helper()
		expect(t, admin, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
			map[string]any{"project": "*", "principals": []string{"dev"}, "capabilities": []string{"*"}},
			map[string]any{"project": "*", "principals": []string{"peer-a", "peer-b"}, "capabilities": []string{peerCapability}},
		}}, nil)
	}
	grant("*")
	entry := func(name string) map[string]any {
		return map[string]any{"principal": "id-" + name, "source_fort_id": "fort_" + name, "combine_fetch_peer_principal": "us-at-" + name}
	}
	create := map[string]any{"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "intake",
		"integration_configs": []map[string]any{{"adapter_type": "peer_intake", "config": map[string]any{"peers": []any{entry("peer-a"), entry("peer-a")}}}}}
	expect(t, dev, http.StatusUnprocessableEntity, "POST", "/v1/instances", create, nil) // listed twice
	create["integration_configs"] = []map[string]any{{"adapter_type": "peer_intake", "config": map[string]any{"peers": []any{entry("peer-a"), entry("peer-b")}}}}
	var inst struct {
		ID string `json:"id"`
	}
	expect(t, dev, http.StatusCreated, "POST", "/v1/instances", create, &inst)

	base := "/v1/instances/" + inst.ID
	issue := map[string]any{"handoff_id": "h-1", "kind": "PEER_INTAKE_KIND_ISSUE", "title": "It fails", "summary": "Always."}
	resp, err := http.Post(env.Daemon.BaseURL()+base+"/peer-intake", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without a login: %d", resp.StatusCode)
	}
	expect(t, peer, http.StatusForbidden, "POST", base+"/peer-intake", issue, nil) // "*" doesn't give it
	grant("peer:intake")
	expect(t, dev, http.StatusForbidden, "POST", base+"/peer-intake", issue, nil)
	expect(t, peer, http.StatusCreated, "POST", base+"/peer-intake", issue, nil)

	env.Daemon.Restart(t)
	admin, dev, peer, other = as("kazw"), as("dev"), as("peer-a"), as("peer-b")
	var receipt struct {
		State string `json:"state"`
	}
	expect(t, peer, http.StatusOK, "POST", base+"/peer-intake", issue, &receipt)
	if receipt.State != "PEER_INTAKE_STATE_PENDING_ACCEPTANCE" {
		t.Errorf("state %q", receipt.State)
	}
	expect(t, other, http.StatusNotFound, "GET", base+"/peer-intake/h-1", nil, nil)
	expect(t, peer, http.StatusForbidden, "GET", base+"/items", nil, nil)
	expect(t, peer, http.StatusForbidden, "GET", base+"/peer-intakes", nil, nil)

	var list struct {
		Intakes []struct {
			IntakeID string `json:"intake_id"`
		} `json:"intakes"`
	}
	expect(t, dev, http.StatusOK, "GET", base+"/peer-intakes", nil, &list)
	if len(list.Intakes) != 1 {
		t.Fatalf("%d intakes", len(list.Intakes))
	}
	var first, again struct {
		WorkItem struct {
			ID string `json:"id"`
		} `json:"work_item"`
	}
	accept := base + "/peer-intakes/" + list.Intakes[0].IntakeID + "/accept"
	expect(t, dev, http.StatusOK, "POST", accept, map[string]any{}, &first)
	expect(t, dev, http.StatusOK, "POST", accept, map[string]any{}, &again)
	if first.WorkItem.ID == "" || first != again {
		t.Fatalf("accepted as %+v, then %+v", first, again)
	}
	moveItem(t, dev, first.WorkItem.ID, "trn_df_start")
	expect(t, peer, http.StatusOK, "GET", base+"/peer-intake/h-1", nil, &receipt)
	if receipt.State != "PEER_INTAKE_STATE_IN_PROGRESS" {
		t.Errorf("state %q after the item moved", receipt.State)
	}

	grant("agent:read")
	expect(t, peer, http.StatusForbidden, "POST", base+"/peer-intake", issue, nil) // also a replay
}
