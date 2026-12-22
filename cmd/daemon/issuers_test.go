// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
)

func TestResolveExtraIssuers(t *testing.T) {
	main := flowauth.OIDCConfig{Issuer: "https://id.example", CacheFile: "/c/main.json"}
	for _, raw := range []any{nil, "", " ", "[]"} {
		if got, err := resolveExtraIssuers(raw, flowauth.OIDCConfig{}); err != nil || len(got) != 0 {
			t.Errorf("%#v: %v, %v", raw, got, err)
		}
	}

	file := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(file, []byte("oidc-extra-issuers:\n  - issuer: https://testers.example\n    client_id: flow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := viper.New()
	v.SetConfigFile(file)
	if err := v.ReadInConfig(); err != nil {
		t.Fatal(err)
	}
	want := flowauth.Namespace{SubjectPrefix: "tester:", UsernamePrefix: "t-", GroupsPrefix: "tester:"}
	for name, raw := range map[string]any{
		"json": `[{"issuer":"https://testers.example","client_id":"flow"}]`,
		"yaml": v.Get(extraIssuersKey),
	} {
		got, err := resolveExtraIssuers(raw, main)
		if err != nil || len(got) != 1 || got[0].Issuer != "https://testers.example" || got[0].ClientID != "flow" || *got[0].Namespace != want {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	got, err := resolveExtraIssuers(`[{"issuer":"https://g.example","audiences":["a"],"subject_prefix":"guest:","username_prefix":"g-","groups_prefix":"gg:"}]`, main)
	if err != nil || *got[0].Namespace != (flowauth.Namespace{SubjectPrefix: "guest:", UsernamePrefix: "g-", GroupsPrefix: "gg:"}) {
		t.Errorf("own prefixes: %+v, %v", got, err)
	}

	for name, raw := range map[string]string{
		"not json":      `https://testers.example`,
		"unknown field": `[{"issuer":"https://t.example","client_id":"flow","prefix":"x"}]`,
		"trailing data": `[{"issuer":"https://t.example","client_id":"flow"}] []`,
		"no issuer":     `[{"client_id":"flow"}]`,
		"no audience":   `[{"issuer":"https://t.example"}]`,
		"shared cache":  `[{"issuer":"https://t.example","client_id":"flow","jwks_cache_file":"/c/main.json"}]`,
	} {
		if got, err := resolveExtraIssuers(raw, main); err == nil {
			t.Errorf("%s: accepted as %+v", name, got)
		}
	}
	if _, err := resolveExtraIssuers(`[{"issuer":"https://t.example","client_id":"flow"}]`, flowauth.OIDCConfig{}); err == nil {
		t.Error("accepted without a main issuer")
	}
}
