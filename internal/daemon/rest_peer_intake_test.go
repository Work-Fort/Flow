// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// These tests run the vectors of workfort.flow.v1/peer_intake.proto in Proto
// against the routes that the daemon serves.

type intakeTemplate struct {
	FirstStep  string `json:"first_step"`
	ReviewStep string `json:"review_step"`
	Steps      map[string]struct {
		Type              string
		Worker            bool
		TimedWake         bool `json:"timed_wake"`
		Publishes         bool
		ApproverRoleID    string `json:"approver_role_id"`
		RequiredApprovers int    `json:"required_approvers"`
		SubjectKind       string `json:"subject_kind"`
	}
	Transitions [][2]string
}

type intakeWorld struct {
	FortID           string `json:"fort_id"`
	CombineAvailable bool   `json:"combine_available"`
	Principals       map[string]struct {
		Kind   string
		Grants []struct{ Capability, Instance string }
	}
	Instances map[string]struct {
		Template string
		RepoID   string `json:"repo_id"`
		Peers    map[string]struct {
			SourceFortID   string `json:"source_fort_id"`
			FetchPrincipal string `json:"fetch_principal"`
		}
	}
	Imports map[string]map[string]map[string]any
}

type intakeStep struct {
	Set  json.RawMessage
	Move *struct {
		WorkItemID string `json:"work_item_id"`
		To         string
	}
	Delete *struct {
		WorkItemID string `json:"work_item_id"`
	}
	Restart          bool
	As, Method, Path string
	Body             json.RawMessage
	Status           int
	Code             string
	Fields           []string
	Response         json.RawMessage
	WorkItems        int         `json:"work_items"`
	DuringImportRead *intakeStep `json:"during_import_read"`
}

type intakeVectors struct {
	Requests  map[string]json.RawMessage
	Template  json.RawMessage
	Templates []struct {
		ID               string
		Patch            json.RawMessage
		SupportsFixOffer bool `json:"supports_fix_offer"`
	}
	World     json.RawMessage
	Scenarios []struct {
		ID    string
		Steps []intakeStep
	}
	Checks []struct {
		ID, At           string
		ReceiptPatch     json.RawMessage `json:"receipt_patch"`
		BranchTip        string          `json:"branch_tip"`
		ApprovedDigest   string          `json:"approved_digest"`
		CombineAvailable *bool           `json:"combine_available"`
		Code             string
	}
}

func loadIntakeVectors(t *testing.T) intakeVectors {
	t.Helper()
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests/flow_peer_intake.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v intakeVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Templates) == 0 || len(v.Scenarios) == 0 || len(v.Checks) == 0 {
		t.Fatal("no vectors")
	}
	return v
}

// mergePatch applies a JSON merge patch (RFC 7396).
func mergePatch(t *testing.T, doc, patch json.RawMessage) json.RawMessage {
	t.Helper()
	if patch == nil {
		return doc
	}
	var merge func(d, p any) any
	merge = func(d, p any) any {
		pm, ok := p.(map[string]any)
		if !ok {
			return p
		}
		out := map[string]any{}
		if dm, ok := d.(map[string]any); ok {
			maps.Copy(out, dm)
		}
		for k, v := range pm {
			if v == nil {
				delete(out, k)
			} else {
				out[k] = merge(out[k], v)
			}
		}
		return out
	}
	var d, p any
	if err := errors.Join(json.Unmarshal(doc, &d), json.Unmarshal(patch, &p)); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(merge(d, p))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// intakeCombine is the local Combine. It publishes a branch at published, or else
// at its tip.
type intakeCombine struct {
	domain.GitForge
	mu        sync.Mutex
	down      bool
	repoID    string
	imports   map[string]*domain.RevisionImport
	tips      map[string]string
	published []domain.PublishBranchInput
	pushes    string // the commit that a push publishes
	during    func() // while an import is read
	actions   domain.WorkflowActions
}

func (c *intakeCombine) WorkflowActions() domain.WorkflowActions { return c.actions }

func (c *intakeCombine) CompareBranch(_ context.Context, _, branch, _ string) (*domain.BranchComparison, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return &domain.BranchComparison{BranchExists: c.tips[branch] != "", BaseExists: true, Tip: c.tips[branch]}, nil
}

func (c *intakeCombine) BranchTip(ctx context.Context, repo, branch string) (string, error) {
	return c.ReviewBranchTip(ctx, repo, branch)
}

func (c *intakeCombine) BranchContains(_ context.Context, _, branch, commit string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tips[branch] == commit, nil
}

func (*intakeCombine) Name() string { return "combine" }

func (c *intakeCombine) RevisionImport(_ context.Context, _, id string) (*domain.RevisionImport, error) {
	c.mu.Lock()
	during, down, r := c.during, c.down, c.imports[id]
	c.during = nil
	c.mu.Unlock()
	if during != nil {
		during()
	}
	if down {
		return nil, domain.ErrCombineUnavailable
	}
	if r == nil {
		return nil, domain.ErrRevisionImportNotFound
	}
	out := *r
	return &out, nil
}

func (c *intakeCombine) ReviewBranchTip(_ context.Context, _, branch string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down {
		return "", domain.ErrCombineUnavailable
	}
	return c.tips[branch], nil
}

func (c *intakeCombine) RepoID(context.Context, string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down {
		return "", domain.ErrCombineUnavailable
	}
	return c.repoID, nil
}

func (c *intakeCombine) PublishBranch(_ context.Context, in domain.PublishBranchInput) (*domain.PublishBranchResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.published = append(c.published, in)
	return &domain.PublishBranchResult{Branch: in.Branch, UpstreamBranch: in.UpstreamBranch, Commit: cmp.Or(c.pushes, c.tips[in.Branch])}, nil
}

func importOf(t *testing.T, receipt map[string]any) *domain.RevisionImport {
	t.Helper()
	s := func(k string) string { v, _ := receipt[k].(string); return v }
	status := map[string]domain.RevisionImportStatus{
		"REVISION_IMPORT_STATUS_QUARANTINED": domain.RevisionImportQuarantined, "REVISION_IMPORT_STATUS_PROMOTED": domain.RevisionImportPromoted}[s("status")]
	return &domain.RevisionImport{Status: status, PromotedBranch: s("promoted_branch"), PeerRevision: domain.PeerRevision{
		ImportID: s("import_id"), OfferID: s("offer_id"), SourceFortID: s("source_fort_id"), SourceRepoID: s("source_repo_id"),
		TargetFortID: s("target_fort_id"), TargetRepoID: s("target_repo_id"), PeerPrincipal: s("peer_principal"),
		BaseSHA: s("base_sha"), HeadSHA: s("head_sha"), HeadTreeSHA: s("head_tree_sha"), BundleSHA256: s("bundle_sha256"), QuarantineRef: s("quarantine_ref"),
	}}
}

type intakeReviewers struct{ domain.IdentityProvider }

func (intakeReviewers) ResolveAgent(_ context.Context, id string) (*domain.IdentityAgent, error) {
	return &domain.IdentityAgent{ID: id, Name: id, Roles: []domain.IdentityRole{{ID: "role_reviewer", Name: "role_reviewer"}}}, nil
}

func (intakeReviewers) ResolveRole(_ context.Context, id string) (*domain.IdentityRole, error) {
	return &domain.IdentityRole{ID: id, Name: id}, nil
}

func (intakeReviewers) GetAgentRoles(context.Context, string) ([]domain.IdentityRole, error) {
	return []domain.IdentityRole{{ID: "role_reviewer", Name: "role_reviewer"}}, nil
}

type intakeWorkers struct {
	mu     sync.Mutex
	starts []string
}

func (w *intakeWorkers) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	w.mu.Lock()
	w.starts = append(w.starts, spec.WorkItemID)
	w.mu.Unlock()
	spec.WillStart(ctx, domain.WorkerPlacement{})
	return domain.WorkerHandle{VMName: "worker-" + spec.WorkItemID, VMID: "vm-1", Node: "http://n1"}, nil
}

