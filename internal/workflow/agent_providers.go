// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Work item fields, also keys of the runtime config, that choose the provider.
const (
	fieldAgentProvider = "agent_provider"
	fieldAgentModel    = "agent_model"
)

// Where a worker finds its provider's files.
const (
	providerKeyPath = domain.WorkerSecretsDir + "/provider/api-key"
	providerCAPath  = domain.WorkerSecretsDir + "/provider/ca.pem"
)

// AgentProviderConfig enables agent providers; only local mode sets it.
type AgentProviderConfig struct {
	// APIImage is the worker image for providers with an API key.
	APIImage string
	// CredentialsFile means --local-model-credentials-file is set. Workers
	// then get that file instead of a provider.
	CredentialsFile bool
	// SeededWorkers are the other names the local seed gave the local-worker
	// role. Flow treats them as workers, like local workers' own names.
	SeededWorkers []string
}

// agentProviderConfig returns nil outside local mode.
func (s *Service) agentProviderConfig() *AgentProviderConfig {
	if s.workers == nil {
		return nil
	}
	return s.workerDefaults().AgentProviders
}

// workersNeedProvider reports whether workers get their credentials from an
// agent provider.
func (s *Service) workersNeedProvider() bool {
	c := s.agentProviderConfig()
	return c != nil && !c.CredentialsFile
}

func (s *Service) requireLocalMode(what string) error {
	if s.agentProviderConfig() == nil {
		return fmt.Errorf("%w: %s are only available in local mode", domain.ErrInvalidState, what)
	}
	return nil
}

func (s *Service) requireProviderChanges() error {
	if err := s.requireLocalMode("agent providers"); err != nil {
		return err
	}
	if !s.workersNeedProvider() {
		return fmt.Errorf("%w: --local-model-credentials-file is set and replaces agent providers; remove that flag first", domain.ErrInvalidState)
	}
	return nil
}

// ListAgentProviders returns every provider, sorted by name.
func (s *Service) ListAgentProviders(ctx context.Context) ([]*domain.AgentProvider, error) {
	if err := s.requireLocalMode("agent providers"); err != nil {
		return nil, err
	}
	return s.store.ListAgentProviders(ctx)
}

// GetAgentProvider returns one provider.
func (s *Service) GetAgentProvider(ctx context.Context, id string) (*domain.AgentProvider, error) {
	if err := s.requireLocalMode("agent providers"); err != nil {
		return nil, err
	}
	return s.store.GetAgentProvider(ctx, id)
}

// AddAgentProvider stores a new provider and starts the workers that waited
// for it.
func (s *Service) AddAgentProvider(ctx context.Context, kind domain.AgentProviderKind, settings *domain.AgentProviderPatch, actor string) (*domain.AgentProvider, error) {
	if err := s.requireProviderChanges(); err != nil {
		return nil, err
	}
	var id [8]byte
	_, _ = rand.Read(id[:]) // never fails
	p := &domain.AgentProvider{ID: domain.AgentProviderIDPrefix + hex.EncodeToString(id[:]), Kind: kind}
	if err := settings.Apply(p); err != nil {
		return nil, err
	}
	vols := s.signInVolumes()
	if si := signInWorker(p, false); si != nil && vols != nil {
		if err := vols.CreateSignInVolume(ctx, p.ID, *si); err != nil {
			s.removeSignInVolume(ctx, vols, si.Volume) // it may exist in part
			return nil, fmt.Errorf("create sign-in volume: %w", err)
		}
	}
	if err := s.store.CreateAgentProvider(ctx, p); err != nil {
		if v := p.SignInVolumeName(); v != "" && vols != nil {
			s.removeSignInVolume(ctx, vols, v)
		}
		return nil, err
	}
	s.agentProviderChanged(ctx, domain.AuditEventAgentProviderAdded, p, actor)
	return p, nil
}

// signInVolumes returns the runtime's sign-in volumes, or nil if it keeps none.
func (s *Service) signInVolumes() domain.SignInVolumeManager {
	if s.workers == nil {
		return nil
	}
	v, _ := s.workers.launcher.(domain.SignInVolumeManager)
	return v
}

