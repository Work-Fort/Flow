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
// rights of a worker, but no keys, volumes or tools. It never pulls the image.
func (d *Driver) TestProvider(ctx context.Context, spec domain.WorkerSpec, limit time.Duration) (exitCode int, err error) {
	if err := checkSpec(spec); err != nil {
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
	uid, gid, err := d.imageUser(ctx, image) // also finds out whether the image is here
	if err != nil {
		return 0, err
	}

	name := "workfort-provider-test-" + strings.ToLower(rand.Text())
	d.tests.Store(name, nil)
	// Before the container is created: a call that failed may have taken effect.
	defer d.cleanUpTest(ctx, name)

	body := d.baseBody(spec, image, spec.Env, []mount{}, map[string]string{labelLocal: "1", labelProviderTest: name})
	body.Cmd = []string{"--check"}
	id, err := d.createContainer(ctx, name, body)
	if err != nil {
		return 0, fmt.Errorf("create provider test container from %s: %w", image, err)
	}
	if err := d.startContainer(ctx, id, specSecrets(spec), uid, gid); err != nil {
		return 0, err
	}

	waitCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var exit struct {
		StatusCode *int `json:"StatusCode"`
		Error      struct {
			Message string `json:"Message"`
		} `json:"Error"`
	}
	err = d.engine.post(waitCtx, "/containers/"+id+"/wait", nil, nil, &exit)
	switch {
	case err != nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
		return 0, fmt.Errorf("%w: still running after %s", domain.ErrProviderTestTimeout, limit)
	case err != nil:
		return 0, fmt.Errorf("wait for provider test container: %w", err)
	case exit.StatusCode == nil || exit.Error.Message != "":
		return 0, errors.New("the engine did not report an exit code for the provider test container")
	}
	return *exit.StatusCode, nil
}

// cleanUpTest removes a test's container, and with it its secret files. It
// returns after testCleanupWait at the latest; the sweep takes over on failure.
func (d *Driver) cleanUpTest(ctx context.Context, name string) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer d.tests.Delete(name)
		// The test's own ctx may have ended.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
		defer cancel()
		if err := d.forceRemove(ctx, name); err != nil {
			log.Warn("provider test container not removed; will retry", "container", name, "err", err)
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
	return errors.Join(errs...)
}
