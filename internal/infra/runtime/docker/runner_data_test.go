// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	testRunnerData  = "workfort-agent-onboarding-runner"
	testRunnerState = "workfort-agent-onboarding-runner-private"
	claudeCopy      = "claude/.credentials.json"
	agyCopy         = "gemini/antigravity-cli/antigravity-oauth-token"
	claudeMarker    = ".workfort-keeper-copy-claude"
	agyMarker       = ".workfort-keeper-copy-antigravity"
)

func TestRunnerDataVolume(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	spec := testAgentSpec()
	create := func() *fakeContainer {
		t.Helper()
		if _, err := d.CreateAgent(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		return f.containers[agentContainerName(spec.AgentID)]
	}
	c := create()
	if want := map[string]string{labelLocal: "1", labelAgent: "onboarding", labelRunnerData: "1"}; !maps.Equal(f.volumes[testRunnerData], want) {
		t.Errorf("labels = %v", f.volumes[testRunnerData])
	}
	if !maps.Equal(f.volumes[testRunnerState], f.volumes[testRunnerData]) {
		t.Errorf("labels of the state volume = %v", f.volumes[testRunnerState])
	}
	if !slices.Contains(archiveDirs(c.archive), "var/lib/adjutant/state/ 0700 999:999") {
		t.Errorf("owned = %v", archiveDirs(c.archive))
	}
	want := []string{"state/ 0711 1000:1001", "state/claude/ 0700 1000:1001", "state/gemini/ 0700 1000:1001", "state/copilot/ 0700 1000:1001"}
	got := slices.DeleteFunc(archiveDirs(c.archive), func(dir string) bool { return !strings.HasPrefix(dir, "state/") })
	if !slices.Equal(got, want) {
		t.Errorf("owned = %v", got)
	}

	// Recreated, the agent finds its data again.
	f.set(func() {
		f.putFile(testRunnerData, "sharkfin-watch.state")
		f.putFile(testRunnerState, "cron.json")
		delete(f.containers, "workfort-agent-onboarding")
	})
	if c = create(); !slices.Contains(mountsOf(c), testRunnerData+":/state") || !f.files[testRunnerData]["sharkfin-watch.state"] ||
		!slices.Contains(mountsOf(c), testRunnerState+":/var/lib/adjutant/state") || !f.files[testRunnerState]["cron.json"] {
		t.Errorf("mounts %v, files %v", mountsOf(c), f.files)
	}

	// Another agent has another volume.
	spec.AgentID, spec.StateVolume = "other", "workfort-agent-other-state"
	if got := mountsOf(create()); !slices.Contains(got, "workfort-agent-other-runner:/state") || slices.Contains(got, testRunnerData+":/state") {
		t.Errorf("mounts of the other agent = %v", got)
	}
}

// When the image starts as root, the runner and the tools can both read the
// secrets and neither can change them. Tools' data is theirs, and the runner's
// state is the runner's.
func TestRunnerDataVolume_RootImage(t *testing.T) {
	for _, user := range []string{"", "0", "0:0", "root"} {
		f, sock := newFakeEngine(t)
		f.imageUser = user
		d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{newFakeMinter("hive")} })
		spec := testAgentSpec()
		spec.AgentProvider, spec.AgentProviderID = "claude", "ap_1"
		spec.SignIn = &domain.WorkerSignIn{Volume: testSignInVolume, Mount: "/state/claude", IsolatedSubfolders: []string{"projects"}}
		spec.Secrets = []domain.WorkerSecret{{Path: "/run/workfort/network/proxy.env", Data: "p"}, {Path: "/run/workfort/provider/ca.pem", Data: "c"}}
		if _, err := d.CreateAgent(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		archive := f.containers["workfort-agent-onboarding"].archive
		dirs := archiveDirs(archive)
		for _, want := range []string{
			"var/lib/adjutant/state/ 0700 999:999", "state/ 0711 1000:1000", "state/claude/ 0700 1000:1000", "state/gemini/ 0700 1000:1000",
			"state/copilot/ 0700 1000:1000", "state/claude/projects/ 0700 1000:1000",
			"run/workfort/ 0755 0:0", "run/workfort/keys/ 0755 0:0", "run/workfort/network/ 0755 0:0", "run/workfort/provider/ 0755 0:0",
		} {
			if !slices.Contains(dirs, want) {
				t.Errorf("user %q: no %q in %v", user, want, dirs)
			}
		}
		var files []string
		for tr := tar.NewReader(bytes.NewReader(archive)); ; {
			hdr, err := tr.Next()
			if err != nil {
				break
			}
			if (hdr.Uid == 0 || hdr.Gid == 0) && !strings.HasPrefix(hdr.Name, "run/workfort/") {
				t.Errorf("user %q: root owns %s", user, hdr.Name)
			}
			if hdr.Typeflag == tar.TypeReg {
				files = append(files, fmt.Sprintf("%s %04o %d:%d", hdr.Name, hdr.Mode, hdr.Uid, hdr.Gid))
			}
		}
		if want := []string{"run/workfort/keys/hive 0444 0:0", "run/workfort/network/proxy.env 0444 0:0", "run/workfort/provider/ca.pem 0444 0:0"}; !slices.Equal(files, want) {
			t.Errorf("user %q: files = %v", user, files)
		}
	}
}

