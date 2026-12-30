// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Worker jobs: an item's own worker runs its builds and tests as Nexus build
// jobs (flow jobs run). Flow submits them with its own key, so the worker needs
// no Nexus account, and passes on nothing of the worker's environment. They
// never move the item, change its fields or post to chat.

const (
	// WorkerJobMaxWait bounds one request that waits for a job.
	WorkerJobMaxWait = 50 * time.Second
	// workerJobRefreshTimeout bounds one read of a job from Nexus.
	workerJobRefreshTimeout = 10 * time.Second
	// WorkerJobReadBudget is more than GetWorkerJob takes besides its wait.
	WorkerJobReadBudget = 2*workerJobRefreshTimeout + 10*time.Second
	// WorkerJobSubmitBudget is more than RunWorkerJob and CancelWorkerJob take.
	WorkerJobSubmitBudget = sentBackTipTimeout + nexusSubmitTimeout + 15*time.Second

	// A Nexus build takes no commands of a job, only its profile's
	// parameters: at most 200 safe characters each. The call's script
	// therefore travels base64-encoded in the parameters script1 to script16,
	// which the profile declares (default "") and its step joins and decodes.
	jobScriptParam     = "script"
	jobScriptParams    = 16
	jobScriptParamSize = 200

	maxWorkerJobCommands = 50
	maxWorkerJobKey      = 200
)

// jobSignal wakes everyone who waits for a worker job to change.
type jobSignal struct {
	mu sync.Mutex
	ch chan struct{}
}

// next returns a channel that is closed at the next change.
func (g *jobSignal) next() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ch == nil {
		g.ch = make(chan struct{})
	}
	return g.ch
}

func (g *jobSignal) changed() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ch != nil {
		close(g.ch)
		g.ch = nil
	}
}

// jobProfile is an entry of the runtime config's job_profiles: a Nexus build
// profile, and the profile that is its larger size, if any. In JSON it is the
// name alone or {"name": ..., "large": ..., "nexus_url": ...}.
type jobProfile struct {
	Name  string `json:"name"`
	Large string `json:"large"`
	// NexusURL is the Nexus that has both profiles, one of the daemon's
	// --nexus-jobs-url for this instance or its project. Empty is the default one.
	NexusURL string `json:"nexus_url"`
}

func (p *jobProfile) UnmarshalJSON(data []byte) error {
	*p = jobProfile{}
	if err := json.Unmarshal(data, &p.Name); err == nil {
		return nil
	}
	type plain jobProfile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode((*plain)(p))
}

func jobProfiles(cfg runtimeInstanceConfig) ([]jobProfile, error) {
	var list []jobProfile
	if len(cfg.JobProfiles) > 0 {
		if err := json.Unmarshal(cfg.JobProfiles, &list); err != nil {
			return nil, fmt.Errorf("%w: job_profiles in the instance's runtime config: a list of profile names or {\"name\", \"large\", \"nexus_url\"} objects: %w", domain.ErrValidation, err)
		}
	}
	for _, p := range list {
		if strings.TrimSpace(p.Name) == "" {
			return nil, fmt.Errorf("%w: job_profiles in the instance's runtime config has an entry without a name", domain.ErrValidation)
		}
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("%w: the instance's workers may run no jobs: its runtime config has no job_profiles", domain.ErrValidation)
	}
	return list, nil
}

// CheckInstanceNexusURLs refuses configs of inst with a nexus_url that inst may
// not send jobs to: ErrValidation when the daemon does not list it,
// ErrPermissionDenied when it lists it for other projects. Submitting a job
// checks again. While Nexus is not configured, only that check is made.
func (s *Service) CheckInstanceNexusURLs(inst *domain.WorkflowInstance, configs []domain.IntegrationConfig) error {
	if s.nexus == nil {
		return nil
	}
	for _, ic := range configs {
		switch {
		case strings.EqualFold(ic.AdapterType, RuntimeAdapterType):
			if err := s.checkJobProfileURLs(inst, ic.Config); err != nil {
				return err
			}
		case strings.EqualFold(ic.AdapterType, "nexus"):
			if err := checkConfigJob(ic.Config); err != nil {
				return fmt.Errorf("nexus config: %w", err)
			}
			if err := checkNexusURL(ic.Config, func(u string) error {
				return s.checkJobURL(u, inst)
			}); err != nil {
				return fmt.Errorf("nexus config: %w", err)
			}
		}
	}
	return nil
}

