// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"encoding/json"
	"net/http"
	"slices"
)

// hiveProvisioning is the state of Hive's routes for setting up projects.
type hiveProvisioning struct {
	supportsLeads, ignoresLeads bool
	calls                       []HiveProvisioningCall
}

// HiveProvisioningCall is a call that changes something.
type HiveProvisioningCall struct {
	Path string
	Body map[string]any
}

// SetLeadSupport says whether the preview announces that project Leads can be
// assigned, and whether creating an agent does it.
func (h *FakeHive) SetLeadSupport(announced, assigns bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.provisioning.supportsLeads, h.provisioning.ignoresLeads = announced, !assigns
}

// ProvisioningCalls returns the calls so far that change something.
func (h *FakeHive) ProvisioningCalls() []HiveProvisioningCall {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return slices.Clone(h.provisioning.calls)
}

// TeamsUnchanged returns how many reads of the team directory got a 304.
func (h *FakeHive) TeamsUnchanged() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.teamsUnchanged
}

func (h *FakeHive) provisioningRoutes(mux *http.ServeMux) {
	handle := func(path string, change bool, answer func(r *http.Request, in map[string]any) map[string]any) {
		mux.HandleFunc("POST /v1/provisioning/"+path, func(w http.ResponseWriter, r *http.Request) {
			var in map[string]any
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				writeHiveError(w, http.StatusBadRequest, "bad json")
				return
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			status := http.StatusOK
			if change {
				h.provisioning.calls = append(h.provisioning.calls, HiveProvisioningCall{Path: r.URL.Path, Body: in})
				status = http.StatusCreated
			}
			writeJSON(w, status, answer(r, in))
		})
	}
	handle("preview", false, func(_ *http.Request, in map[string]any) map[string]any {
		out := map[string]any{"audience": map[string]any{"scope": "AUDIENCE_SCOPE_TEAM", "digest": "aud-1"}}
		agents := []map[string]any{}
		planned, _ := in["agents"].([]any)
		for _, a := range planned {
			agents = append(agents, map[string]any{"agent_id": a.(map[string]any)["agent_id"], "ready": true})
		}
		out["agents"] = agents
		if h.provisioning.supportsLeads {
			out["project_lead_assignment_supported"] = true
		}
		return out
	})
	handle("projects", true, func(_ *http.Request, in map[string]any) map[string]any {
		return map[string]any{"project": map[string]any{"ID": "prj_hive", "Name": in["project"].(map[string]any)["name"]}, "revision": "1"}
	})
	handle("agents", true, func(_ *http.Request, in map[string]any) map[string]any {
		out := map[string]any{"agent": map[string]any{"id": in["agent"].(map[string]any)["id"]}, "revision": "1"}
		if in["is_project_lead"] == true && !h.provisioning.ignoresLeads {
			out["project_lead_assigned"] = true
		}
		return out
	})
	handle("agents/{id}/runtime", true, func(*http.Request, map[string]any) map[string]any { return map[string]any{} })
	handle("agents/{id}/conditional-delete", true, func(r *http.Request, _ map[string]any) map[string]any {
		return map[string]any{"agent_id": r.PathValue("id"), "state": "PROVISIONING_STEP_STATE_SUCCEEDED"}
	})
	handle("projects/{id}/conditional-delete", true, func(r *http.Request, _ map[string]any) map[string]any {
		return map[string]any{"project_id": r.PathValue("id")}
	})
}