// removeSignInVolume removes a sign-in volume whose provider is gone, or never
// came to be. A failure leaves the volume, which carries Flow's labels, behind.
func (s *Service) removeSignInVolume(ctx context.Context, vols domain.SignInVolumeManager, volume string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	if err := vols.RemoveSignInVolume(ctx, volume); err != nil {
		log.Warn("sign-in volume not removed", "volume", volume, "err", err)
	}
}

// MarkAgentProviderSignedIn records that someone signed a sign-in provider in.
// That starts a new generation, which is ready, and the work that waited for the
// sign-in starts again.
func (s *Service) MarkAgentProviderSignedIn(ctx context.Context, id, actor string) (*domain.AgentProvider, error) {
	if err := s.requireProviderChanges(); err != nil {
		return nil, err
	}
	p, err := s.store.MarkAgentProviderSignedIn(ctx, id)
	if err != nil {
		return nil, err
	}
	s.agentProviderChanged(ctx, domain.AuditEventAgentProviderSignedIn, p, actor)
	return p, nil
}

// UpdateAgentProvider changes a provider. Running workers keep what they have.
func (s *Service) UpdateAgentProvider(ctx context.Context, id string, patch *domain.AgentProviderPatch, actor string) (*domain.AgentProvider, error) {
	if err := s.requireProviderChanges(); err != nil {
		return nil, err
	}
	if patch.Name != nil {
		cur, err := s.store.GetAgentProvider(ctx, id)
		if err != nil {
			return nil, err
		}
		// Otherwise the references would break, or later mean another account.
		if *patch.Name != cur.Name {
			if err := s.requireUnreferenced(ctx, cur.Name, cur.Name); err != nil {
				return nil, err
			}
		}
	}
	p, err := s.store.UpdateAgentProvider(ctx, id, patch)
	if err != nil {
		return nil, err
	}
	s.agentProviderChanged(ctx, domain.AuditEventAgentProviderUpdated, p, actor)
	return p, nil
}

// SetDefaultAgentProvider makes a provider the default.
func (s *Service) SetDefaultAgentProvider(ctx context.Context, id, actor string) (*domain.AgentProvider, error) {
	if err := s.requireProviderChanges(); err != nil {
		return nil, err
	}
	if err := s.store.SetDefaultAgentProvider(ctx, id); err != nil {
		return nil, err
	}
	p, err := s.store.GetAgentProvider(ctx, id)
	if err != nil {
		return nil, err
	}
	s.agentProviderChanged(ctx, domain.AuditEventAgentProviderDefaultChanged, p, actor)
	return p, nil
}

// RemoveAgentProvider deletes a provider that nothing refers to. It also works
// while --local-model-credentials-file is set, to get rid of a stored secret.
func (s *Service) RemoveAgentProvider(ctx context.Context, id, actor string) error {
	if err := s.requireLocalMode("agent providers"); err != nil {
		return err
	}
	p, err := s.store.GetAgentProvider(ctx, id)
	if err != nil {
		return err
	}
	if err := s.requireUnreferenced(ctx, p.Name, p.ID, p.Name); err != nil {
		return err
	}
	volume, vols := p.SignInVolumeName(), s.signInVolumes()
	if volume != "" && vols != nil {
		if err := vols.CheckSignInVolumeUnused(ctx, volume); err != nil {
			return err
		}
	}
	if err := s.store.DeleteAgentProvider(ctx, id); err != nil {
		return err
	}
	if volume != "" && vols != nil {
		s.removeSignInVolume(ctx, vols, volume)
	}
	s.agentProviderChanged(ctx, domain.AuditEventAgentProviderRemoved, p, actor)
	return nil
}

// spawnedProvider returns the provider, and the generation of its settings, that
// a worker_spawned event recorded. id is empty if the worker has none.
func spawnedProvider(spawned *domain.AuditEvent) (id string, generation int64) {
	var p struct {
		ID         string `json:"agent_provider_id"`
		Generation int64  `json:"agent_provider_generation"`
	}
	if spawned != nil {
		_ = json.Unmarshal(spawned.Payload, &p)
	}
	return p.ID, p.Generation
}