// CheckTemplateNexusURLs refuses submit_job hooks with a nexus_url the daemon
// does not list. Whether an instance may use it depends on its project, so that
// is checked when the hook runs.
func (s *Service) CheckTemplateNexusURLs(hooks []domain.IntegrationHook) error {
	if s.nexus == nil {
		return nil
	}
	for _, h := range hooks {
		if h.AdapterType != "nexus" || h.Action != "submit_job" {
			continue
		}
		if err := checkConfigJob(h.Config); err != nil {
			return fmt.Errorf("submit_job hook: %w", err)
		}
		if err := checkNexusURL(h.Config, func(u string) error {
			if u == "" {
				return nil
			}
			_, err := s.nexus.clientFor(u)
			return err
		}); err != nil {
			return fmt.Errorf("submit_job hook: %w", err)
		}
	}
	return nil
}

// checkJobURL refuses a nexus_url that jobs of inst can't go to. Naming none is
// fine, even while there is no default. CheckInstanceNexusTrust checks the approval.
func (s *Service) checkJobURL(u string, inst *domain.WorkflowInstance) error {
	if u == "" {
		return nil
	}
	if _, err := s.nexus.submitClientFor(u, inst); !errors.Is(err, domain.ErrNexusBlocked) {
		return err
	}
	return nil
}

// checkNexusURL calls check with the nexus_url of a config that has one.
func checkNexusURL(config json.RawMessage, check func(string) error) error {
	var cfg struct {
		NexusURL json.RawMessage `json:"nexus_url"`
	}
	if json.Unmarshal(config, &cfg) != nil || cfg.NexusURL == nil {
		return nil // a config that is no object has other checks
	}
	var u string
	if err := json.Unmarshal(cfg.NexusURL, &u); err != nil {
		return fmt.Errorf("%w: nexus_url must be a string", domain.ErrValidation)
	}
	return check(domain.NormalizeNexusURL(u))
}

// checkJobProfileURLs refuses a runtime config of inst with a job profile whose
// nexus_url inst may not use. Other mistakes in job_profiles are only found when
// a worker runs a job.
func (s *Service) checkJobProfileURLs(inst *domain.WorkflowInstance, config json.RawMessage) error {
	var cfg struct {
		JobProfiles json.RawMessage `json:"job_profiles"`
	}
	if json.Unmarshal(config, &cfg) != nil {
		return nil
	}
	list, err := jobProfiles(runtimeInstanceConfig{JobProfiles: cfg.JobProfiles})
	if err != nil {
		return nil
	}
	for _, p := range list {
		if err := s.checkJobURL(domain.NormalizeNexusURL(p.NexusURL), inst); err != nil {
			return fmt.Errorf("job_profiles: %q: %w", p.Name, err)
		}
	}
	return nil
}

