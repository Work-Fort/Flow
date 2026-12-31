// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/proto"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/hive"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const (
	opCreate  = policy.CapProvisioningDelegateCreate
	opCleanup = policy.CapProvisioningDelegateCleanup
)

// optInRead is a read of Hive that a step of a scenario makes.
type optInRead struct {
	Directory   string  `json:"directory"`
	Seq         *uint64 `json:"seq,string"`
	Checkpoint  string  `json:"checkpoint"`
	NotFound    bool    `json:"not_found"`
	Unavailable bool    `json:"unavailable"`
}

type optInStep struct {
	Do           string          `json:"do"`
	Request      json.RawMessage `json:"request"`
	Hive         []optInRead     `json:"hive"`
	BeforeCommit []optInStep     `json:"before_commit"`
	CommitFails  bool            `json:"commit_fails"`
	PolicyAdmin  *bool           `json:"policy_admin"`
	Caller       string          `json:"caller"`
	Principal    string          `json:"service_principal"`
	Operation    string          `json:"operation"`
	TeamID       string          `json:"team_id"`
	ProjectID    string          `json:"project_id"`
	ActorAllowed *bool           `json:"actor_allowed"`
	Answer       struct {
		Status   int             `json:"status"`
		Code     string          `json:"code"`
		Body     json.RawMessage `json:"body"`
		Rules    json.RawMessage `json:"rules"`
		Revision string          `json:"revision"`
	} `json:"answer"`
}

type optInScenario struct {
	ID       string `json:"id"`
	Receiver string `json:"receiver"`
	Cache    string `json:"cache"`
	Manual   []struct {
		Principal string `json:"service_principal"`
		Operation string `json:"operation"`
		TeamID    string `json:"team_id"`
	} `json:"manual"`
	Steps []optInStep `json:"steps"`
}

// optInVectors is contract-tests/delegation_opt_in_v1.json of Proto.
type optInVectors struct {
	Operations      map[string][]string        `json:"operations"`
	NeverOperations []string                   `json:"never_operations"`
	Directories     map[string]json.RawMessage `json:"directories"`
	Checkpoints     map[string]json.RawMessage `json:"checkpoints"`
	Scenarios       []optInScenario            `json:"scenarios"`
}

// loadOptInVectors reads the vectors with Flow's operations in place of
// Combine's, for which most of the scenarios are written.
func loadOptInVectors(t *testing.T) optInVectors {
	t.Helper()
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "delegation_opt_in_v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v, orig optInVectors
	if err := errors.Join(json.Unmarshal(raw, &orig), json.Unmarshal([]byte(strings.NewReplacer(
		"combine:delegate:repo-create", opCreate, "combine:delegate:repo-preview", opCleanup,
		opCreate, "combine:delegate:repo-create",
	).Replace(string(raw))), &v)); err != nil {
		t.Fatal(err)
	}
	if len(v.Scenarios) == 0 || len(v.Directories) == 0 || len(orig.NeverOperations) == 0 {
		t.Fatal("no vectors")
	}
	v.Operations, v.NeverOperations = orig.Operations, orig.NeverOperations
	return v
}

// optInStore runs before once, right before the next transaction of the grants.
type optInStore struct {
	domain.Store
	before func() error
}

func (s *optInStore) hook() error {
	f := s.before
	s.before = nil
	if f == nil {
		return nil
	}
	return f()
}

func (s *optInStore) ChangeSetupGrantRules(ctx context.Context, in domain.SetupGrantRuleChange) (string, *domain.AuditEvent, error) {
	if err := s.hook(); err != nil {
		return "", nil, err
	}
	return s.Store.ChangeSetupGrantRules(ctx, in)
}

func (s *optInStore) IssueSetupGrant(ctx context.Context, in domain.SetupGrantIssue) (domain.SetupGrantState, bool, error) {
	if err := s.hook(); err != nil {
		return 0, false, err
	}
	return s.Store.IssueSetupGrant(ctx, in)
}

func (s *optInStore) SuspendSetupGrantRule(ctx context.Context, in domain.SetupGrantSuspend) (bool, error) {
	if err := s.hook(); err != nil {
		return false, err
	}
	return s.Store.SuspendSetupGrantRule(ctx, in)
}