func (w *intakeWorkers) TeardownWorker(context.Context, string, string) error { return nil }

func (w *intakeWorkers) started() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.starts)
}

// deletingStore hides deleted items: Flow itself deletes them only with SQL.
type deletingStore struct {
	domain.Store
	deleted map[string]bool
}

func (s *deletingStore) GetWorkItem(ctx context.Context, id string) (*domain.WorkItem, error) {
	if s.deleted[id] {
		return nil, domain.ErrNotFound
	}
	return s.Store.GetWorkItem(ctx, id)
}

// intakeFort is a daemon in the world of the vectors.
type intakeFort struct {
	t       *testing.T
	v       intakeVectors
	store   *deletingStore
	combine *intakeCombine
	workers *intakeWorkers
	doc     json.RawMessage // of the world
	world   intakeWorld
	handler http.Handler
	rules   []domain.InstanceRule
	stop    func()
	// workerStep is the key of the step with workers.
	workerStep string

	ids, times map[string]string // of the vectors, by ours
}

func newIntakeFort(t *testing.T, v intakeVectors, store domain.Store, rules ...domain.InstanceRule) *intakeFort {
	t.Helper()
	return newIntakeFortWith(t, v, store, "sdlc", rules...)
}

func newIntakeFortWith(t *testing.T, v intakeVectors, store domain.Store, template string, rules ...domain.InstanceRule) *intakeFort {
	t.Helper()
	f := &intakeFort{t: t, v: v, store: &deletingStore{Store: store, deleted: map[string]bool{}}, combine: &intakeCombine{}, workers: &intakeWorkers{},
		doc: v.World, rules: rules, stop: func() {}, ids: map[string]string{}, times: map[string]string{}}
	t.Cleanup(func() { f.stop() })
	ctx := t.Context()
	if err := store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Key: "sdlc", Name: "sdlc"}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTemplate(ctx, f.template(template)); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(json.Unmarshal(f.doc, &f.world), store.CreateMilestone(ctx, &domain.Milestone{ID: "mst_1", Key: "next", Name: "Next", ScopeType: domain.MilestoneScopeTeam, ScopeID: "team"})); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ins_dst", "ins_other"} {
		if err := store.CreateInstance(ctx, f.instance(id)); err != nil {
			t.Fatal(err)
		}
	}
	f.start()
	return f
}

