// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const testSignInVolume = "workfort-signin-prv_1"

func signInSpec(isolated ...string) domain.WorkerSpec {
	spec := testSpec()
	spec.AgentProvider, spec.AgentProviderID = "claude", "prv_1"
	spec.SignIn = &domain.WorkerSignIn{Volume: testSignInVolume, Mount: "/state/claude", IsolatedSubfolders: isolated}
	return spec
}

// archiveDirs returns the directories of an archive as "name mode uid:gid".
func archiveDirs(archive []byte) []string {
	var dirs []string
	for tr := tar.NewReader(bytes.NewReader(archive)); ; {
		h, err := tr.Next()
		if err != nil {
			return dirs
		}
		if h.Typeflag == tar.TypeDir {
			dirs = append(dirs, fmt.Sprintf("%s %04o %d:%d", h.Name, h.Mode, h.Uid, h.Gid))
		}
	}
}

// mountsOf returns a container's mounts as "source:target[:ro]".
func mountsOf(c *fakeContainer) []string {
	var out []string
	for _, m := range c.body.HostConfig.Mounts {
		s := m.Source + ":" + m.Target
		if m.ReadOnly {
			s += ":ro"
		}
		out = append(out, s)
	}
	return out
}

func TestSpawnWithSignIn(t *testing.T) {
	f, sock := newFakeEngine(t)
	m := newFakeMinter("hive")
	d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{m} })
	if _, err := d.SpawnWorker(t.Context(), signInSpec("projects", "nested/sessions")); err != nil {
		t.Fatal(err)
	}
	c := f.containers[testContainer]
	session := "workfort-session-" + testItem
	if want := []string{
		testVolume + ":/workspace", DefaultToolsVolume + ":" + DefaultToolsMount + ":ro", testSignInVolume + ":/state/claude",
		session + "-projects:/state/claude/projects", session + "-nested-sessions:/state/claude/nested/sessions",
	}; !slices.Equal(mountsOf(c), want) {
		t.Errorf("mounts = %v", mountsOf(c))
	}
	// Only the volumes' roots are given to the worker's user; nothing is read.
	owned := slices.DeleteFunc(archiveDirs(c.archive), func(d string) bool { return strings.HasPrefix(d, "run/workfort/") })
	if want := []string{"state/claude/ 0700 1000:1001", "state/claude/projects/ 0700 1000:1001", "state/claude/nested/sessions/ 0700 1000:1001"}; !slices.Equal(owned, want) {
		t.Errorf("owned dirs = %v", archiveDirs(c.archive))
	}
	if want := map[string]string{labelLocal: "1", labelSignIn: "prv_1"}; !maps.Equal(f.volumes[testSignInVolume], want) {
		t.Errorf("sign-in volume labels = %v", f.volumes[testSignInVolume])
	}
	if want := map[string]string{labelLocal: "1", labelWorkItem: testItem, labelSession: "1"}; !maps.Equal(f.volumes[session+"-projects"], want) {
		t.Errorf("session volume labels = %v", f.volumes[session+"-projects"])
	}
	// Sign-in providers run adjutant-acp.
	if !slices.Equal(m.runtimes, []string{runtimeACP}) {
		t.Errorf("runtimes = %v", m.runtimes)
	}

	// Release removes the container and the session volumes, and keeps the
	// workspace and the sign-in.
	if err := d.ReleaseWorker(t.Context(), testItem, ""); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(f.volumes)); !slices.Equal(got, []string{testSignInVolume, testVolume}) {
		t.Errorf("volumes after release = %v", got)
	}
	spec := signInSpec("projects")
	spec.KeepWorkspace = true
	if _, err := d.SpawnWorker(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if err := d.TeardownWorker(t.Context(), testItem, ""); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(f.volumes)); !slices.Equal(got, []string{testSignInVolume}) {
		t.Errorf("volumes after teardown = %v", got)
	}
}

func TestSpawnWithSignIn_TwoAccounts(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	a := signInSpec()
	b := signInSpec()
	b.WorkItemID, b.AgentProviderID = "wi_other", "prv_2"
	b.SignIn = &domain.WorkerSignIn{Volume: "workfort-signin-prv_2", Mount: "/state/claude"}
	for _, s := range []domain.WorkerSpec{a, b} {
		if _, err := d.SpawnWorker(t.Context(), s); err != nil {
			t.Fatal(err)
		}
	}
	if got := mountsOf(f.containers[testContainer]); !slices.Contains(got, testSignInVolume+":/state/claude") || slices.Contains(got, "workfort-signin-prv_2:/state/claude") {
		t.Errorf("first worker mounts %v", got)
	}
	if got := mountsOf(f.containers["workfort-adjutant-wi_other"]); slices.Contains(got, testSignInVolume+":/state/claude") {
		t.Errorf("second worker mounts %v", got)
	}
}

