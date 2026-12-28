// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

func TestCLI_InstancesRulesFlags(t *testing.T) {
	var body map[string]any
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "ins_1"})
	}))
	defer srv.Close()
	dir := t.TempDir()
	tokFile := filepath.Join(dir, "tok")
	rulesFile := filepath.Join(dir, "rules.json")
	if err := os.WriteFile(tokFile, []byte("flk_cli_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rulesFile, []byte(instanceRulesExample), 0o600); err != nil {
		t.Fatal(err)
	}
	var want any
	if err := json.Unmarshal([]byte(instanceRulesExample), &want); err != nil {
		t.Fatal(err)
	}
	run := func(stdin io.Reader, args ...string) error {
		t.Helper()
		root := newTestRoot(t, srv.URL, tokFile)
		root.SetOut(&bytes.Buffer{})
		root.SetErr(&bytes.Buffer{})
		root.SetIn(stdin)
		root.SetArgs(append([]string{"instances"}, args...))
		return root.Execute()
	}

	verbs := map[string][]string{
		"create": {"create", "--template", "t", "--team", "tm", "--name", "n"},
		"update": {"update", "ins_1"},
	}
	for verb, base := range verbs {
		with := func(args ...string) []string { return append(append([]string{}, base...), args...) }
		for name, args := range map[string][]string{
			"inline": with("--rules", instanceRulesExample),
			"file":   with("--rules-file", rulesFile),
			"stdin":  with("--rules-file", "-"),
		} {
			if err := run(strings.NewReader(instanceRulesExample), args...); err != nil {
				t.Fatalf("%s %s: %v", verb, name, err)
			}
			if !reflect.DeepEqual(body["rules"], want) {
				t.Errorf("%s %s: rules = %v, want %v", verb, name, body["rules"], want)
			}
		}

		// An empty list is sent (it removes all rules); no flag sends nothing.
		if err := run(nil, with("--rules", "[]")...); err != nil {
			t.Fatal(err)
		}
		if got, ok := body["rules"].([]any); !ok || len(got) != 0 {
			t.Errorf("%s --rules []: rules = %v", verb, body["rules"])
		}
		if err := run(nil, with("--key", "k")...); err != nil {
			t.Fatal(err)
		}
		if got, ok := body["rules"]; ok {
			t.Errorf("%s without --rules sent rules = %v", verb, got)
		}

		if _, ok := body["lead"]; ok {
			t.Errorf("%s without --lead sent %v", verb, body["lead"])
		}
		if err := run(nil, with("--lead", "app-lead")...); err != nil {
			t.Fatal(err)
		}
		if body["lead"] != "app-lead" {
			t.Errorf("%s --lead: lead = %v", verb, body["lead"])
		}

		if _, ok := body["max_wip"]; ok {
			t.Errorf("%s without --max-wip sent %v", verb, body["max_wip"])
		}
		for _, n := range []string{"2", "0"} {
			if err := run(nil, with("--max-wip", n)...); err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprint(body["max_wip"]); got != n {
				t.Errorf("%s --max-wip %s: max_wip = %s", verb, n, got)
			}
		}

		before := requests
		for name, args := range map[string][]string{
			"not JSON":         with("--rules", "["),
			"not an array":     with("--rules", `{"key":"x"}`),
			"null":             with("--rules", "null"),
			"empty":            with("--rules", ""),
			"both flags":       with("--rules", "[]", "--rules-file", rulesFile),
			"missing file":     with("--rules-file", filepath.Join(dir, "none.json")),
			"stdin used twice": with("--configs-file", "-", "--rules-file", "-"),
		} {
			if err := run(strings.NewReader("[]"), args...); err == nil {
				t.Errorf("%s %s: no error", verb, name)
			}
		}
		if requests != before {
			t.Errorf("%s: refused input was sent to the daemon", verb)
		}
	}
}

// TestInstancesHelpExamples keeps the examples in the help usable.
func TestInstancesHelpExamples(t *testing.T) {
	strict := func(s string, v any) {
		t.Helper()
		d := json.NewDecoder(strings.NewReader(s))
		d.DisallowUnknownFields()
		if err := d.Decode(v); err != nil {
			t.Fatalf("example %s: %v", s, err)
		}
	}
	var rules []domain.InstanceRule
	strict(instanceRulesExample, &rules)
	if err := evaluators.New().ValidateRules(rules); err != nil {
		t.Errorf("rules example: %v", err)
	}
	var cfgs []integrationConfigVM
	strict(instanceConfigsExample, &cfgs)
	if len(cfgs) != 2 || cfgs[1].AdapterType != "nexus" {
		t.Errorf("configs example = %+v", cfgs)
	}

	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"instances", "create"}, []string{instanceConfigsExample, instanceRulesExample, "flow-nexus-jobs"}},
		{[]string{"instances", "update"}, []string{instanceConfigsExample, instanceRulesExample, "flow-nexus-jobs", "replace the whole list"}},
		{[]string{"items", "create"}, []string{"must be strings", "flow-nexus-jobs"}},
		{[]string{"templates", "get"}, []string{"flow-nexus-jobs"}},
	} {
		var out bytes.Buffer
		root := newTestRoot(t, "http://127.0.0.1:1", "")
		root.SetOut(&out)
		root.SetArgs(append(tc.args, "--help"))
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		for _, w := range tc.want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("%v --help lacks %q", tc.args, w)
			}
		}
	}
}