// template returns a template of the vectors. The steps have their keys as IDs.
func (f *intakeFort) template(id string) *domain.WorkflowTemplate {
	f.t.Helper()
	i := slices.IndexFunc(f.v.Templates, func(x struct {
		ID               string
		Patch            json.RawMessage
		SupportsFixOffer bool `json:"supports_fix_offer"`
	}) bool {
		return x.ID == id
	})
	var x intakeTemplate
	if err := json.Unmarshal(mergePatch(f.t, f.v.Template, f.v.Templates[i].Patch), &x); err != nil {
		f.t.Fatal(err)
	}
	tmpl := &domain.WorkflowTemplate{ID: "tpl", Name: "sdlc", Version: 1}
	// The review step is the one with the key local_review.
	key := func(k string) string {
		if x.ReviewStep == "local_review" {
			return k
		}
		return map[string]string{x.ReviewStep: "local_review", "local_review": "formerly_review"}[k] + strings.Repeat(k, boolInt(k != x.ReviewStep && k != "local_review"))
	}
	keys := []string{"triage", "in_progress", "local_review", "publish_gate", "publishing", "done"}
	// Another review step has the IDs changed too: no key may be the ID of another step.
	stepID := func(k string) string {
		if x.ReviewStep == "local_review" {
			return k
		}
		return "s_" + k
	}
	f.workerStep = key("in_progress")
	for i, k := range keys {
		s := x.Steps[k]
		st := domain.Step{ID: stepID(k), TemplateID: "tpl", Key: key(k), Name: k, Type: domain.StepType(s.Type), Position: i}
		if s.TimedWake {
			st.TimedWake = &domain.StepTimedWake{AtField: "wake_at"}
		}
		if s.Type == "gate" || s.SubjectKind != "" {
			st.Approval = &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: s.RequiredApprovers, ApproverRoleID: s.ApproverRoleID, RejectionStepID: stepID("in_progress")}
			if s.SubjectKind != "" {
				st.Approval.Subject = &domain.GateSubjectConfig{Kind: s.SubjectKind}
			}
		}
		tmpl.Steps = append(tmpl.Steps, st)
	}
	for _, tr := range x.Transitions {
		id := tr[0] + "-" + tr[1]
		tmpl.Transitions = append(tmpl.Transitions, domain.Transition{ID: id, TemplateID: "tpl", Key: id, Name: id, FromStepID: stepID(tr[0]), ToStepID: stepID(tr[1])})
		if x.Steps[tr[1]].Publishes {
			tmpl.IntegrationHooks = append(tmpl.IntegrationHooks, domain.IntegrationHook{ID: "hook-" + id, TemplateID: "tpl", TransitionID: id, Event: "on_transition",
				AdapterType: "combine", Action: "publish_branch"})
		}
	}
	return tmpl
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (f *intakeFort) instance(id string) *domain.WorkflowInstance {
	x := f.world.Instances[id]
	type peers struct {
		Peers []workflow.PeerMapping `json:"peers"`
	}
	var list peers
	for _, name := range slices.Sorted(maps.Keys(x.Peers)) {
		p := x.Peers[name]
		list.Peers = append(list.Peers, workflow.PeerMapping{Principal: name, SourceFortID: p.SourceFortID, CombineFetchPeerPrincipal: p.FetchPrincipal})
	}
	config := func(adapter string, v any) domain.IntegrationConfig {
		raw, err := json.Marshal(v)
		if err != nil {
			f.t.Fatal(err)
		}
		return domain.IntegrationConfig{ID: "ic_" + id + "_" + adapter, InstanceID: id, AdapterType: adapter, Config: raw}
	}
	return &domain.WorkflowInstance{ID: id, TemplateID: "tpl", TemplateVersion: 1, TeamID: "team", Name: id, Status: domain.InstanceStatusActive, Rules: f.rules,
		IntegrationConfigs: []domain.IntegrationConfig{
			config("combine", map[string]any{"repo": "org/" + id}),
			config("runtime", map[string]any{"auto_start": true, "max_parallel": 5, "worker_steps": []string{f.workerStep}, "image": "localhost/dev:v1"}),
			config(workflow.PeerIntakeAdapterType, list),
		}}
}

// start restarts the daemon with everything that it does in the background.
func (f *intakeFort) start() {
	f.t.Helper()
	bg, cancel := context.WithCancel(context.Background())
	f.serve(bg)
	stop := f.stop
	f.stop = func() {
		time.Sleep(100 * time.Millisecond) // for what the daemon starts first
		stop()
		cancel()
	}
}

// serve serves the store with the world as it is.
func (f *intakeFort) serve(bg context.Context) {
	f.t.Helper()
	f.stop()
	f.world = intakeWorld{}
	if err := json.Unmarshal(f.doc, &f.world); err != nil {
		f.t.Fatal(err)
	}
	ctx := context.Background()
	for id := range f.world.Instances {
		if err := f.store.UpdateInstance(ctx, f.instance(id)); err != nil {
			f.t.Fatal(err)
		}
	}
	f.combine.mu.Lock()
	f.combine.down, f.combine.repoID, f.combine.imports = !f.world.CombineAvailable, f.world.Instances["ins_dst"].RepoID, map[string]*domain.RevisionImport{}
	for id, r := range f.world.Imports[f.combine.repoID] {
		f.combine.imports[id] = importOf(f.t, r)
	}
	f.combine.mu.Unlock()

	var rules []map[string]any
	for _, name := range slices.Sorted(maps.Keys(f.world.Principals)) {
		for _, g := range f.world.Principals[name].Grants {
			r := map[string]any{"project": "*", "principals": []string{name}, "capabilities": []string{g.Capability}}
			if g.Instance != "*" {
				r["instances"] = []string{g.Instance}
			}
			rules = append(rules, r)
		}
	}
	pol, err := json.Marshal(map[string]any{"flow": rules})
	if err != nil {
		f.t.Fatal(err)
	}
	forges := domain.NewForgeRegistry()
	forges.Register(f.combine)
	drains := &Drains{}
	mux, _, _, _, _, err := buildMux(ServerConfig{Evaluators: evaluators.New(), Store: f.store, Health: NewHealthService(), Policy: mustPolicy(f.t, string(pol)),
		Forges: forges, FortID: f.world.FortID, Workers: f.workers, BackgroundCtx: bg, Drains: drains, Hive: Hive{Identity: intakeReviewers{}}})
	if err != nil {
		f.t.Fatal(err)
	}
	f.handler = mux
	f.stop = func() { drains.Wait(context.Background()); f.stop = func() {} }
}

func (f *intakeFort) set(patch json.RawMessage) {
	f.t.Helper()
	f.doc = mergePatch(f.t, f.doc, patch)
	f.serve(nil)
}

// call sends a request as the principal as.
func (f *intakeFort) call(as, method, path, body string) (int, []byte) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if as != "" {
		id := flowauth.Identity{Subject: as, Username: as, AuthMethod: "key"}
		if f.world.Principals[as].Kind == "user" {
			id.AuthMethod, id.Issuer, id.Groups = "oidc", "https://id.example.test", []string{"role_reviewer"}
		}
		r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), id))
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w.Code, w.Body.Bytes()
}

func (f *intakeFort) items() []*domain.WorkItem {
	f.t.Helper()
	list, err := f.store.ListWorkItems(context.Background(), "ins_dst", "", "", "")
	if err != nil {
		f.t.Fatal(err)
	}
	return slices.DeleteFunc(list, func(w *domain.WorkItem) bool { return f.store.deleted[w.ID] })
}

