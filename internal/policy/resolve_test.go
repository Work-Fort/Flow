// SPDX-License-Identifier: Apache-2.0
package policy_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
)

func TestManagerSavesInstanceKeysAsIDs(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_x", Name: "x", Version: 1}); err != nil {
		t.Fatal(err)
	}
	feedback := &domain.WorkflowInstance{ID: "ins_a", Key: "feedback", TemplateID: "tpl_x", TemplateVersion: 1, TeamID: "t", Name: "a", Status: domain.InstanceStatusActive}
	if err := store.CreateInstance(ctx, feedback); err != nil {
		t.Fatal(err)
	}

	// Revision 1 is from before keys were saved as IDs. Its rule "admins" is
	// protected.
	groups := json.RawMessage(`{"admin":["boss"]}`)
	rules := json.RawMessage(`[
		{"id":"root","project":"*","principals":["group:admin"],"capabilities":["*"]},
		{"id":"ops","project":"*","principals":["ops"],"capabilities":["policy:operate"]},
		{"id":"admins","project":"*","instances":["feedback","ins_a","gone"],"principals":["group:admin"],"capabilities":["work_item:read"]}
	]`)
	if _, err := store.AppendPolicyRevision(ctx, 0, &domain.PolicyRevision{GroupsJSON: groups, RulesJSON: rules, Source: policy.RevisionAPI, Actor: "x", SHA256: "x"}); err != nil {
		t.Fatal(err)
	}
	m, err := policy.NewManager(ctx, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ins_a", "gone"}
	check := func(when string, p *policy.Policy, i int, want []string) {
		t.Helper()
		if got := p.Flow[i].Instances; !slices.Equal(got, want) {
			t.Errorf("%s: instances = %q, want %q", when, got, want)
		}
	}
	old, err := m.ResolveInstances(ctx, m.Current())
	if err != nil {
		t.Fatal(err)
	}
	check("read of an old policy", old, 2, want)
	check("the old policy itself", m.Current(), 2, []string{"feedback", "ins_a", "gone"})

	// Resolving the protected rule is no change by the operator.
	if _, err := m.Mutate(ctx, as("ops"), func(p *policy.Policy) error {
		p.Flow = append(p.Flow, policy.Rule{ID: "new", Project: "*", Instances: []string{"feedback"}, Principals: []string{"tess"}, Capabilities: []string{"work_item:read"}})
		return nil
	}); err != nil {
		t.Fatalf("operator's edit: %v", err)
	}
	check("protected rule after an edit", m.Current(), 2, want)
	check("new rule", m.Current(), 3, []string{"ins_a"})
	if w, err := m.UnknownInstances(ctx, m.Current()); err != nil || len(w) != 1 || !strings.Contains(w[0], `"gone"`) {
		t.Errorf("UnknownInstances = %q, %v; want one for gone", w, err)
	}

	// A real change is still refused in a protected rule.
	if _, err := m.Mutate(ctx, as("ops"), func(p *policy.Policy) error {
		p.Flow[2].Instances = []string{"feedback"}
		return nil
	}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("operator changed a protected rule: %v", err)
	}

	if _, err := m.Rollback(ctx, as("boss"), 1); err != nil {
		t.Fatal(err)
	}
	check("rollback", m.Current(), 2, want)
}

type failingStore struct{ policy.Store }

func (failingStore) GetInstanceByKey(context.Context, string) (*domain.WorkflowInstance, error) {
	return nil, errors.New("database is down")
}

// A failed lookup must not save the key as if it named no instance.
func TestManagerRefusesSaveWhenInstanceLookupFails(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	m, err := policy.NewManager(ctx, failingStore{store}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Replace(ctx, policy.Change{Caller: policy.Caller{Offline: true}}, &policy.Policy{Flow: []policy.Rule{
		{Project: "*", Instances: []string{"feedback"}, Principals: []string{"tess"}, Capabilities: []string{"work_item:read"}},
	}})
	if err == nil || m.Current() != nil {
		t.Errorf("Replace = %v, policy %+v; want an error and nothing saved", err, m.Current())
	}
}
