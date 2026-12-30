// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ProviderTestBudget is the longest that TestAgentProvider takes. With the 10
// seconds in which the server reads a request, a client has its answer within
// 100 seconds.
const ProviderTestBudget = 90 * time.Second

// providerTestLimits divide the budget of a provider test.
type providerTestLimits struct {
	// run is for the container, from looking for the image to its exit code. The
	// rest of the budget is for removing it and for recording the result, which
	// takes at most record.
	run, record time.Duration
	// check is how long the container may run. Its own limit is 60 seconds.
	check time.Duration
}

var defaultProviderTestLimits = providerTestLimits{run: 80 * time.Second, record: 5 * time.Second, check: 65 * time.Second}

// providerTestSweepTimeout bounds one sweep for leftovers of provider tests.
const providerTestSweepTimeout = time.Minute

// ProviderTest is a finished test of an agent provider.
type ProviderTest struct {
	Result   domain.ProviderTestResult
	Model    string
	TestedAt time.Time // when it began
	Duration time.Duration
}

// TestAgentProvider sends one tiny request to a provider, from a container that
// is set up like a worker's, and updates the provider's status if the result says
// something about its key. model replaces the provider's model unless it is empty.
func (s *Service) TestAgentProvider(ctx context.Context, id, model, actor string) (*ProviderTest, error) {
	if err := s.requireLocalMode("provider tests"); err != nil {
		return nil, err
	}
	w := s.workers
	if w.tester == nil {
		return nil, fmt.Errorf("%w: this worker runtime cannot test agent providers", domain.ErrInvalidState)
	}
	if model != "" {
		if err := domain.ValidateAgentModel(model); err != nil {
			return nil, err
		}
	}
	start := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, w.testLimits.run)
	defer cancel()
	p, err := s.store.GetAgentProvider(runCtx, id)
	if err != nil {
		return nil, err
	}
	if !w.beginTest(p.ID) {
		return nil, fmt.Errorf("%w: agent provider %q is already being tested", domain.ErrInvalidState, p.Name)
	}
	defer w.endTest(p.ID)
	p.Model = cmp.Or(model, p.Model)
	spec, err := s.providerTestSpec(runCtx, p)
	if err != nil {
		return nil, err
	}

	result := domain.ProviderTestFailed
	code, err := w.tester.TestProvider(runCtx, spec, w.testLimits.check)
	switch {
	case err == nil:
		result = domain.ProviderTestResultFor(code)
	case ctx.Err() != nil:
		return nil, fmt.Errorf("provider test cancelled: %w", ctx.Err()) // the client is gone
	case errors.Is(err, domain.ErrProviderTestTimeout):
		result = domain.ProviderTestTimeout
	}
	t := &ProviderTest{Result: result, Model: p.Model, TestedAt: start.UTC(), Duration: time.Since(start)}
	if err != nil {
		log.Warn("agent provider test did not finish", "agent_provider", p.ID, "result", result, "err", err)
	} else {
		log.Info("agent provider tested", "agent_provider", p.ID, "result", result, "exit_code", code)
	}
	s.recordProviderTest(ctx, p, t, actor)
	return t, nil
}

// providerTestSpec returns the provider's part of a worker's spec: nothing about
// a work item, an instance or the WorkFort services.
func (s *Service) providerTestSpec(ctx context.Context, p *domain.AgentProvider) (domain.WorkerSpec, error) {
	d := s.workerDefaults()
	env, files := providerEnv(p)
	image := d.AgentProviders.APIImage
	if p.Kind.IsSignIn() {
		image = d.Image
		if image == "" {
			return domain.WorkerSpec{}, fmt.Errorf("%w: no worker image for %s providers; set --local-worker-image", domain.ErrValidation, p.Kind)
		}
	}
	return s.withNetwork(ctx, domain.WorkerSpec{
		Image: image, Env: env, Secrets: files, AgentProvider: p.Name,
		NetworkID: d.NetworkID, HostGateway: true, WorkerSizing: d.WorkerSizing,
		// Before anyone has signed in, the isolated subfolders' parents do not
		// exist, and no worker runs that could share session records anyway.
		SignIn: signInWorker(p, p.Status == domain.AgentProviderReady),
	})
}

// recordProviderTest updates the provider's status, unless its settings have
// changed since the test began, and writes the audit event. Work that waited for
// the key starts again if the provider has accepted it.
func (s *Service) recordProviderTest(ctx context.Context, p *domain.AgentProvider, t *ProviderTest, actor string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.workers.testLimits.record)
	defer cancel()
	rejected := domain.AgentProviderKeyRejected
	if p.Kind.IsSignIn() {
		rejected = domain.AgentProviderSignInRequired
	}
	status, known := map[domain.ProviderTestResult]domain.AgentProviderStatus{
		domain.ProviderTestOK:             domain.AgentProviderReady,
		domain.ProviderTestSignInRejected: rejected,
	}[t.Result]
	if known {
		changed, err := s.store.SetAgentProviderStatus(ctx, p.ID, p.Generation, status)
		if err != nil {
			log.Warn("agent provider status not updated after a test", "agent_provider", p.ID, "err", err)
		}
		if changed && status == domain.AgentProviderReady {
			defer s.retryQueuedSpawns(spawnWake{})
		}
	}
	s.recordAudit(ctx, nil, domain.AuditEvent{Type: domain.AuditEventAgentProviderTested, AgentID: actor, Payload: mustMarshalJSON(map[string]any{
		"agent_provider_id": p.ID, "name": p.Name, "kind": p.Kind, "model": t.Model, "result": t.Result, "actor": actor})})
}

func (w *workerState) beginTest(providerID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.testing[providerID] {
		return false
	}
	w.testing[providerID] = true
	return true
}

func (w *workerState) endTest(providerID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.testing, providerID)
}

// sweepProviderTests removes containers that a test could not remove itself, in
// the background because a hanging engine must not hold up the reconciler.
func (s *Service) sweepProviderTests(ctx context.Context) {
	w := s.workers
	if w.tester == nil || !w.testSweep.TryLock() {
		return
	}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer w.testSweep.Unlock()
		ctx, cancel := context.WithTimeout(ctx, providerTestSweepTimeout)
		defer cancel()
		if err := w.tester.SweepProviderTests(ctx); err != nil {
			log.Debug("sweep of provider tests failed; will retry", "err", err)
		}
	}()
}