// ours returns s with the IDs that Flow chose instead of those of the vectors.
func (f *intakeFort) ours(s string) string {
	parts := strings.Split(s, "/")
	for i, p := range parts {
		for our, vector := range f.ids {
			if p == vector {
				parts[i] = our
			}
		}
	}
	return strings.Join(parts, "/")
}

// learn gives new intakes and items the IDs that the vectors have for them.
func (f *intakeFort) learn() {
	f.t.Helper()
	count := func(prefix string) (n int) {
		for our := range f.ids {
			if strings.HasPrefix(our, prefix) {
				n++
			}
		}
		return n + 1
	}
	list, err := f.store.ListPeerIntakes(context.Background(), domain.PeerIntakeFilter{InstanceID: "ins_dst", Limit: 200})
	if err != nil {
		f.t.Fatal(err)
	}
	for _, in := range slices.Backward(list) {
		if f.ids[in.ID] == "" {
			f.ids[in.ID] = fmt.Sprintf("pin_%d", count("pin_"))
		}
	}
	for _, w := range f.items() {
		if f.ids[w.ID] == "" {
			f.ids[w.ID] = fmt.Sprintf("wi_%d", count("wi_"))
		}
	}
}

func problemOf(t *testing.T, body []byte) (code string, fields []string) {
	t.Helper()
	var p commonv1.Problem
	if err := wire.Unmarshal(body, &p); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	for _, e := range p.GetErrors() {
		fields = append(fields, e.GetLocation())
	}
	slices.Sort(fields)
	return p.GetCode(), fields
}

func (f *intakeFort) check(name string, s intakeStep) {
	f.t.Helper()
	if s.DuringImportRead != nil {
		f.combine.mu.Lock()
		f.combine.during = func() { f.check(name+", during", *s.DuringImportRead) }
		f.combine.mu.Unlock()
	}
	status, body := f.call(s.As, s.Method, f.ours(s.Path), string(s.Body))
	f.learn()
	name = fmt.Sprintf("%s: %s %s as %q", name, s.Method, s.Path, s.As)
	if status != s.Status {
		f.t.Fatalf("%s: %d %s, want %d %s", name, status, body, s.Status, s.Code)
	}
	if s.Code != "" {
		code, fields := problemOf(f.t, body)
		if want := slices.Sorted(slices.Values(s.Fields)); code != s.Code || !slices.Equal(fields, want) {
			f.t.Errorf("%s: %s %v, want %s %v", name, code, fields, s.Code, want)
		}
	}
	if n := len(f.items()); n != s.WorkItems {
		f.t.Errorf("%s: %d work items, want %d", name, n, s.WorkItems)
	}
	if s.Response == nil {
		return
	}
	var got, want proto.Message
	switch _, last, _ := strings.Cut(strings.TrimPrefix(s.Path, "/v1/instances/"), "/"); {
	case strings.HasSuffix(last, "/accept"):
		got, want = &flowv1.AcceptPeerIntakeResponse{}, &flowv1.AcceptPeerIntakeResponse{}
	case strings.HasSuffix(last, "/decline"):
		got, want = &flowv1.PeerIntakeRecord{}, &flowv1.PeerIntakeRecord{}
	case strings.HasPrefix(last, "peer-intakes"):
		got, want = &flowv1.ListPeerIntakesResponse{}, &flowv1.ListPeerIntakesResponse{}
	default:
		got, want = &flowv1.PeerIntakeReceipt{}, &flowv1.PeerIntakeReceipt{}
	}
	if err := errors.Join(protojson.Unmarshal(body, got), protojson.Unmarshal(s.Response, want)); err != nil {
		f.t.Fatalf("%s: %v", name, err)
	}
	if a, ok := got.(*flowv1.AcceptPeerIntakeResponse); ok && a.WorkItem != nil {
		a.GetWorkItem().Rank = want.(*flowv1.AcceptPeerIntakeResponse).GetWorkItem().GetRank()
	}
	f.translate(name, got.ProtoReflect(), want.ProtoReflect())
	if !proto.Equal(got, want) {
		raw, _ := wire.Marshal(got)
		f.t.Errorf("%s:\n got %s\nwant %s", name, raw, s.Response)
	}
}

// translate puts the IDs and times of the vectors into got. Each of ours has to
// stand for the same one everywhere.
func (f *intakeFort) translate(name string, got, want protoreflect.Message) {
	use := func(known map[string]string, our, vector string) {
		if v, ok := known[our]; ok && v != vector {
			f.t.Errorf("%s: %s is %s, but was %s before", name, our, vector, v)
		}
		known[our] = vector
	}
	want.Range(func(fd protoreflect.FieldDescriptor, w protoreflect.Value) bool {
		if !got.Has(fd) {
			return true
		}
		g := got.Get(fd)
		switch {
		case fd.IsList() && fd.Message() != nil:
			for i := range min(g.List().Len(), w.List().Len()) {
				f.translate(name, g.List().Get(i).Message(), w.List().Get(i).Message())
			}
		case fd.Message() != nil && fd.Message().FullName() == "google.protobuf.Timestamp":
			our := g.Message().Interface().(*timestamppb.Timestamp).AsTime().String()
			use(f.times, our, w.Message().Interface().(*timestamppb.Timestamp).AsTime().String())
			got.Set(fd, w)
		case fd.Message() != nil && !fd.IsMap():
			f.translate(name, g.Message(), w.Message())
		case fd.Name() == "intake_id" || fd.Name() == "work_item_id" || fd.FullName() == "workfort.flow.v1.WorkItem.id":
			use(f.ids, g.String(), w.String())
			got.Set(fd, w)
		}
		return true
	})
}

