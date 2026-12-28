// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func providerTestSpec() domain.WorkerSpec {
	return domain.WorkerSpec{
		Image: testImage, HostGateway: true, NetworkID: "custom", AgentProvider: "work",
		Env: map[string]string{"ADJUTANT_PROVIDER": "openai-compatible", "ADJUTANT_PROXY_FILE": "/run/workfort/network/proxy.env"},
		Secrets: []domain.WorkerSecret{
			{Path: "/run/workfort/provider/api-key", Data: "sk-provider"},
			{Path: "/run/workfort/network/proxy.env", Data: "HTTP_PROXY=x"},
		},
	}
}

// testContainers returns the names of the provider test containers.
func (f *fakeEngine) testContainers() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Sorted(maps.Keys(f.containers)), func(n string) bool { return !strings.HasPrefix(n, "workfort-provider-test-") })
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestProviderTest_Container(t *testing.T) {
	f, sock := newFakeEngine(t)
	minter := newFakeMinter("flow")
	d := newTestDriver(t, sock, func(c *Config) { c.MaxWorkers, c.Minters = 1, []KeyMinter{minter} })
	// The only worker slot is taken, and another start is in progress.
	f.seed(testContainer, "running", map[string]string{labelLocal: "1", labelWorkItem: testItem})
	d.spawning <- struct{}{}

	type outcome struct {
		code int
		err  error
	}
	got := make(chan outcome)
	go func() {
		code, err := d.TestProvider(t.Context(), providerTestSpec(), time.Minute)
		got <- outcome{code, err}
	}()
	waitFor(t, "the test to run", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.called("POST /containers/cid2/wait")
	})
	name := f.testContainers()[0]
	if err := d.SweepProviderTests(t.Context()); err != nil || len(f.testContainers()) != 1 {
		t.Errorf("the sweep removed a running test (err %v)", err)
	}
	f.mu.Lock()
	c := f.containers[name]
	if !slices.Equal(c.body.Cmd, []string{"--check"}) || c.body.Image != testImage || c.status != "running" {
		t.Errorf("cmd = %v, image = %s, status = %s", c.body.Cmd, c.body.Image, c.status)
	}
	if want := []string{"ADJUTANT_PROVIDER=openai-compatible", "ADJUTANT_PROXY_FILE=/run/workfort/network/proxy.env", "ADJUTANT_RUNTIME=adjutant-native"}; !slices.Equal(c.body.Env, want) {
		t.Errorf("env = %v", c.body.Env)
	}
	if want := map[string]string{labelLocal: "1", labelProviderTest: name}; !maps.Equal(c.body.Labels, want) {
		t.Errorf("labels = %v; a worker's label would make it count as one", c.body.Labels)
	}
	checkLimitedRights(t, c)
	hc := c.body.HostConfig
	if len(hc.Mounts) != 0 || hc.NetworkMode != "custom" || hc.NanoCpus != 2e9 || hc.Memory != 4<<30 || !slices.Equal(hc.ExtraHosts, []string{"host.docker.internal:host-gateway"}) {
		t.Errorf("host config = %+v", hc)
	}
	if strings.Contains(c.raw, "sk-provider") {
		t.Error("the container settings reveal the key")
	}
	var files []string
	for tr := tar.NewReader(bytes.NewReader(c.archive)); ; {
		h, err := tr.Next()
		if err != nil {
			break
		}
		if h.Typeflag == tar.TypeReg {
			data, _ := io.ReadAll(tr)
			files = append(files, fmt.Sprintf("%s %04o %d:%d %s", h.Name, h.Mode, h.Uid, h.Gid, data))
		}
	}
	if want := []string{"run/workfort/provider/api-key 0400 1000:1001 sk-provider", "run/workfort/network/proxy.env 0400 1000:1001 HTTP_PROXY=x"}; !slices.Equal(files, want) {
		t.Errorf("files = %q", files)
	}
	if minter.minted != 0 || len(f.volumes) != 0 || f.called("POST /volumes") || f.called("POST /images") {
		t.Errorf("%d keys, volumes %v, calls %v", minter.minted, f.volumes, f.calls)
	}
	f.mu.Unlock()

	// Removed by someone else, so the engine has no exit code for it. Another
	// test is independent of that.
	if err := d.forceRemove(t.Context(), name); err != nil {
		t.Fatal(err)
	}
	f.set(func() { f.wait = `{"StatusCode":0}` })
	if code, err := d.TestProvider(t.Context(), providerTestSpec(), time.Minute); code != 0 || err != nil {
		t.Errorf("second test = %d, %v", code, err)
	}
	f.set(func() { close(f.release); f.release = make(chan struct{}) })
	if o := <-got; o.err == nil {
		t.Error("a wait without an answer succeeded")
	}
	if left := f.testContainers(); len(left) != 0 || f.containers[testContainer] == nil {
		t.Errorf("left: %v; the worker must stay", left)
	}
}

