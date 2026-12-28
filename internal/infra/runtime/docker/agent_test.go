// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func testAgentSpec() domain.AgentContainerSpec {
	return domain.AgentContainerSpec{
		AgentID:       "onboarding",
		Image:         testImage,
		Env:           map[string]string{"FLOW_URL": "http://flow:17200", "ROLE": "onboarding"},
		Secrets:       []domain.WorkerSecret{{Path: "/run/workfort/provider/api-key", Data: "provider-secret"}},
		NetworkID:     "workfort-local",
		StateVolume:   "workfort-agent-onboarding-state",
		RestartPolicy: "unless-stopped",
		WorkerSizing:  domain.WorkerSizing{Cores: 1, MemoryGiB: 2},
	}
}

func archiveNames(t *testing.T, archive []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(archive))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		out[hdr.Name] = string(data)
	}
}

func TestCreateAgent(t *testing.T) {
	f, sock := newFakeEngine(t)
	flow, hive := newFakeMinter("flow"), newFakeMinter("hive")
	d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{flow, hive} })

	spec := testAgentSpec()
	spec.SecretsVolume, spec.SecretsReadOnly = "onboarding-secrets", true
	spec.Shares = []string{"team-share"}
	res, err := d.CreateAgent(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != domain.WakeStatusWaking || res.AgentID != "onboarding" || res.NexusVMID != "cid1" {
		t.Fatalf("res = %+v", res)
	}
	c := f.containers["workfort-agent-onboarding"]
	if c == nil || c.status != "running" {
		t.Fatalf("container = %+v", c)
	}
	if want := map[string]string{labelLocal: "1", labelAgent: "onboarding", labelFingerprint: c.body.Labels[labelFingerprint]}; !mapsEqual(c.body.Labels, want) || len(want[labelFingerprint]) != 64 {
		t.Errorf("labels = %v", c.body.Labels)
	}
	checkLimitedRights(t, c)
	if !strings.Contains(c.raw, `"RestartPolicy":{"Name":"unless-stopped"}`) {
		t.Errorf("restart policy missing: %s", c.raw)
	}
	hc := c.body.HostConfig
	if hc.NanoCpus != 1e9 || hc.Memory != 2<<30 || hc.NetworkMode != "workfort-local" {
		t.Errorf("host config = %+v", hc)
	}
	wantMounts := []mount{
		{Type: "volume", Source: "workfort-agent-onboarding-state", Target: "/workspace"},
		{Type: "volume", Source: "workfort-agent-onboarding-runner", Target: "/state"},
		{Type: "volume", Source: "workfort-agent-onboarding-runner-private", Target: "/var/lib/adjutant/state"},
		{Type: "volume", Source: "workfort-tools", Target: "/opt/workfort/tools", ReadOnly: true},
		{Type: "volume", Source: "onboarding-secrets", Target: "/mnt/secrets", ReadOnly: true},
		{Type: "volume", Source: "team-share", Target: "/mnt/shares/team-share"},
	}
	if !slices.Equal(hc.Mounts, wantMounts) {
		t.Errorf("mounts = %+v", hc.Mounts)
	}
	if want := []string{
		"ADJUTANT_RUNTIME=adjutant-acp",
		"FLOW_TOKEN_FILE=/run/workfort/keys/flow", "FLOW_URL=http://flow:17200", "HIVE_TOKEN_FILE=/run/workfort/keys/hive", "ROLE=onboarding",
	}; !slices.Equal(c.body.Env, want) {
		t.Errorf("env = %v", c.body.Env)
	}
	if strings.Contains(c.raw, "provider-secret") || strings.Contains(c.raw, "secret-") {
		t.Errorf("secret leaked into container config: %s", c.raw)
	}
	files := archiveNames(t, c.archive)
	if files["run/workfort/keys/flow"] != "secret-flow-1" || files["run/workfort/keys/hive"] != "secret-hive-1" ||
		files["run/workfort/provider/api-key"] != "provider-secret" {
		t.Errorf("archive = %v", files)
	}
	if flow.live["onboarding"] != 1 || hive.runtimes[0] != runtimeACP {
		t.Errorf("keys: flow %v, hive runtimes %v", flow.live, hive.runtimes)
	}
	if _, ok := f.volumes["workfort-agent-onboarding-state"]; !ok {
		t.Errorf("state volume missing: %v", f.volumes)
	}

	// Waking it again finds it running; once stopped, it starts again.
	if res, err := d.WakeAgent(t.Context(), domain.WakeAgentRequest{AgentID: "onboarding"}); err != nil || res.Status != domain.WakeStatusAlreadyRunning {
		t.Fatalf("wake running: %+v %v", res, err)
	}
	if was, err := d.StopAgent(t.Context(), "onboarding"); err != nil || !was {
		t.Fatalf("stop: was running %v, %v", was, err)
	}
	if c.status != "exited" {
		t.Fatalf("after stop: %s", c.status)
	}
	if was, err := d.StopAgent(t.Context(), "onboarding"); err != nil || was {
		t.Fatalf("second stop: was running %v, %v", was, err)
	}
	res, err = d.CreateAgent(t.Context(), spec)
	if err != nil || res.Status != domain.WakeStatusWaking || res.NexusVMID != "cid1" || c.status != "running" {
		t.Fatalf("create of an existing agent: %+v %v (status %s)", res, err, c.status)
	}
	if flow.minted != 1 {
		t.Errorf("existing container got new keys: %d", flow.minted)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func TestCreateAgentRefusesForeignVolumes(t *testing.T) {
	state := func(s *domain.AgentContainerSpec, v string) { s.StateVolume = v }
	secrets := func(s *domain.AgentContainerSpec, v string) { s.SecretsVolume = v }
	share := func(s *domain.AgentContainerSpec, v string) { s.Shares = []string{"team", v} }
	own := map[string]string{labelLocal: "1", labelAgent: "onboarding"}
	for name, tc := range map[string]struct {
		set    func(*domain.AgentContainerSpec, string)
		volume string
		labels map[string]string // nil: the volume does not exist
	}{
		"state: other agent":        {state, "other-state", map[string]string{labelLocal: "1", labelAgent: "other"}},
		"state: service data":       {state, "hive-data", map[string]string{labelLocal: "1"}},
		"state: no labels":          {state, "someone", map[string]string{}},
		"state: share":              {state, "team-share", map[string]string{labelLocal: "1", labelShare: "1"}},
		"state: default, foreign":   {state, "workfort-agent-onboarding-state", map[string]string{labelLocal: "1"}},
		"secrets: other agent":      {secrets, "other-secrets", map[string]string{labelLocal: "1", labelAgent: "other"}},
		"secrets: service data":     {secrets, "hive-data", map[string]string{labelLocal: "1"}},
		"share: other agent":        {share, "other-state", map[string]string{labelLocal: "1", labelAgent: "other"}},
		"share: own state":          {share, "my-state", own},
		"share: labelLocal only":    {share, "hive-data", map[string]string{labelLocal: "1"}},
		"share: workspace":          {share, "workfort-ws-wi_1", map[string]string{labelLocal: "1", labelWorkItem: "wi_1"}},
		"share: sign-in":            {share, "workfort-signin-ap_1", signInVolumeLabels("ap_1")},
		"state: future workspace":   {state, "workfort-ws-wi_1", nil},
		"secrets: future sign-in":   {secrets, "workfort-signin-ap_1", nil},
		"share: future state":       {share, "workfort-agent-other-state", nil},
		"state: future state":       {state, "workfort-agent-onboarding-b-state", nil},
		"state: own runner data":    {state, "workfort-agent-onboarding-runner", nil},
		"state: other runner data":  {state, "workfort-agent-other-runner", nil},
		"secrets: own runner data":  {secrets, "workfort-agent-onboarding-runner", nil},
		"share: own runner data":    {share, "workfort-agent-onboarding-runner", own},
		"share: other runner data":  {share, "workfort-agent-other-runner", nil},
		"state: own runner state":   {state, testRunnerState, nil},
		"state: other runner state": {state, "workfort-agent-other-runner-private", nil},
		"secrets: own runner state": {secrets, testRunnerState, nil},
		"share: own runner state":   {share, testRunnerState, own},
		"runner state: foreign":     {func(*domain.AgentContainerSpec, string) {}, testRunnerState, map[string]string{labelLocal: "1", labelAgent: "other"}},
		"runner data: foreign":      {func(*domain.AgentContainerSpec, string) {}, "workfort-agent-onboarding-runner", map[string]string{labelLocal: "1", labelAgent: "other"}},
		"share: tools, not created": {share, "my-tools", nil},
	} {
		t.Run(name, func(t *testing.T) {
			f, sock := newFakeEngine(t)
			m := newFakeMinter("flow")
			m.live["onboarding"] = 1
			d := newTestDriver(t, sock, func(c *Config) {
				c.Minters = []KeyMinter{m}
				c.ToolsVolume = "my-tools"
			})
			volumes := 0
			if tc.labels != nil {
				f.volumes[tc.volume] = tc.labels
				volumes = 1
			}
			spec := testAgentSpec()
			tc.set(&spec, tc.volume)
			_, err := d.CreateAgent(t.Context(), spec)
			if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), tc.volume) {
				t.Fatalf("err = %v", err)
			}
			if len(f.containers) != 0 || len(f.volumes) != volumes {
				t.Errorf("created: containers %v, volumes %v", f.containers, f.volumes)
			}
			if m.minted != 0 || m.live["onboarding"] != 1 {
				t.Errorf("keys changed: minted %d, live %v", m.minted, m.live)
			}
		})
	}
}