// move moves an item without the daemon, which then finds out when it is asked.
func (f *intakeFort) move(id, to string) {
	f.t.Helper()
	ctx := context.Background()
	w, err := f.store.GetWorkItem(ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	from := w.CurrentStepID
	w.CurrentStepID = to
	if err := errors.Join(f.store.UpdateWorkItem(ctx, w), f.store.RecordTransition(ctx, &domain.TransitionHistory{ID: NewID("th"), WorkItemID: id,
		FromStepID: from, ToStepID: to, TransitionID: "local_review-done", TriggeredBy: "operator"})); err != nil {
		f.t.Fatal(err)
	}
}

func TestPeerIntakeScenarios(t *testing.T) {
	v := loadIntakeVectors(t)
	for _, x := range v.Scenarios {
		t.Run(x.ID, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, store domain.Store) {
				f := newIntakeFort(t, v, store)
				for i, s := range x.Steps {
					switch {
					case s.Set != nil:
						f.set(s.Set)
						if tmpl := f.world.Instances["ins_dst"].Template; tmpl != "sdlc" {
							if err := store.UpdateTemplate(t.Context(), f.template(tmpl)); err != nil {
								t.Fatal(err)
							}
						}
					case s.Move != nil:
						f.move(f.ours(s.Move.WorkItemID), s.Move.To)
					case s.Delete != nil:
						f.store.deleted[f.ours(s.Delete.WorkItemID)] = true
					case s.Restart:
						f.start()
					default:
						f.check(fmt.Sprintf("step %d", i+1), s)
					}
				}
				if n := len(f.combine.published); n > 0 {
					t.Errorf("%d branches published", n)
				}
			})
		})
	}
}

func TestPeerIntakeTemplates(t *testing.T) {
	v := loadIntakeVectors(t)
	for _, x := range v.Templates {
		t.Run(x.ID, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, store domain.Store) {
				f := newIntakeFortWith(t, v, store, x.ID)
				status, body := f.acceptFix(f.submit("fix"))
				if x.SupportsFixOffer && status != http.StatusOK {
					t.Fatalf("accept: %d %s", status, body)
				}
				if !x.SupportsFixOffer {
					if code, _ := problemOf(t, body); status != http.StatusUnprocessableEntity || code != "template_unsupported" || len(f.items()) > 0 {
						t.Fatalf("accept: %d %s", status, body)
					}
				}
			})
		})
	}
}

// submit submits a request of the vectors and returns the ID of the intake.
func (f *intakeFort) submit(request string) string {
	f.t.Helper()
	if status, body := f.call("peer-a", "POST", "/v1/instances/ins_dst/peer-intake", string(f.v.Requests[request])); status != http.StatusCreated {
		f.t.Fatalf("submit: %d %s", status, body)
	}
	list, err := f.store.ListPeerIntakes(context.Background(), domain.PeerIntakeFilter{InstanceID: "ins_dst", Limit: 1})
	if err != nil || len(list) != 1 {
		f.t.Fatalf("intakes %v, %v", list, err)
	}
	return list[0].ID
}

func (f *intakeFort) acceptFix(intakeID string) (int, []byte) {
	return f.call("operator", "POST", "/v1/instances/ins_dst/peer-intakes/"+intakeID+"/accept", `{"import_id":"imp_1"}`)
}

// atReview returns the ID of the item of an accepted fix offer.
func (f *intakeFort) atReview() string {
	f.t.Helper()
	status, body := f.acceptFix(f.submit("fix"))
	var out flowv1.AcceptPeerIntakeResponse
	if err := protojson.Unmarshal(body, &out); status != http.StatusOK || err != nil {
		f.t.Fatalf("accept: %d %s", status, body)
	}
	if w := out.GetWorkItem(); w.GetCurrentStepId() != "local_review" || out.GetIntake().GetRevisionBinding().GetImportId() != "imp_1" {
		f.t.Fatalf("accepted as %s", body)
	}
	return out.GetWorkItem().GetId()
}

// combineSays sets what Combine has for the import of the vectors.
func (f *intakeFort) combineSays(patch json.RawMessage, tip string) {
	f.t.Helper()
	stored, err := json.Marshal(f.world.Imports["repo_dst"]["imp_1"])
	if err != nil {
		f.t.Fatal(err)
	}
	var receipt map[string]any
	if err := json.Unmarshal(mergePatch(f.t, stored, patch), &receipt); err != nil {
		f.t.Fatal(err)
	}
	f.combine.mu.Lock()
	defer f.combine.mu.Unlock()
	f.combine.imports["imp_1"] = importOf(f.t, receipt)
	f.combine.tips = map[string]string{"review/peer-fix-1": tip}
}

const (
	intakeHead     = "222222222222222222222222222222222222222b"
	intakePromoted = `{"status":"REVISION_IMPORT_STATUS_PROMOTED","promoted_branch":"review/peer-fix-1"}`
)

func (f *intakeFort) transition(item, id string) (int, []byte) {
	return f.call("operator", "POST", "/v1/items/"+item+"/transition", `{"transition_id":"`+id+`"}`)
}

func (f *intakeFort) approve(item string) (int, []byte) {
	f.t.Helper()
	g, err := f.store.LatestGateSubject(context.Background(), item, "publish_gate")
	if err != nil {
		f.t.Fatal(err)
	}
	return f.call("operator", "POST", "/v1/items/"+item+"/approve", `{"agent_id":"operator","transition_id":"publish_gate-publishing","subject_digest":"`+g.Digest+`"}`)
}

func (f *intakeFort) step(item string) string {
	f.t.Helper()
	w, err := f.store.GetWorkItem(context.Background(), item)
	if err != nil {
		f.t.Fatal(err)
	}
	return w.CurrentStepID
}

// publishedHeads returns how many branches were pushed upstream.
func (f *intakeFort) pushed() int {
	f.combine.mu.Lock()
	defer f.combine.mu.Unlock()
	return len(f.combine.published)
}

