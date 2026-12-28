// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// resolvingLauncher knows its drives by ID and name.
type resolvingLauncher struct {
	*fakeLauncher
	drives map[string]string // ID -> name
	err    error             // of every lookup
}

func (l *resolvingLauncher) WorkerDriveName(_ context.Context, ref, nodeURL string) (string, error) {
	if l.err != nil {
		return "", l.err
	}
	if nodeURL != "" {
		return "", fmt.Errorf("%w: unknown node", domain.ErrValidation)
	}
	if name, ok := l.drives[ref]; ok {
		return name, nil
	}
	for _, name := range l.drives {
		if name == ref {
			return name, nil
		}
	}
	return "", domain.ErrNotFound
}

type resourceFixture struct {
	store domain.Store
	svc   *Service
	l     *resolvingLauncher
}

// newResourceFixture has the projects prj_a and prj_b. flag is the deprecated
// --worker-resource-projects.
func newResourceFixture(t *testing.T, flag string) *resourceFixture {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc", Name: "voc"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"prj_a", "prj_b"} {
		if err := store.CreateProject(ctx, &domain.Project{ID: id, Name: id, ChannelName: "#" + id, VocabularyID: "voc"}); err != nil {
			t.Fatal(err)
		}
	}
	projects, err := domain.ParseWorkerResourceProjects(flag)
	if err != nil {
		t.Fatal(err)
	}
	l := &resolvingLauncher{&fakeLauncher{}, map[string]string{"id-a": "a-state", "id-b": "b-secrets"}, nil}
	svc := New(store, nil, evaluators.New()).WithWorkers(l, WorkerDefaults{Shares: []string{"auth", "auth-b"}, ResourceProjects: projects})
	svc.workers.sync = true
	return &resourceFixture{store: store, svc: svc, l: l}
}

func resourceInstance(id, project, runtime, combine string) *domain.WorkflowInstance {
	inst := &domain.WorkflowInstance{ID: id, ProjectID: project, TemplateID: BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "t", Name: id, Status: domain.InstanceStatusActive}
	for adapter, cfg := range map[string]string{RuntimeAdapterType: runtime, "combine": combine} {
		if cfg != "" {
			inst.IntegrationConfigs = append(inst.IntegrationConfigs, domain.IntegrationConfig{ID: id + adapter, InstanceID: id, AdapterType: adapter, Config: json.RawMessage(cfg)})
		}
	}
	return inst
}

func (f *resourceFixture) add(t *testing.T, id, project, runtime string) {
	t.Helper()
	if err := f.store.CreateInstance(context.Background(), resourceInstance(id, project, runtime, "")); err != nil {
		t.Fatal(err)
	}
}

// own records owners: "<resource>=<owner kind>:<ID>", or "<resource>=" for none.
func (f *resourceFixture) own(t *testing.T, entries ...string) {
	t.Helper()
	var list []*domain.WorkerResource
	for _, e := range entries {
		name, owner, _ := strings.Cut(e, "=")
		ref, err := domain.ParseWorkerResourceRef(name)
		if err != nil {
			t.Fatal(err)
		}
		r := &domain.WorkerResource{WorkerResourceRef: ref}
		if kind, id, ok := strings.Cut(owner, ":"); ok {
			r.Owners = []domain.WorkerResourceOwner{{Kind: domain.WorkerResourceOwnerKind(kind), ID: id}}
		}
		list = append(list, r)
	}
	if ok, err := f.store.ImportWorkerResources(context.Background(), list); err != nil || !ok {
		t.Fatalf("import: %v, %v", ok, err)
	}
}

