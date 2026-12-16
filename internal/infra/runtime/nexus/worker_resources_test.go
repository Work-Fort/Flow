// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func limitedDriver(t *testing.T, raw string, nodes ...*statefulNexus) *Driver {
	t.Helper()
	r, err := domain.ParseWorkerResources(raw, []string{"workfort-auth-claude"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Resources: r}
	for _, n := range nodes {
		cfg.BaseURLs = append(cfg.BaseURLs, n.srv.URL)
	}
	return New(cfg)
}

func TestWorker_ResourceLimits(t *testing.T) {
	const flowDrives = "drive:flow-state=prj_flow,drive:flow-secrets=prj_flow,drive:pylon-secrets=prj_pylon"
	for _, tc := range []struct {
		name, limits string
		change       func(*domain.WorkerSpec)
		refused      string // in the message; empty if allowed
		cloned       []string
	}{
		{name: "no limits", change: func(s *domain.WorkerSpec) { s.SecretsDrive = "pylon-secrets"; s.Shares = []string{"media"} },
			cloned: []string{"flow-state", "pylon-secrets"}},
		{name: "only shares limited", limits: "share:media=prj_flow", change: func(s *domain.WorkerSpec) { s.SecretsDrive = "pylon-secrets" },
			cloned: []string{"flow-state", "pylon-secrets"}},
		{name: "allowed by name", limits: flowDrives, cloned: []string{"d_flow-state", "d_flow-secrets"}},
		{name: "allowed by id", limits: flowDrives, change: func(s *domain.WorkerSpec) { s.MasterDrive, s.SecretsDrive = "d_flow-state", "d_flow-secrets" },
			cloned: []string{"d_flow-state", "d_flow-secrets"}},
		{name: "secrets of another project", limits: flowDrives, change: func(s *domain.WorkerSpec) { s.SecretsDrive = "pylon-secrets" }, refused: "pylon-secrets"},
		{name: "secrets of another project by id", limits: flowDrives, change: func(s *domain.WorkerSpec) { s.SecretsDrive = "d_pylon-secrets" }, refused: "d_pylon-secrets"},
		{name: "master of another project by id", limits: flowDrives, change: func(s *domain.WorkerSpec) { s.MasterDrive = "d_pylon-secrets" }, refused: "d_pylon-secrets"},
		{name: "another worker's secrets", limits: flowDrives, change: func(s *domain.WorkerSpec) { s.SecretsDrive = "sec-wi-other" }, refused: "sec-wi-other"},
		{name: "another project", limits: flowDrives, change: func(s *domain.WorkerSpec) { s.ProjectID = "prj_x" }, refused: "flow-state"},
		{name: "no project", limits: flowDrives, change: func(s *domain.WorkerSpec) { s.ProjectID = "" }, refused: "flow-state"},
		{name: "unknown drive", limits: flowDrives, change: func(s *domain.WorkerSpec) { s.SecretsDrive = "nope" }, refused: "nope"},
		{name: "path in a drive name", limits: flowDrives, change: func(s *domain.WorkerSpec) { s.SecretsDrive = "../drives/flow-secrets?x" }, refused: "flow-secrets?x"},
		{name: "allowed share", limits: "share:media=prj_flow", change: func(s *domain.WorkerSpec) { s.Shares = []string{"media", "workfort-auth-claude"} },
			cloned: []string{"flow-state", "flow-secrets"}},
		{name: "share of another project", limits: "share:media=prj_x", change: func(s *domain.WorkerSpec) { s.Shares = []string{"workfort-auth-claude", "media"} }, refused: "media"},
		{name: "unlisted share", limits: "share:media=prj_flow", change: func(s *domain.WorkerSpec) { s.Shares = []string{"other"} }, refused: "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := newStatefulNexus(t, "flow-state", "flow-secrets", "pylon-secrets", "sec-wi-other")
			spec := workerSpec("")
			spec.ProjectID = "prj_flow"
			if tc.change != nil {
				tc.change(&spec)
			}
			_, err := limitedDriver(t, tc.limits, n).SpawnWorker(context.Background(), spec)
			if !slices.Equal(n.cloned, tc.cloned) {
				t.Errorf("cloned %v, want %v", n.cloned, tc.cloned)
			}
			if tc.refused == "" {
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(tc.limits, "drive:") && len(n.lookups) != 0 {
					t.Errorf("drives looked up without limits: %v", n.lookups)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refused) || strings.Contains(err.Error(), "prj_") {
				t.Errorf("err = %v, want it to name %s", err, tc.refused)
			}
			if errors.Is(err, domain.ErrWorkerCapacity) || errors.Is(err, domain.ErrRuntimeUnavailable) {
				t.Errorf("err = %v would be retried", err)
			}
			if len(n.drives) != 4 || len(n.vms) != 0 {
				t.Errorf("created drives %v, vms %v", n.drives, n.vms)
			}
		})
	}
}

func TestWorker_FailedDriveLookupRefuses(t *testing.T) {
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	n.failures = map[string]bool{"GET /v1/drives/flow-secrets": true}
	spec := workerSpec("")
	spec.ProjectID = "prj_flow"
	_, err := limitedDriver(t, "drive:flow-state=prj_flow,drive:flow-secrets=prj_flow", n).SpawnWorker(context.Background(), spec)
	if err == nil || !strings.Contains(err.Error(), "flow-secrets") || len(n.cloned) != 0 {
		t.Fatalf("err = %v, cloned %v", err, n.cloned)
	}
}

// The same ID or name can be another drive on another node.
func TestWorker_DrivesAreCheckedOnEveryNode(t *testing.T) {
	const limits = "drive:flow-state=prj_flow,drive:flow-secrets=prj_flow"
	spec := workerSpec("")
	spec.ProjectID, spec.SecretsDrive = "prj_flow", "d_flow-secrets"

	full := newStatefulNexus(t, "flow-state", "flow-secrets")
	full.refuseVM = "vm count quota exceeded"
	other := newStatefulNexus(t, "flow-state", "pylon-secrets")
	other.drives["pylon-secrets"].ID = "d_flow-secrets"
	_, err := limitedDriver(t, limits, full, other).SpawnWorker(context.Background(), spec)
	if !errors.Is(err, domain.ErrPermissionDenied) || len(other.cloned) != 0 {
		t.Fatalf("err = %v, cloned %v", err, other.cloned)
	}

	// A node without the drives is passed over.
	empty, good := newStatefulNexus(t), newStatefulNexus(t, "flow-state", "flow-secrets")
	if h, err := limitedDriver(t, limits, empty, good).SpawnWorker(context.Background(), spec); err != nil || h.Node != good.srv.URL {
		t.Fatalf("handle = %+v, %v", h, err)
	}
}

func TestWorkerDriveName(t *testing.T) {
	a, b := newStatefulNexus(t), newStatefulNexus(t, "flow-state")
	d := limitedDriver(t, "", a, b)
	if name, err := d.WorkerDriveName(context.Background(), "d_flow-state", ""); name != "flow-state" || err != nil {
		t.Errorf("= %q, %v", name, err)
	}
	if _, err := d.WorkerDriveName(context.Background(), "d_flow-state", a.srv.URL); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("pinned elsewhere: %v", err)
	}
}