// chooseJobProfile returns the Nexus profile for a call and the nexus_url it
// is at: name, or the first one listed when it is empty, in its larger size if
// asked for.
func chooseJobProfile(list []jobProfile, name string, large bool) (profile, nexusURL string, err error) {
	name = strings.TrimSpace(name)
	i := 0
	if name != "" {
		i = slices.IndexFunc(list, func(p jobProfile) bool { return p.Name == name })
	}
	if i < 0 {
		names := make([]string, 0, len(list))
		for _, p := range list {
			names = append(names, p.Name)
		}
		return "", "", fmt.Errorf("%w: profile %q is not one of the instance's job_profiles: %s", domain.ErrValidation, name, strings.Join(names, ", "))
	}
	nexusURL = domain.NormalizeNexusURL(list[i].NexusURL)
	if !large {
		return list[i].Name, nexusURL, nil
	}
	if list[i].Large == "" {
		return "", "", fmt.Errorf("%w: profile %q has no larger size in the instance's job_profiles", domain.ErrValidation, list[i].Name)
	}
	return list[i].Large, nexusURL, nil
}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// jobScriptParameters writes the commands and variables as one shell script
// that stops at the first command that fails, and splits it over the build
// parameters. This is the only place that knows how a call reaches the job.
func jobScriptParameters(commands []string, env map[string]string) (map[string]string, error) {
	if len(commands) == 0 {
		return nil, fmt.Errorf("%w: give at least one command", domain.ErrValidation)
	}
	if len(commands) > maxWorkerJobCommands {
		return nil, fmt.Errorf("%w: at most %d commands", domain.ErrValidation, maxWorkerJobCommands)
	}
	var b strings.Builder
	b.WriteString("set -e\n")
	names := make([]string, 0, len(env))
	for k := range env {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		if !envNameRE.MatchString(k) {
			return nil, fmt.Errorf("%w: env: %q is not a variable name", domain.ErrValidation, k)
		}
		if strings.ContainsRune(env[k], 0) {
			return nil, fmt.Errorf("%w: env: the value of %s has a NUL character", domain.ErrValidation, k)
		}
		fmt.Fprintf(&b, "export %s=%s\n", k, shellQuote(env[k]))
	}
	for i, c := range commands {
		if strings.TrimSpace(c) == "" || strings.ContainsRune(c, 0) {
			return nil, fmt.Errorf("%w: command %d is empty or has a NUL character", domain.ErrValidation, i+1)
		}
		fmt.Fprintf(&b, "printf '%%s\\n' %s\n%s\n", shellQuote("+ "+c), c)
	}
	enc := base64.StdEncoding.EncodeToString([]byte(b.String()))
	if most := jobScriptParams * jobScriptParamSize; len(enc) > most {
		return nil, fmt.Errorf("%w: the commands and variables are too long (%d bytes, at most %d): put them in a script in the repository", domain.ErrValidation, b.Len(), most/4*3)
	}
	params := map[string]string{}
	for i := 1; enc != ""; i++ {
		n := min(len(enc), jobScriptParamSize)
		params[fmt.Sprintf("%s%d", jobScriptParam, i)] = enc[:n]
		enc = enc[n:]
	}
	return params, nil
}

// WorkerJobRequest is a worker's call to run commands as a Nexus job.
type WorkerJobRequest struct {
	WorkItemID string
	// CallerIDs are the authenticated caller's names.
	CallerIDs []string
	// SpawnAttemptID is the worker's FLOW_SPAWN_ATTEMPT_ID. Workers of an
	// instance share their identity; this tells them apart.
	SpawnAttemptID string
	// Commit is the worker's HEAD. It must be the tip of Branch in Combine.
	Commit string
	// Branch is the pushed branch (default the item's combine_branch).
	Branch string
	// Commands run in order in one job, which stops at the first that fails.
	Commands []string
	// Env is the only environment the job gets besides its profile's.
	Env map[string]string
	// Profile is one of the instance's job_profiles (default the first), and
	// Large asks for its larger size.
	Profile string
	Large   bool
	// IdempotencyKey, if any, makes a repeat of the same request return the
	// first one's job instead of starting another.
	IdempotencyKey string
}

