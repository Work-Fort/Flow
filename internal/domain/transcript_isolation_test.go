// SPDX-License-Identifier: Apache-2.0
package domain

import "testing"

func TestTranscriptsIsolated(t *testing.T) {
	own := map[string]string{"ADJUTANT_CLAUDE_CONFIG_DIR": "/tmp/claude", "ADJUTANT_GEMINI_DIR": "/tmp/gemini"}
	with := func(kv ...string) map[string]string {
		env := map[string]string{}
		for k, v := range own {
			env[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			env[kv[i]] = kv[i+1]
		}
		return env
	}
	for name, tc := range map[string]struct {
		env    map[string]string
		mounts []string
		want   bool
	}{
		"own folders":                  {env: own, want: true},
		"shares elsewhere":             {env: own, mounts: []string{"/run/workfort-auth/a", "/opt/tools", "/tmp/claude2"}, want: true},
		"clone of the state drive":     {env: with("CLAUDE_CONFIG_DIR", "/state/claude"), want: true},
		"defaults":                     {want: true},
		"HOME and Copilot not scanned": {env: with("HOME", "/mnt/shares/h", "COPILOT_HOME", "/mnt/shares/c", "ADJUTANT_STATE_DIR", "/mnt/shares/s"), want: true},

		"default folder shared":       {mounts: []string{"/state/gemini"}},
		"default below a state share": {env: map[string]string{"ADJUTANT_STATE_DIR": "/mnt/shares/s"}},
		"Claude below the shares":     {env: with("CLAUDE_CONFIG_DIR", "/mnt/shares/team")},
		"Adjutant's Claude there":     {env: with("ADJUTANT_CLAUDE_CONFIG_DIR", "/mnt/shares/team/claude")},
		"Gemini in the sign-ins":      {env: with("ADJUTANT_GEMINI_DIR", "/run/workfort-auth/a")},
		"parent of the shares":        {env: with("ADJUTANT_GEMINI_DIR", "/mnt")},
		"share is the folder":         {env: own, mounts: []string{"/tmp/claude"}},
		"share is a parent":           {env: own, mounts: []string{"/tmp/"}},
		"share is the root":           {env: own, mounts: []string{"/"}},
		"share is inside":             {env: own, mounts: []string{"/tmp/claude/projects"}},
		"share target not known":      {env: own, mounts: []string{""}},
		"relative":                    {env: with("CLAUDE_CONFIG_DIR", "claude")},
		"dots":                        {env: with("ADJUTANT_GEMINI_DIR", "/tmp/../mnt/shares/x")},
		"trailing slash":              {env: with("ADJUTANT_GEMINI_DIR", "/tmp/gemini/")},
		"root":                        {env: with("CLAUDE_CONFIG_DIR", "/")},
	} {
		if got := TranscriptsIsolated(tc.env, tc.mounts); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
