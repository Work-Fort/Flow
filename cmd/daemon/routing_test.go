// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"maps"
	"slices"
	"testing"

	"github.com/spf13/viper"

	"github.com/Work-Fort/Flow/internal/config"
	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
)

func TestInjectRouting(t *testing.T) {
	t.Cleanup(viper.Reset)
	viper.Reset()
	var cfg flowDaemon.ServerConfig
	if err := injectRouting(&cfg, "svc", nil); err != nil || cfg.WorkerDefaults.Routing != nil {
		t.Fatalf("without --hive-url: %+v, %v", cfg.WorkerDefaults.Routing, err)
	}

	viper.Set("hive-url", "https://hive.example")
	viper.Set(imageByRuntimeKey, "openai=img") // ignored
	if err := injectRouting(&cfg, "svc", nil); err != nil {
		t.Fatal(err)
	}
	r := cfg.WorkerDefaults.Routing
	if r == nil || r.Resolver == nil || r.Images == nil || r.Selector != nil || r.Limits != nil {
		t.Fatalf("routing = %+v", r)
	}

	viper.Set("allot-url", "https://allot.example")
	if err := injectRouting(&cfg, "svc", nil); err != nil || cfg.WorkerDefaults.Routing.Selector == nil || cfg.WorkerDefaults.Routing.Limits == nil {
		t.Fatalf("with --allot-url: %+v, %v", cfg.WorkerDefaults.Routing, err)
	}

	viper.Set("allot-client-cert", "/c.pem")
	if err := injectRouting(&cfg, "svc", nil); err == nil {
		t.Error("allot cert without key accepted")
	}
	viper.Set("allot-client-cert", "")
	viper.Set("hive-token-file", "/does/not/exist")
	if err := injectRouting(&cfg, "svc", nil); err == nil {
		t.Error("missing hive token file accepted")
	}
}

// In local mode, accounts come from the seeded Hive, and only with a keeper
// folder.
func TestInjectRouting_LocalAccounts(t *testing.T) {
	stored := &domain.LocalSettings{Peers: map[string]domain.LocalPeer{"hive": {BaseURL: "http://hive:17000", AdminKey: "hive-admin"}}}
	for name, tc := range map[string]struct {
		runtime, dir, login string
		stored              *domain.LocalSettings
		want                bool
	}{
		"seeded Hive":       {"local", "/srv/auth-keeper", "", stored, true},
		"login keeper only": {"local", "", "/srv/login-keeper", stored, true},
		"no keeper folder":  {"local", "", "", stored, false},
		"no Hive":           {"local", "/srv/auth-keeper", "", nil, false},
		"cluster":           {"nexus", "/srv/auth-keeper", "/srv/login-keeper", stored, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(viper.Reset)
			viper.Reset()
			viper.Set("worker-runtime", tc.runtime)
			viper.Set("local-auth-keeper-dir", tc.dir)
			viper.Set("local-login-keeper-dir", tc.login)
			var cfg flowDaemon.ServerConfig
			if err := injectRouting(&cfg, "svc", tc.stored); err != nil || (cfg.WorkerDefaults.Routing != nil) != tc.want {
				t.Errorf("routing = %+v, %v; want %v", cfg.WorkerDefaults.Routing, err, tc.want)
			}
		})
	}
}