// hash tells requests with the same idempotency key apart.
func (r WorkerJobRequest) hash() (string, error) {
	b, err := json.Marshal([]any{r.SpawnAttemptID, r.Commit, r.Branch, r.Commands, r.Env, r.Profile, r.Large})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// isItemWorker reports whether callerIDs name a worker that may work on the
// item. own: they name the item's local worker, so no other item's.
func isItemWorker(cfg runtimeInstanceConfig, workItemID string, callerIDs []string) (ok, own bool) {
	is := func(name string) bool {
		return slices.ContainsFunc(callerIDs, func(id string) bool {
			id = strings.TrimSpace(id)
			return id != "" && strings.EqualFold(id, strings.TrimSpace(name))
		})
	}
	if is(domain.LocalWorkerPrincipal(workItemID)) {
		return true, true
	}
	return slices.ContainsFunc(cfg.WorkerIdentity, is), false
}

func sameAttempt(a, b string) bool {
	return a != "" && b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// checkCurrentAttempt checks that attempt is the item's current worker. what
// says in the error what only that one can do.
func (s *Service) checkCurrentAttempt(ctx context.Context, workItemID, attempt, what string) error {
	cur, err := s.CurrentHoldAttempt(ctx, domain.HoldTargetWorker, "wkr_"+workItemID)
	if err != nil {
		return err
	}
	if cur == nil || !sameAttempt(cur.SpawnAttemptID, attempt) {
		return fmt.Errorf("%w: only the work item's current worker can %s (its %s does not match)", domain.ErrPermissionDenied, what, EnvSpawnAttemptID)
	}
	return nil
}

// authorizeWorkerJob checks that the caller is the item's own current worker.
func (s *Service) authorizeWorkerJob(ctx context.Context, cfg runtimeInstanceConfig, req WorkerJobRequest) error {
	ok, own := isItemWorker(cfg, req.WorkItemID, req.CallerIDs)
	switch {
	case !ok:
		return fmt.Errorf("%w: only the work item's own worker can run jobs for it", domain.ErrPermissionDenied)
	case own:
		return nil
	}
	return s.checkCurrentAttempt(ctx, req.WorkItemID, req.SpawnAttemptID, "run jobs for it")
}

// pushedCommit returns the full commit to build: the tip of branch in
// Combine, which must be the caller's commit.
func (s *Service) pushedCommit(ctx context.Context, repo, branch, commit string) (string, error) {
	cmp, ok := s.forges.Comparer("combine")
	if !ok {
		return "", fmt.Errorf("%w: no Combine connection is configured", domain.ErrRuntimeUnavailable)
	}
	ctx, cancel := context.WithTimeout(ctx, sentBackTipTimeout)
	defer cancel()
	tip, err := cmp.BranchTip(ctx, repo, branch)
	if errors.Is(err, domain.ErrNotFound) {
		return "", fmt.Errorf("%w: branch %q of %q is not in Combine: push it first, a job builds only pushed commits", domain.ErrValidation, branch, repo)
	}
	if err != nil {
		return "", fmt.Errorf("%w: read the tip of branch %q of %q: %w", domain.ErrRuntimeUnavailable, branch, repo, err)
	}
	tip = normalizeSHA(tip)
	if tip != commit {
		return "", fmt.Errorf("%w: commit %s is not the tip of branch %q in Combine (%s): push it first, a job builds only pushed commits", domain.ErrValidation, commit, branch, tip)
	}
	return tip, nil
}

// RunWorkerJob submits a job for the caller's own work item.
func (s *Service) RunWorkerJob(ctx context.Context, req WorkerJobRequest) (*domain.NexusJob, error) {
	item, err := s.store.GetWorkItem(ctx, req.WorkItemID)
	if err != nil {
		return nil, err
	}
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return nil, err
	}
	cfg, _ := runtimeConfig(inst)
	if err := s.authorizeWorkerJob(ctx, cfg, req); err != nil {
		return nil, err
	}
	if s.nexus == nil {
		return nil, fmt.Errorf("%w: Nexus is not configured (--nexus-jobs-url)", domain.ErrRuntimeUnavailable)
	}
	if len(req.IdempotencyKey) > maxWorkerJobKey {
		return nil, fmt.Errorf("%w: idempotency_key: at most %d bytes", domain.ErrValidation, maxWorkerJobKey)
	}
	hash, err := req.hash()
	if err != nil {
		return nil, err
	}
	// Before the other checks: the branch may have moved on since.
	if j, err := s.repeatedWorkerJob(ctx, item.ID, req.IdempotencyKey, hash); err != nil {
		return nil, err
	} else if j != nil {
		if j.State == domain.NexusJobSubmitting || j.State == domain.NexusJobSubmitFailed {
			// Nexus may or may not have the job: the first try got no answer.
			return s.submitWorkerJob(ctx, inst, j)
		}
		return j, nil
	}
	profiles, err := jobProfiles(cfg)
	if err != nil {
		return nil, err
	}
	profile, nexusURL, err := chooseJobProfile(profiles, req.Profile, req.Large)
	if err != nil {
		return nil, err
	}
	if _, err := s.nexus.submitClientFor(nexusURL, inst); err != nil {
		return nil, fmt.Errorf("profile %q: %w", profile, err)
	}
	project, _, err := s.jobHiveProject(ctx, inst)
	if err != nil {
		return nil, err
	}
	params, err := jobScriptParameters(req.Commands, req.Env)
	if err != nil {
		return nil, err
	}
	repo := handInRepo(inst, hookConfig{}, item)
	branch := trimBranch(firstNonEmpty(req.Branch, stringField(item.Fields, "combine_branch")))
	commit := normalizeSHA(req.Commit)
	switch {
	case repo == "":
		return nil, fmt.Errorf("%w: neither the item nor its instance names a Combine repository", domain.ErrValidation)
	case branch == "":
		return nil, fmt.Errorf("%w: name the pushed branch", domain.ErrValidation)
	case commit == "":
		return nil, fmt.Errorf("%w: name the commit to build", domain.ErrValidation)
	}
	if commit, err = s.pushedCommit(ctx, repo, branch, commit); err != nil {
		return nil, err
	}

	// The settings must have the destination when the job is recorded there.
	release := s.admit()
	nexusURL = s.nexus.pinnedURL(nexusURL)
	if _, err := s.nexus.submitClientFor(nexusURL, inst); err != nil {
		release()
		return nil, fmt.Errorf("profile %q: %w", profile, err)
	}
	job, err := s.createWorkerJob(ctx, domain.NexusJob{
		WebhookSubscriptionID: s.jobSubscription(),
		WorkItemID:            item.ID, InstanceID: item.InstanceID, WaitStepID: item.CurrentStepID, Build: true, WorkerRun: true,
		Commit: commit, Profile: profile, NexusURL: nexusURL, IdempotencyKey: req.IdempotencyKey, RequestHash: hash, State: domain.NexusJobSubmitting,
		HiveProjectID: project, SpawnAttemptID: req.SpawnAttemptID,
	}, &nexusv1.SubmitJobRequest{
		Owner:  strings.TrimSpace(nexusInstance(inst).Owner),
		Labels: map[string]string{domain.NexusLabelItem: item.ID, domain.NexusLabelInstance: item.InstanceID},
		Build:  &nexusv1.JobBuild{Profile: profile, Repo: path.Base(repo), Ref: commit, Params: params},

		HiveProjectId: project,
	})
	release()
	if err != nil {
		return nil, err
	}
	return s.submitWorkerJob(ctx, inst, job)
}

// repeatedWorkerJob returns the job that an earlier request with the same
// idempotency key made, or nil if there is none. hash is the request's.
func (s *Service) repeatedWorkerJob(ctx context.Context, workItemID, key, hash string) (*domain.NexusJob, error) {
	if key == "" {
		return nil, nil
	}
	j, err := s.store.GetWorkerNexusJobByKey(ctx, workItemID, key)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if j.RequestHash != hash {
		return nil, fmt.Errorf("%w: job %s was asked for with the same idempotency_key and a different request", domain.ErrAlreadyExists, j.JobID)
	}
	return j, nil
}

// createWorkerJob records job, which spec asks Nexus for, under the item's next
// free number. It returns the job of a request with the same idempotency key
// if that came first.
func (s *Service) createWorkerJob(ctx context.Context, job domain.NexusJob, spec *nexusv1.SubmitJobRequest) (*domain.NexusJob, error) {
	var err error
	for range 5 { // another job of the item may take the number first
		if job.Seq, err = s.store.NextNexusJobSeq(ctx, job.WorkItemID); err != nil {
			return nil, err
		}
		job.JobID = nexusJobID(job.WorkItemID, job.Seq)
		spec.Id = job.JobID
		if job.Spec, err = wire.Marshal(spec); err != nil {
			return nil, err
		}
		if err = s.store.CreateNexusJob(ctx, &job); err == nil {
			return &job, nil
		}
		if !errors.Is(err, domain.ErrAlreadyExists) {
			return nil, err
		}
		if j, kerr := s.repeatedWorkerJob(ctx, job.WorkItemID, job.IdempotencyKey, job.RequestHash); j != nil || kerr != nil {
			return j, kerr
		}
	}
	return nil, err
}

// submitWorkerJob asks Nexus for the job. Nexus takes an ID only once, so
// asking again never starts a second job.
func (s *Service) submitWorkerJob(ctx context.Context, inst *domain.WorkflowInstance, job *domain.NexusJob) (*domain.NexusJob, error) {
	// A caller that goes away must not leave the record without its outcome.
	ctx = context.WithoutCancel(ctx)
	sctx, cancel := context.WithTimeout(ctx, nexusSubmitTimeout)
	defer cancel()
	audit := map[string]any{"work_item_id": job.WorkItemID, "job_id": job.JobID, "worker_run": true}
	var st *domain.NexusJobStatus
	client, err := s.nexus.submitClientFor(job.NexusURL, inst)
	outOfScope := errors.Is(err, domain.ErrPermissionDenied)
	if err == nil {
		if err = checkJobScope(job, inst); err != nil {
			err = flowError{err}
		}
	}
	if err == nil {
		st, err = client.SubmitJob(sctx, job.Spec)
	}
	if errors.Is(err, domain.ErrAlreadyExists) {
		st, err = client.GetJob(sctx, job.JobID)
	}
	if err == nil {
		err = checkConfirmedScope(job, st)
	}
	if errors.Is(err, domain.ErrNexusBlocked) {
		// Nexus may have it already, so it stays as it is until somebody asks again.
		return nil, fmt.Errorf("job %s not submitted: %w", job.JobID, err)
	}
	if err != nil {
		msg := truncate(err.Error(), 600)
		if _, uerr := s.updateNexusJob(ctx, job.JobID, func(j *domain.NexusJob) {
			if j.State == domain.NexusJobSubmitting || j.State == domain.NexusJobSubmitFailed { // else a repeat of the request got through
				j.State, j.Error, j.Settled = domain.NexusJobSubmitFailed, msg, true
			}
		}); uerr != nil {
			log.Warn("failed worker job not recorded", "job", job.JobID, "err", uerr)
		}
		audit["error"] = publicJobError(err)
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventNexusJobSubmitFailed, WorkflowID: job.InstanceID, Payload: mustMarshalJSON(audit)})
		if outOfScope {
			return nil, err
		}
		if errors.Is(err, domain.ErrValidation) || errors.Is(err, domain.ErrPermissionDenied) {
			return nil, fmt.Errorf("%w: Nexus refused the job: %w", domain.ErrValidation, err)
		}
		return nil, fmt.Errorf("%w: job not submitted: %w", domain.ErrRuntimeUnavailable, err)
	}
	updated, err := s.updateNexusJob(ctx, job.JobID, func(j *domain.NexusJob) {
		if j.State == domain.NexusJobSubmitFailed { // an earlier try
			j.Error, j.Settled = "", false
		}
		applyNexusStatus(j, st)
	})
	if err != nil {
		return nil, err
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventNexusJobSubmitted, WorkflowID: job.InstanceID, Payload: mustMarshalJSON(audit)})
	return updated, nil
}