// requeueRejectedWorker handles the death of a worker whose provider rejected
// its key or sign-in: the item keeps its workspace and waits for a new key or
// sign-in, or starts again at once if the provider has changed since the worker
// started. It runs on the item's op queue.
func (s *Service) requeueRejectedWorker(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, item *domain.WorkItem, p deathPayload, providerID string, generation int64) {
	prov, perr := s.store.GetAgentProvider(ctx, providerID)
	signIn := perr == nil && prov.Kind.IsSignIn()
	status, event := domain.AgentProviderKeyRejected, domain.AuditEventAgentProviderKeyRejected
	if signIn {
		status, event = domain.AgentProviderSignInRequired, domain.AuditEventAgentProviderSignInRequired
	}
	marked, err := s.store.SetAgentProviderStatus(ctx, providerID, generation, status)
	if err != nil {
		log.Warn("agent provider not marked as rejected; will retry", "work_item", item.ID, "err", err)
		return // nothing is recorded yet, so the sweep comes back
	}
	spec := s.workerSpec(cfg, inst, item, nil)
	spec.KeepWorkspace = true
	var cause error
	var unusable unusableProviderError
	if _, err := s.currentSpec(ctx, spec); errors.As(err, &unusable) {
		cause = unusable // any other error is for attemptQueuedSpawn
	}

	// Queue the start first: from then on nothing removes the workspace, even
	// if Flow stops before the rest is done.
	q, err := s.putQueuedSpawn(ctx, spec, cause)
	if err != nil {
		log.Warn("worker start not queued; will retry", "work_item", item.ID, "err", err)
		return
	}
	rec := s.putTeardown(ctx, item, s.workerNode(ctx, item, cfg, nil), true)
	s.recordWorkerDeath(ctx, inst, domain.AuditEventWorkerExited, p)
	log.Warn("agent provider rejected the key or sign-in of a worker", "work_item", item.ID, "agent_provider", providerID, "replaced_meanwhile", cause == nil)
	// A sign-in's event is recorded for every requeue, because it limits them.
	if marked || signIn {
		payload := map[string]any{"agent_provider_id": providerID, "work_item_id": item.ID, "generation": generation}
		if perr == nil {
			payload["name"], payload["kind"] = prov.Name, prov.Kind
		}
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: event, WorkflowID: inst.ID, Payload: mustMarshalJSON(payload)})
	}
	s.spawnQueued(ctx, inst, q, "", cause)
	_ = s.attemptTeardown(ctx, inst, rec, "")
	s.retryQueuedSpawns(spawnWake{}) // also tells the other waiting items
}

// mayRequeueRejected reports whether a worker that exited because its provider
// rejected its key or sign-in is requeued. For a sign-in provider that happens
// once per work item and sign-in (generation), so that a worker that keeps
// reporting a rejected sign-in cannot loop: the next time is a crash.
func (s *Service) mayRequeueRejected(ctx context.Context, inst *domain.WorkflowInstance, itemID, providerID string, generation int64) bool {
	prov, err := s.store.GetAgentProvider(ctx, providerID)
	if err != nil || !prov.Kind.IsSignIn() {
		return true
	}
	events, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: inst.ID, EventType: string(domain.AuditEventAgentProviderSignInRequired)})
	if err != nil {
		log.Warn("earlier sign-in requeues not read; treating the exit as a crash", "work_item", itemID, "err", err)
		return false
	}
	for _, e := range events {
		var p struct {
			ProviderID string `json:"agent_provider_id"`
			WorkItemID string `json:"work_item_id"`
			Generation int64  `json:"generation"`
		}
		if json.Unmarshal(e.Payload, &p) == nil && p.WorkItemID == itemID && p.ProviderID == providerID && p.Generation == generation {
			return false
		}
	}
	return true
}

// agentProviderChanged records a change and retries the starts that wait for a
// provider.
func (s *Service) agentProviderChanged(ctx context.Context, event domain.AuditEventType, p *domain.AgentProvider, actor string) {
	s.recordAudit(context.WithoutCancel(ctx), nil, domain.AuditEvent{Type: event, AgentID: actor,
		Payload: mustMarshalJSON(map[string]any{"name": p.Name, "kind": p.Kind, "actor": actor})})
	s.retryQueuedSpawns(spawnWake{})
}