// TestPeerRevisionChecks runs the revision checks of the vectors on the real
// routes: into the gate, and out of it with an approval, which publishes.
func TestPeerRevisionChecks(t *testing.T) {
	v := loadIntakeVectors(t)
	subject := (&domain.PeerRevisionBinding{PeerRevision: importOf(t, func() map[string]any {
		var w intakeWorld
		if err := json.Unmarshal(v.World, &w); err != nil {
			t.Fatal(err)
		}
		return w.Imports["repo_dst"]["imp_1"]
	}()).PeerRevision}).Subject()
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newIntakeFort(t, v, store)
		item := f.atReview()
		for _, x := range v.Checks {
			if x.At == "publish" && x.ApprovedDigest != subject.Digest {
				continue // see TestPeerRevisionNeedsItsApproval
			}
			from, to := "local_review", "publish_gate"
			f.combineSays(json.RawMessage(intakePromoted), intakeHead)
			if x.At == "publish" {
				from, to = to, "publishing"
				if f.step(item) != from {
					if status, body := f.transition(item, "local_review-publish_gate"); status != http.StatusOK {
						t.Fatalf("%s: into the gate: %d %s", x.ID, status, body)
					}
				}
			}
			f.combineSays(x.ReceiptPatch, x.BranchTip)
			f.combine.mu.Lock()
			f.combine.down = x.CombineAvailable != nil && !*x.CombineAvailable
			f.combine.mu.Unlock()
			before := f.pushed()
			var status int
			var body []byte
			if x.At == "gate" {
				status, body = f.transition(item, "local_review-publish_gate")
			} else {
				status, body = f.approve(item)
			}
			f.combine.mu.Lock()
			f.combine.down = false
			f.combine.mu.Unlock()
			at := f.step(item)
			if x.Code == "" {
				if status != http.StatusOK || at != to {
					t.Fatalf("%s: %d %s, at %s", x.ID, status, body, at)
				}
				if x.At == "publish" && f.pushed() != before+1 {
					t.Fatalf("%s: %d pushes", x.ID, f.pushed()-before)
				}
				f.move(item, "local_review")
				continue
			}
			want := map[string]int{"revision_mismatch": http.StatusConflict, "combine_unavailable": http.StatusServiceUnavailable}[x.Code]
			if code, _ := problemOf(t, body); status != want || code != x.Code || at != from || f.pushed() != before {
				t.Errorf("%s: %d %s, at %s with %d pushes, want %s", x.ID, status, body, at, f.pushed()-before, x.Code)
			}
		}
		if n := len(f.workers.started()); n > 0 {
			t.Errorf("%d workers started", n)
		}
	})
}

// The gate freezes the subject of the binding, and only its approval publishes.
func TestPeerRevisionNeedsItsApproval(t *testing.T) {
	v := loadIntakeVectors(t)
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := t.Context()
		f := newIntakeFort(t, v, store)
		item := f.atReview()
		f.combineSays(json.RawMessage(intakePromoted), intakeHead)
		if status, body := f.transition(item, "local_review-publish_gate"); status != http.StatusOK {
			t.Fatalf("%d %s", status, body)
		}
		g, err := store.LatestGateSubject(ctx, item, "publish_gate")
		if err != nil || g.Kind != domain.GateKindPeerRevision || g.Ref != intakeHead || len(g.Details) != 12 || g.Digest != g.ComputeDigest() {
			t.Fatalf("subject %+v, %v", g, err)
		}
		if status, body := f.transition(item, "publish_gate-publishing"); status == http.StatusOK || f.pushed() != 0 || f.step(item) != "publish_gate" {
			t.Fatalf("published without an approval: %d %s", status, body)
		}

		// Someone gets the item past the gate without one.
		f.move(item, "in_progress")
		tmpl := f.template("sdlc")
		tmpl.Transitions = append(tmpl.Transitions, domain.Transition{ID: "around", TemplateID: "tpl", Key: "around", Name: "around", FromStepID: "in_progress", ToStepID: "publishing"})
		tmpl.IntegrationHooks = append(tmpl.IntegrationHooks, domain.IntegrationHook{ID: "hook-around", TemplateID: "tpl", TransitionID: "around", Event: "on_transition", AdapterType: "combine", Action: "publish_branch"})
		if err := store.UpdateTemplate(ctx, tmpl); err != nil {
			t.Fatal(err)
		}
		status, body := f.transition(item, "around")
		if code, _ := problemOf(t, body); status != http.StatusConflict || code != "revision_mismatch" || f.pushed() != 0 {
			t.Fatalf("published around the gate: %d %s", status, body)
		}

		// The push takes the promoted branch whatever the item says, and a push of
		// something else is no success.
		f.move(item, "local_review")
		if status, body := f.transition(item, "local_review-publish_gate"); status != http.StatusOK {
			t.Fatalf("%d %s", status, body)
		}
		// No field sends it to another upstream branch, such as the trunk.
		if _, err := store.PatchWorkItem(ctx, item, &domain.WorkItemPatch{FieldsPatch: map[string]json.RawMessage{"upstream_branch": json.RawMessage(`"main"`)}}); err != nil {
			t.Fatal(err)
		}
		status, body = f.approve(item)
		if code, _ := problemOf(t, body); status != http.StatusConflict || code != "revision_mismatch" || f.pushed() != 0 || f.step(item) != "publish_gate" {
			t.Fatalf("published to the trunk: %d %s", status, body)
		}
		if _, err := store.PatchWorkItem(ctx, item, &domain.WorkItemPatch{FieldsPatch: map[string]json.RawMessage{"upstream_branch": json.RawMessage(`""`), "combine_branch": json.RawMessage(`"other"`), "combine_repo": json.RawMessage(`"org/other"`)}}); err != nil {
			t.Fatal(err)
		}
		f.combine.mu.Lock()
		f.combine.pushes = strings.Repeat("7", 40)
		f.combine.mu.Unlock()
		status, body = f.approve(item)
		if status != http.StatusConflict || f.step(item) != "publish_gate" {
			t.Fatalf("another commit was pushed: %d %s", status, body)
		}
		if f.pushed() != 1 {
			t.Fatalf("%d pushes: %s", f.pushed(), body)
		}
		if in := f.combine.published[0]; in.Repo != "org/ins_dst" || in.Branch != "review/peer-fix-1" {
			t.Fatalf("pushed %+v", in)
		}
		if w, err := store.GetWorkItem(ctx, item); err != nil || w.ApprovedCommit != "" {
			t.Fatalf("approved commit %q, %v", w.ApprovedCommit, err)
		}
	})
}