// The note that a sign-in is a copy goes through the same archive as the
// secrets, but lies in the agent's data and stays the agent's.
func TestSecretArchive_FileOutsideSecretsRoot(t *testing.T) {
	user, _ := parseImageUser("root")
	archive, err := secretArchive([]secretFile{{path: "/state/" + claudeMarker}}, nil, user)
	if err != nil {
		t.Fatal(err)
	}
	hdr, err := tar.NewReader(bytes.NewReader(archive)).Next()
	if err != nil {
		t.Fatal(err)
	}
	if hdr.Name != "state/"+claudeMarker || hdr.Mode != 0o400 || hdr.Uid != 1000 || hdr.Gid != 1000 {
		t.Errorf("%s is %d:%d %04o", hdr.Name, hdr.Uid, hdr.Gid, hdr.Mode)
	}
}

// Flow cannot resolve a user's name. The folders at /state keep the image's owner.
func TestRunnerDataVolume_NamedUser(t *testing.T) {
	f, sock := newFakeEngine(t)
	f.imageUser = "agent"
	d := newTestDriver(t, sock, nil)
	if _, err := d.CreateAgent(t.Context(), testAgentSpec()); err != nil {
		t.Fatal(err)
	}
	dirs := archiveDirs(f.containers["workfort-agent-onboarding"].archive)
	if !slices.Contains(dirs, "var/lib/adjutant/state/ 0700 999:999") || slices.ContainsFunc(dirs, func(d string) bool { return strings.HasPrefix(d, "state/") }) {
		t.Errorf("owned = %v", dirs)
	}
}

