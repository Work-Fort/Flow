// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/provisioning"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const testIssuer = "https://id.example.test"

// teamList is a team directory that a test can change.
type teamList struct {
	mu    sync.Mutex
	teams []domain.DirectoryTeam
	err   error
	calls int
	// late are the teams from the second read on.
	late []domain.DirectoryTeam
}

func (l *teamList) ListTeams(context.Context) ([]domain.DirectoryTeam, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.calls++; l.calls > 1 && l.late != nil {
		return l.late, l.err
	}
	return l.teams, l.err
}

type flowPartFixture struct {
	t     *testing.T
	store domain.Store
	authz *AuthzService
	part  provisioning.FlowPart
	mux   *http.ServeMux
	dir   *teamList
}

func newFlowPartFixture(t *testing.T, store domain.Store) *flowPartFixture {
	t.Helper()
	ctx := context.Background()
	for _, err := range []error{
		store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Key: "sdlc", Name: "sdlc"}),
		store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_k", Key: "kanban", Name: "k", Version: 3,
			Steps: []domain.Step{{ID: "stp_k", TemplateID: "tpl_k", Key: "todo", Name: "todo", Type: domain.StepTypeTask}}}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	user := func(id string) domain.DirectoryMember {
		return domain.DirectoryMember{Kind: "user", Principal: id, Username: "u-" + id}
	}
	f := &flowPartFixture{t: t, store: store, mux: http.NewServeMux(), dir: &teamList{teams: []domain.DirectoryTeam{
		{ID: "team-a", Slug: "a", Members: []domain.DirectoryMember{user("person-1"), user("person-2"), user("person-3")}, Projects: []domain.DirectoryProject{{ID: "h-1", Name: "orbit"}, {ID: "h-2", Name: "two"}}},
		{ID: "team-b", Slug: "b", Members: []domain.DirectoryMember{user("person-9")}, Projects: []domain.DirectoryProject{{ID: "h-9", Name: "other"}}},
	}}}
	pol := mustPolicy(t, `{"flow": [
		{"project": "*", "principals": ["person-1", "u-person-2", "person-9"], "capabilities": ["project:provision"]},
		{"project": "*", "principals": ["service-flow"], "capabilities": ["provisioning:delegate"]},
		{"project": "*", "principals": ["service-all"], "capabilities": ["*"]}]}`)
	f.authz = NewAuthzService(store, pol).WithTeamDirectory(f.dir).WithMainIssuer(testIssuer)
	f.part = NewFlowPart(store, workflow.New(store, nil, evaluators.New()), f.authz)
	registerFlowPartRoutes(f.mux, store, f.authz, f.part)
	return f
}

func execution(step string) *commonv1.DelegatedExecutionContext {
	return &commonv1.DelegatedExecutionContext{ActorIssuer: testIssuer, ActorSubject: "person-1", TeamId: "team-a", PlanId: "plan-1", RunId: "run-1", StepId: step}
}

func projectRequest(key, hive, name string) *flowv1.ProvisionFlowProjectRequest {
	return &flowv1.ProvisionFlowProjectRequest{Context: execution("flow-project"), IdempotencyKey: key, HiveProjectId: hive,
		Project: &flowv1.CreateFlowProjectRequest{Name: name, ChannelName: "#" + name}}
}

func boardRequest(key, hive, project string) *flowv1.ProvisionWorkflowInstanceRequest {
	return &flowv1.ProvisionWorkflowInstanceRequest{Context: execution("board"), IdempotencyKey: key, HiveProjectId: hive,
		Instance: &flowv1.CreateWorkflowInstanceRequest{Name: "Board", TemplateId: "kanban", TeamId: "team-a", ProjectId: project}}
}

// call posts req as caller. resp gets the answer of a success; the code is that
// of a refusal.
func (f *flowPartFixture) call(caller, path string, req, resp proto.Message) (int, commonv1.ProvisioningErrorCode) {
	f.t.Helper()
	body, err := wire.Marshal(req)
	if err != nil {
		f.t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
	r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), flowauth.Identity{Subject: caller, AuthMethod: "mtls"}))
	rr := httptest.NewRecorder()
	f.mux.ServeHTTP(rr, r)
	if rr.Code >= 300 {
		e := &commonv1.ProvisioningError{}
		if err := wire.Unmarshal(rr.Body.Bytes(), e); err != nil {
			f.t.Fatalf("%s: %d %s", path, rr.Code, rr.Body)
		}
		return rr.Code, e.Code
	}
	if resp != nil {
		if err := wire.Unmarshal(rr.Body.Bytes(), resp); err != nil {
			f.t.Fatal(err)
		}
	}
	return rr.Code, 0
}