// A bound item that is sent back, requeued or restarted never gets a worker, and
// needs a new visit to the gate.
func TestPeerRevisionRework(t *testing.T) {
	v := loadIntakeVectors(t)
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newIntakeFort(t, v, store)
		item := f.atReview()
		f.combineSays(json.RawMessage(intakePromoted), intakeHead)
		for _, tr := range []string{"local_review-in_progress", "in_progress-local_review", "local_review-publish_gate"} {
			if status, body := f.transition(item, tr); status != http.StatusOK {
				t.Fatalf("%s: %d %s", tr, status, body)
			}
		}
		if status, body := f.call("operator", "POST", "/v1/items/"+item+"/reject", `{"agent_id":"operator","comment":"no"}`); status != http.StatusOK || f.step(item) != "in_progress" {
			t.Fatalf("reject: %d %s, at %s", status, body, f.step(item))
		}
		if status, body := f.call("admin", "POST", "/v1/items/"+item+"/worker/restart", `{}`); status == http.StatusOK || status == http.StatusAccepted {
			t.Fatalf("restart: %d %s", status, body)
		}
		f.move(item, "triage") // requeued
		f.start()
		f.stop()
		f.start()
		if at := f.step(item); at != "triage" {
			t.Errorf("the requeued item went to %s", at)
		}
		f.stop()
		if s := f.workers.started(); len(s) > 0 {
			t.Errorf("workers started: %v", s)
		}
		if f.pushed() > 0 {
			t.Error("published")
		}
	})
}

// Nothing runs for a submission, although the instance starts and announces every
// new item, and the daemon restarts.
func TestPeerIntakeStartsNothing(t *testing.T) {
	v := loadIntakeVectors(t)
	rule := domain.InstanceRule{Key: "copy", On: "item.created", Do: []domain.RuleAction{{CreateItem: &domain.RuleCreateItem{Title: "Rule ran"}}}}
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := t.Context()
		f := newIntakeFort(t, v, store, rule)
		quiet := func(when string, items int) {
			t.Helper()
			f.stop() // waits for rules and starts
			if n := len(f.items()); n != items {
				t.Fatalf("%s: %d work items, want %d", when, n, items)
			}
			if s := f.workers.started(); len(s) > 0 {
				t.Fatalf("%s: workers started: %v", when, s)
			}
			audit, err := store.ListAuditEventsByWorkflow(ctx, "ins_dst")
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range audit {
				if !strings.HasPrefix(string(e.Type), "peer_intake_") {
					t.Errorf("%s: audit event %s %s", when, e.Type, e.Payload)
				}
			}
		}
		id := f.submit("issue")
		quiet("submitted", 0)
		f.start()
		for range 3 {
			if status, body := f.call("peer-a", "POST", "/v1/instances/ins_dst/peer-intake", string(v.Requests["issue"])); status != http.StatusOK {
				t.Fatalf("replay: %d %s", status, body)
			}
		}
		quiet("replayed after a restart", 0)

		// Accepting creates the one item and starts nothing either.
		f.start()
		if status, body := f.call("operator", "POST", "/v1/instances/ins_dst/peer-intakes/"+id+"/accept", `{"priority":"high"}`); status != http.StatusOK {
			t.Fatalf("accept: %d %s", status, body)
		}
		quiet("accepted", 1)
		f.start()
		quiet("accepted, after a restart", 1)

		// The control: an item of this fort does start a rule and a worker.
		f.start()
		if status, body := f.call("admin", "POST", "/v1/instances/ins_dst/items", `{"title":"Local"}`); status != http.StatusOK && status != http.StatusCreated {
			t.Fatalf("create: %d %s", status, body)
		}
		for range 200 { // at most 10 seconds
			if len(f.workers.started()) > 0 && len(f.items()) >= 3 {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		f.stop()
		if len(f.workers.started()) == 0 || len(f.items()) < 3 {
			t.Errorf("the fixture starts nothing for local items: %v, %d items", f.workers.started(), len(f.items()))
		}
	})
}

// Whatever happens at once, there is one intake, one decision and one item.
func TestPeerIntakeConcurrency(t *testing.T) {
	v := loadIntakeVectors(t)
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newIntakeFort(t, v, store)
		many := func(calls ...func() int) []int {
			got := make([]int, len(calls))
			var wg sync.WaitGroup
			for i, c := range calls {
				wg.Go(func() { got[i] = c() })
			}
			wg.Wait()
			return got
		}
		count := func(got []int, status int) (n int) {
			for _, s := range got {
				if s == status {
					n++
				}
			}
			return n
		}
		repeat := func(n int, c func() int) []func() int { return slices.Repeat([]func() int{c}, n) }
		submit := func(body string) func() int {
			return func() int {
				s, _ := f.call("peer-a", "POST", "/v1/instances/ins_dst/peer-intake", body)
				return s
			}
		}
		for round := range 5 {
			body := string(mergePatch(t, v.Requests["issue"], json.RawMessage(fmt.Sprintf(`{"handoff_id":"race-%d"}`, round))))
			if got := many(repeat(8, submit(body))...); count(got, 201) != 1 || count(got, 200) != 7 {
				t.Fatalf("submissions: %v", got)
			}
			list, err := store.ListPeerIntakes(t.Context(), domain.PeerIntakeFilter{InstanceID: "ins_dst", Limit: 50})
			if err != nil || len(list) != round+1 {
				t.Fatalf("%d intakes, %v", len(list), err)
			}
			path := "/v1/instances/ins_dst/peer-intakes/" + list[0].ID
			before := len(f.items())
			accept := func() int { s, _ := f.call("operator", "POST", path+"/accept", `{"bucket":"icebox"}`); return s }
			decline := func() int { s, _ := f.call("triager", "POST", path+"/decline", `{}`); return s }
			got := many(slices.Concat(repeat(4, accept), repeat(4, decline), repeat(4, submit(body)))...)
			accepts, declines := count(got[:4], 200), count(got[4:8], 200)
			items := len(f.items()) - before
			if count(got[8:], 200) != 4 || accepts+declines != 4 || accepts != 0 && declines != 0 || items != accepts/4 {
				t.Fatalf("round %d: %v, %d items", round, got, items)
			}
			in, err := store.GetPeerIntake(t.Context(), "ins_dst", list[0].ID)
			if err != nil || (in.WorkItemID != "") != (accepts == 4) || in.State != map[bool]domain.PeerIntakeState{true: domain.PeerIntakeAccepted, false: domain.PeerIntakeDeclined}[accepts == 4] {
				t.Fatalf("intake %+v, %v", in, err)
			}
		}
		f.stop()
		if s := f.workers.started(); len(s) > 0 {
			t.Errorf("workers started: %v", s)
		}
	})
}

