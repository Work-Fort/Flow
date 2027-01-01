// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"google.golang.org/protobuf/encoding/protojson"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/autoswitch"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/nexusjobs"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/nexustrust"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
	"github.com/Work-Fort/Flow/internal/wakecontroller"
	"github.com/Work-Fort/Flow/internal/wiremap"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// settingsVectors is contract-tests/flow_runtime_settings_v1.json of Proto.
type settingsVectors struct {
	Modes []struct {
		ID      string
		Value   json.RawMessage
		PatchOK bool `json:"patch_ok"`
	}
	Sequences []struct {
		ID    string
		Steps []settingsStep
	}
	Access       []settingsAccess
	OriginAccess []settingsAccess `json:"origin_access"`
	URLs         []struct {
		ID, Value string
		Stored    *string
	}
	WorkerTimeouts []struct {
		ID     string
		Value  json.RawMessage
		Stored *uint32
	} `json:"worker_timeouts"`
	Patches []struct {
		ID     string
		Body   map[string]json.RawMessage
		Status int
	}
	Grants []struct {
		ID            string
		Capabilities  []string `json:"caller_capabilities"`
		Before, After struct {
			Groups map[string][]string
			Rules  []policy.Rule
		}
		Status int
	}
}

type settingsAccess struct {
	ID, Method, Caller string
	Rules              []policy.Rule
	Status             int
}

type settingsStep struct {
	Do          string
	Flags       json.RawMessage
	OK          bool
	Body        json.RawMessage
	Status      int
	Code        string
	Answer      json.RawMessage
	Audit       json.RawMessage
	Running     map[string]int
	Started     *[]string
	ReloadError string `json:"reload_error"`
	ID, Agent   string
	Late        bool
	Revision    string

	WithoutNexus                          bool `json:"without_nexus"`
	WithoutWorkerTimeout                  bool `json:"without_worker_timeout"`
	Credentials                           map[string][]string
	ConfigDirURLs                         []string  `json:"config_dir_urls"`
	DaemonRoutingShares                   *[]string `json:"daemon_routing_shares"`
	Origins                               json.RawMessage
	Purpose, URL                          string
	Sends, Asks, Unavailable, Owners      []string
	GoesTo                                *string `json:"goes_to"`
	Instance, Project, Node, Subscription string
	JobsURL                               string `json:"jobs_url"`
	Name                                  string
	Shares                                *[]string
	RoutingShares                         *[]string `json:"routing_shares"`
	Routed, Unlimited                     bool
}

func loadSettingsVectors(t *testing.T) settingsVectors {
	t.Helper()
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests/flow_runtime_settings_v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v settingsVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Modes) == 0 || len(v.Sequences) == 0 || len(v.Access) == 0 || len(v.Grants) == 0 {
		t.Fatal("no vectors")
	}
	return v
}

// startRecorder is a waker that records the agents it started.
type startRecorder struct {
	mu      sync.Mutex
	held    map[string]bool
	started []string
}

func (r *startRecorder) WakeAgent(_ context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.held[req.AgentID] {
		return domain.WakeAgentResult{Status: domain.WakeStatusHeld, AgentID: req.AgentID}, nil
	}
	r.started = append(r.started, req.AgentID)
	return domain.WakeAgentResult{Status: domain.WakeStatusWaking, AgentID: req.AgentID}, nil
}

// loopCounter counts the loops that run, by reading Allot or the mention stream.
type loopCounter struct {
	mu       sync.Mutex
	now, max int
}

func (l *loopCounter) enter() func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.now++
	l.max = max(l.max, l.now)
	return func() { l.mu.Lock(); defer l.mu.Unlock(); l.now-- }
}

func (l *loopCounter) get() (now, most int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.now, l.max
}

type blockingStream struct{ loops *loopCounter }

func (s blockingStream) StreamWakeEvents(ctx context.Context, _ func(domain.WakeEvent) error) error {
	defer s.loops.enter()()
	<-ctx.Done()
	return ctx.Err()
}

func (blockingStream) CheckWakeTarget(context.Context, domain.WakeEvent) (bool, error) {
	return false, nil
}

type blockingPools struct{ loops *loopCounter }

func (p blockingPools) Pools(ctx context.Context) ([]autoswitch.Pool, error) {
	defer p.loops.enter()()
	<-ctx.Done()
	return nil, ctx.Err()
}

type noSwitcher struct{ autoswitch.Switcher }

func (noSwitcher) ListAutoSwitchAgents(ctx context.Context) ([]autoswitch.Agent, error) {
	return nil, ctx.Err()
}

// expiringStore hides the wakes whose time a test says is over.
type expiringStore struct {
	domain.Store
	expired map[string]bool
}

func (s *expiringStore) ListPendingAgentWakes(ctx context.Context, agentID string, after int64, now time.Time) ([]*domain.AgentWake, error) {
	list, err := s.Store.ListPendingAgentWakes(ctx, agentID, after, now)
	return slices.DeleteFunc(list, func(w *domain.AgentWake) bool { return s.expired[w.WakeID] }), err
}

// settingsEnv is a Flow with the parts that the runtime settings control. start
// starts it again on the same database.
type settingsEnv struct {
	dsn    string
	t      *testing.T
	store  *expiringStore
	waker  *startRecorder
	wakes  map[string]*domain.AgentWake
	clock  time.Time // of the wakes
	at     time.Time // of the settings
	stop   context.CancelFunc
	sw, wk *loopCounter
	fail   string // what is missing: "setting: reason"

	health   *HealthService
	settings *runtimeSettings
	starts   *schedules.Service
	mux      *http.ServeMux

	uses      domain.NexusCredentials
	gate      *nexustrust.Gate
	jobs      *nexusjobs.Client
	refs      map[string]workflow.NexusReference
	instances map[string]settingsStep
	owners    map[string][]string
	routing   *[]string
	nexus     domain.NexusSettings // in effect
	// timeout is the startup flag for the worker timeout, nil if not given.
	timeout *uint32
	// older: the Flow of the last start doesn't know the worker timeout yet.
	older bool
}