// CancelWorkerJobRequest is a worker's call to cancel a job that it started.
type CancelWorkerJobRequest struct {
	WorkItemID string
	JobID      string
	// CallerIDs are the authenticated caller's names.
	CallerIDs []string
	// SpawnAttemptID is the worker's FLOW_SPAWN_ATTEMPT_ID.
	SpawnAttemptID string
}

// CancelWorkerJob cancels a job for the item's current worker, which must be the
// attempt that started it. A running job is returned while it still runs: Nexus
// stops it next. A job that has ended is returned as it is, so the call can be
// repeated.
func (s *Service) CancelWorkerJob(ctx context.Context, req CancelWorkerJobRequest) (*domain.NexusJob, error) {
	item, err := s.store.GetWorkItem(ctx, req.WorkItemID)
	if err != nil {
		return nil, err
	}
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return nil, err
	}
	cfg, _ := runtimeConfig(inst)
	if ok, _ := isItemWorker(cfg, item.ID, req.CallerIDs); !ok {
		return nil, fmt.Errorf("%w: only the work item's own worker can cancel its jobs", domain.ErrPermissionDenied)
	}
	// Also for a local worker: its name doesn't tell its attempts apart.
	if err := s.checkCurrentAttempt(ctx, item.ID, req.SpawnAttemptID, "cancel its jobs"); err != nil {
		return nil, err
	}
	j, err := s.workerJob(ctx, item.ID, req.JobID)
	if err != nil {
		return nil, err
	}
	if !sameAttempt(j.SpawnAttemptID, req.SpawnAttemptID) {
		return nil, fmt.Errorf("%w: job %s was not started by this attempt of the worker", domain.ErrPermissionDenied, j.JobID)
	}
	if domain.NexusJobTerminal(j.State) {
		return j, nil
	}

	// A caller that goes away must not leave the record without the outcome.
	ctx = context.WithoutCancel(ctx)
	client, err := s.nexus.clientFor(j.NexusURL)
	if err != nil {
		return nil, nexusReadError(err)
	}
	cctx, cancel := context.WithTimeout(ctx, nexusSubmitTimeout)
	defer cancel()
	st, err := client.CancelJob(cctx, j.JobID)
	switch {
	case errors.Is(err, domain.ErrAlreadyExists): // it ended before Flow heard of it
		if j, err = s.refreshWorkerJob(ctx, j); err == nil && !WorkerJobEnded(j) {
			err = fmt.Errorf("%w: Nexus did not cancel job %s, which is %s", domain.ErrInvalidState, j.JobID, j.State)
		}
		if err != nil {
			return nil, err
		}
		return j, nil
	case errors.Is(err, domain.ErrNotFound) && j.State == domain.NexusJobSubmitFailed:
		return j, nil // Nexus never got it
	case errors.Is(err, domain.ErrNotFound) && j.State == domain.NexusJobSubmitting:
		return nil, fmt.Errorf("%w: job %s is still being submitted: try again", domain.ErrInvalidState, j.JobID)
	case err != nil:
		log.Warn("worker job not cancelled", "job", j.JobID, "err", err)
		return nil, fmt.Errorf("%w: job %s not cancelled: %s", domain.ErrRuntimeUnavailable, j.JobID, publicNexusError(err))
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventNexusJobCancelRequested, WorkflowID: j.InstanceID,
		Payload: mustMarshalJSON(map[string]any{"work_item_id": j.WorkItemID, "job_id": j.JobID, "worker_run": true})})
	return s.updateNexusJob(ctx, j.JobID, func(j *domain.NexusJob) {
		if j.State == domain.NexusJobSubmitFailed { // Nexus has it after all
			j.Error, j.Settled = "", false
		}
		applyNexusStatus(j, st)
		j.Settled = j.Settled || domain.NexusJobTerminal(j.State)
	})
}