// optInFlow is a Flow whose Hive answers as the vectors say.
type optInFlow struct {
	t      *testing.T
	v      optInVectors
	store  *optInStore
	policy *changingPolicy
	manual []string // rules
	authz  *AuthzService
	mux    *http.ServeMux
	hive   *httptest.Server

	reads []optInRead // still to come
	known string      // the last directory
	// extra counts the reads that the vectors don't list. Flow keeps no directory:
	// it checks the person and the project against Hive's current one on every call.
	extra int
}

func newOptInFlow(t *testing.T, v optInVectors, store domain.Store, directory string) *optInFlow {
	t.Helper()
	f := &optInFlow{t: t, v: v, store: &optInStore{Store: store}, policy: &changingPolicy{}, known: directory}
	f.hive = httptest.NewServer(http.HandlerFunc(f.serveHive))
	t.Cleanup(f.hive.Close)
	f.setPolicy()
	f.restart()
	return f
}

func (f *optInFlow) setPolicy() {
	f.t.Helper()
	f.policy.p = mustPolicy(f.t, `{"flow": [`+strings.Join(append([]string{
		`{"project": "*", "principals": ["admin"], "capabilities": ["*"]}`,
		`{"project": "*", "principals": ["operator"], "capabilities": ["policy:operate", "policy:read"]}`,
		`{"project": "*", "principals": ["person-1"], "capabilities": ["project:provision"]}`,
	}, f.manual...), ",")+`]}`).p
}

func (f *optInFlow) allowByHand(service, operation, team string) {
	f.t.Helper()
	f.manual = append(f.manual, fmt.Sprintf(`{"project": "team:%s", "principals": [%q], "capabilities": [%q]}`, team, service, operation))
	f.setPolicy()
}

// restart starts Flow again on the same database.
func (f *optInFlow) restart() {
	f.t.Helper()
	teams, err := hive.NewTeamClient(svcclient.Config{BaseURL: f.hive.URL, Token: "tok"})
	if err != nil {
		f.t.Fatal(err)
	}
	f.authz = NewAuthzService(f.store, f.policy).WithTeamDirectory(teams).WithMainIssuer(testIssuer)
	names := newReservedNames([]string{"service-flow", "service-hive"})
	names.setDirectory(dirFunc(func(context.Context) ([]domain.Principal, error) {
		return []domain.Principal{{Kind: "agent", Principal: "agt-1", Username: "helper", Enabled: true}}, nil
	}))
	guard := delegationGuard{store: f.store, authz: f.authz, services: NewHoldControl(workflow.New(f.store, nil, evaluators.New()), f.authz, names)}
	f.mux = http.NewServeMux()
	registerSetupGrantRoutes(f.mux, f.store, f.authz)
	for path, operation := range map[string]string{"/create": opCreate, "/cleanup": opCleanup} {
		f.mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			req := &flowv1.ProvisionFlowProjectRequest{}
			guard.serve(w, r, operation, req, req.GetHiveProjectId, http.StatusOK, func(context.Context, string) (proto.Message, error) {
				return &flowv1.ProvisionFlowProjectResponse{}, nil
			})
		})
	}
}

func (f *optInFlow) serveHive(w http.ResponseWriter, r *http.Request) {
	checkpoint := r.URL.Path == hive.TeamsPath+"/history-checkpoint"
	next := optInRead{Directory: f.known}
	if len(f.reads) > 0 {
		next, f.reads = f.reads[0], f.reads[1:]
	} else if f.extra++; checkpoint {
		f.t.Errorf("unexpected read of %s", r.URL)
	}
	if checkpoint != (next.Seq != nil) || checkpoint && r.URL.Query().Get("seq") != fmt.Sprint(*next.Seq) {
		f.t.Errorf("read %s, want %+v", r.URL, next)
	}
	switch {
	case next.Unavailable:
		http.Error(w, "{}", http.StatusServiceUnavailable)
	case next.NotFound:
		http.Error(w, "{}", http.StatusNotFound)
	case checkpoint:
		_, _ = w.Write(f.v.Checkpoints[next.Checkpoint])
	default:
		f.known = next.Directory
		// The vectors leave the members out.
		var dir map[string]any
		if err := json.Unmarshal(f.v.Directories[next.Directory], &dir); err != nil {
			f.t.Errorf("directory %q: %v", next.Directory, err)
		}
		teams, _ := dir["teams"].([]any)
		for _, team := range teams {
			team.(map[string]any)["members"] = []map[string]any{{"kind": "user", "principal": "person-1", "username": "ann"}, {"kind": "user", "principal": "person-3", "username": "bea"}}
		}
		_ = json.NewEncoder(w).Encode(dir)
	}
}