func (f *flowPartFixture) want(what, caller, path string, req, resp proto.Message, status int, code commonv1.ProvisioningErrorCode) {
	f.t.Helper()
	if gotStatus, gotCode := f.call(caller, path, req, resp); gotStatus != status || gotCode != code {
		f.t.Errorf("%s: %d %v, want %d %v", what, gotStatus, gotCode, status, code)
	}
}

const (
	projectsPath  = "/v1/provisioning/projects"
	instancesPath = "/v1/provisioning/instances"

	denied      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED
	badContext  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT
	unavailable = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE
	conflict    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT
	nameTaken   = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_NAME_TAKEN
	changed     = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_CHANGED
	inUse       = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_IN_USE
)

// TestProvisioningReplay covers the vectors idempotent-replay,
// idempotency-key-mismatch and resource-name-taken.
func TestProvisioningReplay(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := context.Background()
		f := newFlowPartFixture(t, store)
		first, again := &flowv1.ProvisionFlowProjectResponse{}, &flowv1.ProvisionFlowProjectResponse{}
		f.want("create", "service-flow", projectsPath, projectRequest("k", "h-1", "orbit"), first, 201, 0)
		if first.Revision != 1 || first.Project.GetHiveProjectId() != "h-1" || first.Project.GetKey() != "orbit" {
			t.Fatalf("created %v", first)
		}
		p, err := store.GetProject(ctx, first.Project.Id)
		if err != nil {
			t.Fatal(err)
		}
		p.Description = "edited"
		if err := store.UpdateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
		f.want("replay", "service-flow", projectsPath, projectRequest("k", "h-1", "orbit"), again, 201, 0)
		if !proto.Equal(first, again) {
			t.Errorf("replay gave %v, want %v", again, first)
		}
		f.want("other request", "service-flow", projectsPath, projectRequest("k", "h-1", "orbit2"), nil, 409, conflict)
		f.want("name taken", "service-flow", projectsPath, projectRequest("k2", "h-2", "orbit"), nil, 409, nameTaken)
		f.want("hive project taken", "service-flow", projectsPath, projectRequest("k3", "h-1", "orbit3"), nil, 409, nameTaken)
		// The key of another person is another key.
		other := projectRequest("k", "h-2", "two")
		other.Context.ActorSubject = "person-2"
		f.want("same key, other person", "service-flow", projectsPath, other, nil, 201, 0)
		if list, err := store.ListProjects(ctx); err != nil || len(list) != 2 {
			t.Errorf("projects = %v, %v; want 2", list, err)
		}

		events, err := store.ListAuditEventsByAgent(ctx, "person-1")
		if err != nil || len(events) != 1 || events[0].Type != domain.AuditEventProvisionedCreated || !strings.Contains(string(events[0].Payload), `"service-flow"`) {
			t.Errorf("audit = %+v, %v; want the person and the service once", events, err)
		}
	})
}

// TestProvisioningConcurrentReplay sends one create several times at once.
func TestProvisioningConcurrentReplay(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newFlowPartFixture(t, store)
		ids := make([]string, 8)
		made := make([]bool, len(ids))
		var wg sync.WaitGroup
		for i := range ids {
			wg.Go(func() {
				resp, created, err := f.part.ProvisionProject(context.Background(), "service-flow", projectRequest("k", "h-1", "orbit"))
				if err != nil {
					t.Error(err)
					return
				}
				ids[i], made[i] = resp.Project.Id, created
			})
		}
		wg.Wait()
		n := 0
		for i := range ids {
			if ids[i] != ids[0] {
				t.Errorf("call %d got project %s, not %s", i, ids[i], ids[0])
			}
			if made[i] {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d calls created the project, want 1", n)
		}
	})
}