// emptySettingsDB returns a migrated database file. Migrating one for each test
// takes too long.
var emptySettingsDB = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "flow-settings")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "flow.db")
	store, err := sqlite.Open(path)
	if err != nil {
		return nil, err
	}
	if err := store.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

func newSettingsEnv(t *testing.T) *settingsEnv {
	dsn := filepath.Join(t.TempDir(), "flow.db")
	empty, err := emptySettingsDB()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dsn, empty, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := sqlite.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	e := &settingsEnv{t: t, dsn: dsn, store: &expiringStore{store, map[string]bool{}}, waker: &startRecorder{held: map[string]bool{}}, wakes: map[string]*domain.AgentWake{},
		clock: time.Date(2026, 12, 30, 7, 0, 0, 0, time.UTC), at: time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC), stop: func() {}}
	t.Cleanup(func() { e.stop() })
	return e
}

func (e *settingsEnv) missing(setting string) string {
	why, _ := strings.CutPrefix(e.fail, setting+": ")
	if why == e.fail {
		return ""
	}
	return why
}

func (e *settingsEnv) start(seed func() (domain.RuntimeSettings, error)) error {
	key, jobsKey := []domain.NexusCredential{domain.NexusCredentialWorkerKey}, []domain.NexusCredential{domain.NexusCredentialJobsKey}
	e.uses = domain.NexusCredentials{domain.NexusPurposeWorkers: key, domain.NexusPurposeJobs: jobsKey, domain.NexusPurposeReplay: jobsKey}
	return e.startNexus(seed, nil)
}

func (e *settingsEnv) startNexus(seed func() (domain.RuntimeSettings, error), nexus func() (domain.NexusSettings, error)) error {
	e.stop()
	ctx, cancel := context.WithCancel(context.Background())
	e.stop, e.sw, e.wk, e.health = cancel, &loopCounter{}, &loopCounter{}, NewHealthService()
	e.starts = schedules.New(schedules.Config{Store: e.store, Waker: e.waker, StartsOff: true, Now: func() time.Time { return e.clock }})
	mentions, err := wakecontroller.New(wakecontroller.Config{Stream: blockingStream{e.wk}, Waker: e.waker})
	if err != nil {
		e.t.Fatal(err)
	}
	e.gate = nexustrust.New(e.uses)
	if e.jobs, err = nexusjobs.New(nexusjobs.Config{Gate: e.gate}); err != nil {
		e.t.Fatal(err)
	}
	n := newNexusSettings(e.store, &NexusRuntime{Gate: e.gate, Live: workflow.NewNexusLive(e.gate), Seed: nexus,
		Configure: func(s domain.NexusSettings) { e.nexus = s; e.jobs.Configure(s) },
		Verifier: func(id string) (*stdwebhook.Verifier, error) {
			if strings.HasSuffix(e.fail, " "+id) {
				return nil, errors.New("open /run/secrets/webhook: no such file")
			}
			return stdwebhook.NewVerifier("whsec_c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0")
		}})
	n.references = func(context.Context) ([]workflow.NexusReference, error) {
		return slices.Collect(maps.Values(e.refs)), nil
	}
	n.checkShares = e.checkShares
	c := &runtimeSettings{store: e.store, nexus: n, health: e.health, ctx: ctx, spawn: func(loop func()) { go loop() }, now: func() time.Time { return e.at },
		workerTimeout: func() (uint32, error) {
			if e.timeout == nil {
				return domain.DefaultWorkerTimeoutSeconds, nil
			}
			return *e.timeout, nil
		}, parts: runtimeParts{
			autoSwitch: func() (*autoswitch.Service, string) {
				return autoswitch.New(autoswitch.Config{Pools: blockingPools{e.sw}, Switcher: noSwitcher{}, Interval: time.Millisecond}), e.missing("auto_switch")
			},
			wakeMissing: func() string { return e.missing("wake_controller") },
			starts:      e.starts, mentions: mentions,
		}}
	if err := c.seed(ctx, seed); err != nil {
		return err
	}
	c.apply(0)
	e.settings, e.mux = c, http.NewServeMux()
	authz := NewAuthzService(nil, mustPolicy(e.t, `{"flow": [{"project": "*", "principals": ["alice"], "capabilities": ["settings:read", "settings:write"]}, {"project": "*", "principals": ["root"], "capabilities": ["policy:operate"]}]}`))
	registerRuntimeSettingsRoutes(e.mux, c, authz)
	return nil
}

// base returns the shares of the instance's workers, and whether they are the
// defaults.
func (e *settingsEnv) base(inst settingsStep, defaults []string) ([]string, bool) {
	switch {
	case inst.Routed && inst.RoutingShares != nil:
		return *inst.RoutingShares, false
	case inst.Routed && e.routing != nil:
		return *e.routing, false
	case inst.Shares != nil:
		return *inst.Shares, false
	}
	return defaults, true
}

func (e *settingsEnv) mayLaunch(inst settingsStep, defaults []string) bool {
	if inst.Unlimited {
		return true
	}
	var recorded []*domain.WorkerResource
	for name, ids := range e.owners {
		r := &domain.WorkerResource{WorkerResourceRef: domain.WorkerResourceRef{Kind: domain.WorkerResourceShare, Name: name}}
		for _, id := range ids {
			kind := domain.WorkerResourceOwnerProject
			if strings.HasPrefix(id, "ins_") {
				kind = domain.WorkerResourceOwnerInstance
			}
			r.Owners = append(r.Owners, domain.WorkerResourceOwner{Kind: kind, ID: id})
		}
		recorded = append(recorded, r)
	}
	open := slices.Clone(defaults)
	if e.routing != nil {
		open = append(open, *e.routing...)
	}
	may := domain.NewWorkerResources(inst.Instance, inst.Project, recorded, open)
	shares, _ := e.base(inst, defaults)
	return !slices.ContainsFunc(shares, func(s string) bool { return may.ShareRule(s) == "" })
}