// peer:intake opens nothing of the board.
func TestPeerHasNoBoardRights(t *testing.T) {
	v := loadIntakeVectors(t)
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newIntakeFort(t, v, store)
		id := f.submit("issue")
		if status, body := f.call("operator", "POST", "/v1/instances/ins_dst/peer-intakes/"+id+"/accept", `{"bucket":"icebox"}`); status != http.StatusOK {
			t.Fatalf("accept: %d %s", status, body)
		}
		item := f.items()[0].ID
		for _, c := range [][3]string{
			{"GET", "/v1/instances/ins_dst", ""},
			{"GET", "/v1/instances/ins_dst/items", ""},
			{"POST", "/v1/instances/ins_dst/items", `{"title":"T"}`},
			{"GET", "/v1/items/" + item, ""},
			{"PATCH", "/v1/items/" + item, `{"title":"T"}`},
			{"GET", "/v1/items/" + item + "/history", ""},
			{"GET", "/v1/items/" + item + "/comments", ""},
			{"POST", "/v1/items/" + item + "/comments", `{"body":"B"}`},
			{"POST", "/v1/items/" + item + "/transition", `{"transition_id":"triage-in_progress"}`},
			{"POST", "/v1/items/" + item + "/approve", `{"agent_id":"peer-a"}`},
			{"POST", "/v1/items/" + item + "/reject", `{"agent_id":"peer-a"}`},
			{"GET", "/v1/instances/ins_dst/peer-intakes", ""},
			{"POST", "/v1/instances/ins_dst/peer-intakes/" + id + "/accept", `{}`},
			{"POST", "/v1/instances/ins_dst/peer-intakes/" + id + "/decline", `{}`},
		} {
			if status, body := f.call("peer-a", c[0], c[1], c[2]); status != http.StatusForbidden {
				t.Errorf("%s %s: %d %s", c[0], c[1], status, body)
			}
		}
	})
}

func TestPeerIntakePages(t *testing.T) {
	v := loadIntakeVectors(t)
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newIntakeFort(t, v, store)
		for i := range 5 {
			body := mergePatch(t, v.Requests["issue"], json.RawMessage(fmt.Sprintf(`{"handoff_id":"h%d"}`, i)))
			if status, raw := f.call("peer-a", "POST", "/v1/instances/ins_dst/peer-intake", string(body)); status != http.StatusCreated {
				t.Fatalf("%d %s", status, raw)
			}
		}
		const path = "/v1/instances/ins_dst/peer-intakes?page_size=2"
		var got []string
		token := ""
		for range 3 {
			status, raw := f.call("viewer", "GET", path+"&page_token="+token, "")
			var page flowv1.ListPeerIntakesResponse
			if err := protojson.Unmarshal(raw, &page); status != http.StatusOK || err != nil {
				t.Fatalf("%d %s", status, raw)
			}
			for _, in := range page.GetIntakes() {
				got = append(got, in.GetHandoffId())
			}
			if token = page.GetNextPageToken(); token == "" {
				break
			}
			if status, _ := f.call("viewer", "GET", path+"&state=PEER_INTAKE_STATE_DECLINED&page_token="+token, ""); status != http.StatusBadRequest {
				t.Errorf("a token of another list: %d", status)
			}
		}
		if want := []string{"h4", "h3", "h2", "h1", "h0"}; !slices.Equal(got, want) || token != "" {
			t.Errorf("listed %v, then %q", got, token)
		}
		for _, q := range []string{"page_size=-1", "page_size=x", "page_token=x", "state=ACCEPTED"} {
			if status, _ := f.call("viewer", "GET", "/v1/instances/ins_dst/peer-intakes?"+q, ""); status != http.StatusBadRequest {
				t.Errorf("%s: %d", q, status)
			}
		}
	})
}

// A list of peers has to be exact, or the instance isn't saved.
func TestPeerIntakeConfig(t *testing.T) {
	svc := workflow.New(nil, nil, evaluators.New())
	const ok = `{"principal":"p","source_fort_id":"f","combine_fetch_peer_principal":"c"}`
	for config, valid := range map[string]bool{
		`{"peers":[` + ok + `]}`:                                true,
		`{"peers":[]}`:                                          true,
		`{"peers":[` + ok + `,` + ok + `]}`:                     false,
		`{"peers":[` + ok + `],"all":true}`:                     false,
		`{"peers":[{"principal":"p"}]}`:                         false,
		strings.Replace(`{"peers":[`+ok+`]}`, `"p"`, `"*"`, 1):  false,
		strings.Replace(`{"peers":[`+ok+`]}`, `"p"`, `" p"`, 1): false,
		`[]`: false,
	} {
		err := svc.CheckInstancePeerIntake([]domain.IntegrationConfig{{AdapterType: "Peer_Intake", Config: json.RawMessage(config)}})
		if (err == nil) != valid {
			t.Errorf("%s: %v", config, err)
		}
	}
	two := domain.IntegrationConfig{AdapterType: workflow.PeerIntakeAdapterType, Config: json.RawMessage(`{"peers":[` + ok + `]}`)}
	if svc.CheckInstancePeerIntake([]domain.IntegrationConfig{two, two}) == nil {
		t.Error("two lists are accepted")
	}
}
