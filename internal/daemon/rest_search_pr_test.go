// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"encoding/json"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestPRLinkOf(t *testing.T) {
	inst := &domain.WorkflowInstance{IntegrationConfigs: []domain.IntegrationConfig{
		{AdapterType: "github", Config: json.RawMessage(`{"repo":"acme/app"}`)},
		{AdapterType: "combine", Config: json.RawMessage(`{"repo":"app"}`)},
	}}
	if gh, cb := integrationRepo(inst, "github"), integrationRepo(inst, "combine"); gh != "acme/app" || cb != "app" {
		t.Errorf("integration repos = %q, %q", gh, cb)
	}
	if got := integrationRepo(nil, "github"); got != "" {
		t.Errorf("nil instance repo = %q", got)
	}
	if got := prLinkOf(map[string]any{"requester": "x"}); got != nil {
		t.Errorf("no link: %+v", got)
	}
	got := prLinkOf(map[string]any{"github_pr_number": "7", "github_repo": "acme/other"})
	if got == nil || *got != (workItemPRLink{Forge: "github", Repo: "acme/other", Number: 7}) {
		t.Errorf("string number: %+v", got)
	}
	got = prLinkOf(map[string]any{"combine_branch": "feat/x"})
	if got == nil || *got != (workItemPRLink{Forge: "github", CombineBranch: "feat/x"}) {
		t.Errorf("branch only: %+v", got)
	}
}

func TestPRFilterOf(t *testing.T) {
	if f, err := prFilterOf(itemSearchParams{}); f != nil || err != nil {
		t.Errorf("empty: %+v %v", f, err)
	}
	for _, bad := range []string{"x", "0", "-1"} {
		if _, err := prFilterOf(itemSearchParams{PRNumber: bad}); err == nil {
			t.Errorf("pr_number=%q accepted", bad)
		}
	}
	f, err := prFilterOf(itemSearchParams{PRRepo: "Acme/App", PRNumber: "1, 2"})
	if err != nil {
		t.Fatal(err)
	}
	link := &workItemPRLink{Repo: "acme/app", Number: 2}
	if !f.keep(link) || f.keep(nil) || f.keep(&workItemPRLink{Repo: "acme/app", Number: 3}) {
		t.Errorf("keep mismatch")
	}
}