func (e *settingsEnv) checkShares(_ context.Context, shares []string) error {
	for _, inst := range e.instances {
		if _, usesDefaults := e.base(inst, shares); usesDefaults && !e.mayLaunch(inst, shares) {
			return domain.ErrValidation
		}
	}
	return nil
}

func reference(s settingsStep) workflow.NexusReference {
	r := workflow.NexusReference{ProjectID: s.Project, InstanceID: s.Instance, Subscription: s.Subscription}
	if s.Node != "" {
		r.Nodes = []string{s.Node}
	}
	if s.JobsURL != "" {
		r.JobURLs = []string{s.JobsURL}
	}
	return r
}

// seedOf reads the flags of a start step.
func (e *settingsEnv) seedOf(s settingsStep) (func() (domain.RuntimeSettings, error), func() (domain.NexusSettings, error)) {
	read := func() (domain.RuntimeSettings, error) {
		out := domain.RuntimeSettings{AutoSwitch: domain.AutoSwitchOff}
		var f flowv1.RuntimeSettings
		if err := protojson.Unmarshal(s.Flags, &f); err != nil {
			e.t.Fatal(err)
		}
		if f.AutoSwitch != 0 {
			req := &flowv1.PatchRuntimeSettingsRequest{AutoSwitch: f.AutoSwitch.Enum()}
			if out.AutoSwitch = *wiremap.RuntimeSettingsPatchFromProto(req).AutoSwitch; out.AutoSwitch == "" {
				return out, errors.New("bad mode")
			}
		}
		out.WakeController, out.AdvertiseNotificationPath = f.WakeController, f.AdvertiseNotificationPath
		n := &out.Nexus
		n.VMImage, n.Network, n.WorkerShares, n.URLs, n.DefaultJobsURL = f.NexusVmImage, f.NexusNetwork, f.NexusWorkerShares, f.NexusUrls, f.DefaultNexusJobsUrl
		if len(n.URLs) == 0 {
			n.URLs = s.ConfigDirURLs
		}
		for _, d := range f.ScopedNexusJobsUrls {
			n.ScopedJobsURLs = append(n.ScopedJobsURLs, domain.NexusJobDestination{URL: d.Url, Scopes: d.Scopes})
		}
		for _, w := range f.NexusWebhookSubscriptions {
			n.WebhookSubscriptions = append(n.WebhookSubscriptions, w.SubscriptionId)
		}
		return out, nil
	}
	return func() (domain.RuntimeSettings, error) {
			out, err := read()
			out.Nexus = domain.NexusSettings{}
			return out, err
		}, func() (domain.NexusSettings, error) {
			out, err := read()
			return out.Nexus, err
		}
}

func credentialsOf(names []string) []domain.NexusCredential {
	var out []domain.NexusCredential
	for _, n := range names {
		out = append(out, domain.NexusCredential(flowv1.NexusCredential_value[n]))
	}
	return out
}

func originsRequest(h http.Handler, caller, method, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/v1/settings/nexus-origins", strings.NewReader(body))
	r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), flowauth.Identity{Subject: caller, Username: caller}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func settingsRequest(h http.Handler, caller, method, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/v1/settings/runtime", strings.NewReader(body))
	r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), flowauth.Identity{Subject: caller, Username: caller}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// running waits for the loops to be as the settings say.
func (e *settingsEnv) running(want map[string]int) {
	e.t.Helper()
	for name, l := range map[string]*loopCounter{"auto_switch": e.sw, "wake_controller": e.wk} {
		deadline := time.Now().Add(5 * time.Second)
		now, most := l.get()
		for ; now != want[name] && time.Now().Before(deadline); now, most = l.get() {
			time.Sleep(time.Millisecond)
		}
		if now != want[name] || most > 1 {
			e.t.Errorf("%d %s loops run (at most %d at once), want %d", now, name, most, want[name])
		}
	}
}

// tick lets the scheduler look at the starts, past every backoff.
func (e *settingsEnv) tick() {
	e.starts.WaitStarts()
	e.clock = e.clock.Add(20 * time.Minute)
	e.starts.CheckStarts(context.Background())
	e.starts.WaitStarts()
}

func (e *settingsEnv) auditEvents() []*domain.AuditEvent {
	e.t.Helper()
	list, err := e.store.ListAuditEventsByAgent(context.Background(), "alice")
	if err != nil {
		e.t.Fatal(err)
	}
	root, err := e.store.ListAuditEventsByAgent(context.Background(), "root")
	if err != nil {
		e.t.Fatal(err)
	}
	return append(list, root...)
}