// TestProvisioningDelegation covers the vectors preview-context-on-mutation,
// delegation-caller-not-allowed, delegation-issuer-mismatch,
// delegation-cross-team-project and team-missing-in-directory.
func TestProvisioningDelegation(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newFlowPartFixture(t, store)
		with := func(change func(c *commonv1.DelegatedExecutionContext)) *flowv1.ProvisionFlowProjectRequest {
			req := projectRequest("k", "h-1", "orbit")
			change(req.Context)
			return req
		}
		f.want("preview context", "service-flow", projectsPath, with(func(c *commonv1.DelegatedExecutionContext) { c.PlanId, c.RunId, c.StepId = "", "", "" }), nil, 400, badContext)
		f.want("no key", "service-flow", projectsPath, projectRequest("", "h-1", "orbit"), nil, 400, badContext)
		f.want("caller without the right", "service-x", projectsPath, projectRequest("k", "h-1", "orbit"), nil, 403, denied)
		f.want("caller with a wildcard", "service-all", projectsPath, projectRequest("k", "h-1", "orbit"), nil, 403, denied)
		f.want("person without the right", "service-flow", projectsPath, with(func(c *commonv1.DelegatedExecutionContext) { c.ActorSubject = "person-3" }), nil, 403, denied)
		f.want("other issuer", "service-flow", projectsPath, with(func(c *commonv1.DelegatedExecutionContext) { c.ActorIssuer = "https://other.example.test" }), nil, 403, denied)
		f.want("not a member", "service-flow", projectsPath, with(func(c *commonv1.DelegatedExecutionContext) { c.ActorSubject = "person-9" }), nil, 403, denied)
		f.want("project of another team", "service-flow", projectsPath, projectRequest("k", "h-9", "orbit"), nil, 403, denied)
		f.want("unknown project", "service-flow", projectsPath, projectRequest("k", "h-404", "orbit"), nil, 503, unavailable)
		f.want("unknown team", "service-flow", projectsPath, with(func(c *commonv1.DelegatedExecutionContext) { c.TeamId = "team-new" }), nil, 503, unavailable)

		board := boardRequest("k", "h-1", "")
		board.Instance.TeamId = "team-b"
		f.want("board of another team", "service-flow", instancesPath, board, nil, 403, denied)

		f.dir.calls, f.dir.late = 0, append([]domain.DirectoryTeam{{ID: "team-new", Members: []domain.DirectoryMember{{Kind: "user", Principal: "person-1"}}}}, f.dir.teams...)
		if err := f.authz.AuthorizeProvisioningActor(context.Background(), testIssuer, "person-1", "team-new"); err != nil || f.dir.calls != 2 {
			t.Errorf("a team found on the second read: %v after %d reads", err, f.dir.calls)
		}
		f.dir.late, f.dir.err = nil, errors.New("down")
		f.want("directory down", "service-flow", projectsPath, projectRequest("k", "h-1", "orbit"), nil, 503, unavailable)
		f.authz.WithTeamDirectory(nil)
		f.want("no directory", "service-flow", projectsPath, projectRequest("k", "h-1", "orbit"), nil, 403, denied)
		if list, err := store.ListProjects(context.Background()); err != nil || len(list) != 0 {
			t.Errorf("projects = %v, %v; want none", list, err)
		}
	})
}

func removeBoard(key, id, created string, revision int64) *flowv1.ConditionalDeleteWorkflowInstanceRequest {
	return &flowv1.ConditionalDeleteWorkflowInstanceRequest{Context: execution("board"), IdempotencyKey: key, InstanceId: id, ExpectedIdempotencyKey: created, ExpectedRevision: revision}
}

func removeProject(key, id, created string, revision int64) *flowv1.ConditionalDeleteFlowProjectRequest {
	return &flowv1.ConditionalDeleteFlowProjectRequest{Context: execution("flow-project"), IdempotencyKey: key, ProjectId: id, ExpectedIdempotencyKey: created, ExpectedRevision: revision}
}

// provisionBoth creates a project and its board, both by run-1.
func (f *flowPartFixture) provisionBoth() (project, board string) {
	f.t.Helper()
	p, b := &flowv1.ProvisionFlowProjectResponse{}, &flowv1.ProvisionWorkflowInstanceResponse{}
	f.want("project", "service-flow", projectsPath, projectRequest("kp", "h-1", "orbit"), p, 201, 0)
	f.want("board", "service-flow", instancesPath, boardRequest("kb", "h-1", p.Project.GetId()), b, 201, 0)
	if p.Project.GetId() == "" || b.Instance.GetId() == "" {
		f.t.Fatal("nothing created")
	}
	return p.Project.Id, b.Instance.Id
}