// requireUnreferenced returns ErrHasDependencies if an instance or an open work
// item chooses a provider by one of refs.
func (s *Service) requireUnreferenced(ctx context.Context, name string, refs ...string) error {
	matches := func(ref string) bool {
		for _, r := range refs {
			if r == ref {
				return true
			}
		}
		return false
	}
	instances, err := s.loadInstances(ctx, "")
	if err != nil {
		return err
	}
	for _, inst := range instances {
		if cfg, _ := runtimeConfig(inst); matches(strings.TrimSpace(cfg.AgentProvider)) {
			return fmt.Errorf("%w: agent provider %q is used by instance %s", domain.ErrHasDependencies, name, inst.ID)
		}
		tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
		if err != nil {
			return err
		}
		open := map[string]bool{} // steps an item can still leave
		for _, t := range tmpl.Transitions {
			open[t.FromStepID] = true
		}
		items, err := s.store.ListWorkItems(ctx, inst.ID, "", "", "")
		if err != nil {
			return err
		}
		for _, it := range items {
			if ref, _, err := itemAgentOverride(it.Fields); err == nil && open[it.CurrentStepID] && matches(ref) {
				return fmt.Errorf("%w: agent provider %q is used by open work item %s", domain.ErrHasDependencies, name, it.ID)
			}
		}
	}
	return nil
}

// itemAgentOverride reads the provider and model a work item chooses.
func itemAgentOverride(fields json.RawMessage) (provider, model string, err error) {
	var m map[string]json.RawMessage
	if len(fields) > 0 && json.Unmarshal(fields, &m) != nil {
		return "", "", nil // not an object, so it chooses nothing
	}
	read := func(key string) (v string) {
		if raw, ok := m[key]; ok && json.Unmarshal(raw, &v) != nil {
			err = fmt.Errorf("%w: %s must be a string", domain.ErrValidation, key)
		}
		return strings.TrimSpace(v)
	}
	return read(fieldAgentProvider), read(fieldAgentModel), err
}

// CheckItemAgentProvider refuses work item fields that choose an unknown
// provider. Outside local mode the fields have no meaning.
func (s *Service) CheckItemAgentProvider(ctx context.Context, fields json.RawMessage) error {
	if s.agentProviderConfig() == nil {
		return nil
	}
	provider, model, err := itemAgentOverride(fields)
	if err != nil {
		return err
	}
	return s.checkAgentOverride(ctx, provider, model)
}

