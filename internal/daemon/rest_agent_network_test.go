// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

func TestAgentNetworkRoutes(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	log.SetLevel(log.DebugLevel)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetLevel(log.InfoLevel) })
	// The settings also work while a credentials file replaces the providers.
	e := newProvidersEnv(t, &workflow.AgentProviderConfig{CredentialsFile: true})
	tlsSrv := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsSrv.Close()
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw}))
	const path, secret = "/v1/agent-network", "zz-secret"
	want := func(got, n obj) {
		t.Helper()
		all := obj{"http_proxy": "", "http_proxy_has_credentials": false, "https_proxy": "", "https_proxy_has_credentials": false, "no_proxy": "", "ca_bundle": ""}
		maps.Copy(all, n)
		delete(got, "$schema")
		if !maps.Equal(got, all) {
			t.Errorf("got %v, want %v", got, all)
		}
	}

	want(e.do("reader", 200, "GET", path, nil), obj{})
	first := obj{"http_proxy": "http://zz-user:" + secret + "@proxy:1", "https_proxy": "http://proxy:2", "no_proxy": "a,b", "ca_bundle": cert}
	shown := obj{"http_proxy": "http://proxy:1", "http_proxy_has_credentials": true, "https_proxy": "http://proxy:2", "no_proxy": "a,b", "ca_bundle": cert}
	want(e.do("manager", 200, "PUT", path, first), shown)
	e.do("manager", 200, "PUT", path, first) // no change, so no audit event
	want(e.do("reader", 200, "GET", path, nil), shown)
	if n, err := e.store.GetAgentNetwork(context.Background()); err != nil || n.HTTPProxy.Reveal() != first["http_proxy"] {
		t.Errorf("the stored address lacks the password: %v", err)
	}

	for name, tc := range map[string]struct {
		body any
		want string
	}{
		"bad proxy":     {obj{"http_proxy": "ftp://u:" + secret + "@h"}, "http_proxy must be"},
		"line break":    {obj{"https_proxy": "http://u:" + secret + "@h\nX=1"}, "https_proxy must not contain"},
		"bad no_proxy":  {obj{"no_proxy": secret + "\n"}, "no_proxy must not contain"},
		"bad bundle":    {obj{"ca_bundle": secret}, "ca_bundle must contain only"},
		"unknown field": {obj{"insecure": secret}, "no fields other than"},
		"wrong type":    {obj{"http_proxy": []string{secret}}, "no fields other than"},
		"broken JSON":   {`{"http_proxy":"` + secret, "no fields other than"},
		"null":          {`null`, "no fields other than"},
	} {
		if out := e.do("manager", 422, "PUT", path, tc.body); !strings.Contains(out["detail"].(string), tc.want) {
			t.Errorf("%s: %v, want %q", name, out, tc.want)
		}
	}
	e.do("manager", 413, "PUT", path, `{"ca_bundle":"`+strings.Repeat("a", maxNetworkBody)+`"}`)
	want(e.do("reader", 200, "GET", path, nil), shown) // refused changes change nothing

	e.do("worker", 403, "GET", path, nil)
	e.do("worker", 403, "PUT", path, obj{})
	e.do("reader", 403, "PUT", path, obj{})
	e.do("manager", 403, "GET", path, nil)

	// Sending a result back is allowed, and drops what it lacks.
	want(e.do("manager", 200, "PUT", path, shown), obj{"http_proxy": "http://proxy:1", "https_proxy": "http://proxy:2", "no_proxy": "a,b", "ca_bundle": cert})
	want(e.do("manager", 200, "PUT", path, obj{"https_proxy": "http://proxy:2", "no_proxy": ""}), obj{"https_proxy": "http://proxy:2"})
	want(e.do("manager", 200, "PUT", path, obj{}), obj{})

	events, err := e.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ev := range events {
		if ev.Type != domain.AuditEventAgentNetworkUpdated || ev.AgentID != "manager" {
			t.Errorf("event = %+v", ev)
		}
		got = append(got, string(ev.Payload))
	}
	wantEvents := []string{`["http_proxy","https_proxy","no_proxy","ca_bundle"]`, `["http_proxy"]`, `["http_proxy","no_proxy","ca_bundle"]`, `["https_proxy"]`}
	if len(got) != len(wantEvents) {
		t.Fatalf("events = %v", got)
	}
	for i, fields := range wantEvents {
		var p struct {
			Actor  string          `json:"actor"`
			Fields json.RawMessage `json:"fields"`
		}
		if err := json.Unmarshal([]byte(got[i]), &p); err != nil || p.Actor != "manager" || strings.ReplaceAll(string(p.Fields), " ", "") != fields {
			t.Errorf("event %d = %s, want fields %s", i, got[i], fields)
		}
	}
	for what, s := range map[string]string{"a response": e.seen.String(), "the audit log": strings.Join(got, ""), "the log": logs.String()} {
		if strings.Contains(s, secret) || strings.Contains(s, "zz-user") {
			t.Errorf("%s reveals the credentials", what)
		}
	}
	if strings.Contains(strings.Join(got, "")+logs.String(), "proxy:") {
		t.Error("the audit log or the log reveals a proxy address")
	}
}

func TestAgentNetworkRoutes_NotLocal(t *testing.T) {
	e := newProvidersEnv(t, nil)
	for _, out := range []obj{e.do("reader", 409, "GET", "/v1/agent-network", nil), e.do("manager", 409, "PUT", "/v1/agent-network", obj{})} {
		if !strings.Contains(out["detail"].(string), "only available in local mode") {
			t.Errorf("got %v", out)
		}
	}
}