func (e *settingsEnv) step(s settingsStep) {
	t, ctx := e.t, context.Background()
	t.Helper()
	e.fail = s.ReloadError
	audits := len(e.auditEvents())
	var body []byte
	switch s.Do {
	case "start":
		e.at = time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
		seed, nexus := e.seedOf(s)
		key, jobs := []domain.NexusCredential{domain.NexusCredentialWorkerKey}, []domain.NexusCredential{domain.NexusCredentialJobsKey}
		if c := s.Credentials["NEXUS_PURPOSE_WORKERS"]; c != nil {
			key = credentialsOf(c)
		}
		if c := s.Credentials["NEXUS_PURPOSE_JOBS"]; c != nil {
			jobs = credentialsOf(c)
		}
		e.uses = domain.NexusCredentials{domain.NexusPurposeWorkers: key, domain.NexusPurposeJobs: jobs, domain.NexusPurposeReplay: jobs}
		e.routing = s.DaemonRoutingShares
		var flags flowv1.RuntimeSettings
		if err := protojson.Unmarshal(s.Flags, &flags); err != nil {
			t.Fatal(err)
		}
		e.timeout, e.older = flags.WorkerTimeoutSeconds, s.WithoutNexus || s.WithoutWorkerTimeout
		if e.refs == nil {
			e.refs, e.instances, e.owners = map[string]workflow.NexusReference{}, map[string]settingsStep{}, map[string][]string{}
		}
		if s.WithoutNexus {
			e.seedOld(seed)
			break
		}
		if s.WithoutWorkerTimeout { // it imports none
			e.exec(`UPDATE runtime_settings SET worker_timeout_seeded = TRUE`)
		}
		err := e.startNexus(seed, nexus)
		if s.WithoutWorkerTimeout {
			e.exec(`UPDATE runtime_settings SET worker_timeout_seeded = FALSE`)
		}
		if (err == nil) != s.OK {
			t.Fatalf("start: %v", err)
		}
	case "patch":
		e.at = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
		if s.Late {
			// Saved, but another try has the lock.
			var req struct {
				WakeController *bool `json:"wake_controller"`
			}
			if err := json.Unmarshal(s.Body, &req); err != nil {
				t.Fatal(err)
			}
			if _, err := e.settings.save(ctx, "alice", domain.RuntimeSettingsPatch{ExpectedRevision: 1, WakeController: req.WakeController}); err != nil {
				t.Fatal(err)
			}
			break
		}
		w := settingsRequest(e.mux, "alice", http.MethodPatch, string(s.Body))
		if w.Code != s.Status {
			t.Fatalf("status %d, want %d: %s", w.Code, s.Status, w.Body)
		}
		if body = w.Body.Bytes(); s.Code != "" && !strings.Contains(string(body), strconv.Quote(s.Code)) {
			t.Fatalf("answer %s, want code %s", body, s.Code)
		}
	case "reload":
		e.settings.apply(0)
	case "apply":
		n, err := strconv.ParseUint(s.Revision, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		e.settings.apply(n)
	case "wake":
		w, err := e.starts.EnqueueWake(ctx, &flowv1.AgentWake{AgentId: s.Agent})
		if err != nil {
			t.Fatal(err)
		}
		e.wakes[s.ID] = w
	case "ack":
		if _, err := e.store.AckAgentWake(ctx, e.wakes[s.ID].WakeID, e.clock); err != nil {
			t.Fatal(err)
		}
	case "expire":
		e.store.expired[e.wakes[s.ID].WakeID] = true
	case "hold", "release":
		e.waker.mu.Lock()
		e.waker.held[s.Agent] = s.Do == "hold"
		e.waker.mu.Unlock()
	case "connect":
		_, unsubscribe := e.starts.Hub().Subscribe(s.Agent)
		t.Cleanup(unsubscribe)
	case "trust":
		e.at = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
		w := originsRequest(e.mux, "root", http.MethodPatch, string(s.Body))
		if w.Code != s.Status || s.Code != "" && !strings.Contains(w.Body.String(), strconv.Quote(s.Code)) {
			t.Fatalf("status %d, want %d %s: %s", w.Code, s.Status, s.Code, w.Body)
		}
		if s.Origins != nil && !sameJSON(w.Body.Bytes(), string(s.Origins)) {
			t.Errorf("origins %s\nwant %s", w.Body, s.Origins)
		}
	case "contact":
		p := domain.NexusPurpose(flowv1.NexusPurpose_value[s.Purpose])
		var sends []domain.NexusCredential
		if e.gate.Allowed(s.URL, p) {
			sends = e.gate.Uses()[p]
		}
		if !slices.Equal(sends, credentialsOf(s.Sends)) {
			t.Errorf("sends %v, want %v", sends, s.Sends)
		}
	case "replay":
		_, err := e.jobs.ReplayWebhook(deadContext(), "wh_a", "")
		var asks, unavailable []string
		for _, u := range append(e.nexus.JobURLs(), e.nexus.URLs...) {
			if slices.Contains(asks, u) || slices.Contains(unavailable, u) {
				continue
			}
			if e.gate.Allowed(u, domain.NexusPurposeReplay) {
				asks = append(asks, u)
				continue
			}
			unavailable = append(unavailable, u)
			if err == nil || !strings.Contains(err.Error(), u+": replays are unavailable") {
				t.Errorf("replay: %v doesn't name %s", err, u)
			}
		}
		if !slices.Equal(asks, s.Asks) || !slices.Equal(unavailable, s.Unavailable) {
			t.Errorf("asks %v, not %v; want %v, not %v", asks, unavailable, s.Asks, s.Unavailable)
		}
	case "reconcile":
		r := e.refs[s.ID]
		url, purpose := "", domain.NexusPurposeWorkers
		if len(r.Nodes) > 0 {
			url = r.Nodes[0]
		} else {
			url, purpose = r.JobURLs[0], domain.NexusPurposeJobs
		}
		if e.gate.Allowed(url, purpose) != (s.GoesTo != nil) || s.GoesTo != nil && url != *s.GoesTo {
			t.Errorf("%s at %s: allowed %v, want %v", s.ID, url, e.gate.Allowed(url, purpose), s.GoesTo)
		}
	case "submit":
		c, err := e.jobs.ForURLFor(s.URL, s.Project, s.Instance)
		if (err == nil) != (s.GoesTo != nil) || err == nil && c.(domain.NexusWebBase).WebBaseURL() != *s.GoesTo {
			t.Errorf("job for %q: %v, %v; want %v", s.URL, c, err, s.GoesTo)
		}
	case "refer":
		e.refs[s.ID] = reference(s)
	case "unrefer":
		delete(e.refs, s.ID)
	case "admit":
		ok := s.Node == "" || slices.Contains(e.nexus.URLs, s.Node) && e.gate.Allowed(s.Node, domain.NexusPurposeWorkers)
		if s.JobsURL != "" {
			_, err := e.jobs.ForURLFor(s.JobsURL, s.Project, s.Instance)
			ok = ok && err == nil
		}
		ok = ok && (s.Subscription == "" || slices.Contains(e.nexus.WebhookSubscriptions, s.Subscription))
		if ok != s.OK {
			t.Errorf("admitted: %v, want %v", ok, s.OK)
		}
		if ok {
			e.refs[s.ID] = reference(s)
		}
	case "resource":
		e.owners[s.Name] = s.Owners
	case "instance":
		e.instances[s.Instance] = s
	case "launch":
		if ok := e.mayLaunch(e.instances[s.Instance], e.nexus.WorkerShares); ok != s.OK {
			t.Errorf("launched: %v, want %v", ok, s.OK)
		}
	case "get":
	default:
		t.Fatalf("unknown step %q", s.Do)
	}
	if s.Answer != nil {
		if body == nil {
			body = settingsRequest(e.mux, "alice", http.MethodGet, "").Body.Bytes()
		}
		if e.older {
			body = withoutWorkerTimeout(t, body)
		}
		if !sameJSON(body, string(s.Answer)) {
			t.Errorf("answer  %s\nwant %s", body, s.Answer)
		}
		// The health says whether something isn't in effect, but not what.
		status := e.health.Report()
		var said string
		for _, c := range status.Checks {
			if c.Name == runtimeSettingsCheck {
				said = c.Message
			}
		}
		pending := e.settings.failure != ""
		if (said != "") != pending || strings.Contains(said, ":") {
			t.Errorf("health says %q with failure %q", said, e.settings.failure)
		}
	}
	if s.Origins != nil {
		if w := originsRequest(e.mux, "root", http.MethodGet, ""); !sameJSON(w.Body.Bytes(), string(s.Origins)) {
			t.Errorf("origins %s\nwant %s", w.Body, s.Origins)
		}
	}
	events := e.auditEvents()
	if s.Audit == nil && len(events) != audits {
		t.Errorf("%d new audit events, want none", len(events)-audits)
	}
	if s.Audit != nil {
		if len(events) != audits+1 {
			t.Fatalf("%d new audit events, want 1", len(events)-audits)
		}
		found := false
		for _, ev := range events {
			found = found || (ev.Type == domain.AuditEventRuntimeSettingsUpdated || ev.Type == domain.AuditEventNexusOriginsUpdated) && sameJSON(ev.Payload, string(s.Audit))
		}
		if !found {
			t.Errorf("no audit event %s", s.Audit)
		}
	}
	if s.Running != nil {
		e.running(s.Running)
	}
	if s.Started != nil {
		e.tick()
		e.waker.mu.Lock()
		defer e.waker.mu.Unlock()
		if got := e.waker.started; len(got) != len(*s.Started) || len(got) > 0 && !reflect.DeepEqual(got, *s.Started) {
			t.Errorf("started %v, want %v", got, *s.Started)
		}
	}
}

func deadContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// seedOld makes the database one of a Flow without the settings for Nexus.
func (e *settingsEnv) seedOld(seed func() (domain.RuntimeSettings, error)) {
	e.t.Helper()
	if err := e.startNexus(seed, nil); err != nil {
		e.t.Fatal(err)
	}
	e.exec(`UPDATE runtime_settings SET nexus_initialized = FALSE, worker_timeout_seeded = FALSE`, `DELETE FROM nexus_origins_state`)
}

// exec changes the database behind the back of Flow.
func (e *settingsEnv) exec(queries ...string) {
	e.t.Helper()
	db, err := sql.Open("sqlite", e.dsn)
	if err != nil {
		e.t.Fatal(err)
	}
	defer db.Close()
	for _, q := range queries {
		if _, err := db.Exec(q); err != nil {
			e.t.Fatal(err)
		}
	}
}

// withoutWorkerTimeout returns the answer as a Flow from before the worker timeout
// gives it.
func withoutWorkerTimeout(t *testing.T, body []byte) []byte {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	delete(out["settings"].(map[string]any), "worker_timeout_seconds")
	return mustJSON(t, out)
}

// openSettings starts a Flow that approves every server.
func openSettings(t *testing.T) *settingsEnv {
	e := newSettingsEnv(t)
	if err := e.start(nil); err != nil {
		t.Fatal(err)
	}
	return e
}

// approve approves url for all that Flow does.
func (e *settingsEnv) approve(url string) {
	list := domain.SeedNexusOrigins(domain.NexusSettings{URLs: []string{url}, DefaultJobsURL: url}, e.uses)
	e.gate.Set(list)
}

func TestRuntimeSettings_ContractURLs(t *testing.T) {
	list := loadSettingsVectors(t).URLs
	if len(list) == 0 {
		t.Fatal("no vectors")
	}
	for _, v := range list {
		value, _ := json.Marshal(v.Value)
		for name, body := range map[string]string{
			"node": `"nexus_urls":{"urls":[%s]}`, "default": `"default_nexus_jobs_url":%s`, "scoped": `"scoped_nexus_jobs_urls":{"destinations":[{"url":%s,"scopes":["prj_1"]}]}`,
		} {
			e := openSettings(t)
			if v.Stored != nil {
				e.approve(*v.Stored)
			}
			w := settingsRequest(e.mux, "alice", http.MethodPatch, `{"expected_revision":"1",`+strings.Replace(body, "%s", string(value), 1)+`}`)
			if v.Stored == nil {
				if w.Code != http.StatusUnprocessableEntity || strings.Contains(w.Body.String(), "untrusted_origin") {
					t.Errorf("%s as %s: %d %s", v.ID, name, w.Code, w.Body)
				}
				continue
			}
			if got := append(e.nexus.JobURLs(), e.nexus.URLs...); w.Code != http.StatusOK || !slices.Equal(got, []string{*v.Stored}) {
				t.Errorf("%s as %s: %d, stored %q, want %q", v.ID, name, w.Code, got, *v.Stored)
			}
		}
	}
}

func TestRuntimeSettings_ContractPatches(t *testing.T) {
	for _, v := range loadSettingsVectors(t).Patches {
		e := openSettings(t)
		var all []domain.TrustedNexusOrigin
		for _, m := range regexp.MustCompile(`https?://[a-z0-9.:-]+`).FindAllString(string(mustJSON(t, v.Body)), -1) {
			if u, ok := domain.CanonicalNexusURL(m); ok {
				all = append(all, domain.SeedNexusOrigins(domain.NexusSettings{URLs: []string{u}, DefaultJobsURL: u}, e.uses)...)
			}
		}
		e.gate.Set(all)
		v.Body["expected_revision"] = json.RawMessage(`"1"`)
		if w := settingsRequest(e.mux, "alice", http.MethodPatch, string(mustJSON(t, v.Body))); w.Code != v.Status {
			t.Errorf("%s: %d %s, want %d", v.ID, w.Code, w.Body, v.Status)
		}
	}
}

func TestRuntimeSettings_ContractWorkerTimeouts(t *testing.T) {
	list := loadSettingsVectors(t).WorkerTimeouts
	if len(list) == 0 {
		t.Fatal("no vectors")
	}
	for _, v := range list {
		e, was := newSettingsEnv(t), uint32(3600)
		e.timeout = &was
		if err := e.start(nil); err != nil {
			t.Fatal(err)
		}
		body := `{"expected_revision":"1"`
		if v.Value != nil {
			body += `,"worker_timeout_seconds":` + string(v.Value)
		}
		w := settingsRequest(e.mux, "alice", http.MethodPatch, body+"}")
		if (w.Code == http.StatusUnprocessableEntity) != (v.Stored == nil) || v.Stored != nil && w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", v.ID, w.Code, w.Body)
			continue
		}
		want := was
		if v.Stored != nil {
			want = *v.Stored
		}
		if st, err := e.store.GetRuntimeSettings(t.Context()); err != nil || st.Settings.WorkerTimeoutSeconds != want {
			t.Errorf("%s: stored %+v, %v; want %d", v.ID, st, err, want)
		}
		// Unlimited is an explicit 0 for readers.
		if got := settingsRequest(e.mux, "alice", http.MethodGet, "").Body.String(); !regexp.MustCompile(`"worker_timeout_seconds": ?` + strconv.FormatUint(uint64(want), 10) + `[,}]`).MatchString(got) {
			t.Errorf("%s: GET %s, want %d", v.ID, got, want)
		}
	}
}