func (f *resourceFixture) owners(t *testing.T) []string {
	t.Helper()
	list, err := f.store.ListWorkerResources(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range list {
		out = append(out, fmt.Sprint(r.String(), " ", r.Owners))
	}
	return out
}

func (f *resourceFixture) audits(t *testing.T, typ domain.AuditEventType) []map[string]any {
	t.Helper()
	evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{EventType: string(typ)})
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, e := range evs {
		var p map[string]any
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

func TestCheckInstanceWorkerResources(t *testing.T) {
	const ok = `{"repo":"a"}`
	const none = "-" // an existing instance without a runtime config
	for _, tc := range []struct {
		name, runtime, combine, prev string // prev "" is a new instance
		refused                      []string
	}{
		{name: "allowed", runtime: `{"repo":"a","shares":["auth"," media "]}`, prev: none},
		{name: "drive by id", runtime: `{"repo":"a","master_drive":"id-a"}`, prev: none},
		{name: "other drive by id", runtime: `{"repo":"a","secrets_drive":"id-b"}`, prev: none, refused: []string{"id-b"}},
		{name: "same project, other instance", runtime: `{"repo":"b","shares":["media-b"]}`, prev: none, refused: []string{"b-state", "b-secrets", "media-b"}},
		{name: "unknown drive", runtime: `{"repo":"a","master_drive":"sec-wi-1"}`, prev: none, refused: []string{"sec-wi-1"}},
		{name: "from the combine config", runtime: `{}`, combine: `{"repo":"org/b"}`, prev: none, refused: []string{"b-state", "b-secrets"}},
		{name: "no drives known yet", runtime: `{"shares":[]}`, prev: none},
		{name: "recorded default share", runtime: ok, prev: none},
		{name: "routing and credential shares", runtime: `{"repo":"a","routing_shares":["r"],"credential_source_shares":{"k":"c","none":""}}`, prev: none, refused: []string{"r", "c"}},
		{name: "no workers", combine: `{"repo":"b"}`, prev: none},
		{name: "off", runtime: `{"repo":"b","shares":["media-b"],"keep_resources_in_scope":false}`, prev: none},
		{name: "explicitly on", runtime: `{"repo":"b","keep_resources_in_scope":true}`, prev: none, refused: []string{"b-state", "b-secrets"}},
		{name: "on again", runtime: `{"repo":"b"}`, prev: `{"repo":"b","keep_resources_in_scope":false}`, refused: []string{"b-state", "b-secrets"}},
		{name: "unchanged", runtime: `{"repo":"b","shares":["media-b"],"image":"new"}`, prev: `{"repo":"b","shares":["media-b"]}`},
		{name: "one more", runtime: `{"repo":"b","shares":["media-b","x"]}`, prev: `{"repo":"b","shares":["media-b"]}`, refused: []string{"x"}},
		{name: "changed", runtime: `{"repo":"b"}`, prev: ok, refused: []string{"b-state", "b-secrets"}},
		{name: "new, nobody's drives", runtime: `{"repo":"new"}`},
		{name: "new, imported without owner", runtime: `{"master_drive":"free-state"}`},
		{name: "new, another's drives", runtime: `{"repo":"b"}`, refused: []string{"b-state", "b-secrets"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResourceFixture(t, "")
			f.own(t, "drive:a-state=instance:ins_a", "drive:a-secrets=project:prj_a", "drive:b-state=instance:ins_b", "drive:b-secrets=instance:ins_b",
				"share:media=instance:ins_a", "share:media-b=project:prj_b", "drive:free-state=")
			var prev *domain.WorkflowInstance
			if tc.prev != "" {
				prev = resourceInstance("ins_a", "prj_a", strings.TrimPrefix(tc.prev, none), "")
			}
			err := f.svc.CheckInstanceWorkerResources(context.Background(), resourceInstance("ins_a", "prj_a", tc.runtime, tc.combine), prev)
			if len(tc.refused) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, domain.ErrPermissionDenied) || strings.Count(err.Error(), "not allowed") != len(tc.refused) {
				t.Fatalf("err = %v, want %v refused", err, tc.refused)
			}
			for _, name := range tc.refused {
				if !strings.Contains(err.Error(), `"`+name+`"`) {
					t.Errorf("err = %v does not name %s", err, name)
				}
			}
			if strings.Contains(err.Error(), "prj_") || strings.Contains(err.Error(), "ins_") {
				t.Errorf("err = %v names an owner", err)
			}
		})
	}
}

func TestImportWorkerResources(t *testing.T) {
	for _, tc := range []struct {
		name, flag string
		want       []string
	}{
		{name: "without the flag", want: []string{
			"drive:a-secrets [instance:ins_a instance:ins_a2]", "drive:a-state [instance:ins_a instance:ins_a2]",
			"drive:b-secrets [instance:ins_b instance:ins_thief]", "drive:b-state [instance:ins_b]", "drive:thief-state [instance:ins_thief]",
			"share:folder/x [instance:ins_a]", "share:media [instance:ins_a]", "share:unlisted [instance:ins_a]",
		}},
		// The thief gets nothing that the flag refused, and neither does anyone
		// get a drive that it did not list.
		{name: "with the flag", flag: "drive:a-state=prj_a,drive:a-secrets=prj_a,drive:b-state=prj_b,drive:b-secrets=prj_b,drive:old-state=prj_a," +
			"share:media=prj_a,share:folder/*=prj_a,share:auth-b=prj_b",
			want: []string{
				"drive:a-secrets [instance:ins_a instance:ins_a2]", "drive:a-state [instance:ins_a instance:ins_a2]",
				"drive:b-secrets [instance:ins_b]", "drive:b-state [instance:ins_b]", "drive:old-state []",
				"share:auth-b [instance:ins_b]", "share:folder/* []", "share:folder/x [instance:ins_a]", "share:media [instance:ins_a]",
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResourceFixture(t, tc.flag)
			f.add(t, "ins_a", "prj_a", `{"repo":"a","master_drive":"id-a","shares":["media","folder/x","unlisted","auth","all/*"]}`)
			f.add(t, "ins_a2", "prj_a", `{"repo":"org/a"}`)
			f.add(t, "ins_b", "prj_b", `{"repo":"b"}`)
			f.add(t, "ins_thief", "prj_a", `{"repo":"thief","secrets_drive":"id-b"}`)
			f.add(t, "ins_none", "prj_a", "")
			if err := f.svc.ImportWorkerResources(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := f.owners(t); !slices.Equal(got, tc.want) {
				t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
			if n := len(f.audits(t, domain.AuditEventWorkerResourcesImported)); n != 1 {
				t.Fatalf("%d audit events", n)
			}
			// Naming a drive later gives nobody a right to it.
			f.add(t, "ins_later", "prj_a", `{"repo":"later"}`)
			if err := f.svc.ImportWorkerResources(context.Background()); err != nil || !slices.Equal(f.owners(t), tc.want) {
				t.Errorf("a second import changed the owners to %v (%v)", f.owners(t), err)
			}
		})
	}
}

// While Nexus fails, nothing is imported, and a later start does it.
func TestImportWorkerResources_LookupFails(t *testing.T) {
	f := newResourceFixture(t, "drive:a-state=prj_a,drive:a-secrets=prj_a,drive:old-state=prj_a")
	ctx := context.Background()
	f.add(t, "ins_a", "prj_a", `{"repo":"a","master_drive":"id-a"}`)
	f.add(t, "ins_lost", "prj_a", `{"repo":"a","node_url":"http://gone"}`) // holds up nobody
	for _, err := range []error{domain.ErrRuntimeUnavailable, context.DeadlineExceeded, errors.New("nexus: 500")} {
		f.l.err = err
		if err := f.svc.ImportWorkerResources(ctx); err != nil {
			t.Fatalf("Flow would not start: %v", err)
		}
		if done, err := f.store.WorkerResourcesImported(ctx); done || err != nil {
			t.Fatalf("marked as imported: %v, %v", done, err)
		}
		if got := f.owners(t); len(got) != 0 {
			t.Fatalf("recorded %v", got)
		}
	}
	f.l.err = nil
	if err := f.svc.ImportWorkerResources(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"drive:a-secrets [instance:ins_a]", "drive:a-state [instance:ins_a]", "drive:old-state []"}
	if got := f.owners(t); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if n := len(f.audits(t, domain.AuditEventWorkerResourcesImported)); n != 1 {
		t.Errorf("%d audit events", n)
	}
}

// modelResolver answers with one candidate for each agent and model, and none for
// agents that it does not know.
type modelResolver map[domain.CandidateRequest]string

func (r modelResolver) ResolveCandidates(_ context.Context, req domain.CandidateRequest) (*domain.CandidateSet, error) {
	switch ref := r[req]; ref {
	case "":
		return nil, domain.ErrNotFound
	case "invalid":
		return nil, domain.ErrValidation
	default:
		c := domain.RoutingCandidate{ID: ref + ":m", CredentialSource: domain.CredentialSourceAuthShare}
		c.Profile.CredentialRef = ref
		return &domain.CandidateSet{Candidates: []domain.RoutingCandidate{c}}, nil
	}
}

// An upgrade refuses no credential share that routed workers used before it, and
// gives nobody one that the deprecated setting refused.
func TestImportWorkerResources_Candidates(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, flag    string
		want, refused []string
	}{
		{name: "without the flag", want: []string{
			"share:claude [instance:ins_a instance:ins_b]", "share:claude-work [instance:ins_a instance:ins_b]", "share:mapped [instance:ins_a]"}},
		{name: "with the flag", flag: "share:claude-work=prj_a,share:claude-work=prj_b,share:claude=prj_a,share:mapped=prj_b,share:auth-b=prj_a",
			want: []string{"share:auth-b [instance:ins_a instance:ins_items]", "share:claude [instance:ins_a]",
				"share:claude-work [instance:ins_a instance:ins_b]", "share:mapped []"},
			refused: []string{"ins_a mapped", "ins_b auth-b", "ins_b claude"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResourceFixture(t, tc.flag)
			f.svc.workers.defaults.Routing = &RoutingDefaults{Resolver: &fakeResolver{set: accountCandidates("claude-work", "claude", "auth", "auth-b", "key")}}
			const cfg = `{"worker_identity":["dev"],"master_drive":" ","shares":[]`
			f.add(t, "ins_a", "prj_a", cfg+`,"credential_source_shares":{"key":"mapped"}}`)
			f.add(t, "ins_b", "prj_b", cfg+`,"credential_source_shares":{"key":""}}`)
			f.add(t, "ins_off", "prj_b", cfg+`,"routing":false}`)
			if tc.flag != "" {
				f.add(t, "ins_items", "prj_a", cfg+`,"credential_source_shares":{"key":"","claude":"","claude-work":""}}`)
			}
			if err := f.svc.ImportWorkerResources(ctx); err != nil {
				t.Fatal(err)
			}
			if got := f.owners(t); !slices.Equal(got, tc.want) {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
			instances, _ := f.store.ListInstances(ctx, "")
			report, err := f.svc.CheckWorkerResources(ctx, instances)
			if err != nil {
				t.Fatal(err)
			}
			var refused []string
			for _, r := range report.Refused {
				refused = append(refused, r.InstanceID+" "+r.Name)
			}
			if slices.Sort(refused); !slices.Equal(refused, tc.refused) {
				t.Errorf("refused %q, want %q", refused, tc.refused)
			}
		})
	}
}

// Items can name another agent or model than their instance, also finished ones.
func TestImportWorkerResources_ItemCandidates(t *testing.T) {
	ctx := context.Background()
	f := newResourceFixture(t, "")
	f.svc.workers.defaults.Routing = &RoutingDefaults{Resolver: modelResolver{
		{Agent: "a-dev", Model: "m"}: "one", {Agent: "b-dev", Model: "m"}: "two", {Agent: "b-dev", Model: "n"}: "three", {Agent: "bad-dev", Model: "m"}: "invalid",
	}}
	f.add(t, "ins_a", "prj_a", `{"agent_model":"m"}`)
	for i, fields := range []string{`{"combine_repo":"a"}`, `{"combine_repo":"b"}`, `{"combine_repo":"b","agent_model":"n"}`, `{"combine_repo":"bad"}`, `{"combine_repo":"unknown"}`} {
		if err := f.store.CreateWorkItem(ctx, &domain.WorkItem{ID: fmt.Sprint("wi_", i), InstanceID: "ins_a", Title: "w", CurrentStepID: "stp_df_done", Fields: json.RawMessage(fields)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.svc.ImportWorkerResources(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"share:one [instance:ins_a]", "share:three [instance:ins_a]", "share:two [instance:ins_a]"}
	if got := f.owners(t); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// While Hive cannot name the candidates, starts wait; the import is tried again
// without a restart.
func TestImportWorkerResources_HiveFails(t *testing.T) {
	ctx := context.Background()
	f := newResourceFixture(t, "")
	resolver := &fakeResolver{set: accountCandidates("claude"), err: domain.ErrPermissionDenied}
	f.svc.workers.defaults.Routing = &RoutingDefaults{Resolver: resolver}
	f.add(t, "ins_a", "prj_a", `{"worker_identity":["dev"]}`)
	f.add(t, "ins_off", "prj_a", `{"routing":false,"keep_resources_in_scope":false}`)
	for _, inst := range []string{"ins_a", "ins_off"} {
		if err := f.store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_" + inst, InstanceID: inst, Title: "w", CurrentStepID: "stp_df_triage"}); err != nil {
			t.Fatal(err)
		}
	}
	route := func(inst string) error {
		_, err := f.svc.routeSpec(ctx, domain.WorkerSpec{WorkItemID: "wi_" + inst, InstanceID: inst})
		return err
	}
	if err := f.svc.ImportWorkerResources(ctx); err != nil {
		t.Fatalf("Flow would not start: %v", err)
	}
	if done, _ := f.store.WorkerResourcesImported(ctx); done || len(f.owners(t)) != 0 {
		t.Fatalf("imported %v", f.owners(t))
	}
	resolver.err = nil
	if err := route("ins_a"); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("a start before the import: %v, want it to wait", err)
	}
	if err := route("ins_off"); err != nil {
		t.Errorf("an instance that needs no owners waits: %v", err)
	}
	f.svc.retryWorkerResourceImport(ctx, time.Millisecond)
	if got := f.owners(t); !slices.Equal(got, []string{"share:claude [instance:ins_a]"}) {
		t.Errorf("imported %q", got)
	}
	if err := route("ins_a"); err != nil {
		t.Errorf("a start after the import: %v", err)
	}
}

// The dry run says what the check says after the real import, and stores nothing.
func TestDryRunWorkerResources(t *testing.T) {
	ctx := context.Background()
	f := newResourceFixture(t, "share:claude=prj_a,share:old=prj_a")
	resolver := &fakeResolver{set: accountCandidates("claude")}
	f.svc.workers.defaults.Routing = &RoutingDefaults{Resolver: resolver}
	f.add(t, "ins_a", "prj_a", `{"repo":"a"}`)
	f.add(t, "ins_b", "prj_b", `{"repo":"b"}`)
	if err := f.store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_1", InstanceID: "ins_b", Title: "w", CurrentStepID: "stp_df_triage"}); err != nil {
		t.Fatal(err)
	}
	snap := WorkerResourceSnapshot{Items: map[string][]*domain.WorkItem{}, Templates: map[string]*domain.WorkflowTemplate{}}
	snap.Instances, _ = f.svc.loadInstances(ctx, "")
	for _, inst := range snap.Instances {
		snap.Items[inst.ID], _ = f.store.ListWorkItems(ctx, inst.ID, "", "", "")
		snap.Templates[inst.TemplateID], _ = f.store.GetTemplate(ctx, inst.TemplateID)
	}
	dry := func() (*WorkerResourceReport, []string, error) {
		report, list, err := DryRunWorkerResources(ctx, snap, f.l, f.svc.workers.defaults)
		var owners []string
		for _, r := range list {
			owners = append(owners, fmt.Sprint(r.String(), " ", r.Owners))
		}
		return report, owners, err
	}
	report, owners, err := dry()
	if err != nil || len(f.owners(t)) != 0 {
		t.Fatalf("err = %v, stored %v", err, f.owners(t))
	}
	if err := f.svc.ImportWorkerResources(ctx); err != nil {
		t.Fatal(err)
	}
	real, err := f.svc.CheckWorkerResources(ctx, snap.Instances)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(owners, f.owners(t)) || !slices.Equal(report.Refused, real.Refused) || len(real.Refused) != 1 || real.Refused[0].Name != "claude" {
		t.Errorf("dry run: %v, %v; upgrade: %v, %v", owners, report.Refused, f.owners(t), real.Refused)
	}

	// With owners recorded already, nothing is imported.
	snap.Imported = true
	if report, _, err := dry(); err != nil || len(report.Refused) != 6 {
		t.Errorf("imported before: %v, %v", report, err)
	}
	snap.Imported, resolver.err = false, domain.ErrRuntimeUnavailable
	if _, _, err := dry(); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("Hive does not answer: %v", err)
	}
}

func TestCheckInstanceRuntimeConfig(t *testing.T) {
	svc := New(nil, nil, evaluators.New())
	for adapters, ok := range map[string]bool{"": true, "runtime": true, "runtime,combine,combine": true, "runtime,runtime": false, "Runtime,combine,runtime": false} {
		var configs []domain.IntegrationConfig
		for _, a := range strings.Split(adapters, ",") {
			configs = append(configs, domain.IntegrationConfig{AdapterType: a})
		}
		if err := svc.CheckInstanceRuntimeConfig(configs); ok != (err == nil) || !ok && !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%q: %v", adapters, err)
		}
	}
}

func TestCheckInstanceRuntimeConfig_ReviewFlags(t *testing.T) {
	for config, ok := range map[string]bool{
		"": true, `{}`: true, `{"review_flags":null}`: true, `{"review_flags":[]}`: true, `{"review_flags":["ci/**","*.snap"]}`: true,
		`{"review_flags":false}`: false, `{"review_flags":"ci/**"}`: false, `{"review_flags":["[a"]}`: false, `{"review_flags":[" "]}`: false,
		`{"review_flags":["**/**/**/**/**/a"]}`: false,
	} {
		err := New(nil, nil, evaluators.New()).CheckInstanceRuntimeConfig([]domain.IntegrationConfig{{AdapterType: "runtime", Config: json.RawMessage(config)}})
		if ok != (err == nil) || !ok && !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", config, err)
		}
	}
}

func TestSetWorkerResourceOwners(t *testing.T) {
	f := newResourceFixture(t, "")
	f.add(t, "ins_a", "prj_a", `{}`)
	ctx := context.Background()
	drive := domain.WorkerResourceRef{Kind: domain.WorkerResourceDrive, Name: "d"}
	ins := domain.WorkerResourceOwner{Kind: domain.WorkerResourceOwnerInstance, ID: "ins_a"}
	prj := domain.WorkerResourceOwner{Kind: domain.WorkerResourceOwnerProject, ID: "prj_b"}
	for _, owners := range [][]domain.WorkerResourceOwner{{ins}, {prj, ins, prj}, nil} {
		if _, err := f.svc.SetWorkerResourceOwners(ctx, drive, owners, "kaz"); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []domain.WorkerResourceOwner{{Kind: "instance", ID: "ins_x"}, {Kind: "project", ID: "ins_a"}, {Kind: "team", ID: "t"}, {}} {
		if _, err := f.svc.SetWorkerResourceOwners(ctx, drive, []domain.WorkerResourceOwner{bad}, "kaz"); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	if _, err := f.svc.SetWorkerResourceOwners(ctx, domain.WorkerResourceRef{Kind: "disk", Name: "d"}, nil, "kaz"); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("unknown kind: %v", err)
	}
	evs := f.audits(t, domain.AuditEventWorkerResourceOwnersChanged)
	if len(evs) != 3 || evs[1]["actor"] != "kaz" || fmt.Sprint(evs[1]["previous_owners"], evs[1]["owners"]) !=
		"[map[id:ins_a kind:instance]] [map[id:ins_a kind:instance] map[id:prj_b kind:project]]" {
		t.Errorf("audit = %v", evs)
	}
	if got := f.owners(t); len(got) != 0 {
		t.Errorf("left: %v", got)
	}
}

func TestCheckWorkerResources(t *testing.T) {
	f := newResourceFixture(t, "")
	f.svc.workers.defaults.AuthParentShare = "accounts"
	f.svc.workers.defaults.Routing = &RoutingDefaults{Resolver: &fakeResolver{set: accountCandidates("x", "y")}}
	f.own(t, "drive:a-state=instance:ins_a", "drive:a-secrets=instance:ins_a", "share:accounts/x=project:prj_a")
	f.add(t, "ins_a", "prj_a", `{"repo":"a","shares":["media"]}`)
	f.add(t, "ins_items", "prj_a", `{"routing":false}`)
	f.add(t, "ins_off", "prj_b", `{"repo":"b","keep_resources_in_scope":false}`)
	for id, step := range map[string]string{"wi_open": "stp_df_triage", "wi_done": "stp_df_done"} {
		if err := f.store.CreateWorkItem(context.Background(), &domain.WorkItem{ID: id, InstanceID: "ins_items", Title: id, CurrentStepID: step,
			Fields: json.RawMessage(`{"combine_repo":"` + id + `"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	instances, err := f.store.ListInstances(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.svc.CheckWorkerResources(context.Background(), instances)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range report.Refused {
		got = append(got, fmt.Sprintf("%s %s:%s %s", r.InstanceID, r.Kind, r.Name, r.Source))
	}
	slices.Sort(got)
	want := []string{"ins_a share:accounts/y candidate y:m", "ins_a share:media config", "ins_items drive:wi_open-secrets item wi_open", "ins_items drive:wi_open-state item wi_open"}
	if !slices.Equal(got, want) || len(report.Unchecked) != 0 {
		t.Errorf("refused = %q, want %q; unchecked %v", got, want, report.Unchecked)
	}

	// Hive's silence is reported, and the log has the same list.
	f.svc.workers.defaults.Routing.Resolver = &fakeResolver{err: domain.ErrRuntimeUnavailable}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	f.svc.WarnRefusedWorkerResources(context.Background())
	if out := buf.String(); strings.Count(out, "WARN") != 4 || !strings.Contains(out, "media") || !strings.Contains(out, "not checked") {
		t.Errorf("log = %s", out)
	}
}

// Every start gets the owners and the setting as they are then.
func TestWorkerStartResources(t *testing.T) {
	f := newResourceFixture(t, "")
	f.add(t, "ins_a", "prj_a", `{"repo":"a"}`)
	ctx := context.Background()
	start := func() *domain.WorkerResources {
		t.Helper()
		spec, err := f.svc.withResources(ctx, domain.WorkerSpec{InstanceID: "ins_a"})
		if err != nil {
			t.Fatal(err)
		}
		return spec.Resources
	}
	if r := start(); r == nil || r.CheckDrive("a-state", "a-state") == nil || r.CheckShare("auth") != nil {
		t.Error("want the drive refused and the default share allowed")
	}
	f.own(t, "drive:a-state=instance:ins_a")
	if start().CheckDrive("a-state", "a-state") != nil {
		t.Error("own drive refused")
	}
	prev, _ := f.store.GetInstance(ctx, "ins_a")
	off := resourceInstance("ins_a", "prj_a", `{"repo":"a","keep_resources_in_scope":false}`, "")
	if !f.svc.LeavesResourceScope(off, prev) || !f.svc.LeavesResourceScope(off, nil) || f.svc.LeavesResourceScope(off, off) || f.svc.LeavesResourceScope(prev, off) {
		t.Error("wrong LeavesResourceScope")
	}
	if err := f.store.UpdateInstance(ctx, off); err != nil {
		t.Fatal(err)
	}
	f.svc.RecordResourceScope(ctx, off, prev, "kaz")
	f.svc.RecordResourceScope(ctx, off, off, "kaz")
	if !start().Unlimited() {
		t.Error("still limited after it was turned off")
	}
	if evs := f.audits(t, domain.AuditEventWorkerResourceScopeChanged); len(evs) != 1 || evs[0]["keep_resources_in_scope"] != false || evs[0]["actor"] != "kaz" {
		t.Errorf("audit = %v", evs)
	}
	if _, err := f.svc.withResources(ctx, domain.WorkerSpec{InstanceID: "ins_gone"}); err == nil {
		t.Error("a start without its instance got resources")
	}
	for cfg, ok := range map[string]bool{`{"keep_resources_in_scope":true}`: true, `{}`: true, `{"keep_resources_in_scope":"no"}`: false, `{"keep_resources_in_scope":0}`: false} {
		if err := f.svc.CheckInstanceResourceScope([]domain.IntegrationConfig{{AdapterType: "Runtime", Config: json.RawMessage(cfg)}}); (err == nil) != ok {
			t.Errorf("%s: %v", cfg, err)
		}
	}
}
