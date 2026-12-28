// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/runtime/stub"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const providersPolicy = `{"flow": [
	{"project": "*", "principals": ["boss"], "capabilities": ["*"]},
	{"project": "*", "principals": ["reader"], "capabilities": ["provider:read"]},
	{"project": "*", "principals": ["manager"], "capabilities": ["provider:manage"]},
	{"project": "*", "principals": ["worker"], "capabilities": ["work_item:read", "work_item:write"]}
]}`

type providersEnv struct {
	t     *testing.T
	mux   *http.ServeMux
	store domain.Store
	seen  strings.Builder // every response body
}

func newProvidersEnv(t *testing.T, providers *workflow.AgentProviderConfig) *providersEnv {
	t.Helper()
	return newProvidersEnvWith(t, stub.New(), providers)
}

func newProvidersEnvWith(t *testing.T, launcher domain.WorkerLauncher, providers *workflow.AgentProviderConfig) *providersEnv {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(path, []byte(providersPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := policy.NewReloader(ctx, path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pol.Close)
	svc := workflow.New(store, nil, evaluators.New()).WithWorkers(launcher, workflow.WorkerDefaults{AgentProviders: providers})
	t.Cleanup(svc.WaitWorkers)
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	authz := NewAuthzService(store, pol)
	registerAgentProviderRoutes(api, svc, authz)
	registerAgentNetworkRoutes(api, svc, authz)
	registerInstanceRoutes(api, store, svc, authz)
	registerWorkItemRoutes(api, store, svc, authz)
	return &providersEnv{t: t, mux: mux, store: store}
}

// do sends body (a string as is, anything else as JSON) and checks the status.
func (e *providersEnv) do(user string, status int, method, path string, body any) map[string]any {
	e.t.Helper()
	raw, ok := body.(string)
	if !ok && body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		raw = string(b)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(flowauth.ContextWithIdentity(req.Context(), flowauth.Identity{Subject: user, Username: user, AuthMethod: "oidc"}))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	e.seen.WriteString(rec.Body.String())
	if rec.Code != status {
		e.t.Fatalf("%s %s as %s: status %d, want %d: %s", method, path, user, rec.Code, status, rec.Body)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

type obj = map[string]any

// signInLauncher is a stub launcher that keeps sign-in volumes.
type signInLauncher struct {
	*stub.Driver
	volumes map[string]string // volume -> mount
	inUse   map[string]bool
}

func (l *signInLauncher) CreateSignInVolume(_ context.Context, _ string, si domain.WorkerSignIn) error {
	l.volumes[si.Volume] = si.Mount
	return nil
}

func (l *signInLauncher) CheckSignInVolumeUnused(_ context.Context, volume string) error {
	if l.inUse[volume] {
		return domain.ErrHasDependencies
	}
	return nil
}

func (l *signInLauncher) RemoveSignInVolume(_ context.Context, volume string) error {
	delete(l.volumes, volume)
	return nil
}

func TestAgentProviderRoutes_SignIn(t *testing.T) {
	l := &signInLauncher{Driver: stub.New(), volumes: map[string]string{}, inUse: map[string]bool{}}
	e := newProvidersEnvWith(t, l, &workflow.AgentProviderConfig{APIImage: "img"})
	const root = "/v1/agent-providers"

	key := e.do("manager", 201, "POST", root, obj{"name": "key", "kind": "anthropic", "secret": "zz-secret", "model": "claude"})
	if _, ok := key["volume_name"]; ok {
		t.Errorf("API-key provider has a volume: %v", key)
	}
	for _, kind := range []string{"claude", "antigravity", "github_copilot"} {
		p := e.do("manager", 201, "POST", root, obj{"name": kind, "kind": kind, "model": "m"})
		id := p["id"].(string)
		if p["status"] != "sign_in_required" || p["volume_name"] != "workfort-signin-"+id || p["has_secret"] != false {
			t.Errorf("%s created = %v", kind, p)
		}
		if _, ok := l.volumes["workfort-signin-"+id]; !ok {
			t.Errorf("%s: volume not created: %v", kind, l.volumes)
		}
		// Renaming keeps it waiting for a sign-in.
		if got := e.do("manager", 200, "PATCH", root+"/"+id, obj{"name": kind + "-2", "model": "m2"}); got["status"] != "sign_in_required" {
			t.Errorf("%s patched = %v", kind, got)
		}
		e.do("manager", 422, "PATCH", root+"/"+id, obj{"secret": "zz-secret"})
		e.do("reader", 403, "POST", root+"/"+id+"/signed-in", nil)
		got := e.do("manager", 200, "POST", root+"/"+id+"/signed-in", nil)
		if got["status"] != "ready" || got["volume_name"] != "workfort-signin-"+id || got["name"] != kind+"-2" {
			t.Errorf("%s signed in = %v", kind, got)
		}
	}
	e.do("manager", 422, "POST", root+"/"+key["id"].(string)+"/signed-in", nil)
	e.do("manager", 404, "POST", root+"/prv_x/signed-in", nil)

	claude := e.do("manager", 201, "POST", root, obj{"name": "claude-b", "kind": "claude", "model": "m"})
	id, volume := claude["id"].(string), claude["volume_name"].(string)
	l.inUse[volume] = true
	e.do("manager", 409, "DELETE", root+"/"+id, nil)
	if _, ok := l.volumes[volume]; !ok {
		t.Error("volume removed while in use")
	}
	e.do("reader", 200, "GET", root+"/"+id, nil)
	l.inUse[volume] = false
	e.do("manager", 204, "DELETE", root+"/"+id, nil)
	if _, ok := l.volumes[volume]; ok {
		t.Error("volume not removed with its provider")
	}
	if strings.Contains(e.seen.String(), "zz-secret") {
		t.Error("a response contains the secret")
	}
}

func TestAgentProviderRoutes_SignedInNeedsProviders(t *testing.T) {
	e := newProvidersEnv(t, &workflow.AgentProviderConfig{APIImage: "img", CredentialsFile: true})
	e.do("manager", 409, "POST", "/v1/agent-providers/prv_x/signed-in", nil)
	e = newProvidersEnv(t, nil)
	e.do("manager", 409, "POST", "/v1/agent-providers/prv_x/signed-in", nil)
}

func TestAgentProviderRoutes(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	log.SetLevel(log.DebugLevel)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetLevel(log.InfoLevel) })
	e := newProvidersEnv(t, &workflow.AgentProviderConfig{APIImage: "img"})
	const root = "/v1/agent-providers"
	const secret = "zz-secret"

	first := e.do("manager", 201, "POST", root, obj{"name": "work", "kind": "anthropic", "secret": secret, "model": "claude"})
	if first["is_default"] != true || first["has_secret"] != true || first["status"] != "ready" || first["updated_at"] == nil || first["base_url"] != "" || first["auth"] != "api_key" {
		t.Errorf("created = %v", first)
	}
	second := e.do("manager", 201, "POST", root, obj{"name": "mac", "kind": "openai_compatible", "model": "q", "base_url": "http://localhost:11434/v1/"})
	if second["is_default"] != false || second["has_secret"] != false || second["base_url"] != "http://localhost:11434/v1/" || second["auth"] != "" {
		t.Errorf("created = %v", second)
	}
	id1, id2 := root+"/"+first["id"].(string), root+"/"+second["id"].(string)

	for name, tc := range map[string]struct {
		body any
		want string
	}{
		"antigravity":     {obj{"name": "n", "kind": "antigravity", "model": "m", "secret": secret}, "do not accept a secret"},
		"copilot":         {obj{"name": "n", "kind": "github_copilot", "model": "m", "base_url": "http://h"}, "not base_url"},
		"unknown kind":    {obj{"name": "n", "kind": secret}, "kind must be"},
		"subscription":    {obj{"name": "n", "kind": "anthropic", "model": "m", "secret": "sk-ant-oat01-" + secret}, "subscription"},
		"missing url":     {obj{"name": "n", "kind": "openai_compatible", "model": "m", "secret": secret}, "base_url"},
		"unknown auth":    {obj{"name": "n", "kind": "anthropic", "model": "m", "secret": secret, "auth": secret}, "auth must be"},
		"unknown field":   {obj{"name": "n", "kind": "anthropic", "model": "m", "secret": secret, "x": secret}, "no fields other than"},
		"wrong type":      {obj{"name": "n", "secret": []string{secret}}, "no fields other than"},
		"broken JSON":     {`{"secret":"` + secret, "no fields other than"},
		"two values":      {`{} "` + secret + `"`, "no fields other than"},
		"null":            {`null`, "no fields other than"},
		"not one line":    {obj{"name": "n", "kind": "anthropic", "model": "m", "secret": secret + "\nx"}, "one line"},
		"url with a user": {obj{"name": "n", "kind": "openai_compatible", "model": "m", "base_url": "http://u:" + secret + "@h"}, "user name"},
	} {
		if out := e.do("manager", 422, "POST", root, tc.body); !strings.Contains(out["detail"].(string), tc.want) {
			t.Errorf("%s: %v, want %q", name, out, tc.want)
		}
	}
	pad := func(n int) string {
		const frame = `{"name":""}`
		return `{"name":"` + strings.Repeat("a", n-len(frame)) + `"}`
	}
	e.do("manager", 422, "POST", root, pad(64<<10))
	e.do("manager", 413, "POST", root, pad(64<<10+1))
	e.do("manager", 409, "POST", root, obj{"name": "work", "kind": "anthropic", "secret": secret, "model": "m"})

	if got := e.do("manager", 200, "PATCH", id1, obj{"model": "m2", "auth": "bearer"}); got["model"] != "m2" || got["auth"] != "bearer" || got["has_secret"] != true {
		t.Errorf("patched = %v", got)
	}
	if out := e.do("manager", 422, "PATCH", id1, obj{"kind": "openai_compatible"}); !strings.Contains(out["detail"].(string), "kind cannot") {
		t.Errorf("kind change: %v", out)
	}
	e.do("manager", 422, "PATCH", id1, obj{"secret": ""})
	e.do("manager", 404, "PATCH", root+"/prv_x", obj{"model": "m"})
	e.do("reader", 200, "GET", root, nil)
	e.do("reader", 200, "GET", id1, nil)
	e.do("reader", 404, "GET", root+"/prv_x", nil)
	e.do("manager", 409, "DELETE", id1, nil) // the default
	e.do("manager", 404, "PUT", root+"/default", obj{"id": "prv_x"})
	if got := e.do("manager", 200, "PUT", root+"/default", obj{"id": second["id"]}); got["is_default"] != true || got["name"] != "mac" {
		t.Errorf("default = %v", got)
	}

	for _, c := range []struct{ user, method, path string }{
		{"worker", "GET", root}, {"worker", "GET", id1}, {"worker", "POST", root}, {"worker", "PATCH", id1}, {"worker", "DELETE", id1},
		{"worker", "PUT", root + "/default"}, {"reader", "POST", root}, {"reader", "PATCH", id1}, {"reader", "DELETE", id1},
		{"reader", "PUT", root + "/default"}, {"manager", "GET", root},
	} {
		body := any(obj{"id": "x"})
		if c.method == "GET" {
			body = nil
		}
		e.do(c.user, 403, c.method, c.path, body)
	}

	// Choosing a provider.
	inst := func(provider any) obj {
		return obj{"template_id": workflow.BuiltinDualForgeSDLCTemplateID, "team_id": "t", "name": "n",
			"integration_configs": []obj{{"adapter_type": "runtime", "config": obj{"agent_provider": provider}}}}
	}
	e.do("boss", 422, "POST", "/v1/instances", inst("gone"))
	e.do("boss", 422, "POST", "/v1/instances", inst(5))
	ins := "/v1/instances/" + e.do("boss", 201, "POST", "/v1/instances", inst("mac"))["id"].(string)
	e.do("boss", 422, "PATCH", ins, obj{"integration_configs": inst("gone")["integration_configs"]})
	e.do("worker", 422, "POST", ins+"/items", obj{"title": "t", "fields": obj{"agent_provider": "gone"}})
	item := "/v1/items/" + e.do("worker", 201, "POST", ins+"/items", obj{"title": "t", "fields": obj{"agent_provider": "work"}})["id"].(string)
	e.do("worker", 422, "PATCH", item, obj{"fields_patch": obj{"agent_provider": "gone"}})
	e.do("worker", 422, "PATCH", item, obj{"fields_patch": obj{"agent_model": "a\nb"}})
	e.do("worker", 422, "PATCH", item, obj{"fields": obj{"agent_provider": "gone"}})
	e.do("manager", 409, "DELETE", id1, nil) // the item names it
	e.do("worker", 200, "PATCH", item, obj{"fields_patch": obj{"agent_provider": nil}})
	e.do("manager", 204, "DELETE", id1, nil)
	e.do("manager", 409, "DELETE", id2, nil) // the instance names it

	events, err := e.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, ev := range events {
		types = append(types, string(ev.Type))
		if ev.Type == domain.AuditEventWorkItemUpdated { // the worker dropped the item's provider
			continue
		}
		var p map[string]string
		if json.Unmarshal(ev.Payload, &p) != nil || len(p) != 3 || p["name"] == "" || p["kind"] == "" || p["actor"] != "manager" {
			t.Errorf("audit payload = %s", ev.Payload)
		}
	}
	if got := strings.Join(types, " "); got != "agent_provider_added agent_provider_added agent_provider_updated agent_provider_default_changed work_item_updated agent_provider_removed" {
		t.Errorf("audit events = %s", got)
	}
	audit, _ := json.Marshal(events)
	for what, s := range map[string]string{"a response": e.seen.String(), "the audit log": string(audit), "the log": logs.String()} {
		if strings.Contains(s, secret) {
			t.Errorf("%s reveals the secret", what)
		}
	}
}

func TestAgentProviderRoutes_Conflicts(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg  *workflow.AgentProviderConfig
		want string
		read int
	}{
		"not local":        {nil, "only available in local mode", 409},
		"credentials file": {&workflow.AgentProviderConfig{CredentialsFile: true}, "--local-model-credentials-file", 200},
	} {
		t.Run(name, func(t *testing.T) {
			e := newProvidersEnv(t, tc.cfg)
			e.do("reader", tc.read, "GET", "/v1/agent-providers", nil)
			for _, c := range [][3]string{{"POST", "", `{}`}, {"PATCH", "/prv_1", `{}`}, {"PUT", "/default", `{"id":"x"}`}} {
				out := e.do("manager", 409, c[0], "/v1/agent-providers"+c[1], c[2])
				if !strings.Contains(out["detail"].(string), tc.want) {
					t.Errorf("%s: %v", c[0], out)
				}
			}
			if tc.cfg == nil {
				e.do("reader", 409, "GET", "/v1/agent-providers/prv_1", nil)
				e.do("manager", 409, "DELETE", "/v1/agent-providers/prv_1", nil)
			}
		})
	}
}