func TestCreateAgentReusesOwnVolumes(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	spec := testAgentSpec()
	spec.StateVolume, spec.SecretsVolume, spec.Shares = "onb-state", "workfort-agent-onboarding-secrets", []string{"team"}
	if _, err := d.CreateAgent(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if l := f.volumes["team"]; l[labelShare] != "1" || l[labelAgent] != "" {
		t.Errorf("share labels = %v", l)
	}
	for _, v := range []string{"onb-state", "workfort-agent-onboarding-secrets"} {
		if l := f.volumes[v]; l[labelAgent] != "onboarding" || l[labelShare] != "" {
			t.Errorf("%s labels = %v", v, l)
		}
	}
	// The container is removed by hand; its volumes are still the agent's.
	delete(f.containers, "workfort-agent-onboarding")
	if res, err := d.CreateAgent(t.Context(), spec); err != nil || res.Status != domain.WakeStatusWaking {
		t.Fatalf("recreate: %+v %v", res, err)
	}
	// Another agent may use the share, but not the state.
	spec.AgentID, spec.StateVolume, spec.SecretsVolume = "other", "workfort-agent-other-state", ""
	if _, err := d.CreateAgent(t.Context(), spec); err != nil {
		t.Fatalf("share with another agent: %v", err)
	}
}

func TestCreateAgentSignIn(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{newFakeMinter("hive")} })
	spec := testAgentSpec()
	spec.AgentProvider, spec.AgentProviderID = "claude", "ap_1"
	spec.SignIn = &domain.WorkerSignIn{Volume: "workfort-signin-ap_1", Mount: "/home/agent/.claude", IsolatedSubfolders: []string{"projects"}}
	if _, err := d.CreateAgent(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	c := f.containers["workfort-agent-onboarding"]
	mounts := c.body.HostConfig.Mounts
	if !slices.Contains(mounts, mount{Type: "volume", Source: "workfort-signin-ap_1", Target: "/home/agent/.claude"}) ||
		!slices.Contains(mounts, mount{Type: "volume", Source: "workfort-agent-onboarding-session-projects", Target: "/home/agent/.claude/projects"}) {
		t.Errorf("mounts = %+v", mounts)
	}
	if got := f.volumes["workfort-agent-onboarding-session-projects"]; got[labelAgent] != "onboarding" || got[labelWorkItem] != "" {
		t.Errorf("session volume labels = %v", got)
	}
	if got := f.volumes["workfort-signin-ap_1"]; got[labelSignIn] != "ap_1" {
		t.Errorf("sign-in volume labels = %v", got)
	}
}