func (f *optInFlow) send(id flowauth.Identity, method, path string, body []byte) (int, []byte) {
	r := httptest.NewRequest(method, path, strings.NewReader(string(body)))
	rr := httptest.NewRecorder()
	f.mux.ServeHTTP(rr, r.WithContext(flowauth.ContextWithIdentity(r.Context(), id)))
	return rr.Code, rr.Body.Bytes()
}

func optInAdmin(name string) flowauth.Identity {
	return flowauth.Identity{Issuer: testIssuer, Subject: name, Username: name, AuthMethod: "oidc"}
}

func (f *optInFlow) admin(method, path string, body []byte) (int, []byte) {
	return f.send(optInAdmin("admin"), method, setupGrantsPath+path, body)
}

func (f *optInFlow) call(caller, operation, team, project, person string) (int, []byte) {
	f.t.Helper()
	body, err := json.Marshal(map[string]any{"idempotency_key": "k", "hive_project_id": project, "context": map[string]any{
		"actor_issuer": testIssuer, "actor_subject": person, "team_id": team, "plan_id": "plan-1", "run_id": "run-1", "step_id": "s",
		// Never trusted.
		"operation": opCreate,
	}})
	if err != nil {
		f.t.Fatal(err)
	}
	path := map[string]string{opCreate: "/create", opCleanup: "/cleanup"}[operation]
	return f.send(flowauth.Identity{Subject: caller, Username: caller, AuthMethod: "mtls"}, http.MethodPost, path, body)
}

// withoutTimes removes what the bodies of the scenarios leave out.
func withoutTimes(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for _, k := range []string{"updated_at", "updated_by", "issued_at", "revoked_at", "revoked_by"} {
			delete(v, k)
		}
		for _, x := range v {
			withoutTimes(x)
		}
	case []any:
		for _, x := range v {
			withoutTimes(x)
		}
	}
	return v
}

func (f *optInFlow) sameBody(where string, got, want []byte) {
	f.t.Helper()
	var a, b any
	if err := errors.Join(json.Unmarshal(got, &a), json.Unmarshal(want, &b)); err != nil {
		f.t.Fatalf("%s: %v in %s", where, err, got)
	}
	// The operations of Flow sort in another order than those they stand for.
	// TestSetupGrantPages checks the order.
	for _, v := range []any{a, b} {
		if m, ok := v.(map[string]any); ok {
			if grants, ok := m["grants"].([]any); ok {
				withoutTimes(grants)
				slices.SortFunc(grants, func(x, y any) int { return strings.Compare(fmt.Sprint(x), fmt.Sprint(y)) })
			}
		}
	}
	if !reflect.DeepEqual(withoutTimes(a), b) {
		f.t.Errorf("%s:\n got %s\nwant %s", where, got, want)
	}
}

// foreign reports whether the step uses an operation that Flow doesn't have.
func (s optInStep) foreign() bool {
	return s.Do == "call" && s.Operation != opCreate && s.Operation != opCleanup
}

