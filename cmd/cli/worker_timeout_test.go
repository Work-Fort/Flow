// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"math"
	"testing"
)

func TestWorkerTimeoutText(t *testing.T) {
	for in, want := range map[string]uint32{
		"2h": 7200, "90m": 5400, " 1h30m ": 5400, "48h": 172800, "0": 0, "0s": 0, "Unlimited": 0, "4294967295s": math.MaxUint32,
	} {
		if got, err := parseWorkerTimeout(in); err != nil || got != want {
			t.Errorf("%q = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "-1h", "500ms", "1.5s", "4294967296s", "7200", "forever", "inherit"} {
		if got, err := parseWorkerTimeout(in); err == nil {
			t.Errorf("%q = %d, want an error", in, got)
		}
	}
	for in, want := range map[uint32]string{
		0: "Unlimited", 1: "1 second", 60: "1 minute", 3600: "1 hour", 5400: "1 hour 30 minutes", 7200: "2 hours", 172800: "48 hours", 3661: "1 hour 1 minute 1 second",
	} {
		if got := formatWorkerTimeout(in); got != want {
			t.Errorf("%d = %q, want %q", in, got, want)
		}
	}
}

// --worker-timeout changes max_duration_sec of the runtime config and nothing else.
func TestCLI_InstancesWorkerTimeout(t *testing.T) {
	const get, patch, post = "GET /v1/instances/app", "PATCH /v1/instances/app", "POST /v1/instances"
	inst := `{"id":"ins_1","name":"app","status":"active","integration_configs":[{"adapter_type":"chat","config":{"channel":"app"}},` +
		`{"adapter_type":"runtime","config":{"cores":4,"env":{"A":"1"},"max_duration_sec":60,"tool_vm":{"image":"img","max_duration_sec":30}}}]}`
	sent := func(config string) string {
		return `{"integration_configs":[{"adapter_type":"chat","config":{"channel":"app"}},{"adapter_type":"runtime","config":` + config + `}]}`
	}
	const rest = `"tool_vm":{"image":"img","max_duration_sec":30}}`
	url, tok, requests := cliServer(t, map[string]string{get: inst, patch: inst, post: inst, "GET /v1/instances/bare": `{"id":"ins_2"}`})
	update := func(args ...string) []string { return append([]string{"instances", "update", "app"}, args...) }
	create := func(args ...string) []string {
		return append([]string{"instances", "create", "--template", "t", "--team", "tm", "--name", "app"}, args...)
	}
	runCases(t, url, tok, requests, []cliCase{
		{args: update("--worker-timeout", "4h"), requests: []string{get, patch + " " + sent(`{"cores":4,"env":{"A":"1"},"max_duration_sec":14400,`+rest)}},
		{args: update("--worker-timeout", "unlimited"), requests: []string{get, patch + " " + sent(`{"cores":4,"env":{"A":"1"},"max_duration_sec":0,`+rest)}},
		{args: update("--worker-timeout", "inherit"), requests: []string{get, patch + " " + sent(`{"cores":4,"env":{"A":"1"},`+rest)}},
		{args: update("--configs", `[{"adapter_type":"runtime","config":{"cores":2}}]`, "--worker-timeout", "2h"),
			requests: []string{patch + ` {"integration_configs":[{"adapter_type":"runtime","config":{"cores":2,"max_duration_sec":7200}}]}`}},
		{args: update("--worker-timeout", "soon"), requests: []string{get}, out: []string{"--worker-timeout", "inherit"}, fails: true},
		{args: []string{"instances", "update", "bare", "--worker-timeout", "2h"}, requests: []string{"GET /v1/instances/bare"}, out: []string{"no runtime config"}, fails: true},
		{args: create("--configs", `[{"adapter_type":"runtime","config":{}}]`, "--worker-timeout", "90m"),
			requests: []string{post + ` {"integration_configs":[{"adapter_type":"runtime","config":{"max_duration_sec":5400}}],"name":"app","team_id":"tm","template_id":"t"}`}},
		{args: create("--worker-timeout", "90m"), requests: []string{}, out: []string{"no runtime config"}, fails: true},
	})
}
