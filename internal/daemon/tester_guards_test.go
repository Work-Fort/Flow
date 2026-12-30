// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/media"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

type staticPolicy struct{ p *policy.Policy }

func (f staticPolicy) Current() *policy.Policy { return f.p }

func mustPolicy(t *testing.T, src string) staticPolicy {
	t.Helper()
	p, err := policy.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return staticPolicy{p}
}

type fixedDirectory struct {
	list []domain.Principal
	err  error
}

func (d fixedDirectory) ListPrincipals(context.Context) ([]domain.Principal, error) {
	return d.list, d.err
}

func TestAuthorizeGateResponder(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_ = store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc", Name: "v"})
	if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl", Name: "t", Version: 1}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"flow", "hive"} {
		if err := store.CreateProject(ctx, &domain.Project{ID: "prj_" + n, Name: n, ChannelName: "#" + n, VocabularyID: "voc"}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_" + n, TemplateID: "tpl", TemplateVersion: 1, Name: n, ProjectID: "prj_" + n}); err != nil {
			t.Fatal(err)
		}
	}
	pol := mustPolicy(t, `{"groups": {"devs": ["dev"]}, "flow": [
		{"project": "flow", "principals": ["kaz", "group:devs", "sub-ann", "sub-off", "sub-two", "pre*"], "capabilities": ["work_item:write"]},
		{"project": "flow", "principals": ["reader"], "capabilities": ["work_item:read"]}]}`)
	dir := fixedDirectory{list: []domain.Principal{
		{Kind: "user", Principal: "sub-ann", Username: "ann", Enabled: true},
		{Kind: "user", Principal: "sub-off", Username: "off"},
		{Kind: "user", Principal: "sub-two", Username: "two", Enabled: true},
		{Kind: "user", Principal: "sub-2", Username: "two", Enabled: true},
	}}
	authz := NewAuthzService(store, pol, "boss")
	for _, c := range []struct {
		handle, instance string
		want             bool
	}{
		{"kaz", "ins_flow", true}, {"dev", "ins_flow", true}, {"ann", "ins_flow", true}, {"boss", "ins_hive", true},
		{"kaz", "ins_hive", false}, {"kaz", "ins_gone", false}, {"reader", "ins_flow", false},
		// Never by a stripped or otherwise changed form.
		{"t-kaz", "ins_flow", false}, {"Kaz", "ins_flow", false}, {" kaz", "ins_flow", false}, {"tester:kaz", "ins_flow", false},
		{"off", "ins_flow", false}, {"two", "ins_flow", false},
		// People choose their handles, so prefix rules do not match them.
		{"pre-x", "ins_flow", false}, {"", "ins_flow", false},
	} {
		err := authz.AuthorizeGateResponder(ctx, dir, c.handle, c.instance)
		if (err == nil) != c.want || (err != nil && !errors.Is(err, domain.ErrPermissionDenied)) {
			t.Errorf("%q on %s = %v, want allowed %v", c.handle, c.instance, err, c.want)
		}
	}
	// Without the directory only rules by username apply.
	down := fixedDirectory{err: errors.New("down")}
	if err := authz.AuthorizeGateResponder(ctx, down, "kaz", "ins_flow"); err != nil {
		t.Errorf("kaz without hive: %v", err)
	}
	if err := authz.AuthorizeGateResponder(ctx, down, "ann", "ins_flow"); err == nil {
		t.Error("ann passed without hive")
	}
	if err := NewAuthzService(store, nil).AuthorizeGateResponder(ctx, nil, "anyone", "ins_flow"); err != nil {
		t.Errorf("without a policy: %v", err)
	}
	if err := NewAuthzService(store, nil).WithRequirePolicy(true).AuthorizeGateResponder(ctx, nil, "anyone", "ins_flow"); err == nil {
		t.Error("allowed although a policy is required")
	}
}

// headerIdentity signs callers in by an X-User header; "x-" marks an outside
// issuer.
func headerIdentity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := r.Header.Get("X-User"); u != "" {
			r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), flowauth.Identity{Subject: u, Username: u, External: strings.HasPrefix(u, "x-")}))
		}
		next.ServeHTTP(w, r)
	})
}