// ListWorkerJobs returns the jobs the item's worker ran, oldest first.
func (s *Service) ListWorkerJobs(ctx context.Context, workItemID string) ([]*domain.NexusJob, error) {
	if _, err := s.store.GetWorkItem(ctx, workItemID); err != nil {
		return nil, err
	}
	return s.store.ListWorkerNexusJobs(ctx, workItemID)
}

func (s *Service) workerJob(ctx context.Context, workItemID, jobID string) (*domain.NexusJob, error) {
	if s.nexus == nil {
		return nil, fmt.Errorf("%w: Nexus is not configured (--nexus-jobs-url)", domain.ErrRuntimeUnavailable)
	}
	j, err := s.store.GetNexusJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	if !j.WorkerRun || j.WorkItemID != workItemID {
		return nil, fmt.Errorf("%w: work item %q has no worker job %q", domain.ErrNotFound, workItemID, jobID)
	}
	return j, nil
}

// WorkerJobEnded reports whether nothing about j will change any more.
func WorkerJobEnded(j *domain.NexusJob) bool { return j.Summary().Ended }

// workerJobCurrent reports whether Nexus has nothing to add to the record.
func workerJobCurrent(j *domain.NexusJob) bool {
	return WorkerJobEnded(j) && (j.State != domain.NexusJobDone || j.ArtifactsKnown)
}

