// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCLI_ItemsUpdateAndUIConfigFlags(t *testing.T) {
	seen := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seen[r.Method+" "+r.URL.Path] = body
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "x"})
	}))
	defer srv.Close()
	tokFile := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokFile, []byte("flk_cli_tok\n"), 0600); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) {
		t.Helper()
		root := newTestRoot(t, srv.URL, tokFile)
		root.SetOut(&bytes.Buffer{})
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	check := func(key string, want map[string]any) {
		t.Helper()
		if got := seen[key]; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s body = %v, want %v", key, got, want)
		}
	}

	run("items", "update", "wi_1", "--priority", "high", "--description", "",
		"--fields-patch", `{"a":null,"b":1}`, "--expected-updated-at", "2026-12-14T03:10:45.123456Z")
	check("PATCH /v1/items/wi_1", map[string]any{
		"priority": "high", "description": "",
		"fields_patch":        map[string]any{"a": nil, "b": float64(1)},
		"expected_updated_at": "2026-12-14T03:10:45.123456Z",
	})

	run("templates", "create", "--name", "t", "--ui-config", `{"v":1}`)
	check("POST /v1/templates", map[string]any{"name": "t", "description": "", "ui_config": map[string]any{"v": float64(1)}})

	run("templates", "update", "tpl_1", "--ui-config", "null")
	check("PATCH /v1/templates/tpl_1", map[string]any{"ui_config": nil})

	run("instances", "create", "--template", "tpl_1", "--team", "tm", "--name", "n", "--ui-config", `{"k":"v"}`)
	check("POST /v1/instances", map[string]any{"template_id": "tpl_1", "team_id": "tm", "name": "n", "ui_config": map[string]any{"k": "v"}})

	run("instances", "update", "ins_1", "--ui-config", `{"k":"w"}`)
	check("PATCH /v1/instances/ins_1", map[string]any{"ui_config": map[string]any{"k": "w"}})

	run("templates", "create", "--name", "t", "--protected")
	check("POST /v1/templates", map[string]any{"name": "t", "description": "", "protected": true})
	run("templates", "update", "tpl_1", "--protected=false")
	check("PATCH /v1/templates/tpl_1", map[string]any{"protected": false})
	run("instances", "update", "ins_1", "--protected")
	check("PATCH /v1/instances/ins_1", map[string]any{"protected": true})
}
