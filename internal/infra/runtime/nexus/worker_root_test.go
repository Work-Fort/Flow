// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestWorker_AllowRoot(t *testing.T) {
	// The whole request without allow_root, as Flow sent it before it knew the field.
	const without = `{"name":"worker-wi-6a4d6f5f","image":"localhost/adjutant-acp-dev:v0.9.0",` +
		`"env":{"ADJUTANT_ACP_MODE":"claude-agent-acp","ADJUTANT_SHARKFIN_HANDLE":""},"shares":["workfort-auth-claude"],` +
		`"labels":{"flow.instance":"ins_1","flow.item":"wi_6a4d6f5f"}}`
	root := domain.WorkerRoot{AllowRoot: true, AllowRootReason: "drops to 999"}
	for _, tc := range []struct {
		name string
		root domain.WorkerRoot
		want string
	}{
		{"unset", domain.WorkerRoot{}, without},
		{"set", root, strings.TrimSuffix(without, "}") + `,"allow_root":true,"allow_root_reason":"drops to 999"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := newStatefulNexus(t, "flow-state", "flow-secrets")
			spec := workerSpec("")
			spec.WorkerRoot = tc.root
			h, err := New(Config{BaseURLs: []string{n.srv.URL}}).SpawnWorker(context.Background(), spec)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(n.lastVMRaw); got != tc.want {
				t.Errorf("request = %s\nwant      %s", got, tc.want)
			}
			if h.WorkerRoot != tc.root {
				t.Errorf("handle root = %+v, want %+v", h.WorkerRoot, tc.root)
			}
		})
	}
}

func TestWorker_AllowRootWithoutReasonCreatesNothing(t *testing.T) {
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	spec := workerSpec("")
	spec.AllowRoot = true
	_, err := New(Config{BaseURLs: []string{n.srv.URL}}).SpawnWorker(context.Background(), spec)
	if !errors.Is(err, domain.ErrValidation) || len(n.vms) != 0 || len(n.drives) != 2 {
		t.Fatalf("err = %v, vms = %d, drives = %d", err, len(n.vms), len(n.drives))
	}
}

// A worker that already runs reports the root setting of its VM, not of the spec.
func TestWorker_AllowRootOfRunningWorker(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "vm_1", "state": "running", "allow_root": true, "allow_root_reason": "drops to 999"})
	}))
	defer srv.Close()
	h, err := New(Config{BaseURLs: []string{srv.URL}}).SpawnWorker(context.Background(), workerSpec(""))
	if want := (domain.WorkerRoot{AllowRoot: true, AllowRootReason: "drops to 999"}); err != nil || h.WorkerRoot != want {
		t.Fatalf("root = %+v, %v, want %+v", h.WorkerRoot, err, want)
	}
}
