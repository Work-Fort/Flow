// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"errors"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestWakeAgent(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	f.set(func() {
		f.containers["workfort-agent-alice"] = &fakeContainer{id: "cid-a", status: "exited"}
		f.containers["workfort-agent-bob"] = &fakeContainer{id: "cid-b", status: "running"}
		f.containers["carol-box"] = &fakeContainer{id: "cid-c", status: "created",
			body: createContainerBody{Labels: map[string]string{labelLocal: "", labelAgent: "carol"}}}
		f.containers["dave-worker"] = &fakeContainer{id: "cid-d", status: "exited",
			body: createContainerBody{Labels: map[string]string{labelAgent: "dave", labelWorkItem: "wi_1"}}}
		f.containers["workfort-agent-erin"] = &fakeContainer{id: "cid-e", status: "exited",
			body: createContainerBody{Labels: map[string]string{labelWorkItem: "wi_2"}}}
	})

	cases := []struct {
		agent  string
		status domain.WakeStatus
		vmID   string
		name   string // container to check after the wake
		after  string // its status then
	}{
		{"alice", domain.WakeStatusWaking, "cid-a", "workfort-agent-alice", "running"},
		{"bob", domain.WakeStatusAlreadyRunning, "cid-b", "workfort-agent-bob", "running"},
		{"carol", domain.WakeStatusWaking, "cid-c", "carol-box", "running"},
		{"dave", domain.WakeStatusNotWakeable, "", "dave-worker", "exited"},
		{"erin", domain.WakeStatusNotWakeable, "", "workfort-agent-erin", "exited"},
		{"nobody", domain.WakeStatusNotWakeable, "", "", ""},
		{"../etc", domain.WakeStatusNotWakeable, "", "", ""},
	}
	for _, tc := range cases {
		res, err := d.WakeAgent(t.Context(), domain.WakeAgentRequest{AgentID: tc.agent})
		if err != nil {
			t.Errorf("%s: %v", tc.agent, err)
			continue
		}
		if res.Status != tc.status || res.NexusVMID != tc.vmID || res.AgentID != tc.agent || res.Recreated {
			t.Errorf("%s: %+v", tc.agent, res)
		}
		if tc.name != "" {
			var status string
			f.set(func() { status = f.containers[tc.name].status })
			if status != tc.after {
				t.Errorf("%s: container is %s, want %s", tc.agent, status, tc.after)
			}
		}
	}
	f.set(func() { f.containers["workfort-agent-alice"].status = "exited" })
	f.fail["POST /containers/cid-a/start"] = 500
	if _, err := d.WakeAgent(t.Context(), domain.WakeAgentRequest{AgentID: "alice"}); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("failing start: %v", err)
	}
	delete(f.fail, "POST /containers/cid-a/start")
	f.fail["GET /containers/"] = 500
	if _, err := d.WakeAgent(t.Context(), domain.WakeAgentRequest{AgentID: "alice"}); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("failing inspect: %v", err)
	}
}
