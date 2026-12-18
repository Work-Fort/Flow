// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

const directHosts = "localhost,127.0.0.1,::1,host.docker.internal,host.containers.internal"

// setNetwork stores settings without validation, so that CABundle can be short.
func (f *queueFixture) setNetwork(t *testing.T, n domain.AgentNetwork) {
	t.Helper()
	if _, err := f.store.PutAgentNetwork(context.Background(), n); err != nil {
		t.Fatal(err)
	}
}

// wantNetworkFiles checks the network files of a worker, their variables, and
// that its environment holds no proxy address.
func wantNetworkFiles(t *testing.T, s domain.WorkerSpec, proxy, ca string) {
	t.Helper()
	got := map[string]string{}
	for _, f := range s.Secrets {
		if strings.HasPrefix(f.Path, "/run/workfort/network/") {
			got[f.Path] = f.Data.Reveal()
		}
	}
	want := map[string]string{}
	for _, f := range []struct{ name, path, data string }{
		{"ADJUTANT_PROXY_FILE", "/run/workfort/network/proxy.env", proxy},
		{"ADJUTANT_EXTRA_CA_FILE", "/run/workfort/network/extra-ca.pem", ca},
	} {
		v, set := s.Env[f.name]
		if set != (f.data != "") || (set && v != f.path) {
			t.Errorf("%s: %s = %q", s.WorkItemID, f.name, v)
		}
		if f.data != "" {
			want[f.path] = f.data
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s: files = %v, want %v", s.WorkItemID, got, want)
	}
	for k, v := range s.Env {
		if strings.Contains(v, "corp") || strings.HasSuffix(k, "_PROXY") {
			t.Errorf("%s: the environment has %s=%s", s.WorkItemID, k, v)
		}
	}
}

func TestAgentNetwork_Workers(t *testing.T) {
	f := newProviderFixture(t, `{"env":{"HIVE_URL":"https://My-Hive:8/x","ADJUTANT_EXTRA_CA_FILE":"/gone"}}`)
	f.svc.workers.defaults.Env = map[string]string{"FLOW_URL": "http://flow:17200", "HIVE_URL": "http://hive", "COMBINE_URL": "http://combine:1/x"}
	f.addProvider(t, domain.AgentProviderAnthropic, "work")

	f.startWith(t, "wi_none", "", `{}`)
	wantNetworkFiles(t, f.spec(t, "wi_none"), "", "")

	f.setNetwork(t, domain.AgentNetwork{HTTPProxy: "http://u:p%24@corp:1", HTTPSProxy: "http://corp:2", NoProxy: "a.example", CABundle: "pem"})
	f.startWith(t, "wi_all", "", `{}`)
	wantNetworkFiles(t, f.spec(t, "wi_all"), "HTTP_PROXY=http://u:p%24@corp:1\nHTTPS_PROXY=http://corp:2\n"+
		"NO_PROXY=a.example,"+directHosts+",flow,my-hive,combine\n", "pem")
	if n := len(f.spec(t, "wi_none").Secrets); n != 1 {
		t.Errorf("the running worker's spec changed: %d files", n)
	}

	f.setNetwork(t, domain.AgentNetwork{HTTPSProxy: "http://corp:2"})
	f.startWith(t, "wi_https", "", `{}`)
	wantNetworkFiles(t, f.spec(t, "wi_https"), "HTTPS_PROXY=http://corp:2\nNO_PROXY="+directHosts+",flow,my-hive,combine\n", "")

	f.setNetwork(t, domain.AgentNetwork{NoProxy: "a.example", CABundle: "pem"})
	f.startWith(t, "wi_ca", "", `{}`)
	wantNetworkFiles(t, f.spec(t, "wi_ca"), "", "pem")

	// A provider's own certificates are separate.
	own := "http://localhost:1"
	if err := f.store.CreateAgentProvider(context.Background(), &domain.AgentProvider{ID: "prv_own", Name: "own",
		Kind: domain.AgentProviderOpenAICompatible, Model: "m", BaseURL: own, CACert: "own-pem"}); err != nil {
		t.Fatal(err)
	}
	f.startWith(t, "wi_own", "", `{"agent_provider":"own"}`)
	s := f.spec(t, "wi_own")
	wantNetworkFiles(t, s, "", "pem")
	if s.Env["ADJUTANT_NATIVE_TLS_CA"] != "/run/workfort/provider/ca.pem" || s.Secrets[0].Data.Reveal() != "own-pem" {
		t.Errorf("the provider's certificates are missing: %v", s.Env)
	}
}

func TestAgentNetwork_OtherWorkers(t *testing.T) {
	for name, tc := range map[string]struct {
		providers *AgentProviderConfig
		ca        string
	}{"credentials file": {&AgentProviderConfig{CredentialsFile: true}, "pem"}, "not local": {nil, ""}} {
		t.Run(name, func(t *testing.T) {
			f := newProviderFixture(t, `{}`)
			f.svc.workers.defaults.AgentProviders = tc.providers
			f.setNetwork(t, domain.AgentNetwork{CABundle: "pem"})
			f.startWith(t, "wi_a", "", `{}`)
			wantNetworkFiles(t, f.spec(t, "wi_a"), "", tc.ca)
			_, err := f.svc.GetAgentNetwork(context.Background())
			if local := tc.providers != nil; (err == nil) != local || (!local && !errors.Is(err, domain.ErrInvalidState)) {
				t.Errorf("get: %v", err)
			}
		})
	}
}
