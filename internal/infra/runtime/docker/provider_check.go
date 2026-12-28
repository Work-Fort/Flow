// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// defaultTestCleanupWait bounds how long an answer waits for the clean-up of its
// test, which otherwise goes on in the background.
const defaultTestCleanupWait = 5 * time.Second

// TestProvider implements domain.ProviderTester. The container gets the limited
// rights of a worker, but no keys or workspace. A test of a sign-in provider
// also gets the tools, which run the vendor's CLI, and the sign-in volume, with
// fresh volumes of its own for the isolated subfolders that the spec names. It
// never pulls the image.
func (d *Driver) TestProvider(ctx context.Context, spec domain.WorkerSpec, limit time.Duration) (exitCode int, err error) {
	if err := d.checkSpec(spec); err != nil {
		return 0, err
	}
	image := strings.TrimSpace(spec.Image)
	if image == "" {
		return 0, fmt.Errorf("no image for the provider test: %w", domain.ErrValidation)
	}
	defer func() {
		// Not from err: an engine that cannot be dialled also reports a timeout.
		if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("%w: %w", domain.ErrProviderTestTimeout, err)
		}
	}()
	user, err := d.imageUser(ctx, image) // also finds out whether the image is here
	if err != nil {
		return 0, err
	}

	name := "workfort-provider-test-" + strings.ToLower(rand.Text())
	d.tests.Store(name, nil)
	// Before the container is created: a call that failed may have taken effect.
	defer d.cleanUpTest(ctx, name, spec.SignIn != nil)

	labels := map[string]string{labelLocal: "1", labelProviderTest: name}
	mounts := []mount{}
	var ownedDirs []string
	if si := spec.SignIn; si != nil {
		if d.cfg.ToolsVolume != "" {
			mounts = append(mounts, mount{Type: "volume", Source: d.cfg.ToolsVolume, Target: d.cfg.ToolsMount, ReadOnly: true})
		}
		signIn, isolated, dirs := signInMounts(si, name)
		for _, v := range isolated {
			if err := d.createVolume(ctx, v, labels); err != nil {
				return 0, fmt.Errorf("provider test volume: %w", err)
			}
		}
		mounts, ownedDirs = append(mounts, signIn...), dirs
	}
	body := d.baseBody(spec, image, runtimeEnv(spec.Env, workerRuntime(spec)), mounts, labels)
	body.Cmd = []string{"--check"}
	id, err := d.createContainer(ctx, name, body)
	if err != nil {
		return 0, fmt.Errorf("create provider test container from %s: %w", image, err)
	}
	if err := d.startContainer(ctx, id, specSecrets(spec), ownedDirs, user); err != nil {
		return 0, err
	}

	waitCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	exitCode, err = d.waitExit(waitCtx, id)
	switch {
	case err != nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
		return 0, fmt.Errorf("%w: still running after %s", domain.ErrProviderTestTimeout, limit)
	case err != nil:
		return 0, fmt.Errorf("provider test: %w", err)
	}
	return exitCode, nil
}

// waitExit waits until a container has exited and returns its exit code.
func (d *Driver) waitExit(ctx context.Context, containerID string) (int, error) {
	var exit struct {
		StatusCode *int `json:"StatusCode"`
		Error      struct {
			Message string `json:"Message"`
		} `json:"Error"`
	}
	if err := d.engine.post(ctx, "/containers/"+containerID+"/wait", nil, nil, &exit); err != nil {
		return 0, fmt.Errorf("wait for container: %w", err)
	}
	if exit.StatusCode == nil || exit.Error.Message != "" {
		return 0, errors.New("the engine did not report the container's exit code")
	}
	return *exit.StatusCode, nil
}

// cleanUpTest removes a test's container, and with it its secret files, and
// then its volumes. It returns after testCleanupWait at the latest; the sweep
// takes over on failure.
func (d *Driver) cleanUpTest(ctx context.Context, name string, volumes bool) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer d.tests.Delete(name)
		// The test's own ctx may have ended.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		if err := d.forceRemove(ctx, name); err != nil {
			log.Warn("provider test container not removed; will retry", "container", name, "err", err)
			return
		}
		if volumes {
			d.removeTestVolumes(ctx, name)
		}
	}()
	wait := time.NewTimer(d.testCleanupWait)
	defer wait.Stop()
	select {
	case <-done:
	case <-wait.C:
	}
}

// SweepProviderTests implements domain.ProviderTester.
func (d *Driver) SweepProviderTests(ctx context.Context) error {
	filters, err := json.Marshal(map[string][]string{"label": {labelLocal + "=1", labelProviderTest}})
	if err != nil {
		return err
	}
	var found []struct {
		ID     string            `json:"Id"`
		Labels map[string]string `json:"Labels"`
	}
	if err := d.engine.get(ctx, "/containers/json", url.Values{"all": {"1"}, "filters": {string(filters)}}, &found); err != nil {
		return fmt.Errorf("list provider test containers: %w", err)
	}
	var errs []error
	for _, c := range found {
		// Looked up after the list was made, and names are registered before
		// their container exists, so a running test is never missed.
		if _, running := d.tests.Load(c.Labels[labelProviderTest]); running {
			continue
		}
		errs = append(errs, d.forceRemove(ctx, c.ID))
	}
	if err := errors.Join(errs...); err != nil {
		return err // their volumes are still in use
	}
	return d.sweepTestVolumes(ctx)
}

// sweepTestVolumes removes the volumes of provider tests that are over.
func (d *Driver) sweepTestVolumes(ctx context.Context) error {
	filters, err := json.Marshal(map[string][]string{"label": {labelLocal + "=1", labelProviderTest}})
	if err != nil {
		return err
	}
	var found struct {
		Volumes []struct {
			Name   string            `json:"Name"`
			Labels map[string]string `json:"Labels"`
		} `json:"Volumes"`
	}
	if err := d.engine.get(ctx, "/volumes", url.Values{"filters": {string(filters)}}, &found); err != nil {
		return fmt.Errorf("list provider test volumes: %w", err)
	}
	var errs []error
	for _, v := range found.Volumes {
		if _, running := d.tests.Load(v.Labels[labelProviderTest]); running {
			continue
		}
		errs = append(errs, d.removeVolume(ctx, v.Name))
	}
	return errors.Join(errs...)
}
