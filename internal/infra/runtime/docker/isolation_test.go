// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestSpawnWorker_IsolatedTranscripts(t *testing.T) {
	claude, _ := domain.AgentProviderClaude.SignIn()
	signIn := &domain.WorkerSignIn{Volume: domain.SignInVolumePrefix + "p", Mount: claude.Mount, IsolatedSubfolders: claude.IsolatedSubfolders}
	for name, tc := range map[string]struct {
		change func(*domain.WorkerSpec)
		tools  string
		want   bool
	}{
		"own container":        {want: true},
		"own workspace volume": {change: func(s *domain.WorkerSpec) { s.Env["CLAUDE_CONFIG_DIR"] = "/workspace/.claude" }, want: true},
		"kept workspace": {change: func(s *domain.WorkerSpec) {
			s.Env["CLAUDE_CONFIG_DIR"], s.KeepWorkspace = "/workspace/.claude", true
		}},
		"no run":                 {change: func(s *domain.WorkerSpec) { s.RunID = "" }},
		"sign-in volume":         {change: func(s *domain.WorkerSpec) { s.SignIn, s.AgentProviderID = signIn, "p" }},
		"folder in the sign-ins": {change: func(s *domain.WorkerSpec) { s.Env["ADJUTANT_GEMINI_DIR"] = "/run/workfort-auth/a" }},
		"relative folder":        {change: func(s *domain.WorkerSpec) { s.Env["CLAUDE_CONFIG_DIR"] = "claude" }},
		"tools in the folder":    {tools: "/state/claude/tools"},
	} {
		t.Run(name, func(t *testing.T) {
			f, sock := newFakeEngine(t)
			d := newTestDriver(t, sock, func(c *Config) { c.ToolsMount = tc.tools })
			spec := testSpec()
			spec.RunID = "run_1"
			if tc.change != nil {
				tc.change(&spec)
			}
			if _, err := d.SpawnWorker(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(f.containers[testContainer].body.Env, "FLOW_ISOLATED_TRANSCRIPT_STATE=1"); got != tc.want {
				t.Errorf("isolated = %v, want %v", got, tc.want)
			}
		})
	}
}
