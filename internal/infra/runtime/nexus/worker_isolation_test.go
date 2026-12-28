// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func shareMount(entry, target string) map[string]any {
	return map[string]any{"entry": entry, "container_path": target}
}

// A VM is told that its transcripts are its own only if Nexus said where all of
// its shares are, and before it starts.
func TestWorker_IsolatedTranscripts(t *testing.T) {
	const auth = "workfort-auth-claude" // the share of workerSpec
	authMount := shareMount(auth, "/run/workfort-auth/claude")
	for name, tc := range map[string]struct {
		noRun  bool
		env    map[string]string
		shares []string // attached by Nexus itself
		mounts []map[string]any
		want   bool
	}{
		"own folders":                {mounts: []map[string]any{authMount}, want: true},
		"on the cloned drive":        {env: map[string]string{"ADJUTANT_CLAUDE_CONFIG_DIR": "/state/claude"}, mounts: []map[string]any{authMount}, want: true},
		"tools attached by Nexus":    {shares: []string{"tools"}, mounts: []map[string]any{authMount, shareMount("tools", "/opt/tools")}, want: true},
		"no run":                     {noRun: true, mounts: []map[string]any{authMount}},
		"older Nexus":                {},
		"share without a mount":      {shares: []string{"tools"}, mounts: []map[string]any{authMount}},
		"share on the folder":        {mounts: []map[string]any{shareMount(auth, "/tmp/claude")}},
		"share above the folder":     {mounts: []map[string]any{shareMount(auth, "/tmp")}},
		"share inside, by Nexus":     {shares: []string{"x"}, mounts: []map[string]any{authMount, shareMount("x", "/tmp/gemini/antigravity-cli/brain")}},
		"folder in the shares":       {env: map[string]string{"CLAUDE_CONFIG_DIR": "/mnt/shares/team"}, mounts: []map[string]any{authMount}},
		"folder in the sign-ins":     {env: map[string]string{"ADJUTANT_GEMINI_DIR": "/run/workfort-auth/x"}, mounts: []map[string]any{authMount}},
		"folder not an absolute one": {env: map[string]string{"CLAUDE_CONFIG_DIR": "../claude"}, mounts: []map[string]any{authMount}},
	} {
		t.Run(name, func(t *testing.T) {
			n := newStatefulNexus(t, "flow-state", "flow-secrets")
			n.shares, n.shareMounts = append([]string{auth}, tc.shares...), tc.mounts
			spec := isolatedSpec(tc.env)
			if tc.noRun {
				spec.RunID = ""
			}
			if _, err := New(Config{BaseURLs: []string{n.srv.URL}}).SpawnWorker(context.Background(), spec); err != nil {
				t.Fatal(err)
			}
			wantIsolated(t, n, tc.want)
			if strings.Contains(n.lastVMRaw, domain.EnvIsolatedTranscripts) {
				t.Error("claimed before Nexus said what is mounted")
			}
		})
	}
}

func isolatedSpec(env map[string]string) domain.WorkerSpec {
	spec := workerSpec("")
	spec.RunID = "run_1"
	spec.Env["ADJUTANT_CLAUDE_CONFIG_DIR"], spec.Env["ADJUTANT_GEMINI_DIR"] = "/tmp/claude", "/tmp/gemini"
	for k, v := range env {
		spec.Env[k] = v
	}
	return spec
}

func wantIsolated(t *testing.T, n *statefulNexus, isolated bool) {
	t.Helper()
	var want []string
	if isolated {
		want = []string{`created {"set":{"FLOW_ISOLATED_TRANSCRIPT_STATE":"1"}}`}
	}
	if !slices.Equal(n.envPatches, want) {
		t.Errorf("env patches = %q, want %q", n.envPatches, want)
	}
}

// A kept work drive has the transcripts of an earlier run.
func TestWorker_IsolatedTranscriptsKeptDrive(t *testing.T) {
	for dir, want := range map[string]bool{"/tmp/claude": true, "/state/claude": false} {
		n := newStatefulNexus(t, "flow-state", "flow-secrets")
		d := New(Config{BaseURLs: []string{n.srv.URL}})
		kept, _ := releasedWorker(t, d, n)
		n.drives[keptWork].MountPath = "/state"
		n.shareMounts = []map[string]any{shareMount("workfort-auth-claude", "/run/workfort-auth/claude")}
		spec := isolatedSpec(map[string]string{"ADJUTANT_CLAUDE_CONFIG_DIR": dir})
		spec.KeepWorkspace, spec.WorkspaceNode = true, kept.WorkspaceNode
		if _, err := d.SpawnWorker(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		t.Run(dir, func(t *testing.T) { wantIsolated(t, n, want) })
	}
}

// The worker starts all the same if it cannot be told.
func TestWorker_IsolatedTranscriptsPatchFails(t *testing.T) {
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	n.shareMounts = []map[string]any{shareMount("workfort-auth-claude", "/run/workfort-auth/claude")}
	d := New(Config{BaseURLs: []string{n.srv.URL}})
	spec := isolatedSpec(nil)
	spec.BeforeStart = func(context.Context, domain.WorkerPlacement) {
		if len(n.envPatches) != 0 {
			t.Error("the patch went through")
		}
	}
	n.failEnv = true
	if _, err := d.SpawnWorker(context.Background(), spec); err != nil || n.vms[keptVM].State != "running" {
		t.Fatalf("worker not started: %v", err)
	}
}