// Flow copies a Sharkfin attachment only for a person who may read it there and
// may write to the item. Neither replaces the other.
func TestSharkfinAttachmentCopies(t *testing.T) {
	const iss, otherIss = "https://id.example.com", "https://testers.example.org"
	person := func(issuer, sub, username string) flowauth.Identity {
		return flowauth.Identity{Issuer: issuer, Subject: sub, Username: username, AuthMethod: "oidc"}
	}
	tester := person(otherIss, "tester:100", "x-tester")
	tester.External = true
	collider := person(otherIss, "tester:100", "dana")
	collider.External = true
	key := flowauth.Identity{Subject: "100", Username: "dana", AuthMethod: "key"}
	cert := flowauth.Identity{Subject: "dana", Username: "dana", AuthMethod: "mtls"}
	dana, eve, reader := person(iss, "100", "dana"), person(iss, "200", "eve"), person(iss, "300", "reader")

	const attach, card = "/v1/items/wi_m/attachments", "/v1/items/wi_m/gate-card"
	copies := map[string]string{
		attach: `{"sharkfin_attachment_id":"%s"}`,
		card:   `{"attachment_ids":["%s"]}`,
	}
	const option = `{"options":[{"label":"A","action":"approve","attachment_id":"%s"}]}`
	for _, c := range []struct {
		name  string
		who   flowauth.Identity
		id    string
		down  bool
		want  int
		asked string // whom Flow asked about; empty when it must not ask
	}{
		{"may read and write", dana, "att_sf", false, http.StatusCreated, iss + " 100"},
		{"may write, not read", eve, "att_sf", false, http.StatusForbidden, iss + " 200"},
		{"may read, not write", reader, "att_sf", false, http.StatusForbidden, ""},
		{"unknown attachment", dana, "att_gone", false, http.StatusForbidden, iss + " 100"},
		{"check unavailable", dana, "att_sf", true, http.StatusServiceUnavailable, iss + " 100"},
		{"tester", tester, "att_sf", false, http.StatusForbidden, ""},
		{"tester with an internal username", collider, "att_sf", false, http.StatusForbidden, ""},
		{"API key", key, "att_sf", false, http.StatusForbidden, ""},
		{"client certificate", cert, "att_sf", false, http.StatusForbidden, ""},
	} {
		for path, body := range map[string]string{attach: copies[attach], card: copies[card], card + "?option": option} {
			t.Run(c.name+path, func(t *testing.T) {
				e := newMediaEnv(t) // seeds the store
				// The tester could read it: Flow refuses testers regardless.
				e.sf.readers = []string{iss + " 100", iss + " 300", otherIss + " 100", otherIss + " tester:100"}
				e.sf.checkDown = c.down
				fs, err := media.NewFSStore(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				signer, err := media.NewSigner([]byte("secret"))
				if err != nil {
					t.Fatal(err)
				}
				mux, _, _, _, _, err := buildMux(ServerConfig{
					Evaluators: evaluators.New(),
					Store:      e.store, Health: NewHealthService(),
					Policy: mustPolicy(t, `{"flow": [
						{"project": "*", "principals": ["x-tester", "tester:100", "dana", "eve"], "capabilities": ["work_item:write", "work_item:read"]},
						{"project": "*", "principals": ["reader"], "capabilities": ["work_item:read"]}]}`),
					Sharkfin: sharkfininfra.New(newTestServer(t, e.sf), "sfk_test"),
					Media:    workflow.MediaConfig{Store: fs, Signer: signer, MaxUploadBytes: 1 << 20},
				})
				if err != nil {
					t.Fatal(err)
				}
				post := func(path, contentType, body string) *httptest.ResponseRecorder {
					r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
					r.Header.Set("Content-Type", contentType)
					w := httptest.NewRecorder()
					mux.ServeHTTP(w, r.WithContext(flowauth.ContextWithIdentity(r.Context(), c.who)))
					return w
				}
				w := post(strings.TrimSuffix(path, "?option"), "application/json", fmt.Sprintf(body, c.id))
				if w.Code != c.want {
					t.Fatalf("status = %d %s, want %d", w.Code, w.Body, c.want)
				}
				e.sf.mu.Lock()
				checks, downloaded := slices.Compact(slices.Clone(e.sf.checks)), e.sf.downloaded
				e.sf.mu.Unlock()
				if c.asked == "" && len(checks) != 0 || c.asked != "" && !slices.Equal(checks, []string{c.asked}) {
					t.Errorf("asked about %v, want %q", checks, c.asked)
				}
				atts, err := e.store.ListWorkItemAttachments(t.Context(), "wi_m")
				if err != nil {
					t.Fatal(err)
				}
				if c.want == http.StatusCreated {
					if downloaded != 1 || path == attach && (len(atts) != 1 || atts[0].SharkfinAttachmentID != "att_sf" || atts[0].CreatedBy != "dana") {
						t.Fatalf("%d downloads, attachments = %+v", downloaded, atts)
					}
					return
				}
				if downloaded != 0 || len(atts) != 0 {
					t.Fatalf("%d downloads, attachments = %+v", downloaded, atts)
				}
				if strings.Contains(w.Body.String(), "frame.png") || strings.Contains(w.Body.String(), "hidden") {
					t.Errorf("answer tells about the attachment: %s", w.Body)
				}
				// Uploading a file of one's own takes only the item's capability.
				if c.who.Username != "reader" {
					if w := post(attach+"?filename=a.txt", "text/plain", "mine"); w.Code != http.StatusCreated {
						t.Errorf("upload = %d %s", w.Code, w.Body)
					}
				}
			})
		}
	}
}

func TestTokenPerson(t *testing.T) {
	id := flowauth.Identity{Issuer: "https://id.example.com/", Subject: " 1|a ", Username: "dana", AuthMethod: "oidc"}
	with := func(change func(*flowauth.Identity)) context.Context {
		c := id
		change(&c)
		return flowauth.ContextWithIdentity(context.Background(), c)
	}
	if got := tokenPerson(with(func(*flowauth.Identity) {})); got != (domain.TokenPerson{Issuer: id.Issuer, Subject: id.Subject}) {
		t.Errorf("person = %+v, want the exact claims", got)
	}
	for name, ctx := range map[string]context.Context{
		"nobody":          context.Background(),
		"key":             with(func(i *flowauth.Identity) { i.AuthMethod = "key" }),
		"certificate":     with(func(i *flowauth.Identity) { i.AuthMethod = "mtls" }),
		"outside account": with(func(i *flowauth.Identity) { i.External = true }),
		"refs only":       with(func(i *flowauth.Identity) { i.RestrictedScope = flowauth.RestrictedScopeRefs }),
		"agents' issuer":  with(func(i *flowauth.Identity) { i.Issuer = flowauth.AgentIssuer }),
	} {
		if got := tokenPerson(ctx); got != (domain.TokenPerson{}) {
			t.Errorf("%s: person = %+v", name, got)
		}
	}
}

func TestRequirePolicy(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	mgr, err := policy.NewManager(ctx, store, nil, []string{"boss"})
	if err != nil {
		t.Fatal(err)
	}
	authz := NewAuthzService(store, mgr, mgr.BootstrapAdmins()...).WithRequirePolicy(true)
	mux := http.NewServeMux()
	registerUIRoutes(mux, fstest.MapFS{"remoteEntry.js": &fstest.MapFile{Data: []byte("x")}}, "v1", false, authz, nil)
	mux.HandleFunc("GET /own", func(http.ResponseWriter, *http.Request) {})
	h := headerIdentity(authz.denyWithoutPolicy(mux))
	get := func(user, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-User", user)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	uiHealth := func(status string, active bool) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ui/health", nil))
		var got struct {
			Status   string `json:"status"`
			Metadata struct {
				PolicyRequired bool     `json:"policy_required"`
				PolicyActive   bool     `json:"policy_active"`
				Capabilities   []string `json:"capabilities"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got.Status != status ||
			!got.Metadata.PolicyRequired || got.Metadata.PolicyActive != active || !slices.Contains(got.Metadata.Capabilities, "report") {
			t.Fatalf("/ui/health = %d %s", w.Code, w.Body)
		}
	}

	uiHealth("degraded", false)
	if r := policyCheck(authz)(ctx); r.Severity != SeverityWarning {
		t.Fatalf("health check = %+v", r)
	}
	// Also a route that asks for no capability is closed.
	if w := get("dev", "/own"); w.Code != http.StatusForbidden {
		t.Fatalf("dev = %d", w.Code)
	}
	if w := get("boss", "/own"); w.Code != http.StatusOK {
		t.Fatalf("bootstrap admin = %d", w.Code)
	}

	if _, err := mgr.Replace(ctx, policy.Change{Caller: policy.Caller{Offline: true}}, &policy.Policy{Flow: []policy.Rule{
		{Project: "*", Principals: []string{"dev"}, Capabilities: []string{"agent:read"}},
	}}); err != nil {
		t.Fatal(err)
	}
	uiHealth("ok", true)
	if r := policyCheck(authz)(ctx); r.Severity != SeverityOK {
		t.Fatalf("health check = %+v", r)
	}
	if w := get("dev", "/own"); w.Code != http.StatusOK {
		t.Fatalf("dev with a policy = %d", w.Code)
	}

	// No policy source and no bootstrap admin at all.
	none := NewAuthzService(store, nil)
	devCtx := flowauth.ContextWithIdentity(ctx, flowauth.Identity{Subject: "dev", Username: "dev"})
	if err := none.Authorize(devCtx, "project:read", policy.ProjectRef{}); err != nil {
		t.Fatalf("default changed: %v", err)
	}
	none.WithRequirePolicy(true)
	if none.Authorize(devCtx, "project:read", policy.ProjectRef{}) == nil || none.AuthorizeAnywhere(devCtx, "agent:read") == nil || !none.PolicyMissing() {
		t.Fatal("allowed although a policy is required")
	}
}

// A bootstrap admin entry in an additional issuer's namespace gives its people
// nothing, on any path that checks bootstrap admins.
func TestExternalCallersAreNeverBootstrapAdmins(t *testing.T) {
	ctx := context.Background()
	external := []flowauth.Namespace{{SubjectPrefix: "tester:", UsernamePrefix: "t-", GroupsPrefix: "tester:"}}
	service := func(pol policy.Provider) *AuthzService {
		return NewAuthzService(nil, pol, "boss", "t-boss", "tester:boss").WithExternalNamespaces(external)
	}
	boss := flowauth.Identity{Subject: "sub-boss", Username: "boss"}
	tester := flowauth.Identity{Subject: "tester:boss", Username: "t-boss", External: true}
	authz := service(mustPolicy(t, `{"flow": [{"project": "*", "principals": ["t-named"], "capabilities": ["work_item:write"]}]}`))
	required := service(nil).WithRequirePolicy(true)

	for _, c := range []struct {
		id   flowauth.Identity
		want bool
	}{{boss, true}, {tester, false}} {
		idCtx := flowauth.ContextWithIdentity(ctx, c.id)
		if err := authz.Authorize(idCtx, "project:read", policy.ProjectRef{}); (err == nil) != c.want {
			t.Errorf("Authorize %s = %v, want allowed %v", c.id.Username, err, c.want)
		}
		if err := authz.AuthorizeAnywhere(idCtx, "agent:read"); (err == nil) != c.want {
			t.Errorf("AuthorizeAnywhere %s = %v, want allowed %v", c.id.Username, err, c.want)
		}
		if err := authz.AuthorizeGateResponder(ctx, nil, c.id.Username, "ins"); (err == nil) != c.want {
			t.Errorf("AuthorizeGateResponder %s = %v, want allowed %v", c.id.Username, err, c.want)
		}
		w := httptest.NewRecorder()
		required.denyWithoutPolicy(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
			ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(idCtx))
		if (w.Code == http.StatusOK) != c.want {
			t.Errorf("denyWithoutPolicy %s = %d, want allowed %v", c.id.Username, w.Code, c.want)
		}
	}
	// A rule that names a tester still counts for their gate card answers.
	if err := authz.AuthorizeGateResponder(ctx, nil, "t-named", "ins"); err != nil {
		t.Errorf("AuthorizeGateResponder t-named: %v", err)
	}
}

// Whoever may only create items writes their fields too, so an outside account
// with work_item:create counts as one that writes items of the instance.
func TestExternalCallersCanWrite(t *testing.T) {
	external := []flowauth.Namespace{{SubjectPrefix: "tester:", UsernamePrefix: "t-", GroupsPrefix: "tester:"}}
	for _, c := range []struct {
		principal, capability string
		want                  bool
	}{
		{"t-bob", policy.CapWorkItemCreate, true},
		{"t-bob", policy.CapWorkItemWrite, true},
		{"t-bob", policy.CapWorkItemRead, false},
		{"dana", policy.CapWorkItemCreate, false},
	} {
		for _, instances := range []string{"", `"instances": ["ins_a"], `} {
			pol := mustPolicy(t, `{"flow": [{"project": "*", `+instances+`"principals": ["`+c.principal+`"], "capabilities": ["`+c.capability+`"]}]}`)
			authz := NewAuthzService(nil, pol).WithExternalNamespaces(external)
			got, err := externalCallers{authz}.CanWrite(context.Background(), &domain.WorkflowInstance{ID: "ins_a"})
			if err != nil || got != c.want {
				t.Errorf("%s with %s%s: CanWrite = %v, %v, want %v", c.principal, instances, c.capability, got, err, c.want)
			}
		}
	}
}

// Every way to write a work item marks it when the caller is external, and
// only then.
func TestExternalEditsAreMarked(t *testing.T) {
	e := newMediaEnv(t)
	store := &externalEditStore{Store: e.store}
	title := "changed"
	for _, c := range []struct {
		user string
		want bool
	}{{"dev", false}, {"x-tester", true}} {
		ctx := flowauth.ContextWithIdentity(context.Background(), flowauth.Identity{Username: c.user, External: c.want})
		for name, write := range map[string]func(id string) error{
			"create": func(id string) error {
				return store.CreateWorkItem(ctx, &domain.WorkItem{ID: id + "_new", InstanceID: "ins_m", Title: "n", CurrentStepID: "stp_dev", Priority: domain.PriorityNormal})
			},
			"placed": func(id string) error {
				return store.CreatePlacedWorkItem(ctx, &domain.WorkItem{ID: id + "_new", InstanceID: "ins_m", Title: "n", CurrentStepID: "stp_dev", Priority: domain.PriorityNormal}, nil)
			},
			"patch": func(id string) error {
				_, err := store.PatchWorkItem(ctx, id, &domain.WorkItemPatch{Title: &title})
				return err
			},
			"update": func(id string) error {
				w, err := store.GetWorkItem(ctx, id)
				if err != nil {
					return err
				}
				return store.UpdateWorkItem(ctx, w)
			},
		} {
			id := "wi_" + c.user + "_" + name
			if err := e.store.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins_m", Title: "n", CurrentStepID: "stp_dev", Priority: domain.PriorityNormal}); err != nil {
				t.Fatal(err)
			}
			if err := write(id); err != nil {
				t.Fatalf("%s by %s: %v", name, c.user, err)
			}
			if got, err := store.ExternallyEdited(ctx, id, id+"_new"); err != nil || got != c.want {
				t.Errorf("%s by %s: marked %v, %v, want %v", name, c.user, got, err, c.want)
			}
		}
	}
}

// Outside callers change no schedule either, also with an explicit grant.
func TestExternalCallersCannotChangeSchedules(t *testing.T) {
	e := newMediaEnv(t)
	if err := e.store.CreateSchedule(context.Background(), &domain.Schedule{ID: "sch_old", Name: "old", AgentID: "x-tester", Interval: 3600e9}); err != nil {
		t.Fatal(err)
	}
	mux, _, _, _, _, err := buildMux(ServerConfig{Evaluators: evaluators.New(), Store: e.store, Health: NewHealthService(),
		Policy: mustPolicy(t, `{"flow": [{"project": "*", "principals": ["x-tester", "dev"], "capabilities": ["schedule:write", "schedule:read"]}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	h := headerIdentity(mux)
	for _, c := range []struct {
		user, method string
		want         int
	}{
		{"x-tester", http.MethodPatch, http.StatusForbidden},
		{"dev", http.MethodPatch, http.StatusOK},
		{"x-tester", http.MethodGet, http.StatusOK},
		{"x-tester", http.MethodDelete, http.StatusNoContent},
	} {
		r := httptest.NewRequest(c.method, "/v1/schedules/sch_old", strings.NewReader(`{"enabled":true}`))
		r.Header.Set("X-User", c.user)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s %s = %d %s, want %d", c.user, c.method, w.Code, w.Body, c.want)
		}
	}
}
