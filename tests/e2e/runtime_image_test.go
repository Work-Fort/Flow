// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// answerRuntimeImage answers Hive's image lookup with "<runtime>-image", and
// reports whether r was one.
func answerRuntimeImage(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/v1/runtime-images/resolve" {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	rt := r.URL.Query().Get("runtime")
	_, _ = fmt.Fprintf(w, `{"runtime":%q,"tool_set":"dev","image":%q}`, rt, rt+"-image")
	return true
}

// imageNexus is a vmNexus that records the image of every VM it creates.
type imageNexus struct {
	*vmNexus
	imageMu sync.Mutex
	images  []string
}

func (n *imageNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && r.URL.Path == "/v1/vms" {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var b struct{ Image string }
		_ = json.Unmarshal(body, &b)
		n.imageMu.Lock()
		n.images = append(n.images, b.Image)
		n.imageMu.Unlock()
	}
	n.vmNexus.ServeHTTP(w, r)
}

func (n *imageNexus) created() []string {
	n.imageMu.Lock()
	defer n.imageMu.Unlock()
	return slices.Clone(n.images)
}

// A worker boots the image Hive names for its profile's runtime. While Hive has
// none the item waits, and it never boots the default image.
func TestRuntimeImage(t *testing.T) {
	nexus := &imageNexus{vmNexus: &vmNexus{vms: map[string]string{}}}
	nexusSrv := httptest.NewServer(nexus)
	t.Cleanup(nexusSrv.Close)
	var hasImage atomic.Bool
	hive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/runtime-images/resolve" && (!hasImage.Load() || r.URL.Query().Get("tool_set") != "dev"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"title":"Not Found","status":404,"detail":"no image","runtime":"adjutant-native","tool_set":"dev"}`)
		case answerRuntimeImage(w, r):
		case r.URL.Path == "/v1/profiles/resolve-candidates":
			_, _ = io.WriteString(w, `{"strategy":"s","candidates":[{"id":"one:m","credential_source":"secret","allot":{"account":"one"},"profile":{"runtime":"native","model":"m"}}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(hive.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+nexusSrv.URL),
		harness.WithEnvExtraArgs("--hive-url", hive.URL))
	t.Cleanup(func() { env.Cleanup(t) })
	e := &resourceEnv{Env: env, c: harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))}
	project := e.post(t, "/v1/projects", map[string]any{"name": "alpha", "channel_name": "#alpha"})
	inst := e.post(t, "/v1/instances", instanceBody(project, map[string]any{"keep_resources_in_scope": false, "notify_channel": "alpha", "tool_set": "dev"}))
	item := e.start(t, inst, "alpha")
	e.waitFor(t, item, "waiting_for_image")
	eventually(t, "a notice", func() bool {
		return slices.ContainsFunc(env.Sharkfin.Messages(), func(m harness.SharkfinMessage) bool {
			return strings.Contains(m.Body, item) && strings.Contains(m.Body, "no native image for tool set dev")
		})
	})
	if got := nexus.created(); len(got) != 0 {
		t.Fatalf("VMs created on %v without a fitting image", got)
	}

	hasImage.Store(true)
	if status, body, err := e.c.PostJSON("/v1/items/"+item+"/worker/restart", nil, nil); err != nil || status >= 300 {
		t.Fatalf("restart: status=%d body=%s err=%v", status, body, err)
	}
	e.waitFor(t, item, "running")
	if got := nexus.created(); !slices.Equal(got, []string{"native-image"}) {
		t.Errorf("VMs created on %v", got)
	}
}
