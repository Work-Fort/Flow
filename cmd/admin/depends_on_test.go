// SPDX-License-Identifier: Apache-2.0
package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/cmd/admin"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra"
)

func TestConvertDependsOn(t *testing.T) {
	db := filepath.Join(t.TempDir(), "flow.db")
	store, err := infra.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl", Name: "t", Version: 1,
		Steps: []domain.Step{{ID: "stp_a", TemplateID: "tpl", Key: "a", Name: "A", Type: domain.StepTypeTask}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins", TemplateID: "tpl", TemplateVersion: 1, TeamID: "tm", Name: "i", Status: domain.InstanceStatusActive}); err != nil {
		t.Fatal(err)
	}
	for id, fields := range map[string]string{
		"wi_a":     `{"k":"v"}`,
		"wi_b":     `{"k":"v","depends_on":"wi_a"}`,
		"wi_c":     `{"depends_on":["wi_a","wi_gone","wi_b (merge first)"]}`,
		"wi_text":  `{"depends_on":"the new API"}`,
		"wi_self":  `{"depends_on":"wi_self"}`,
		"wi_empty": `{"depends_on":[]}`,
	} {
		if err := store.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins", Title: "T " + id, CurrentStepID: "stp_a", Fields: json.RawMessage(fields)}); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) (string, error) {
		cmd := admin.NewCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"convert-depends-on", "--db", db}, args...))
		err := cmd.ExecuteContext(ctx)
		return out.String(), err
	}
	state := func(id string) (deps []string, hasKey bool) {
		t.Helper()
		w, err := store.GetWorkItem(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range w.ExternalLinks {
			if l.ServiceType == domain.LinkTypeBlockedBy {
				deps = append(deps, l.ExternalID)
			}
		}
		slices.Sort(deps)
		return deps, strings.Contains(string(w.Fields), "depends_on")
	}

	out, err := run()
	if err != nil || !strings.Contains(out, "blocked_by wi_a (T wi_a, stp_a)") || !strings.Contains(out, "items that don't exist: wi_c -> wi_gone") || !strings.Contains(out, "dry run") {
		t.Fatalf("dry run = %s, %v", out, err)
	}
	if deps, key := state("wi_b"); deps != nil || !key {
		t.Errorf("the dry run changed wi_b: %v, %v", deps, key)
	}
	if _, err := run("--dry-run", "--apply"); err == nil {
		t.Error("--dry-run with --apply is not refused")
	}

	// The items that can't be converted keep their key and fail the run.
	out, err = run("--apply")
	if err == nil || !strings.Contains(out, "converted 3 items with 3 links; 2 items kept their key") {
		t.Errorf("apply = %s, %v", out, err)
	}
	for id, want := range map[string]struct {
		deps []string
		key  bool
	}{
		"wi_a": {nil, false}, "wi_b": {[]string{"wi_a"}, false}, "wi_c": {[]string{"wi_a", "wi_b"}, false},
		"wi_text": {nil, true}, "wi_self": {nil, true}, "wi_empty": {nil, false},
	} {
		if deps, key := state(id); !slices.Equal(deps, want.deps) || key != want.key {
			t.Errorf("%s: deps %v, key %v, want %+v", id, deps, key, want)
		}
	}
	if w, _ := store.GetWorkItem(ctx, "wi_b"); string(w.Fields) != `{"k":"v"}` {
		t.Errorf("fields = %s", w.Fields)
	}
	if out, _ = run("--apply"); !strings.Contains(out, "converted 0 items") {
		t.Errorf("second run = %s", out)
	}
}