func TestCreateAgentRollsBack(t *testing.T) {
	f, sock := newFakeEngine(t)
	m := newFakeMinter("flow")
	d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{m} })
	f.fail["POST /containers/cid1/start"] = 500
	if _, err := d.CreateAgent(t.Context(), testAgentSpec()); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if f.containers["workfort-agent-onboarding"] != nil || len(m.live) != 0 {
		t.Errorf("not rolled back: containers %v, keys %v", f.containers, m.live)
	}
	if _, ok := f.volumes["workfort-agent-onboarding-state"]; !ok {
		t.Error("state volume removed")
	}
}

func TestCreateAgentRefusesWorkerName(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	f.seed("workfort-agent-onboarding", "exited", map[string]string{labelWorkItem: "wi_1"})
	if _, err := d.CreateAgent(t.Context(), testAgentSpec()); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateAgentValidation(t *testing.T) {
	_, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	for name, mutate := range map[string]func(*domain.AgentContainerSpec){
		"agent id":       func(s *domain.AgentContainerSpec) { s.AgentID = "../x" },
		"image":          func(s *domain.AgentContainerSpec) { s.Image = " " },
		"sizing":         func(s *domain.AgentContainerSpec) { s.Cores = -1 },
		"secret path":    func(s *domain.AgentContainerSpec) { s.Secrets[0].Path = "/etc/passwd" },
		"state volume":   func(s *domain.AgentContainerSpec) { s.StateVolume = "/host" },
		"secrets volume": func(s *domain.AgentContainerSpec) { s.SecretsVolume = s.StateVolume },
		"share":          func(s *domain.AgentContainerSpec) { s.Shares = []string{"a", "a"} },
		"restart":        func(s *domain.AgentContainerSpec) { s.RestartPolicy = "sometimes" },
		"sign-in":        func(s *domain.AgentContainerSpec) { s.SignIn = &domain.WorkerSignIn{Volume: "v", Mount: "/"} },
	} {
		spec := testAgentSpec()
		mutate(&spec)
		if _, err := d.CreateAgent(t.Context(), spec); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestStopAgentWithoutContainer(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	f.seed("workfort-agent-erin", "running", map[string]string{labelWorkItem: "wi_2"})
	for _, id := range []string{"nobody", "../etc", "erin"} {
		if was, err := d.StopAgent(t.Context(), id); err != nil || was {
			t.Errorf("%s: was running %v, %v", id, was, err)
		}
	}
	if f.containers["workfort-agent-erin"].status != "running" {
		t.Error("a worker was stopped")
	}
}
