// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	pylonv1 "github.com/Work-Fort/Proto/gen/go/workfort/pylon/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/workflow/bundle"
)

// noItemStore fails the test when something reads a work item.
type noItemStore struct {
	domain.Store
	t *testing.T
}

func (s noItemStore) GetWorkItem(ctx context.Context, id string) (*domain.WorkItem, error) {
	s.t.Errorf("read work item %s", id)
	return s.Store.GetWorkItem(ctx, id)
}

func (s noItemStore) ListWorkItems(ctx context.Context, instanceID, stepID, agentID string, p domain.Priority) ([]*domain.WorkItem, error) {
	s.t.Errorf("list work items of %s", instanceID)
	return s.Store.ListWorkItems(ctx, instanceID, stepID, agentID, p)
}

func (s noItemStore) SearchWorkItems(ctx context.Context, f domain.WorkItemSearchFilter) ([]*domain.WorkItem, error) {
	s.t.Error("searched work items")
	return s.Store.SearchWorkItems(ctx, f)
}

// What Flow does for a person who publishes a workflow: it reads no work item, has no
// credential, needs template:write and sends nothing. Armory has its own part of this test.
func TestWorkflowPublisherBoundary(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	tmpl := &domain.WorkflowTemplate{
		ID: "tpl_buy", Key: "purchases", Name: "Purchases", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_a", TemplateID: "tpl_buy", Key: "request", Name: "Request", Type: domain.StepTypeTask, TimedWake: &domain.StepTimedWake{AtField: "due_on", DefaultTimeUTC: "08:00", AgentID: "agt_local", Prompt: "Write to ops@corp.example in #buying."}},
			{ID: "stp_b", TemplateID: "tpl_buy", Key: "ordered", Name: "Ordered", Type: domain.StepTypeTask, Position: 1},
		},
		Transitions: []domain.Transition{{ID: "trn_a", TemplateID: "tpl_buy", Key: "order", Name: "Order", FromStepID: "stp_a", ToStepID: "stp_b"}},
	}
	other := &domain.WorkflowTemplate{ID: "tpl_other", Key: "other", Name: "Other", Version: 1, Steps: []domain.Step{{ID: "stp_o", TemplateID: "tpl_other", Key: "a", Name: "A", Type: domain.StepTypeTask}}}
	for _, x := range []*domain.WorkflowTemplate{tmpl, other} {
		if err := store.CreateTemplate(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	for id, of := range map[string]string{"ins_buy": "tpl_buy", "ins_other": "tpl_other"} {
		if err := store.CreateInstance(ctx, &domain.WorkflowInstance{ID: id, Key: strings.ReplaceAll(id, "_", "-"), TemplateID: of, TemplateVersion: 1, TeamID: "team_local", Name: id, Status: domain.InstanceStatusActive}); err != nil {
			t.Fatal(err)
		}
	}
	const secretItem = "Secret chairs for the board room"
	if err := store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_real", InstanceID: "ins_buy", Title: secretItem, Description: secretItem, CurrentStepID: "stp_a", Priority: domain.PriorityNormal}); err != nil {
		t.Fatal(err)
	}
	e := newImportEnv(t, noItemStore{store, t})
	const path = "/v1/templates/tpl_buy/export"

	export := func(t *testing.T, body string) *flowv1.ExportTemplateResponse {
		t.Helper()
		w := e.do("author", "POST", path, body)
		var out flowv1.ExportTemplateResponse
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("export = %d %q: %s", w.Code, w.Header().Get("Cache-Control"), w.Body)
		}
		if err := protojson.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return &out
	}
	refused := func(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		var p commonv1.Problem
		_ = (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(w.Body.Bytes(), &p)
		if w.Code != status || p.Code != code || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%d %q %q, want %d %q: %s", w.Code, p.Code, w.Header().Get("Cache-Control"), status, code, w.Body)
		}
	}

	t.Run("no real items", func(t *testing.T) {
		out := export(t, `{"instance_id":"ins_buy","include_starter_rules":true}`)
		raw, _ := protojson.Marshal(out)
		for _, s := range []string{"Secret", "wi_real", "ins_buy", "team_local", "agt_local", "tpl_buy"} {
			if strings.Contains(string(raw), s) {
				t.Errorf("the answer has %q", s)
			}
		}
		b, err := bundle.Decode([]byte(out.CanonicalBundle))
		if err != nil || !proto.Equal(b, out.Bundle) {
			t.Errorf("canonical bundle: %v", err)
		}
		if len(b.PreviewScreens) != 3 || b.PreviewScreens[0].Items[0].Title != "Example item 1" {
			t.Errorf("screens %v", b.PreviewScreens)
		}
	})
	t.Run("findings and replacements", func(t *testing.T) {
		if out := export(t, `{}`); len(out.Findings) != 2 || out.Findings[0].MatchedText != "ops@corp.example" || out.Findings[1].MatchedText != "#buying" {
			t.Errorf("findings %v", out.Findings)
		}
		out := export(t, `{"replacements":[{"location":"steps[0].timed_wake.prompt","matched_text":"ops@corp.example","replacement":"the buyer"},{"location":"steps[0].timed_wake.prompt","matched_text":" in #buying"}]}`)
		if p := out.Bundle.Steps[0].TimedWake.Prompt; p != "Write to the buyer." || len(out.Findings) != 0 {
			t.Errorf("%q, findings %v", p, out.Findings)
		}
		if now, err := store.GetTemplate(ctx, "tpl_buy"); err != nil || !strings.Contains(now.Steps[0].TimedWake.Prompt, "ops@corp.example") {
			t.Errorf("the export changed the template: %v", err)
		}
	})
	t.Run("refused", func(t *testing.T) {
		for body, want := range map[string]struct {
			status int
			code   string
		}{
			`{"publisher_token":"x"}`:        {422, "invalid_request"},
			`{"instanceId":"ins_buy"}`:       {422, "invalid_request"},
			`{"instance_id":""}`:             {422, "invalid_request"},
			`{"include_starter_rules":true}`: {422, "invalid_request"},
			`{"replacements":[{"location":"steps[0].key","matched_text":"request","replacement":"x"}]}`: {422, "invalid_request"},
			`{"instance_id":"ins_other"}`: {404, "instance_not_found"},
			`{"instance_id":"ins_none"}`:  {404, "instance_not_found"},
		} {
			w := e.do("author", "POST", path, body)
			refused(t, w, want.status, want.code)
			if strings.Contains(w.Body.String(), "corp.example") {
				t.Errorf("%s quotes the template: %s", body, w.Body)
			}
		}
		refused(t, e.do("author", "POST", "/v1/templates/tpl_none/export", `{}`), 404, "template_not_found")
	})
	t.Run("template:write", func(t *testing.T) {
		for _, r := range [][2]string{{"POST", path}, {"GET", "/v1/templates/tpl_buy/share/listing"}, {"PUT", "/v1/templates/tpl_buy/share/listing"}, {"GET", "/v1/catalog-sources"}} {
			if w := e.do("reader", r[0], r[1], `{}`); w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("%v for a reader = %d", r, w.Code)
			}
			if w := e.do("", r[0], r[1], `{}`); w.Code != http.StatusUnauthorized {
				t.Errorf("%v without a sign-in = %d", r, w.Code)
			}
		}
	})
	t.Run("drafts", func(t *testing.T) {
		const at = "/v1/templates/tpl_buy/share/"
		same := func(user, part, want string) {
			t.Helper()
			w := e.do(user, "GET", at+part, "")
			var got, wanted any
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			_ = json.Unmarshal([]byte(want), &wanted)
			g, _ := json.Marshal(got)
			x, _ := json.Marshal(wanted)
			if w.Code != http.StatusOK || string(g) != string(x) {
				t.Errorf("%s of %s = %d %s, want %s", part, user, w.Code, g, x)
			}
		}
		same("author", "listing", `{}`)
		for part, body := range map[string]string{
			"listing": `{"label":"Purchases","license":"Apache-2.0"}`,
			"names":   `{"replacements":[{"location":"steps[0].timed_wake.prompt","matched_text":"#buying","replacement":"the chat channel"}]}`,
		} {
			if w := e.do("author", "PUT", at+part, body); w.Code != http.StatusOK {
				t.Errorf("put %s = %d: %s", part, w.Code, w.Body)
			}
			same("author", part, body)
			same("worker-wi-1", part, `{}`) // drafts are private
		}
		for part, body := range map[string]string{"listing": `{"publisher_token":"x"}`, "texts": `{"label":"x"}`} {
			if w := e.do("author", "PUT", at+part, body); w.Code != http.StatusUnprocessableEntity {
				t.Errorf("put %s %s = %d", part, body, w.Code)
			}
		}
		if w := e.do("author", "GET", at+"other", ""); w.Code != http.StatusNotFound {
			t.Errorf("unknown part = %d", w.Code)
		}
	})
	t.Run("catalog sources", func(t *testing.T) {
		w := e.do("author", "GET", "/v1/catalog-sources", "")
		var list pylonv1.ListCatalogSourcesResponse
		if err := protojson.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.CatalogSources) == 0 || list.CatalogSources[0].Url == "" {
			t.Errorf("sources = %d %s, %v", w.Code, w.Body, err)
		}
	})
}
