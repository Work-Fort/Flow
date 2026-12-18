// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"testing"

	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
)

func TestParseImageByRuntime(t *testing.T) {
	got, err := parseImageByRuntime(" claude-acp = img-acp ,openai=img-openai,")
	if err != nil || len(got) != 2 || got["claude-acp"] != "img-acp" || got["openai"] != "img-openai" {
		t.Errorf("got %v, %v", got, err)
	}
	if got, err := parseImageByRuntime(""); err != nil || got != nil {
		t.Errorf("empty: %v, %v", got, err)
	}
	for _, bad := range []string{"openai", "=img", "rt="} {
		if _, err := parseImageByRuntime(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestInjectRouting(t *testing.T) {
	t.Cleanup(viper.Reset)
	viper.Reset()
	var cfg flowDaemon.ServerConfig
	if err := injectRouting(&cfg, "svc"); err != nil || cfg.WorkerDefaults.Routing != nil {
		t.Fatalf("without --hive-url: %+v, %v", cfg.WorkerDefaults.Routing, err)
	}

	viper.Set("hive-url", "https://hive.example")
	viper.Set(imageByRuntimeKey, "openai=img")
	if err := injectRouting(&cfg, "svc"); err != nil {
		t.Fatal(err)
	}
	r := cfg.WorkerDefaults.Routing
	if r == nil || r.Resolver == nil || r.Selector != nil || cfg.WorkerDefaults.ImageByRuntime["openai"] != "img" {
		t.Fatalf("routing = %+v", r)
	}

	viper.Set("allot-url", "https://allot.example")
	if err := injectRouting(&cfg, "svc"); err != nil || cfg.WorkerDefaults.Routing.Selector == nil {
		t.Fatalf("with --allot-url: %+v, %v", cfg.WorkerDefaults.Routing, err)
	}

	viper.Set("allot-client-cert", "/c.pem")
	if err := injectRouting(&cfg, "svc"); err == nil {
		t.Error("allot cert without key accepted")
	}
	viper.Set("allot-client-cert", "")
	viper.Set("hive-token-file", "/does/not/exist")
	if err := injectRouting(&cfg, "svc"); err == nil {
		t.Error("missing hive token file accepted")
	}
}