func TestParseCredentialSourceShares(t *testing.T) {
	got, err := parseCredentialSourceShares(" openrouter-key = or-share ,claude-b=auth-b,")
	if err != nil || !maps.Equal(got, map[string]string{"openrouter-key": "or-share", "claude-b": "auth-b"}) {
		t.Errorf("got %v, %v", got, err)
	}
	if got, err := parseCredentialSourceShares(" "); err != nil || got != nil {
		t.Errorf("empty: %v, %v", got, err)
	}
	for _, bad := range []string{"openrouter-key", "=share", "ref=", "a=b,c"} {
		if _, err := parseCredentialSourceShares(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// routingEnv loads the daemon config from env as the daemon does.
func routingEnv(t *testing.T, env map[string]string) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	for k, v := range env {
		t.Setenv(k, v)
	}
	config.InitViper()
	NewCmd()
}

func TestInjectRouting_ShareDefaults(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want []string
	}{
		"unset":     {nil, nil},
		"empty":     {map[string]string{"FLOW_NEXUS_ROUTING_SHARES": ""}, []string{}},
		"blank":     {map[string]string{"FLOW_NEXUS_ROUTING_SHARES": " , "}, []string{}},
		"non-empty": {map[string]string{"FLOW_NEXUS_ROUTING_SHARES": "workfort-tools, media"}, []string{"workfort-tools", "media"}},
	} {
		t.Run(name, func(t *testing.T) {
			routingEnv(t, tc.env)
			var cfg flowDaemon.ServerConfig
			if err := injectRouting(&cfg, "svc", nil); err != nil {
				t.Fatal(err)
			}
			got := cfg.WorkerDefaults.RoutingShares
			if (got == nil) != (tc.want == nil) || !slices.Equal(got, tc.want) {
				t.Errorf("RoutingShares = %#v, want %#v", got, tc.want)
			}
		})
	}

	t.Run("flag", func(t *testing.T) {
		routingEnv(t, nil)
		cmd := NewCmd()
		if err := cmd.Flags().Parse([]string{"--" + routingSharesKey + "="}); err != nil {
			t.Fatal(err)
		}
		if got, err := routingShares(); err != nil || got == nil || len(got) != 0 {
			t.Errorf("--%s=: %#v, %v", routingSharesKey, got, err)
		}
	})

	t.Run("list", func(t *testing.T) {
		routingEnv(t, nil)
		viper.Set(routingSharesKey, []any{"a"})
		var cfg flowDaemon.ServerConfig
		if err := injectRouting(&cfg, "svc", nil); err == nil {
			t.Error("a list was accepted")
		}
	})

	t.Run("credential source shares", func(t *testing.T) {
		routingEnv(t, map[string]string{"FLOW_NEXUS_CREDENTIAL_SOURCE_SHARES": "openrouter-key=or-share"})
		var cfg flowDaemon.ServerConfig
		if err := injectRouting(&cfg, "svc", nil); err != nil || !maps.Equal(cfg.WorkerDefaults.CredentialSourceShares, map[string]string{"openrouter-key": "or-share"}) {
			t.Errorf("CredentialSourceShares = %v, %v", cfg.WorkerDefaults.CredentialSourceShares, err)
		}
		t.Setenv("FLOW_NEXUS_CREDENTIAL_SOURCE_SHARES", "openrouter-key")
		if err := injectRouting(&cfg, "svc", nil); err == nil {
			t.Error("malformed entry accepted")
		}
	})
}

func TestHiveConfig(t *testing.T) {
	t.Cleanup(viper.Reset)
	viper.Reset()
	cfg, err := serviceClientConfig("hive", "svc")
	if err != nil || cfg.BaseURL != "" {
		t.Fatalf("without --hive-url: %+v, %v", cfg, err)
	}

	viper.Set("hive-url", " https://hive.example ")
	if cfg, err = serviceClientConfig("hive", "svc"); err != nil {
		t.Fatal(err)
	}
	if cfg.BaseURL != "https://hive.example" || cfg.Name != "hive" || cfg.Token != "svc" {
		t.Fatalf("hive = %+v", cfg)
	}

	viper.Set("hive-client-cert", "/c.pem")
	viper.Set("hive-client-key", "/k.pem")
	if cfg, err = serviceClientConfig("hive", "svc"); err != nil {
		t.Fatal(err)
	}
	if cfg.ClientCert != "/c.pem" || cfg.ClientKey != "/k.pem" || cfg.Token != "" {
		t.Fatalf("mTLS hive = %+v", cfg)
	}

	viper.Set("hive-client-key", "")
	if cfg, err = serviceClientConfig("hive", "svc"); err == nil {
		t.Error("hive cert without key accepted")
	}
	viper.Set("hive-client-cert", "")
	viper.Set("hive-token-file", "/does/not/exist")
	if cfg, err = serviceClientConfig("hive", "svc"); err == nil {
		t.Error("missing hive token file accepted")
	}
}

func TestInjectRouting_AllotHubURL(t *testing.T) {
	t.Cleanup(viper.Reset)
	for _, hive := range []string{"", "https://hive.example"} {
		viper.Reset()
		viper.Set("hive-url", hive)
		var cfg flowDaemon.ServerConfig
		if err := injectRouting(&cfg, "svc", nil); err != nil {
			t.Fatal(err)
		}
		if _, ok := cfg.WorkerDefaults.Env[allotHubURLEnv]; ok {
			t.Errorf("hive=%q without --allot-url: env = %v", hive, cfg.WorkerDefaults.Env)
		}

		viper.Set("allot-url", "https://allot.example/")
		if err := injectRouting(&cfg, "svc", nil); err != nil {
			t.Fatal(err)
		}
		if got := cfg.WorkerDefaults.Env[allotHubURLEnv]; got != "https://allot.example" {
			t.Errorf("hive=%q: ALLOT_HUB_URL = %q, want trimmed allot URL", hive, got)
		}

		shared := map[string]string{allotHubURLEnv: "https://custom.example", "OTHER": "1"}
		cfg.WorkerDefaults.Env = shared
		if err := injectRouting(&cfg, "svc", nil); err != nil {
			t.Fatal(err)
		}
		if got := cfg.WorkerDefaults.Env[allotHubURLEnv]; got != "https://custom.example" {
			t.Errorf("hive=%q: existing ALLOT_HUB_URL overwritten: %q", hive, got)
		}

		shared = map[string]string{"OTHER": "1"}
		cfg.WorkerDefaults.Env = shared
		if err := injectRouting(&cfg, "svc", nil); err != nil {
			t.Fatal(err)
		}
		if _, ok := shared[allotHubURLEnv]; ok || cfg.WorkerDefaults.Env["OTHER"] != "1" {
			t.Errorf("hive=%q: shared map mutated or other env lost: shared=%v env=%v", hive, shared, cfg.WorkerDefaults.Env)
		}

		viper.Set("allot-client-cert", "/c.pem")
		if err := injectRouting(&cfg, "svc", nil); err == nil {
			t.Errorf("hive=%q: allot cert without key accepted", hive)
		}
	}
}

func TestInjectRouting_AuthParentShare(t *testing.T) {
	for raw, want := range map[string]string{"": "", " workfort-auth ": "workfort-auth"} {
		routingEnv(t, map[string]string{"FLOW_NEXUS_AUTH_PARENT_SHARE": raw})
		var cfg flowDaemon.ServerConfig
		if err := injectRouting(&cfg, "svc", nil); err != nil || cfg.WorkerDefaults.AuthParentShare != want {
			t.Errorf("%q: %q, %v", raw, cfg.WorkerDefaults.AuthParentShare, err)
		}
	}
	for _, bad := range []string{"workfort-auth/acct", "a,b", "..", "auth/", "auth/*", "a b"} {
		routingEnv(t, map[string]string{"FLOW_NEXUS_AUTH_PARENT_SHARE": bad})
		var cfg flowDaemon.ServerConfig
		if err := injectRouting(&cfg, "svc", nil); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