func TestSpawnWithSignIn_RollsBack(t *testing.T) {
	for _, failing := range []string{"POST /containers/create", "PUT /containers/cid1/archive", "POST /containers/cid1/start"} {
		t.Run(failing, func(t *testing.T) {
			f, sock := newFakeEngine(t)
			f.fail[failing] = 500
			d := newTestDriver(t, sock, nil)
			if _, err := d.SpawnWorker(t.Context(), signInSpec("projects", "sessions")); err == nil {
				t.Fatal("spawned")
			}
			if got := slices.Sorted(maps.Keys(f.volumes)); len(f.containers) != 0 || !slices.Equal(got, []string{testSignInVolume}) {
				t.Errorf("left behind: containers %v, volumes %v", f.containers, got)
			}
		})
	}
}

func TestSpawnWithSignIn_Validation(t *testing.T) {
	_, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	for _, si := range []domain.WorkerSignIn{
		{Volume: "bad/volume", Mount: "/state/claude"},
		{Volume: testSignInVolume, Mount: "state"},
		{Volume: testSignInVolume, Mount: "/workspace"},
		{Volume: testSignInVolume, Mount: "/run/workfort/x"},
		{Volume: testSignInVolume, Mount: "/state/claude", IsolatedSubfolders: []string{"../escape"}},
		{Volume: testSignInVolume, Mount: "/state/claude", IsolatedSubfolders: []string{"/abs"}},
	} {
		spec := signInSpec()
		spec.SignIn = &si
		if _, err := d.SpawnWorker(t.Context(), spec); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%+v: %v", si, err)
		}
	}
}

func TestCreateSignInVolume(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	si := domain.WorkerSignIn{Volume: "workfort-signin-prv_c", Mount: "/state/copilot"}
	if err := d.CreateSignInVolume(t.Context(), "prv_c", si); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{labelLocal: "1", labelSignIn: "prv_c"}; !maps.Equal(f.volumes[si.Volume], want) {
		t.Errorf("volume labels = %v", f.volumes[si.Volume])
	}
	// The root was given to the image's user from a container that never ran,
	// and which is gone.
	f.mu.Lock()
	for _, call := range f.calls {
		if strings.HasSuffix(call, "/start") {
			t.Errorf("a container was started: %s", call)
		}
	}
	f.mu.Unlock()
	waitFor(t, "the clean-up", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.containers) == 0
	})
	f.mu.Lock()
	ok := f.called("PUT /containers/cid1/archive")
	f.mu.Unlock()
	if !ok {
		t.Fatal("no archive was copied")
	}

	// Again, with the container kept to look at it.
	f.set(func() { f.fail["DELETE /containers/"] = 500 })
	if err := d.CreateSignInVolume(t.Context(), "prv_c", si); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	var c *fakeContainer
	for name, fc := range f.containers {
		if strings.HasPrefix(name, "workfort-signin-init-") {
			c = fc
		}
	}
	if c == nil {
		f.mu.Unlock()
		t.Fatal("no container")
	}
	if want := []string{si.Volume + ":/state/copilot"}; !slices.Equal(mountsOf(c), want) || c.status != "created" {
		t.Errorf("mounts = %v, status %s", mountsOf(c), c.status)
	}
	if want := []string{"state/copilot/ 0700 1000:1001"}; !slices.Equal(archiveDirs(c.archive), want) {
		t.Errorf("owned dirs = %v", archiveDirs(c.archive))
	}
	checkLimitedRights(t, c)
	delete(f.fail, "DELETE /containers/")
	f.mu.Unlock()
	// The sweep of provider tests removes what is left.
	waitFor(t, "the sweep", func() bool {
		f.mu.Lock()
		n := len(f.containers)
		f.mu.Unlock()
		return n == 0 || d.SweepProviderTests(t.Context()) != nil
	})

	// Without a default image only the volume is created.
	f2, sock2 := newFakeEngine(t)
	d2 := newTestDriver(t, sock2, func(c *Config) { c.Image = "" })
	if err := d2.CreateSignInVolume(t.Context(), "prv_c", si); err != nil || len(f2.volumes) != 1 || f2.called("POST /containers") {
		t.Errorf("err %v, volumes %v, calls %v", err, f2.volumes, f2.calls)
	}
	if err := d2.CreateSignInVolume(t.Context(), "prv_c", domain.WorkerSignIn{Volume: "x/y", Mount: "/state/c"}); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("bad volume: %v", err)
	}

	// Without the image on the engine the volume is still created; workers set
	// the owner. A volume that cannot be created is an error.
	f3, sock3 := newFakeEngine(t)
	d3 := newTestDriver(t, sock3, func(c *Config) { c.Image = "missing" })
	if err := d3.CreateSignInVolume(t.Context(), "prv_c", si); err != nil || len(f3.volumes) != 1 {
		t.Errorf("without the image: %v, volumes %v", err, f3.volumes)
	}
	f3.fail["POST /volumes/create"] = 500
	if err := d3.CreateSignInVolume(t.Context(), "prv_d", domain.WorkerSignIn{Volume: "workfort-signin-prv_d", Mount: "/state/c"}); err == nil {
		t.Error("created without a volume")
	}
}

