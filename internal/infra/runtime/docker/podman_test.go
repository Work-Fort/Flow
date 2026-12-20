// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Podman's Docker API makes the missing folder of a bind mount. It would belong
// to root, and the keeper could not write the sign-in to it.
func TestPodman_MissingAccountFolder(t *testing.T) {
	login := func(ref string) domain.WorkerSpec { return loginSpec(ref, "agy") }
	for name, tc := range map[string]struct {
		dir  string
		spec func(string) domain.WorkerSpec
	}{
		"ChatGPT":     {testKeeperDir, accountSpec},
		"Antigravity": {testLoginDir, login},
	} {
		t.Run(name, func(t *testing.T) {
			x := newAccountFixture(t)
			x.f.podman = true
			spec, folder := tc.spec("first"), tc.dir+"/first"
			wantNoFolder := func(what string) {
				t.Helper()
				x.f.set(func() {
					if _, ok := x.f.host[folder]; ok {
						t.Errorf("%s made the folder", what)
					}
				})
			}

			var signIn *domain.AccountSignInError
			if _, _, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(spec)); !errors.As(err, &signIn) {
				t.Errorf("worker: err = %v", err)
			}
			wantNoFolder("a worker")
			if ok, err := x.d.AccountSignedIn(t.Context(), testImage, *spec.Account); ok || err != nil {
				t.Errorf("signed in = %v, %v", ok, err)
			}
			wantNoFolder("the sign-in check")
			agent := testAgentSpec()
			agent.Account = spec.Account
			if _, err := x.d.CreateAgentWithAccount(t.Context(), agent, func(context.Context) ([]domain.AgentContainerSpec, error) {
				return []domain.AgentContainerSpec{agent}, nil
			}); !errors.As(err, &signIn) {
				t.Errorf("agent: err = %v", err)
			}
			wantNoFolder("an agent")

			// With the folder and a sign-in, the worker starts, and only it is left.
			if tc.dir == testLoginDir {
				x.loginSignIn("first", "agy", time.Now())
			} else {
				x.signIn("first", time.Now())
			}
			if _, _, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(spec)); err != nil {
				t.Fatal(err)
			}
			x.f.set(func() {
				if len(x.f.containers) != 1 || x.f.containers[testContainer] == nil {
					t.Errorf("containers = %v", x.f.containers)
				}
			})
		})
	}
}

// If Podman cannot say whether the folder exists, nothing may create it.
func TestPodman_FolderCheckFails(t *testing.T) {
	x := newAccountFixture(t)
	x.f.podman = true
	x.f.fail["POST /v4.0.0/libpod/"] = 500
	var signIn *domain.AccountSignInError
	if _, _, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(accountSpec("first"))); err == nil || errors.As(err, &signIn) {
		t.Errorf("err = %v, want the engine's", err)
	}
	if x.f.called("POST /containers/create") {
		t.Error("the container was created all the same")
	}
	x.wantNothingLeft(t)
}

// Podman finds a volume by the beginning of its name.
func TestPodman_VolumesByExactName(t *testing.T) {
	f, sock := newFakeEngine(t)
	f.podman = true
	d := newTestDriver(t, sock, nil)
	other := map[string]string{labelLocal: "1", labelAgent: "dev-2"}
	f.volumes["vol-2"] = other
	if err := d.removeVolume(t.Context(), "vol"); err != nil {
		t.Errorf("removeVolume: %v", err)
	}
	if err := d.RemoveSignInVolume(t.Context(), "vol"); err != nil {
		t.Errorf("RemoveSignInVolume: %v", err)
	}
	if ok, err := d.checkAgentVolume(t.Context(), agentVolume{use: "state volume", name: "vol", owner: labelAgent, labels: map[string]string{labelAgent: "dev"}}); ok || err != nil {
		t.Errorf("checkAgentVolume = %v, %v", ok, err)
	}
	if f.volumes["vol-2"] == nil {
		t.Fatal("another volume was removed")
	}
	if err := d.removeVolume(t.Context(), "vol-2"); err != nil || len(f.volumes) != 0 {
		t.Errorf("exact name: %v, volumes %v", err, f.volumes)
	}
}
