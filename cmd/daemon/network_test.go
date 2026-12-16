// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/spf13/viper"

	"github.com/Work-Fort/Flow/internal/domain"
)

type fixedNetwork struct {
	domain.AgentNetworkStore
	n domain.AgentNetwork
}

func (f fixedNetwork) GetAgentNetwork(context.Context) (domain.AgentNetwork, error) { return f.n, nil }

// Only GitHub is reached through the proxy of the network settings, and only in
// local mode.
func TestNetworkSettingsAreForGitHub(t *testing.T) {
	var uses atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		uses.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer proxy.Close()
	store := fixedNetwork{n: domain.AgentNetwork{HTTPProxy: domain.Secret(proxy.URL)}}
	for _, tc := range []struct {
		runtime, forge string
		want           int32
	}{{"local", "github", 1}, {"local", "combine", 0}, {"", "github", 0}} {
		viper.Reset()
		t.Cleanup(viper.Reset)
		viper.Set("worker-runtime", tc.runtime)
		viper.Set("github-api-url", "http://github.invalid")
		viper.Set("combine-url", "http://combine.invalid")
		forges, err := buildForgeRegistry(store, nil)
		if err != nil {
			t.Fatal(err)
		}
		forge, ok := forges.Get(tc.forge)
		if !ok {
			t.Fatalf("no %s", tc.forge)
		}
		uses.Store(0)
		_, err = forge.GetIssue(t.Context(), "a/b", 1)
		if got := uses.Load(); got != tc.want || (err == nil) != (tc.want == 1) {
			t.Errorf("runtime %q, %s: %d proxy requests, want %d (err %v)", tc.runtime, tc.forge, got, tc.want, err)
		}
	}
}