// A flag that can't be read stops the import, and the next start tries again.
func TestRuntimeSettings_BadWorkerTimeoutFlag(t *testing.T) {
	e := openSettings(t)
	e.exec(`UPDATE runtime_settings SET worker_timeout_seeded = FALSE`)
	c := &runtimeSettings{store: e.store, nexus: e.settings.nexus, now: time.Now, workerTimeout: func() (uint32, error) { return 0, errors.New("bad flag") }}
	if err := c.seed(t.Context(), nil); err == nil || !strings.Contains(err.Error(), "bad flag") {
		t.Errorf("seed with a bad flag: %v", err)
	}
	c.workerTimeout = func() (uint32, error) { return 0, nil }
	if err := c.seed(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if st, err := e.store.GetRuntimeSettings(t.Context()); err != nil || !st.WorkerTimeoutSeeded || st.Settings.WorkerTimeoutSeconds != 0 || st.Revision != 2 {
		t.Errorf("after the import: %+v, %v", st, err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRuntimeSettings_ContractOriginAccess(t *testing.T) {
	for _, a := range loadSettingsVectors(t).OriginAccess {
		e := openSettings(t)
		p := &policy.Policy{}
		for _, r := range a.Rules {
			r.Principals = []string{"caller"}
			p.Flow = append(p.Flow, r)
		}
		authz := NewAuthzService(e.store, fixedPolicy{p}, "root")
		if a.Caller == "service" {
			authz.WithKnownPrincipals(nil, []string{"caller"})
		}
		mux := http.NewServeMux()
		registerRuntimeSettingsRoutes(mux, e.settings, authz)
		body := ""
		if a.Method == http.MethodPatch {
			body = `{"expected_revision":"1"}`
		}
		if w := originsRequest(mux, "caller", a.Method, body); w.Code != a.Status {
			t.Errorf("%s: %d %s, want %d", a.ID, w.Code, w.Body, a.Status)
		}
		// Rights are checked before the body.
		if w := originsRequest(mux, "nobody", http.MethodPatch, "nonsense"); w.Code != http.StatusForbidden {
			t.Errorf("%s: without rights: %d", a.ID, w.Code)
		}
	}
}

func TestRuntimeSettings_ContractSequences(t *testing.T) {
	for _, seq := range loadSettingsVectors(t).Sequences {
		t.Run(seq.ID, func(t *testing.T) {
			e := newSettingsEnv(t)
			for i, s := range seq.Steps {
				e.step(s)
				if t.Failed() {
					t.Fatalf("at step %d (%s)", i, s.Do)
				}
			}
		})
	}
}

func TestRuntimeSettings_ContractModes(t *testing.T) {
	for _, m := range loadSettingsVectors(t).Modes {
		e := newSettingsEnv(t)
		if err := e.start(nil); err != nil {
			t.Fatal(err)
		}
		want := http.StatusUnprocessableEntity
		if m.PatchOK {
			want = http.StatusOK
		}
		if w := settingsRequest(e.mux, "alice", http.MethodPatch, `{"expected_revision":"1","auto_switch":`+string(m.Value)+`}`); w.Code != want {
			t.Errorf("%s: %d %s, want %d", m.ID, w.Code, w.Body, want)
		}
	}
}

// adminMayToo are the statuses of access cases that Proto v0.191.0 still lists with
// the earlier rule, under which policy:operate and policy:super_admin did not
// include the settings rights. Remove a case here once Proto's vectors say the same.
var adminMayToo = map[string]int{
	"policy_operate_get":       http.StatusOK,
	"policy_operate_patch":     http.StatusOK,
	"policy_super_admin_get":   http.StatusOK,
	"policy_super_admin_patch": http.StatusOK,
}

func TestRuntimeSettings_ContractAccess(t *testing.T) {
	vectors := loadSettingsVectors(t).Access
	for id := range adminMayToo {
		if !slices.ContainsFunc(vectors, func(a settingsAccess) bool { return a.ID == id }) {
			t.Errorf("%s: Proto's vectors don't have this case any more: remove it from adminMayToo", id)
		}
	}
	for _, a := range vectors {
		if now, ok := adminMayToo[a.ID]; ok {
			if now == a.Status {
				t.Errorf("%s: Proto's vectors have the current rule: remove it from adminMayToo", a.ID)
			}
			a.Status = now
		}
		e := newSettingsEnv(t)
		if err := e.start(nil); err != nil {
			t.Fatal(err)
		}
		// Validate refuses some of these rules; a stored one must still give nothing.
		p := &policy.Policy{}
		for _, r := range a.Rules {
			r.Principals = []string{"caller"}
			p.Flow = append(p.Flow, r)
		}
		authz := NewAuthzService(e.store, fixedPolicy{p}, "root")
		if a.Caller == "service" {
			authz.WithKnownPrincipals(nil, []string{"caller"})
		}
		mux := http.NewServeMux()
		registerRuntimeSettingsRoutes(mux, e.settings, authz)
		body := ""
		if a.Method == http.MethodPatch {
			body = `{"expected_revision":"1","advertise_notification_path":true}`
		}
		if w := settingsRequest(mux, "caller", a.Method, body); w.Code != a.Status {
			t.Errorf("%s: %d %s, want %d", a.ID, w.Code, w.Body, a.Status)
		}
		if w := settingsRequest(mux, "root", http.MethodGet, ""); w.Code != http.StatusForbidden {
			t.Errorf("%s: a bootstrap admin without a rule got %d", a.ID, w.Code)
		}
	}
	// Without a policy nobody has the rights.
	e := newSettingsEnv(t)
	if err := e.start(nil); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerRuntimeSettingsRoutes(mux, e.settings, NewAuthzService(e.store, nil))
	if w := settingsRequest(mux, "alice", http.MethodGet, ""); w.Code != http.StatusForbidden {
		t.Errorf("without a policy: %d", w.Code)
	}
}

// An admin has the settings rights without a rule that names them.
func TestRuntimeSettings_PolicyOperateIsEnough(t *testing.T) {
	e := newSettingsEnv(t)
	if err := e.start(nil); err != nil {
		t.Fatal(err)
	}
	authz := NewAuthzService(e.store, mustPolicy(t, `{"flow": [{"project": "*", "principals": ["ops"], "capabilities": ["policy:operate"]}]}`))
	mux := http.NewServeMux()
	registerRuntimeSettingsRoutes(mux, e.settings, authz)
	if w := settingsRequest(mux, "ops", http.MethodGet, ""); w.Code != http.StatusOK {
		t.Errorf("get: %d %s", w.Code, w.Body)
	}
	if w := settingsRequest(mux, "ops", http.MethodPatch, `{"expected_revision":"1","worker_timeout_seconds":0}`); w.Code != http.StatusOK {
		t.Errorf("patch: %d %s", w.Code, w.Body)
	}
	if got, err := e.settings.snapshot(context.Background()); err != nil || got.GetSavedRevision() != 2 || got.GetSettings().GetWorkerTimeoutSeconds() != 0 {
		t.Errorf("saved: %v %v", got, err)
	}
	if w := settingsRequest(mux, "other", http.MethodGet, ""); w.Code != http.StatusForbidden {
		t.Errorf("without a rule: %d", w.Code)
	}
}

func TestRuntimeSettings_ContractGrants(t *testing.T) {
	ctx := context.Background()
	for _, g := range loadSettingsVectors(t).Grants {
		e := newSettingsEnv(t)
		if err := e.store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Name: "sdlc"}); err != nil {
			t.Fatal(err)
		}
		if err := e.store.CreateProject(ctx, &domain.Project{ID: "prj_1", Name: "one", ChannelName: "#one", VocabularyID: "voc_sdlc"}); err != nil {
			t.Fatal(err)
		}
		mgr, err := policy.NewManager(ctx, e.store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		build := func(groups map[string][]string, rules []policy.Rule) *policy.Policy {
			p := &policy.Policy{Groups: maps.Clone(groups), Flow: append([]policy.Rule(nil), rules...)}
			if len(g.Capabilities) > 0 {
				p.Flow = append(p.Flow, policy.Rule{Project: "*", Principals: []string{"editor"}, Capabilities: g.Capabilities})
			}
			return p
		}
		offline := policy.Change{Caller: policy.Caller{Name: "cli", Offline: true}, Source: policy.RevisionImport}
		if _, err := mgr.Replace(ctx, offline, build(g.Before.Groups, g.Before.Rules)); err != nil {
			t.Fatalf("%s: before: %v", g.ID, err)
		}
		edit := policy.Change{Caller: policy.Caller{Name: "editor", Subject: "editor", Username: "editor"}, Source: policy.RevisionAPI}
		_, err = mgr.Mutate(ctx, edit, func(p *policy.Policy) error {
			after := build(g.After.Groups, g.After.Rules)
			for i, r := range after.Flow { // an unchanged rule keeps its ID
				for _, old := range p.Flow {
					if r.ID = old.ID; reflect.DeepEqual(r, old) {
						after.Flow[i] = r
					}
				}
			}
			p.Groups, p.Flow = after.Groups, after.Flow
			return nil
		})
		got := http.StatusOK
		switch {
		case errors.Is(err, domain.ErrPermissionDenied):
			got = http.StatusForbidden
		case errors.Is(err, domain.ErrValidation):
			got = http.StatusUnprocessableEntity
		case err != nil:
			t.Errorf("%s: %v", g.ID, err)
			continue
		}
		if got != g.Status {
			t.Errorf("%s: %d (%v), want %d", g.ID, got, err, g.Status)
		}
	}
}

// Many changes at once leave one loop of each kind at most, and the state of the
// last revision.
func TestRuntimeSettings_ConcurrentToggles(t *testing.T) {
	e := newSettingsEnv(t)
	if err := e.start(nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 10 {
				cur, err := e.store.GetRuntimeSettings(context.Background())
				if err != nil {
					t.Error(err)
					return
				}
				on, mode := (i+j)%2 == 0, domain.AutoSwitchOff
				if on {
					mode = domain.AutoSwitchOn
				}
				_, err = e.settings.change(context.Background(), "alice", domain.RuntimeSettingsPatch{ExpectedRevision: cur.Revision, AutoSwitch: &mode, WakeController: &on})
				if err != nil && !errors.Is(err, domain.ErrStaleRevision) {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	out, err := e.settings.snapshot(context.Background())
	if err != nil || out.GetAppliedRevision() != out.GetSavedRevision() || out.GetApplyError() != "" {
		t.Fatalf("%v, %v", out, err)
	}
	want := map[string]int{}
	if out.GetSettings().GetWakeController() {
		want["wake_controller"] = 1
	}
	if out.GetSettings().GetAutoSwitch() == flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_ON {
		want["auto_switch"] = 1
	}
	e.running(want)
}

// The server builds the real parts: without Hive and Allot it starts, says what is
// missing to those who may read the settings, and only "not in effect" in health.
func TestRuntimeSettings_ServerWithoutDependencies(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	pol := mustPolicy(t, `{"flow": [{"project": "*", "principals": ["alice"], "capabilities": ["settings:read", "settings:write"]}]}`)
	cfg := ServerConfig{Evaluators: evaluators.New(), Store: store, Policy: pol, Health: NewHealthService(), BackgroundCtx: t.Context(), RuntimeSeed: func() (domain.RuntimeSettings, error) {
		return domain.RuntimeSettings{AutoSwitch: domain.AutoSwitchOn, WakeController: true}, nil
	}}
	srv, _, _, err := NewServers(cfg)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) string {
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Body.String()
	}
	if health := get("/v1/health"); !strings.Contains(health, "not fully in effect") || strings.Contains(health, "Allot") || strings.Contains(health, "Hive") {
		t.Errorf("health = %s", health)
	}
	if report := cfg.Health.Report(); report.Status != string(StatusDegraded) {
		t.Errorf("status = %s", report.Status)
	}
	plain, id, hash, err := flowauth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAPIKey(t.Context(), &domain.APIKey{ID: id, Name: "alice", Principal: "alice", KeyHash: hash}); err != nil {
		t.Fatal(err)
	}
	do := func(method, body string) (out struct {
		Applied string `json:"applied_revision"`
		Saved   string `json:"saved_revision"`
		Error   string `json:"apply_error"`
	}) {
		r := httptest.NewRequest(method, "/v1/settings/runtime", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+plain)
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, r)
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", method, w.Code, w.Body)
		}
		return out
	}
	if out := do(http.MethodGet, ""); out.Applied != "" || !strings.Contains(out.Error, "auto_switch: ") || !strings.Contains(out.Error, "wake_controller: ") {
		t.Errorf("state = %+v", out)
	}
	if out := do(http.MethodPatch, `{"expected_revision":"1","auto_switch":"AUTO_SWITCH_MODE_OFF","wake_controller":false}`); out.Applied != "2" || out.Saved != "2" || out.Error != "" {
		t.Errorf("switched off: %+v", out)
	}
	if report := cfg.Health.Report(); report.Status != string(StatusHealthy) {
		t.Errorf("switched off: %+v", report)
	}
}

// The MCP tools have the same rules and answers as REST.
func TestRuntimeSettings_MCP(t *testing.T) {
	e := newSettingsEnv(t)
	if err := e.start(nil); err != nil {
		t.Fatal(err)
	}
	authz := NewAuthzService(nil, mustPolicy(t, `{"flow": [{"project": "*", "principals": ["alice"], "capabilities": ["settings:read", "settings:write"]}]}`))
	s := server.NewMCPServer("flow", "test")
	registerRuntimeSettingsTools(s, MCPDeps{RuntimeSettings: &runtimeSettingsAPI{settings: e.settings, authz: authz}})
	for _, c := range []struct {
		who, tool string
		args      map[string]any
		want      string
		failed    bool
	}{
		{"bob", "get_runtime_settings", nil, "permission_denied", true},
		{"bob", "update_runtime_settings", map[string]any{"expected_revision": "1", "wake_controller": true}, "permission_denied", true},
		{"alice", "update_runtime_settings", map[string]any{"wake_controller": true}, "stale_revision", true},
		{"alice", "update_runtime_settings", map[string]any{"expected_revision": "1", "wake": true}, "invalid_request", true},
		{"alice", "update_runtime_settings", map[string]any{"expected_revision": "1", "wake_controller": true}, `"applied_revision":"2"`, false},
		{"alice", "get_runtime_settings", nil, `"wake_controller":true`, false},
	} {
		req := mcp.CallToolRequest{}
		req.Params.Name, req.Params.Arguments = c.tool, c.args
		ctx := flowauth.ContextWithIdentity(t.Context(), flowauth.Identity{Subject: c.who, Username: c.who})
		res, err := s.GetTool(c.tool).Handler(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		text := res.Content[0].(mcp.TextContent).Text
		if res.IsError != c.failed || !strings.Contains(strings.ReplaceAll(text, " ", ""), c.want) {
			t.Errorf("%s %s %v = %s, want %s", c.who, c.tool, c.args, text, c.want)
		}
	}
}

// Switched off, the manifest loses the path at once.
func TestRuntimeSettings_AdvertiseIsLive(t *testing.T) {
	e := newSettingsEnv(t)
	if err := e.start(nil); err != nil {
		t.Fatal(err)
	}
	for i, on := range []bool{true, false, true} {
		if _, err := e.settings.change(context.Background(), "alice", domain.RuntimeSettingsPatch{ExpectedRevision: uint64(i + 1), AdvertiseNotificationPath: &on}); err != nil {
			t.Fatal(err)
		}
		if e.settings.advertises() != on {
			t.Errorf("advertises = %v, want %v", !on, on)
		}
	}
}
