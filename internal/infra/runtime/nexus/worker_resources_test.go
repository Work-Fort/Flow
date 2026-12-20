// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"errors"
	"fmt"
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

// missingFolder is Nexus's answer when the folder of workfort-auth/acct does not
// exist.
const missingFolder = `host share "workfort-auth/acct": directory "/srv/workfort/auth/acct" does not exist: create it on the host`

// Only a missing folder means that the account needs a sign-in. The other
// answers are setup mistakes and fail the start with Nexus's reason.
func TestWorker_CredentialFolderRefused(t *testing.T) {
	const acct = "workfort-auth/acct"
	for name, tc := range map[string]struct {
		answer, share string
		want          bool
	}{
		"missing folder":   {answer: missingFolder, share: acct, want: true},
		"no subpaths":      {answer: `host share "workfort-auth" does not allow subpaths, requested "workfort-auth/acct": set allow_subpaths`, share: acct},
		"unknown share":    {answer: `unknown host share "workfort-auth/acct": not configured`, share: acct},
		"symlink":          {answer: `host share "workfort-auth/acct": "/srv/workfort/auth/acct" leads outside the share through a symlink: refused`, share: acct},
		"not a directory":  {answer: `host share "workfort-auth/acct": "/srv/workfort/auth/acct" is not a directory: refused`, share: acct},
		"missing parent":   {answer: `host share "workfort-auth/acct": directory "/srv/workfort/auth" does not exist: create it`, share: acct},
		"another account":  {answer: missingFolder, share: "workfort-auth/acct-2"},
		"not a credential": {answer: missingFolder},
	} {
		for _, atStart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/at start %v", name, atStart), func(t *testing.T) {
				n := newStatefulNexus(t, "flow-state", "flow-secrets")
				n.noFolder, n.noFolderAtStart = tc.answer, atStart
				spec := workerSpec("")
				spec.CredentialShare = tc.share
				_, err := limitedDriver(t, "", n).SpawnWorker(context.Background(), spec)
				if err == nil || errors.Is(err, domain.ErrCredentialShareRefused) != tc.want {
					t.Fatalf("err = %v, want refused %v", err, tc.want)
				}
				if !strings.Contains(strings.ReplaceAll(err.Error(), `\"`, `"`), tc.answer) {
					t.Errorf("err = %v, want Nexus's reason", err)
				}
				if len(n.vms) != 0 || len(n.drives) != 2 {
					t.Errorf("left behind: vms %v, drives %v", n.vms, n.drives)
				}
			})
		}
	}

	// Another node may have the folder; otherwise the refusal is reported.
	a, b := newStatefulNexus(t, "flow-state", "flow-secrets"), newStatefulNexus(t, "flow-state", "flow-secrets")
	a.noFolder = missingFolder
	spec := workerSpec("")
	spec.CredentialShare = "workfort-auth/acct"
	if h, err := limitedDriver(t, "", a, b).SpawnWorker(context.Background(), spec); err != nil || h.Node != b.srv.URL {
		t.Errorf("second node: %+v, %v", h, err)
	}
	c := newStatefulNexus(t)
	if _, err := limitedDriver(t, "", a, c).SpawnWorker(context.Background(), spec); !errors.Is(err, domain.ErrCredentialShareRefused) {
		t.Errorf("no node: %v", err)
	}
}