func (f *optInFlow) run(steps []optInStep) {
	f.t.Helper()
	for i, s := range steps {
		if s.foreign() {
			continue
		}
		where := fmt.Sprintf("step %d (%s %s)", i+1, s.Do, s.TeamID)
		outer, outerExtra := f.reads, f.extra
		f.reads, f.extra = s.Hive, 0
		if s.BeforeCommit != nil || s.CommitFails {
			f.store.before = func() error {
				f.run(s.BeforeCommit)
				if s.CommitFails {
					return errors.New("the commit failed")
				}
				return nil
			}
		}
		id := optInAdmin("admin")
		if s.PolicyAdmin != nil && !*s.PolicyAdmin {
			id = optInAdmin("person-1")
		}
		post := func(path string) (int, []byte) { return f.send(id, http.MethodPost, setupGrantsPath+path, s.Request) }
		var status int
		var body []byte
		switch s.Do {
		case "enable":
			status, body = post("/rules/enable")
		case "disable":
			status, body = post("/rules/disable")
		case "revoke":
			status, body = post("/grants/revoke")
		case "bulk_revoke":
			status, body = post("/grants/bulk-revoke")
		case "list_grants":
			var fields map[string]any
			if err := json.Unmarshal(s.Request, &fields); err != nil {
				f.t.Fatal(err)
			}
			q := url.Values{}
			for k, v := range fields {
				q.Set(k, fmt.Sprint(v))
			}
			status, body = f.admin(http.MethodGet, "/grants?"+q.Encode(), nil)
		case "list_rules":
			status, body = f.admin(http.MethodGet, "/rules", nil)
			var got struct {
				Rules    json.RawMessage `json:"rules"`
				Revision string          `json:"revision"`
			}
			if err := json.Unmarshal(body, &got); err != nil {
				f.t.Fatalf("%s: %s", where, body)
			}
			if got.Rules == nil {
				got.Rules = json.RawMessage("[]")
			}
			f.sameBody(where, got.Rules, s.Answer.Rules)
			if got.Revision != s.Answer.Revision {
				f.t.Errorf("%s: revision %s, want %s", where, got.Revision, s.Answer.Revision)
			}
		case "call":
			person := "person-1"
			if s.ActorAllowed != nil && !*s.ActorAllowed {
				person = "person-3"
			}
			path, err := f.store.HasSetupGrantPath(f.t.Context(), s.Caller, s.Operation)
			if err != nil {
				f.t.Fatal(err)
			}
			path = path || f.authz.delegatesSomewhere(flowauth.Identity{Subject: s.Caller}, s.Operation)
			status, body = f.call(s.Caller, s.Operation, s.TeamID, s.ProjectID, person)
			if !path && f.extra > 0 {
				f.t.Errorf("%s: Hive was asked for a caller without any grant", where)
			}
		case "grant_by_hand":
			f.allowByHand(s.Principal, s.Operation, s.TeamID)
			status = s.Answer.Status
		case "restart":
			f.restart()
			status = s.Answer.Status
		default:
			f.t.Fatalf("%s: unknown step", where)
		}
		if s.Do != "call" && f.extra > 0 {
			f.t.Errorf("%s: %d reads of Hive too many", where, f.extra)
		}
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(body, &refusal)
		if status != s.Answer.Status || refusal.Code != s.Answer.Code {
			f.t.Errorf("%s: %d %s, want %d %s", where, status, body, s.Answer.Status, s.Answer.Code)
		}
		if len(f.reads) > 0 {
			f.t.Errorf("%s: %d reads of Hive are missing", where, len(f.reads))
		}
		if s.Answer.Body != nil {
			f.sameBody(where, body, s.Answer.Body)
		}
		f.reads, f.extra = outer, outerExtra
	}
}

func (f *optInFlow) scenario(s optInScenario) {
	f.t.Helper()
	for _, m := range s.Manual {
		f.allowByHand(m.Principal, m.Operation, m.TeamID)
	}
	f.run(s.Steps)
}