func TestProviderTest_Outcomes(t *testing.T) {
	for name, tc := range map[string]struct {
		wait string
		fail string
		code int
		ok   bool
	}{
		"ok":             {wait: `{"StatusCode":0}`, ok: true},
		"podman":         {wait: `{"StatusCode":77,"Error":{"Message":""}}`, code: 77, ok: true},
		"docker":         {wait: `{"StatusCode":82,"Error":null}`, code: 82, ok: true},
		"no code":        {wait: `{}`},
		"not JSON":       {wait: `x`},
		"engine error":   {wait: `{"StatusCode":0,"Error":{"Message":"x"}}`},
		"create fails":   {fail: "POST /containers/create"},
		"copy fails":     {fail: "PUT /containers/"},
		"start fails":    {fail: "POST /containers/cid1/start"},
		"wait fails":     {fail: "POST /containers/cid1/wait"},
		"removal fails":  {wait: `{"StatusCode":78}`, fail: "DELETE /containers/", code: 78, ok: true},
		"image unusable": {fail: "GET /images/"},
	} {
		t.Run(name, func(t *testing.T) {
			f, sock := newFakeEngine(t)
			d := newTestDriver(t, sock, nil)
			f.wait = tc.wait
			if tc.fail != "" {
				f.fail[tc.fail] = 500
				if f.wait == "" {
					f.wait = `{"StatusCode":0}`
				}
			}
			code, err := d.TestProvider(t.Context(), providerTestSpec(), time.Minute)
			if code != tc.code || (err == nil) != tc.ok || errors.Is(err, domain.ErrProviderTestTimeout) {
				t.Errorf("= %d, %v", code, err)
			}
			f.set(func() { clear(f.fail) })
			if err := d.SweepProviderTests(t.Context()); err != nil || len(f.testContainers()) != 0 {
				t.Errorf("left %v, err %v", f.testContainers(), err)
			}
		})
	}
}

func TestProviderTest_MissingImage(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	spec := providerTestSpec()
	for image, want := range map[string]error{"absent": domain.ErrNotFound, "": domain.ErrValidation} {
		spec.Image = image
		if _, err := d.TestProvider(t.Context(), spec, time.Minute); !errors.Is(err, want) {
			t.Errorf("image %q: %v", image, err)
		}
	}
	if !slices.Equal(f.calls, []string{"GET /images/absent/json"}) {
		t.Errorf("calls = %v, want only the one that looks for the image", f.calls)
	}
}

func TestProviderTest_LimitAndCancel(t *testing.T) {
	f, sock := newFakeEngine(t) // whose containers never exit
	d := newTestDriver(t, sock, nil)
	if _, err := d.TestProvider(t.Context(), providerTestSpec(), 50*time.Millisecond); !errors.Is(err, domain.ErrProviderTestTimeout) {
		t.Errorf("past its limit: %v", err)
	}
	if left := f.testContainers(); len(left) != 0 {
		t.Errorf("left after the limit: %v", left)
	}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := d.TestProvider(ctx, providerTestSpec(), time.Minute); !errors.Is(err, context.Canceled) || errors.Is(err, domain.ErrProviderTestTimeout) {
		t.Errorf("cancelled: %v", err)
	}
	if left := f.testContainers(); len(left) != 0 {
		t.Errorf("left after the client went away: %v", left)
	}
}

func TestProviderTest_HangingEngine(t *testing.T) {
	for _, call := range []string{"GET /images/", "POST /containers/create", "PUT /containers/", "POST /containers/cid1/start", "DELETE /containers/"} {
		t.Run(call, func(t *testing.T) {
			f, sock := newFakeEngine(t)
			d := newTestDriver(t, sock, nil)
			d.testCleanupWait = 50 * time.Millisecond
			f.hang, f.wait = call, `{"StatusCode":0}`
			cleanup := strings.HasPrefix(call, "DELETE")
			deadline := 100 * time.Millisecond
			if cleanup {
				// The test itself must succeed, however slow the machine is;
				// testCleanupWait bounds the hanging clean-up.
				deadline = 10 * time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), deadline)
			defer cancel()
			start := time.Now()
			_, err := d.TestProvider(ctx, providerTestSpec(), time.Minute)
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("took %s", took)
			}
			if cleanup != (err == nil) || (!cleanup && !errors.Is(err, domain.ErrProviderTestTimeout)) {
				t.Errorf("err = %v", err)
			}
			// The engine recovers, so the sweep can finish the job.
			f.set(func() { f.hang = ""; close(f.release); f.release = make(chan struct{}) })
			waitFor(t, "the clean-up", func() bool {
				return d.SweepProviderTests(t.Context()) == nil && len(f.testContainers()) == 0
			})
		})
	}
}

// TestProviderTest_SweepAfterRestart uses a new driver, which knows nothing of
// the tests that the last one started.
func TestProviderTest_SweepAfterRestart(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	for name, status := range map[string]string{"workfort-provider-test-a": "running", "workfort-provider-test-b": "exited", "workfort-provider-test-c": "created"} {
		f.seed(name, status, map[string]string{labelLocal: "1", labelProviderTest: name})
	}
	f.seed(testContainer, "exited", map[string]string{labelLocal: "1", labelWorkItem: testItem})
	f.seed("workfort-flow", "running", map[string]string{labelLocal: "1"})
	if err := d.SweepProviderTests(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left := slices.Sorted(maps.Keys(f.containers)); !slices.Equal(left, []string{testContainer, "workfort-flow"}) {
		t.Errorf("left: %v", left)
	}
}