// An agent's name may end in "-runner". Its volumes are not another agent's.
func TestRunnerVolumeNamesDoNotClash(t *testing.T) {
	_, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	for _, id := range []string{"onboarding", "onboarding-runner"} {
		spec := testAgentSpec()
		spec.AgentID, spec.StateVolume = id, agentContainerName(id)+"-state"
		if _, err := d.CreateAgent(t.Context(), spec); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
}

// A sign-in provider's volumes are mounted inside the runner's data.
func TestRunnerDataVolume_SignInProvider(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	spec := testAgentSpec()
	spec.AgentProvider, spec.AgentProviderID = "claude", "ap_1"
	spec.SignIn = &domain.WorkerSignIn{Volume: testSignInVolume, Mount: "/state/claude", IsolatedSubfolders: []string{"projects"}}
	if _, err := d.CreateAgent(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	c := f.containers["workfort-agent-onboarding"]
	got := slices.DeleteFunc(mountsOf(c), func(m string) bool { return !strings.Contains(m, ":/state") })
	if want := []string{testRunnerData + ":/state", testSignInVolume + ":/state/claude", "workfort-agent-onboarding-session-projects:/state/claude/projects"}; !slices.Equal(got, want) {
		t.Errorf("mounts = %v", got)
	}
	dirs := archiveDirs(c.archive)
	if i := slices.Index(dirs, "state/ 0711 1000:1001"); i < 0 || slices.Index(dirs, "state/claude/projects/ 0700 1000:1001") < i {
		t.Errorf("owned = %v", dirs)
	}
}

// run is one container of the agent; the runner in it signs in as a real one.
type run struct {
	harness string // of the account; "native" for ChatGPT's
	// provider is Flow's own: "api-key", "claude" (sign-in) or "".
	provider string
	// signsIn is the sign-in file that the runner or the agent writes.
	signsIn string
}

func (x *accountFixture) runAgent(t *testing.T, r run) error {
	t.Helper()
	x.f.set(func() { delete(x.f.containers, "workfort-agent-onboarding") })
	spec := testAgentSpec()
	switch {
	case r.harness == "native":
		x.signIn("chatgpt", time.Now())
		spec.Account = &domain.WorkerAccount{CandidateID: "chatgpt:m", CredentialRef: "chatgpt"}
	case r.harness != "":
		x.loginSignIn("login", r.harness, time.Now())
		spec.Account = &domain.WorkerAccount{CandidateID: "login:m", CredentialRef: "login", Harness: r.harness}
	case r.provider == "claude":
		spec.AgentProvider, spec.AgentProviderID = "team", "ap_1"
		spec.SignIn = &domain.WorkerSignIn{Volume: testSignInVolume, Mount: "/state/claude"}
	case r.provider != "":
		spec.AgentProvider, spec.AgentProviderID = "key", "ap_2"
	}
	var err error
	if spec.Account != nil {
		_, err = x.d.CreateAgentWithAccount(t.Context(), testAgentSpec(), func(context.Context) ([]domain.AgentContainerSpec, error) {
			return []domain.AgentContainerSpec{spec}, nil
		})
	} else {
		_, err = x.d.CreateAgent(t.Context(), spec)
	}
	if err == nil && r.signsIn != "" {
		x.f.set(func() { x.f.putFile(testRunnerData, r.signsIn) })
	}
	return err
}

func TestSignInCopiesWhenTheAccountChanges(t *testing.T) {
	claude, agy := run{harness: "claude-agent-acp", signsIn: claudeCopy}, run{harness: "agy", signsIn: agyCopy}
	chatGPT, apiKey := run{harness: "native"}, run{provider: "api-key"}
	for name, tc := range map[string]struct {
		runs []run
		want []string // files left
	}{
		"Claude keeper":                    {[]run{claude}, []string{claudeMarker, claudeCopy}},
		"same provider":                    {[]run{claude, claude}, []string{claudeMarker, claudeCopy}},
		"Claude to Antigravity":            {[]run{claude, agy}, []string{agyMarker, claudeMarker, claudeCopy, agyCopy}},
		"Claude to ChatGPT":                {[]run{claude, chatGPT}, nil},
		"Antigravity to an API key":        {[]run{agy, apiKey}, nil},
		"both to ChatGPT":                  {[]run{claude, agy, chatGPT}, nil},
		"own sign-in to ChatGPT":           {[]run{{signsIn: claudeCopy}, chatGPT}, []string{claudeCopy}},
		"own Antigravity, Claude keeper":   {[]run{{signsIn: agyCopy}, claude, chatGPT}, []string{agyCopy}},
		"own sign-in, then a keeper's":     {[]run{{signsIn: claudeCopy}, claude, chatGPT}, []string{claudeCopy}},
		"a keeper's, then own sign-in":     {[]run{claude, {signsIn: claudeCopy}, chatGPT}, []string{claudeCopy}},
		"sign-in provider in between":      {[]run{claude, {provider: "claude"}, chatGPT}, nil},
		"Copilot in between":               {[]run{claude, {harness: "copilot"}, chatGPT}, nil},
		"back to Claude after an API key":  {[]run{claude, apiKey, claude}, []string{claudeMarker, claudeCopy}},
		"ChatGPT, then own, then ChatGPT":  {[]run{claude, chatGPT, {signsIn: claudeCopy}, chatGPT}, []string{claudeCopy}},
		"own under a provider's, not seen": {[]run{{signsIn: claudeCopy}, {provider: "claude"}, apiKey}, []string{claudeCopy}},
	} {
		t.Run(name, func(t *testing.T) {
			x := newAccountFixture(t)
			// The provider's own sign-in has the same path in its container.
			x.f.putFile(testSignInVolume, ".credentials.json")
			for i, r := range tc.runs {
				if err := x.runAgent(t, r); err != nil {
					t.Fatalf("run %d: %v", i, err)
				}
			}
			if got := slices.Sorted(maps.Keys(x.f.files[testRunnerData])); !slices.Equal(got, tc.want) {
				t.Errorf("files = %v, want %v", got, tc.want)
			}
			if !x.f.files[testSignInVolume][".credentials.json"] {
				t.Error("the provider's sign-in was removed")
			}
			if len(x.f.containers) != 1 {
				t.Errorf("containers = %v", x.f.containers)
			}
		})
	}
}

// The files go after the new container was made and before it starts, in a
// container with nothing but the agent's volume.
func TestSignInCopies_Removal(t *testing.T) {
	x := newAccountFixture(t)
	if err := x.runAgent(t, run{harness: "agy", signsIn: agyCopy}); err != nil {
		t.Fatal(err)
	}
	x.f.set(func() { x.f.calls = nil; x.f.fail["DELETE /containers/workfort-runner-data-"] = 500 })
	if err := x.runAgent(t, run{provider: "api-key"}); err != nil {
		t.Fatal(err)
	}
	var starts []string
	for _, c := range x.f.calls {
		if strings.HasSuffix(c, "/start") {
			starts = append(starts, c)
		}
	}
	agent := x.f.containers["workfort-agent-onboarding"]
	for name, c := range x.f.containers {
		if !strings.HasPrefix(name, "workfort-runner-data-") {
			continue
		}
		checkLimitedRights(t, c)
		if want := []string{"POST /containers/" + c.id + "/start", "POST /containers/" + agent.id + "/start"}; !slices.Equal(starts, want) {
			t.Errorf("starts = %v, want %v", starts, want)
		}
		if got := mountsOf(c); !slices.Equal(got, []string{testRunnerData + ":/state"}) || c.body.User != "0:0" || len(c.body.Env) != 0 {
			t.Errorf("mounts %v, user %q, env %v", got, c.body.User, c.body.Env)
		}
		if want := []string{"-f", "--", "/state/" + agyCopy, "/state/" + agyMarker}; !slices.Equal(c.body.Cmd, want) {
			t.Errorf("rm %v", c.body.Cmd)
		}
		return
	}
	t.Error("no container removed the files")
}

func TestSignInCopies_Failures(t *testing.T) {
	claude, chatGPT := run{harness: "claude-agent-acp", signsIn: claudeCopy}, run{harness: "native"}

	// If the copy cannot be removed, the agent does not start, and the next
	// wake tries again.
	x := newAccountFixture(t)
	if err := x.runAgent(t, claude); err != nil {
		t.Fatal(err)
	}
	x.f.set(func() { x.f.rmExit = 1 })
	if err := x.runAgent(t, chatGPT); err == nil {
		t.Error("started with the old copy")
	}
	if len(x.f.containers) != 0 || len(x.hive.live) != 0 || !x.f.files[testRunnerData][claudeMarker] {
		t.Errorf("containers %v, keys %v, files %v", x.f.containers, x.hive.live, x.f.files)
	}
	x.f.set(func() { x.f.rmExit = 0 })
	if err := x.runAgent(t, chatGPT); err != nil || len(x.f.files[testRunnerData]) != 0 {
		t.Errorf("second try: %v, files %v", err, x.f.files)
	}

	// Own sign-in, and a keeper's account whose container never starts: the
	// file stays unknown.
	x = newAccountFixture(t)
	if err := x.runAgent(t, run{signsIn: claudeCopy}); err != nil {
		t.Fatal(err)
	}
	x.f.set(func() { x.f.fail["POST /containers/cid2/start"] = 500 })
	if err := x.runAgent(t, claude); err == nil {
		t.Error("started")
	}
	if err := x.runAgent(t, chatGPT); err != nil || !x.f.files[testRunnerData][claudeCopy] {
		t.Errorf("own sign-in removed: %v, files %v", err, x.f.files)
	}
}
