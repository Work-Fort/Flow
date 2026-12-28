// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/cmd/skills"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

func skillText(t *testing.T, name string) string {
	t.Helper()
	var out bytes.Buffer
	cmd := skills.NewCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"show", name})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// skillRules decodes a rules example strictly and validates it.
func skillRules(t *testing.T, raw string) []domain.InstanceRule {
	t.Helper()
	var rules []domain.InstanceRule
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&rules); err != nil {
		t.Fatalf("rules example: %v\n%s", err, raw)
	}
	if err := evaluators.New().ValidateRules(rules); err != nil {
		t.Fatalf("rules example: %v", err)
	}
	return rules
}

// TestNexusJobsSkill_ExamplesAreValid sends the JSON of the flow-nexus-jobs
// skill to the API, so that the guide cannot go stale unnoticed. The e2e
// test TestNexusJobsSkill_FollowedLiterally runs its commands.
func TestNexusJobsSkill_ExamplesAreValid(t *testing.T) {
	docs := regexp.MustCompile(`(?s)<<'JSON'\n(.*?)\nJSON\n`).FindAllStringSubmatch(skillText(t, "flow-nexus-jobs"), -1)
	if len(docs) != 3 {
		t.Fatalf("the skill has %d JSON documents, want template, configs and rules", len(docs))
	}
	template, configs, rules := docs[0][1], docs[1][1], docs[2][1]
	if got := skillRules(t, rules); len(got) != 1 || got[0].On != domain.TriggerItemCreated {
		t.Errorf("rules = %+v", got)
	}

	f := newConfigDeployFixture(t, true)
	f.want(f.do("writer", http.MethodPost, "/v1/templates", map[string]any{"name": "nexus-build", "key": "nexus-build"}, false), http.StatusCreated, "template")
	f.want(f.do("writer", http.MethodPatch, "/v1/templates/nexus-build", json.RawMessage(template), false), http.StatusOK, "template body")
	rr := f.do("writer", http.MethodPost, "/v1/instances", map[string]any{
		"name": "voice-takes", "template_id": "nexus-build", "team_id": "t1",
		"integration_configs": json.RawMessage(configs), "rules": json.RawMessage(rules),
	}, false)
	f.want(rr, http.StatusCreated, "instance")

	// The API takes any nexus config; its artifact policy is only checked
	// when a job is submitted.
	var cfgs []struct {
		AdapterType string `json:"adapter_type"`
		Config      struct {
			Artifacts *domain.NexusArtifactPolicy `json:"artifacts"`
		} `json:"config"`
	}
	if err := json.Unmarshal([]byte(configs), &cfgs); err != nil {
		t.Fatal(err)
	}
	if len(cfgs) != 2 || cfgs[0].AdapterType != "nexus" || cfgs[0].Config.Artifacts == nil {
		t.Fatalf("configs = %+v", cfgs)
	}
	if err := cfgs[0].Config.Artifacts.Validate(); err != nil {
		t.Error(err)
	}
}

func TestCLISkill_RulesExampleIsValid(t *testing.T) {
	m := regexp.MustCompile("(?s)## Instance Rules.*?```json\n(.*?)```").FindStringSubmatch(skillText(t, "flow-cli"))
	if m == nil {
		t.Fatal("flow-cli has no rules example")
	}
	skillRules(t, m[1])
}