// TestDelegationOptInScenarios runs every scenario of the contract that isn't
// Hive's own against the routes, Hive's client and both databases.
func TestDelegationOptInScenarios(t *testing.T) {
	v := loadOptInVectors(t)
	onBothDatabases(t, func(t *testing.T, store domain.Store, driver, dsn string) {
		db, err := sql.Open(driver, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		ran := 0
		for _, s := range v.Scenarios {
			if s.Receiver == "hive" {
				continue // Hive reads its own database, where an unknown team is no reason to wait
			}
			ran++
			// Every scenario starts without rules. A new Postgres database for each
			// takes seconds.
			for _, q := range []string{`DELETE FROM setup_grant_requests`, `DELETE FROM setup_grants`, `DELETE FROM setup_grant_rules`, `UPDATE setup_grant_state SET revision = 0`} {
				if _, err := db.ExecContext(t.Context(), q); err != nil {
					t.Fatal(err)
				}
			}
			t.Run(s.ID, func(t *testing.T) { newOptInFlow(t, v, store, s.Cache).scenario(s) })
		}
		if ran < 41 {
			t.Errorf("only %d scenarios", ran)
		}
	})
}

// TestDisableAutoSetupKeepsIssuedGrants: turning automatic setup grants off stops
// new grants only. Those that were issued stay visible and keep working, also after
// a restart, until an administrator revokes them, one at a time or in bulk. A retry
// never brings them back, and permissions given by hand never change.
func TestDisableAutoSetupKeepsIssuedGrants(t *testing.T) {
	v := loadOptInVectors(t)
	for _, bulk := range []bool{false, true} {
		t.Run(map[bool]string{false: "one at a time", true: "in bulk"}[bulk], func(t *testing.T) {
			onBothStores(t, func(t *testing.T, store domain.Store) {
				f := newOptInFlow(t, v, store, "at-3")
				f.allowByHand("service-flow", opCreate, "team_1")
				f.allowByHand("service-flow", opCreate, "team_5")
				admin := func(path, body string) {
					t.Helper()
					if status, answer := f.admin(http.MethodPost, path, []byte(body)); status != 200 {
						t.Fatalf("%s: %d %s", path, status, answer)
					}
				}
				call := func(what, team string, want int) {
					t.Helper()
					if status, body := f.call("service-flow", opCreate, team, "", "person-1"); status != want {
						t.Errorf("%s: %s: %d %s, want %d", what, team, status, body, want)
					}
				}
				shown := func(what, query string, want ...string) {
					t.Helper()
					_, body := f.admin(http.MethodGet, "/grants"+query, nil)
					var list struct{ Grants []map[string]any }
					if err := json.Unmarshal(body, &list); err != nil {
						t.Fatal(err)
					}
					var got []string
					for _, g := range list.Grants {
						got = append(got, fmt.Sprint(g["team_id"]))
					}
					if !slices.Equal(got, want) {
						t.Errorf("%s: grants for %v, want %v", what, got, want)
					}
				}
				byHand := func(what string) {
					t.Helper()
					call(what+", by hand", "team_1", 200)
					call(what+", by hand", "team_5", 200)
				}
				names := `"service_principal": "service-flow", "operations": ["` + opCreate + `"]`

				call("before the opt-in", "team_2", 403)
				admin("/rules/enable", `{"idempotency_key": "on", "base_revision": "0", `+names+`}`)
				f.known = "at-7"
				call("on", "team_4", 200)
				call("on", "team_6", 200)
				call("on, created before", "team_2", 403)
				admin("/rules/disable", `{"idempotency_key": "off", `+names+`}`)
				for _, what := range []string{"off", "off, after a restart"} {
					call(what, "team_4", 200)
					call(what, "team_6", 200)
					call(what+", new team", "team_7", 403)
					shown(what, "", "team_4", "team_6")
					byHand(what)
					f.restart()
				}

				if bulk {
					admin("/grants/bulk-revoke", `{"all_teams": true, `+names+`}`)
				} else {
					admin("/grants/revoke", `{"service_principal": "service-flow", "operation": "`+opCreate+`", "team_id": "team_4"}`)
					call("the other one was not revoked", "team_6", 200)
					admin("/grants/revoke", `{"service_principal": "service-flow", "operation": "`+opCreate+`", "team_id": "team_6"}`)
				}
				gone := func(what string) {
					t.Helper()
					for range 2 {
						call(what, "team_4", 403)
						call(what, "team_6", 403)
					}
					shown(what, "")
					shown(what, "?include_revoked=true", "team_4", "team_6")
					byHand(what)
				}
				gone("revoked")
				f.restart()
				gone("revoked, after a restart")
				// Also not with an older cutoff that covers both teams.
				f.known = "at-3"
				admin("/rules/enable", `{"idempotency_key": "on again", "base_revision": "2", `+names+`}`)
				f.known = "at-7"
				call("on again, new team", "team_7", 200)
				for range 2 {
					call("on again, revoked", "team_4", 403)
					call("on again, revoked", "team_6", 403)
				}
				byHand("on again")
			})
		})
	}
}

// TestTeamMissingOnGrantRetry: a team is created while Flow checks a new grant, so
// Flow reads Hive's directory again, and the team that needs the grant is gone from
// it. The earlier directory is out of date: Flow answers 503, issues nothing from it
// and leaves the opt-in on.
func TestTeamMissingOnGrantRetry(t *testing.T) {
	v := loadOptInVectors(t)
	// The directory after team_4 was deleted too. The history keeps its digest.
	const without = "at-5-without-team-4"
	var dir map[string]any
	if err := json.Unmarshal(v.Directories["at-5-boundary-deleted"], &dir); err != nil {
		t.Fatal(err)
	}
	teams, _ := dir["teams"].([]any)
	left := slices.DeleteFunc(slices.Clone(teams), func(x any) bool { return x.(map[string]any)["id"] == "team_4" })
	if len(left) != len(teams)-1 {
		t.Fatalf("team_4 is not once in %v", teams)
	}
	dir["teams"], dir["team_count"] = left, len(left)
	raw, err := json.Marshal(dir)
	if err != nil {
		t.Fatal(err)
	}
	v.Directories[without] = raw

	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newOptInFlow(t, v, store, "at-3")
		if status, body := f.admin(http.MethodPost, "/rules/enable", []byte(`{"idempotency_key": "on", "base_revision": "0", "service_principal": "service-flow", "operations": ["`+opCreate+`"]}`)); status != 200 {
			t.Fatalf("%d %s", status, body)
		}
		cutoff := uint64(3)
		call := func(what, team string, want int, reads ...optInRead) {
			t.Helper()
			f.reads, f.extra = reads, 0
			status, body := f.call("service-flow", opCreate, team, "", "person-1")
			var refusal struct{ Code, Message string }
			_ = json.Unmarshal(body, &refusal)
			// Not the 503 for a directory that can't be read.
			missing := refusal.Code == "PROVISIONING_ERROR_CODE_UNAVAILABLE" && strings.Contains(refusal.Message, "doesn't have the team")
			if status != want || want == 503 && !missing {
				t.Errorf("%s: %d %s, want %d", what, status, body, want)
			}
			if len(f.reads) > 0 || f.extra > 0 {
				t.Errorf("%s: %d reads of Hive are missing, %d too many", what, len(f.reads), f.extra)
			}
		}
		untouched := func(what string) {
			t.Helper()
			grants, err := store.ListSetupGrants(t.Context(), domain.SetupGrantFilter{IncludeRevoked: true, Limit: 10})
			if err != nil || len(grants) != 0 {
				t.Errorf("%s: grants %+v, %v", what, grants, err)
			}
			rule, err := store.GetSetupGrantRule(t.Context(), "service-flow", opCreate)
			if err != nil {
				t.Fatal(err)
			}
			if rule.State != domain.SetupGrantRuleEnabled || rule.Suspension != 0 || rule.Cutoff.Seq != cutoff {
				t.Errorf("%s: rule %+v", what, rule)
			}
		}

		// Fails if anything tries to issue a grant or to suspend the rule.
		f.store.before = func() error {
			t.Error("Flow changed the setup grants")
			return nil
		}
		call("gone on the second read", "team_4", 503,
			optInRead{Directory: "at-4-boundary-deleted"}, optInRead{Seq: &cutoff, Checkpoint: "3-of-5"}, optInRead{Directory: without})
		untouched("gone on the second read")
		call("retry", "team_4", 503, optInRead{Directory: without}, optInRead{Directory: without})
		untouched("retry")

		// The opt-in still works for a team that is there.
		f.store.before = nil
		call("another team", "team_5", 200, optInRead{Directory: without}, optInRead{Seq: &cutoff, Checkpoint: "3-of-5"})
	})
}