// TestProvisioningCleanup covers the vectors cleanup-unchanged,
// cleanup-wrong-key and cleanup-concurrent-change.
func TestProvisioningCleanup(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newFlowPartFixture(t, store)
		project, board := f.provisionBoth()
		pPath, bPath := projectsPath+"/"+project+"/conditional-delete", instancesPath+"/"+board+"/conditional-delete"
		f.want("wrong path", "service-flow", instancesPath+"/ins_x/conditional-delete", removeBoard("d", board, "kb", 1), nil, 400, badContext)
		f.want("wrong key", "service-flow", bPath, removeBoard("d", board, "kp", 1), nil, 409, changed)
		f.want("wrong revision", "service-flow", bPath, removeBoard("d", board, "kb", 2), nil, 409, changed)
		f.want("project before its board", "service-flow", pPath, removeProject("dp", project, "kp", 1), nil, 409, inUse)

		resp := &flowv1.ConditionalDeleteWorkflowInstanceResponse{}
		f.want("board", "service-flow", bPath, removeBoard("d", board, "kb", 1), resp, 200, 0)
		if resp.AlreadyRemoved || resp.InstanceId != board {
			t.Errorf("answer %v", resp)
		}
		f.want("board again", "service-flow", bPath, removeBoard("d", board, "kb", 1), resp, 200, 0)
		if !resp.AlreadyRemoved {
			t.Error("a repeat doesn't say already_removed")
		}
		f.want("cleanup key for another request", "service-flow", bPath, removeBoard("d", board, "kb", 3), nil, 409, conflict)
		f.want("project after its board", "service-flow", pPath, removeProject("dp", project, "kp", 1), nil, 200, 0)
		if _, err := store.GetProject(context.Background(), project); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("project still there: %v", err)
		}
	})
}

// TestProvisioningUseIsLasting checks that a change or a use keeps a resource,
// also when it was undone (vector cleanup-emptied-is-still-used).
func TestProvisioningUseIsLasting(t *testing.T) {
	ctx := context.Background()
	item := func(board string) *domain.WorkItem {
		return &domain.WorkItem{ID: NewID("wi"), InstanceID: board, Title: "x", CurrentStepID: "stp_k", Priority: domain.PriorityNormal}
	}
	for name, c := range map[string]struct {
		do                 func(t *testing.T, s domain.Store, project, board string) error
		boardGone          bool
		wantBoard, wantPrj commonv1.ProvisioningErrorCode
	}{
		"item": {do: func(t *testing.T, s domain.Store, _, board string) error { return s.CreateWorkItem(ctx, item(board)) }, wantBoard: inUse, wantPrj: inUse},
		"board renamed": {do: func(t *testing.T, s domain.Store, _, board string) error {
			i, err := s.GetInstance(ctx, board)
			if err != nil {
				return err
			}
			i.Name = "renamed"
			return s.UpdateInstance(ctx, i)
		}, wantBoard: changed, wantPrj: inUse},
		"project renamed": {do: func(t *testing.T, s domain.Store, project, _ string) error {
			p, err := s.GetProject(ctx, project)
			if err != nil {
				return err
			}
			p.Description = "x"
			return s.UpdateProject(ctx, p)
		}, wantPrj: changed},
		"other instance, deleted again": {do: func(t *testing.T, s domain.Store, project, _ string) error {
			id := NewID("ins")
			return errors.Join(s.CreateInstance(ctx, &domain.WorkflowInstance{ID: id, TemplateID: "tpl_k", TemplateVersion: 3, TeamID: "team-a", ProjectID: project, Name: "o"}), s.DeleteInstance(ctx, id))
		}, wantPrj: inUse},
		"board deleted by a person": {do: func(t *testing.T, s domain.Store, _, board string) error { return s.DeleteInstance(ctx, board) }, wantPrj: inUse},
		"bot": {do: func(t *testing.T, s domain.Store, project, _ string) error {
			return s.CreateBot(ctx, &domain.Bot{ID: NewID("bot"), ProjectID: project, APIKeyHash: "h" + project, APIKeyID: "k" + project})
		}, wantPrj: inUse},
	} {
		t.Run(name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, store domain.Store) {
				f := newFlowPartFixture(t, store)
				project, board := f.provisionBoth()
				if err := c.do(t, store, project, board); err != nil {
					t.Fatal(err)
				}
				status := func(code commonv1.ProvisioningErrorCode) int {
					if code != 0 {
						return 409
					}
					return 200
				}
				f.want("board", "service-flow", instancesPath+"/"+board+"/conditional-delete", removeBoard("d", board, "kb", 1), nil, status(c.wantBoard), c.wantBoard)
				f.want("project", "service-flow", projectsPath+"/"+project+"/conditional-delete", removeProject("d", project, "kp", 1), nil, status(c.wantPrj), c.wantPrj)
			})
		})
	}
}