// refreshWorkerJob reads the job once from Nexus.
func (s *Service) refreshWorkerJob(ctx context.Context, j *domain.NexusJob) (*domain.NexusJob, error) {
	ctx, cancel := context.WithTimeout(ctx, workerJobRefreshTimeout)
	defer cancel()
	st, err := s.nexus.getJob(ctx, j)
	if err != nil {
		return nil, fmt.Errorf("%w: read job %s: %w", domain.ErrRuntimeUnavailable, j.JobID, err)
	}
	release, err := s.admitJob(j)
	if err != nil {
		return nil, fmt.Errorf("read job %s: %w", j.JobID, err)
	}
	defer release()
	return s.updateNexusJob(ctx, j.JobID, func(j *domain.NexusJob) {
		applyNexusStatus(j, st)
		j.Settled = j.Settled || domain.NexusJobTerminal(j.State)
	})
}

// GetWorkerJob returns a job of the item's worker, waiting up to wait (at most
// WorkerJobMaxWait) for it to end. It wakes on the job's Nexus events, and
// reads the job from Nexus at the start and the end of the wait, so a missed
// event only delays the answer until then.
func (s *Service) GetWorkerJob(ctx context.Context, workItemID, jobID string, wait time.Duration) (*domain.NexusJob, error) {
	j, err := s.workerJob(ctx, workItemID, jobID)
	if err != nil {
		return nil, err
	}
	if !workerJobCurrent(j) {
		if j, err = s.refreshWorkerJob(ctx, j); err != nil {
			return nil, err
		}
	}
	if wait <= 0 {
		return j, nil
	}
	timer := time.NewTimer(min(wait, WorkerJobMaxWait))
	defer timer.Stop()
	for {
		changed := s.nexus.workerJobs.next()
		if j, err = s.workerJob(ctx, workItemID, jobID); err != nil {
			return nil, err
		}
		if WorkerJobEnded(j) {
			if !workerJobCurrent(j) {
				return s.refreshWorkerJob(ctx, j)
			}
			return j, nil
		}
		select {
		case <-changed:
		case <-timer.C:
			return s.refreshWorkerJob(ctx, j)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// nexusReadError hides the kind of a Nexus error: a refusal of Flow's own key
// must not look like one of the caller.
func nexusReadError(err error) error {
	return fmt.Errorf("%w: %v", domain.ErrRuntimeUnavailable, err)
}