// Only Flow's two operations can be opted in to, each on its own.
func TestSetupGrantOperations(t *testing.T) {
	v := loadOptInVectors(t)
	if got := policy.ProvisioningOperations(); !slices.Equal(got, v.Operations["flow"]) {
		t.Errorf("operations %q, want %q", got, v.Operations["flow"])
	}
	refused := slices.Clone(v.NeverOperations)
	for receiver, operations := range v.Operations {
		if receiver != "flow" {
			refused = append(refused, operations...)
		}
	}
	for _, op := range refused {
		if checkSetupGrantNames("service-flow", []string{opCreate, op}) == nil {
			t.Errorf("%q was accepted", op)
		}
	}
	for _, name := range []string{"", "*", "service-*", "group:services", "team:ops", " service-flow", "a b"} {
		if checkSetupGrantNames(name, []string{opCreate}) == nil {
			t.Errorf("service %q was accepted", name)
		}
	}
}

// Setup grants belong to admins (policy:operate): nobody else sees or changes
// them, and nobody does without a policy.
func TestSetupGrantAccess(t *testing.T) {
	v := loadOptInVectors(t)
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newOptInFlow(t, v, store, "at-3")
		routes := map[string]string{"/rules": "GET", "/grants": "GET", "/rules/enable": "POST", "/rules/disable": "POST", "/grants/revoke": "POST", "/grants/bulk-revoke": "POST"}
		external, limited := optInAdmin("admin"), optInAdmin("admin")
		external.External, limited.RestrictedScope = true, "orbit"
		check := func(what string, ids ...flowauth.Identity) {
			t.Helper()
			for path, method := range routes {
				for _, id := range ids {
					if status, body := f.send(id, method, setupGrantsPath+path, []byte(`{}`)); status != http.StatusForbidden {
						t.Errorf("%s: %s %s: %d %s", what, id.Subject, path, status, body)
					}
				}
			}
		}
		check("others", flowauth.Identity{}, optInAdmin("person-1"), external, limited, flowauth.Identity{Subject: "service-flow", Username: "service-flow", AuthMethod: "mtls"})
		if f.extra != 0 {
			t.Errorf("Hive was asked %d times", f.extra)
		}
		for path, method := range map[string]string{"/rules": "GET", "/grants": "GET"} {
			if status, body := f.send(optInAdmin("operator"), method, setupGrantsPath+path, nil); status != http.StatusOK {
				t.Errorf("admin: %s: %d %s", path, status, body)
			}
		}
		if status, body := f.send(optInAdmin("operator"), "POST", setupGrantsPath+"/rules/enable", []byte(`{"idempotency_key": "on", "base_revision": "0", "service_principal": "service-flow", "operations": ["`+opCreate+`"]}`)); status != http.StatusOK {
			t.Errorf("admin enables: %d %s", status, body)
		}
		f.policy.p = nil
		check("no policy", optInAdmin("admin"))
	})
}