func TestRemoveSignInVolume(t *testing.T) {
	f, sock := newFakeEngine(t)
	f.strictVolumes = true
	d := newTestDriver(t, sock, nil)
	if _, err := d.SpawnWorker(t.Context(), signInSpec()); err != nil {
		t.Fatal(err)
	}
	if err := d.CheckSignInVolumeUnused(t.Context(), testSignInVolume); !errors.Is(err, domain.ErrHasDependencies) {
		t.Errorf("check while running: %v", err)
	}
	if err := d.RemoveSignInVolume(t.Context(), testSignInVolume); !errors.Is(err, domain.ErrHasDependencies) {
		t.Errorf("remove while running: %v", err)
	}
	if err := d.StopWorker(t.Context(), testItem, "", domain.WorkerStopGrace); err != nil {
		t.Fatal(err)
	}
	// A stopped worker still holds it.
	if err := d.CheckSignInVolumeUnused(t.Context(), testSignInVolume); !errors.Is(err, domain.ErrHasDependencies) {
		t.Errorf("check while stopped: %v", err)
	}
	if err := d.TeardownWorker(t.Context(), testItem, ""); err != nil {
		t.Fatal(err)
	}
	if err := d.CheckSignInVolumeUnused(t.Context(), testSignInVolume); err != nil {
		t.Errorf("check when unused: %v", err)
	}
	for range 2 { // the second time there is nothing to remove
		if err := d.RemoveSignInVolume(t.Context(), testSignInVolume); err != nil {
			t.Errorf("remove: %v", err)
		}
	}
	if _, ok := f.volumes[testSignInVolume]; ok {
		t.Error("volume left")
	}
}

func TestProviderTest_SignIn(t *testing.T) {
	for name, isolated := range map[string][]string{"signed in": {"antigravity-cli/brain", "config/projects"}, "not signed in": nil} {
		t.Run(name, func(t *testing.T) {
			f, sock := newFakeEngine(t)
			d := newTestDriver(t, sock, nil)
			spec := domain.WorkerSpec{Image: testImage, HostGateway: true, Env: map[string]string{"ADJUTANT_ACP_MODE": "agy"},
				SignIn: &domain.WorkerSignIn{Volume: testSignInVolume, Mount: "/state/gemini", IsolatedSubfolders: isolated}}
			f.volumes[testSignInVolume] = map[string]string{labelLocal: "1", labelSignIn: "prv_1"}
			f.set(func() { f.fail["DELETE /containers/"] = 500 }) // keep it to look at it
			f.wait = `{"StatusCode":0}`
			if code, err := d.TestProvider(t.Context(), spec, time.Minute); err != nil || code != 0 {
				t.Fatalf("= %d, %v", code, err)
			}
			f.mu.Lock()
			name := ""
			for n := range f.containers {
				name = n
			}
			c := f.containers[name]
			want := []string{DefaultToolsVolume + ":" + DefaultToolsMount + ":ro", testSignInVolume + ":/state/gemini"}
			wantDirs := []string{"state/gemini/ 0700 1000:1001"}
			for _, sub := range isolated {
				want = append(want, name+"-"+strings.ReplaceAll(sub, "/", "-")+":/state/gemini/"+sub)
				wantDirs = append(wantDirs, "state/gemini/"+sub+"/ 0700 1000:1001")
			}
			if !slices.Equal(mountsOf(c), want) {
				t.Errorf("mounts = %v, want %v", mountsOf(c), want)
			}
			if !slices.Equal(archiveDirs(c.archive), wantDirs) {
				t.Errorf("owned dirs = %v", archiveDirs(c.archive))
			}
			if len(f.volumes) != 1+len(isolated) {
				t.Errorf("volumes = %v", f.volumes)
			}
			delete(f.fail, "DELETE /containers/")
			f.mu.Unlock()
			// The sweep removes the container and its volumes, never the sign-in.
			waitFor(t, "the sweep", func() bool {
				return d.SweepProviderTests(t.Context()) == nil && len(f.testContainers()) == 0
			})
			f.mu.Lock()
			defer f.mu.Unlock()
			if got := slices.Sorted(maps.Keys(f.volumes)); !slices.Equal(got, []string{testSignInVolume}) {
				t.Errorf("volumes after the sweep = %v", got)
			}
		})
	}
}

func TestProviderTest_SignInCleansUp(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	f.wait = `{"StatusCode":77}`
	f.volumes[testSignInVolume] = map[string]string{labelLocal: "1", labelSignIn: "prv_1"}
	spec := domain.WorkerSpec{Image: testImage, SignIn: &domain.WorkerSignIn{Volume: testSignInVolume, Mount: "/state/claude", IsolatedSubfolders: []string{"projects"}}}
	code, err := d.TestProvider(t.Context(), spec, time.Minute)
	if err != nil || code != 77 {
		t.Fatalf("= %d, %v", code, err)
	}
	waitFor(t, "the clean-up", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		_, kept := f.volumes[testSignInVolume]
		return len(f.containers) == 0 && len(f.volumes) == 1 && kept
	})
}