// CheckInstanceAgentProvider does the same for an instance's runtime config.
func (s *Service) CheckInstanceAgentProvider(ctx context.Context, configs []domain.IntegrationConfig) error {
	if s.agentProviderConfig() == nil {
		return nil
	}
	for _, ic := range configs {
		if !strings.EqualFold(ic.AdapterType, RuntimeAdapterType) || len(ic.Config) == 0 {
			continue
		}
		var cfg struct {
			AgentProvider string `json:"agent_provider"`
			AgentModel    string `json:"agent_model"`
		}
		if err := json.Unmarshal(ic.Config, &cfg); err != nil {
			return fmt.Errorf("%w: runtime config: agent_provider and agent_model must be strings in a JSON object", domain.ErrValidation)
		}
		if err := s.checkAgentOverride(ctx, strings.TrimSpace(cfg.AgentProvider), strings.TrimSpace(cfg.AgentModel)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) checkAgentOverride(ctx context.Context, provider, model string) error {
	if model != "" {
		if err := domain.ValidateAgentModel(model); err != nil {
			return fmt.Errorf("%s: %w", fieldAgentModel, err)
		}
	}
	if provider == "" {
		return nil
	}
	_, err := s.findAgentProvider(ctx, provider)
	var missing *missingProviderError
	if errors.As(err, &missing) {
		return fmt.Errorf("%w: %s: %w", domain.ErrValidation, fieldAgentProvider, err)
	}
	return err
}

// missingProviderError means a worker has no agent provider to use. ref is the
// one it was told to use, or empty for the default.
type missingProviderError struct{ ref string }

// unusableProviderError is an error that ends when someone changes the agent
// providers, so a worker start waits instead of failing.
type unusableProviderError interface {
	error
	waitsFor() domain.SpawnWait
}

func (e *missingProviderError) waitsFor() domain.SpawnWait { return domain.SpawnWaitProvider }

// rejectedKeyError means that the provider to use has rejected its API key.
type rejectedKeyError struct{ name string }

func (e *rejectedKeyError) waitsFor() domain.SpawnWait { return domain.SpawnWaitProviderKey }

func (e *rejectedKeyError) Error() string {
	return fmt.Sprintf("agent provider %q rejected its API key", e.name)
}

// signInRequiredError means that the sign-in provider to use has no sign-in,
// or that its sign-in was rejected. Work waits for it and never moves to another
// provider.
type signInRequiredError struct{ name string }

func (e *signInRequiredError) waitsFor() domain.SpawnWait { return domain.SpawnWaitSignIn }

func (e *signInRequiredError) Error() string {
	return fmt.Sprintf("agent provider %q needs a sign-in", e.name)
}

func (e *missingProviderError) Error() string {
	if e.ref == "" {
		return "no agent provider is set up"
	}
	return fmt.Sprintf("agent provider %q does not exist", e.ref)
}

// findAgentProvider returns the provider with the ID or name ref, or the
// default if ref is empty. It never returns another one instead.
func (s *Service) findAgentProvider(ctx context.Context, ref string) (*domain.AgentProvider, error) {
	providers, err := s.store.ListAgentProviders(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range providers {
		if (ref == "" && p.IsDefault) || (ref != "" && (p.ID == ref || p.Name == ref)) {
			return p, nil
		}
	}
	return nil, &missingProviderError{ref: ref}
}

// chooseAgentProvider returns the provider for a work item's worker, with the
// model to use: the work item's choice, then the instance's, then the default.
func (s *Service) chooseAgentProvider(ctx context.Context, cfg runtimeInstanceConfig, item *domain.WorkItem) (*domain.AgentProvider, error) {
	ref, model, err := itemAgentOverride(item.Fields)
	if err != nil {
		return nil, err
	}
	if ref == "" {
		// The instance's model belongs to the instance's provider.
		ref, model = strings.TrimSpace(cfg.AgentProvider), cmp.Or(model, strings.TrimSpace(cfg.AgentModel))
	}
	p, err := s.findAgentProvider(ctx, ref)
	if err != nil {
		return nil, err
	}
	p.Model = cmp.Or(model, p.Model)
	return p, nil
}

// currentSpec returns the spec to start a work item's worker with now. Outside
// local mode that is spec itself, and with accounts from Hive the choice is left
// to launchWorker. An unusableProviderError means that the start
// has to wait.
func (s *Service) currentSpec(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerSpec, error) {
	if s.agentProviderConfig() == nil {
		return spec, nil
	}
	if !s.workersNeedProvider() {
		return s.withNetwork(ctx, spec)
	}
	item, inst, _, cfg, _, err := s.itemWorkerContext(ctx, spec.WorkItemID)
	if err != nil {
		return spec, err
	}
	if s.usesHiveAccounts(cfg, item) {
		base := s.workerSpec(cfg, inst, item, nil)
		copyRequest(&base, spec)
		base.HiveAccounts = true // launchWorker does the rest
		return base, nil
	}
	return s.providerSpec(ctx, cfg, inst, item, spec)
}

// usable returns an unusableProviderError if p rejected its key or needs a
// sign-in.
func usable(p *domain.AgentProvider) error {
	switch p.Status {
	case domain.AgentProviderKeyRejected:
		return &rejectedKeyError{name: p.Name}
	case domain.AgentProviderSignInRequired:
		return &signInRequiredError{name: p.Name}
	}
	return nil
}

// providerSpec returns the spec of a local worker that uses one of Flow's own
// agent providers. request says what else the start was asked for.
func (s *Service) providerSpec(ctx context.Context, cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, item *domain.WorkItem, request domain.WorkerSpec) (domain.WorkerSpec, error) {
	p, err := s.chooseAgentProvider(ctx, cfg, item)
	if err == nil {
		err = usable(p)
	}
	if err != nil {
		return request, err
	}
	spec := s.workerSpec(cfg, inst, item, p)
	copyRequest(&spec, request)
	if spec.Image == "" {
		flag := "--local-native-worker-image"
		if p.Kind.IsSignIn() {
			flag = "--local-worker-image"
		}
		return spec, fmt.Errorf("%w: no worker image for %s providers; set %s", domain.ErrValidation, p.Kind, flag)
	}
	return s.withNetwork(ctx, spec)
}

// providerEnv returns the settings of adjutant-native for a provider. The
// ADJUTANT_NATIVE_* variables are the same for every provider kind; only the
// Anthropic auth scheme is protocol-specific. Secrets are only referred to by
// path.
func providerEnv(p *domain.AgentProvider) (map[string]string, []domain.WorkerSecret) {
	if si, ok := p.Kind.SignIn(); ok {
		return signInEnv(p, si), nil
	}
	const prefix = "ADJUTANT_NATIVE_"
	provider := "openai-compatible"
	if p.Kind == domain.AgentProviderAnthropic {
		provider = "anthropic"
	}
	env := map[string]string{
		"ADJUTANT_PROVIDER": provider,
		prefix + "MODEL":    p.Model,
		// Replaces localhost in the base URL by the host's address. "true"
		// makes Adjutant find out whether that is Docker's or Podman's.
		"ADJUTANT_LOCAL_MODE": "true",
	}
	if p.Kind == domain.AgentProviderAnthropic {
		env["ADJUTANT_ANTHROPIC_AUTH_SCHEME"] = "x-api-key"
		if p.Auth == domain.AgentProviderAuthBearer {
			env["ADJUTANT_ANTHROPIC_AUTH_SCHEME"] = "bearer"
		}
	}
	var files []domain.WorkerSecret
	if p.BaseURL != "" {
		env[prefix+"BASE_URL"] = p.BaseURL
	}
	if p.Secret != "" {
		env[prefix+"API_KEY_FILE"] = providerKeyPath
		files = append(files, domain.WorkerSecret{Path: providerKeyPath, Data: p.Secret})
	}
	if p.CACert != "" {
		env[prefix+"TLS_CA"] = providerCAPath
		files = append(files, domain.WorkerSecret{Path: providerCAPath, Data: domain.Secret(p.CACert)})
	}
	return env, files
}

// signInEnv returns the settings of adjutant-acp for a sign-in provider. There
// are no secrets: the vendor's CLI finds its sign-in in the mounted volume.
func signInEnv(p *domain.AgentProvider, si domain.SignInSettings) map[string]string {
	env := map[string]string{
		envACPMode:  si.ACPMode,
		si.ModelEnv: p.Model,
		// Lets Adjutant know that it runs on the local runtime.
		"ADJUTANT_LOCAL_MODE": "true",
	}
	maps.Copy(env, si.Env)
	return env
}

// stripSignInEnv removes, from the final environment of a sign-in provider's
// worker, what would make it overwrite the shared sign-in, and puts back the
// provider's own settings.
func stripSignInEnv(env map[string]string, p *domain.AgentProvider) {
	for _, k := range domain.SignInStrippedEnv {
		delete(env, k)
	}
	if si, ok := p.Kind.SignIn(); ok {
		maps.Copy(env, signInEnv(p, si))
	}
}

// signInWorker returns how a worker of p mounts its sign-in, or nil for an
// API-key provider. isolated is false where the isolated subfolders must not be
// mounted: the engine would create their parents, as root, in a volume that
// nobody has signed in to yet.
func signInWorker(p *domain.AgentProvider, isolated bool) *domain.WorkerSignIn {
	si, ok := p.Kind.SignIn()
	if !ok {
		return nil
	}
	w := &domain.WorkerSignIn{Volume: p.SignInVolumeName(), Mount: si.Mount}
	if isolated {
		w.IsolatedSubfolders = slices.Clone(si.IsolatedSubfolders)
	}
	return w
}