// The list is paged, and a page token isn't trusted.
func TestSetupGrantPages(t *testing.T) {
	v := loadOptInVectors(t)
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newOptInFlow(t, v, store, "empty")
		if status, body := f.admin("POST", "/rules/enable", []byte(`{"idempotency_key": "on", "base_revision": "0", "service_principal": "service-flow", "operations": ["`+opCreate+`", "`+opCleanup+`"]}`)); status != 200 {
			t.Fatalf("%d %s", status, body)
		}
		f.known = "at-3"
		cp := optInRead{Seq: new(uint64), Checkpoint: "0-of-3"}
		var want []string
		for _, op := range []string{opCleanup, opCreate} {
			for _, team := range []string{"team_1", "team_2", "team_3"} {
				f.reads = []optInRead{{Directory: "at-3"}, cp}
				if status, body := f.call("service-flow", op, team, "", "person-1"); status != 200 {
					t.Fatalf("%d %s", status, body)
				}
				want = append(want, op+" "+team)
			}
		}
		var got []string
		token := ""
		for range 10 {
			status, body := f.admin("GET", "/grants?limit=2&page_token="+token, nil)
			var page struct {
				Grants []struct{ Operation, Team_ID string }
				Next   string `json:"next_page_token"`
			}
			if err := json.Unmarshal(body, &page); err != nil || status != 200 || len(page.Grants) != 2 {
				t.Fatalf("%d %s", status, body)
			}
			for _, g := range page.Grants {
				got = append(got, g.Operation+" "+g.Team_ID)
			}
			if token = page.Next; token == "" {
				break
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("pages %q, want %q", got, want)
		}
		for _, q := range []string{"page_token=x", "page_token=bnVsbA", "limit=-1", "include_revoked=maybe", "operation=*"} {
			if status, body := f.admin("GET", "/grants?"+q, nil); status != 400 {
				t.Errorf("%s: %d %s", q, status, body)
			}
		}
		// Who did what is audited.
		events, err := store.ListAuditEventsFiltered(t.Context(), domain.AuditFilter{})
		if err != nil {
			t.Fatal(err)
		}
		count := map[domain.AuditEventType]int{}
		for _, e := range events {
			count[e.Type]++
		}
		if count[domain.AuditEventSetupGrantsEnabled] != 1 || count[domain.AuditEventSetupGrantIssued] != 6 {
			t.Errorf("audit events %v", count)
		}
	})
}