// TestProvisioningConcurrentUse covers the vector cleanup-concurrent-use: of a
// first work item and a cleanup at the same time, exactly one wins.
func TestProvisioningConcurrentUse(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := context.Background()
		f := newFlowPartFixture(t, store)
		for i := range 12 {
			hive := "h-" + NewID("x")
			b, _, err := f.part.ProvisionInstance(ctx, "service-flow", boardRequest(hive, hive, ""))
			if err != nil {
				t.Fatal(err)
			}
			id := b.Instance.Id
			var itemErr, removeErr error
			var wg sync.WaitGroup
			wg.Go(func() {
				itemErr = store.CreateWorkItem(ctx, &domain.WorkItem{ID: NewID("wi"), InstanceID: id, Title: "x", CurrentStepID: "stp_k", Priority: domain.PriorityNormal})
			})
			wg.Go(func() {
				_, removeErr = f.part.DeleteInstance(ctx, "service-flow", removeBoard("d"+hive, id, hive, 1))
			})
			wg.Wait()
			if (itemErr == nil) == (removeErr == nil) {
				t.Fatalf("round %d: item %v, cleanup %v; want exactly one to win", i, itemErr, removeErr)
			}
			if removeErr != nil && provisioning.CodeOf(removeErr) != inUse {
				t.Errorf("round %d: cleanup = %v", i, removeErr)
			}
			if _, err := store.GetInstance(ctx, id); (err == nil) != (itemErr == nil) {
				t.Errorf("round %d: instance = %v, item = %v", i, err, itemErr)
			}
		}
	})
}

// TestProvisionedBoard checks the policies, the consent and auto_start.
func TestProvisionedBoard(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := context.Background()
		f := newFlowPartFixture(t, store)
		req := boardRequest("k", "h-1", "")
		if err := addConfig(`{"adapter_type":"runtime","config":{"Auto_Start":true,"repo":"orbit"}}`, req); err != nil {
			t.Fatal(err)
		}
		req.Runtime = &flowv1.RuntimeDefaults{ProfileRef: "claude", CredentialRef: "team-a", Pool: "shared"}
		req.PublicationPolicy = &flowv1.PublicationPolicy{ApprovalMode: flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED,
			Target: &flowv1.PublicationTarget{Provider: "github", UpstreamRepoId: "7", UpstreamBaseRef: "main"}, PublishGrantId: "g-1", PublishGrantRevision: 4}
		f.want("no merge policy", "service-flow", instancesPath, req, nil, 422, 0)
		req.MergePolicy = commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY
		req.PublicationPolicy.ConsentedBySubject = "somebody"
		f.want("consent in the body", "service-flow", instancesPath, req, nil, 422, 0)
		req.PublicationPolicy.ConsentedBySubject = ""
		req.Runtime.CredentialRef = "not a name"
		f.want("credential that is no name", "service-flow", instancesPath, req, nil, 422, 0)
		req.Runtime.CredentialRef = "team-a"

		resp := &flowv1.ProvisionWorkflowInstanceResponse{}
		f.want("board", "service-flow", instancesPath, req, resp, 201, 0)
		pub := resp.PublicationPolicy
		if resp.Revision != 1 || resp.MergePolicy.GetRevision() != 1 || resp.MergePolicy.GetMergePolicy() != commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY ||
			pub.GetRevision() != 1 || pub.GetConsentedByIssuer() != testIssuer || pub.GetConsentedBySubject() != "person-1" || pub.GetConsentedAt() == nil {
			t.Errorf("answer %v", resp)
		}
		autoStart := func() any {
			t.Helper()
			i, err := store.GetInstance(ctx, resp.Instance.GetId())
			if err != nil {
				t.Fatal(err)
			}
			cfg := map[string]any{}
			if err := json.Unmarshal(i.IntegrationConfigs[0].Config, &cfg); err != nil || cfg["repo"] != "orbit" {
				t.Fatalf("config %s: %v", i.IntegrationConfigs[0].Config, err)
			}
			for k, v := range cfg {
				if strings.EqualFold(k, "auto_start") {
					return v
				}
			}
			return nil
		}
		if v := autoStart(); v != nil {
			t.Errorf("auto_start = %v before the run succeeded", v)
		}
		for range 2 {
			if err := f.part.EnableInstance(ctx, resp.Instance.GetId()); err != nil {
				t.Fatal(err)
			}
		}
		if v := autoStart(); v != true {
			t.Errorf("auto_start = %v after the run succeeded, want true", v)
		}
	})
}

// addConfig adds an integration config to req.
func addConfig(cfg string, req *flowv1.ProvisionWorkflowInstanceRequest) error {
	ic := &flowv1.IntegrationConfig{}
	if err := wire.Unmarshal([]byte(cfg), ic); err != nil {
		return err
	}
	req.Instance.IntegrationConfigs = append(req.Instance.IntegrationConfigs, ic)
	return nil
}