// Enabling asks Hive for a whole new answer, not whether an earlier one holds.
func TestSetupGrantCutoffIsFresh(t *testing.T) {
	v := loadOptInVectors(t)
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newOptInFlow(t, v, store, "at-3")
		var asked []string
		inner := f.hive.Config.Handler
		f.hive.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked = append(asked, r.Header.Get("If-None-Match"))
			inner.ServeHTTP(w, r)
		})
		if _, err := f.authz.readDirectory(t.Context(), false); err != nil { // now there is an earlier one
			t.Fatal(err)
		}
		if status, body := f.admin("POST", "/rules/enable", []byte(`{"idempotency_key": "on", "base_revision": "0", "service_principal": "service-flow", "operations": ["`+opCreate+`"]}`)); status != 200 {
			t.Fatalf("%d %s", status, body)
		}
		if !slices.Equal(asked, []string{"", ""}) {
			t.Errorf("If-None-Match %q", asked)
		}
	})
}

// The audit log says who changed what and why, and nothing that only Flow and Hive
// need: no digests and no idempotency keys.
func TestSetupGrantAudit(t *testing.T) {
	v := loadOptInVectors(t)
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newOptInFlow(t, v, store, "at-3")
		names := `"service_principal": "service-flow", "operations": ["` + opCreate + `"]`
		post := func(path, body string) {
			t.Helper()
			if status, answer := f.admin("POST", path, []byte(body)); status != 200 {
				t.Fatalf("%s: %d %s", path, status, answer)
			}
		}
		post("/rules/enable", `{"idempotency_key": "secret-key", "base_revision": "0", "note": "why on", `+names+`}`)
		f.known = "at-7"
		for _, team := range []string{"team_4", "team_6"} {
			if status, body := f.call("service-flow", opCreate, team, "", "person-1"); status != 200 {
				t.Fatalf("%s: %d %s", team, status, body)
			}
		}
		post("/rules/disable", `{"idempotency_key": "secret-key-2", "note": "why off", `+names+`}`)
		post("/grants/revoke", `{"service_principal": "service-flow", "operation": "`+opCreate+`", "team_id": "team_4", "note": "why one"}`)
		post("/grants/bulk-revoke", `{"all_teams": true, "note": "why all", `+names+`}`)
		post("/grants/bulk-revoke", `{"all_teams": true, "note": "changes nothing", `+names+`}`)

		events, err := store.ListAuditEventsFiltered(t.Context(), domain.AuditFilter{})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range events {
			var p struct {
				Note   string
				By     string
				Grants []struct {
					Team string `json:"team_id"`
				}
			}
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(e.Payload), "digest") || strings.Contains(string(e.Payload), "secret-key") {
				t.Errorf("%s has too much: %s", e.Type, e.Payload)
			}
			if e.Type == domain.AuditEventSetupGrantIssued {
				continue
			}
			if p.By == "" || e.AgentID == "" {
				t.Errorf("%s doesn't say who: %s", e.Type, e.Payload)
			}
			line := string(e.Type) + ": " + p.Note
			for _, g := range p.Grants {
				line += " " + g.Team
			}
			got = append(got, line)
		}
		slices.Sort(got)
		if want := []string{"setup_grants_disabled: why off", "setup_grants_enabled: why on", "setup_grants_revoked: why all team_6", "setup_grants_revoked: why one team_4"}; !slices.Equal(got, want) {
			t.Errorf("audited %q, want %q", got, want)
		}
	})
}
