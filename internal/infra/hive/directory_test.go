// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

const directoryBody = `{"principals":[
	{"kind":"user","principal":"sub-kaz","username":"Kaz","display_name":"Kaz W","teams":["core"],"team_id":"tm_1","is_lead":true},
	{"kind":"agent","principal":"agt_flow","username":"flow-lead","teams":["flow"],"agent_access_state":"AGENT_ACCESS_STATE_ACTIVE"},
	{"kind":"user","principal":"","username":"ghost"}
]}`

func newTestDirectory(t *testing.T, h http.HandlerFunc) (*Directory, *time.Time) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	d, err := NewDirectory(svcclient.Config{BaseURL: srv.URL, Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	d.now = func() time.Time { return now }
	return d, &now
}

func TestDirectory_DecodeAndCache(t *testing.T) {
	var calls, revalidated atomic.Int32
	d, now := newTestDirectory(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/directory/principals" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("authorization = %q", got)
		}
		if r.Header.Get("If-None-Match") == `"v1"` {
			revalidated.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(directoryBody))
	})
	ctx := context.Background()
	got, err := d.ListPrincipals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("principals = %+v", got)
	}
	kaz, agent := got[0], got[1]
	if kaz.Kind != "user" || kaz.Principal != "sub-kaz" || kaz.Username != "Kaz" || kaz.DisplayName != "Kaz W" ||
		len(kaz.Teams) != 1 || kaz.Teams[0] != "core" || kaz.TeamID != "tm_1" || !kaz.IsLead || !kaz.Enabled {
		t.Errorf("user = %+v", kaz)
	}
	if agent.Principal != "agt_flow" || len(agent.Teams) != 1 || agent.Teams[0] != "flow" || !agent.Enabled {
		t.Errorf("agent = %+v", agent)
	}

	// Within the TTL: served from the cache.
	got[0].Username = "changed by caller"
	if again, _ := d.ListPrincipals(ctx); calls.Load() != 1 || again[0].Username != "Kaz" {
		t.Errorf("calls = %d, cached = %+v", calls.Load(), again)
	}

	// After the TTL: revalidated with If-None-Match, 304 keeps the copy.
	*now = now.Add(DirectoryTTL + time.Second)
	again, err := d.ListPrincipals(ctx)
	if err != nil || len(again) != 2 || calls.Load() != 2 || revalidated.Load() != 1 {
		t.Errorf("after ttl: %v %v calls=%d revalidated=%d", again, err, calls.Load(), revalidated.Load())
	}
	// The 304 refreshed the TTL.
	if _, _ = d.ListPrincipals(ctx); calls.Load() != 2 {
		t.Errorf("calls = %d after refresh", calls.Load())
	}
}

// Only an explicitly active agent is enabled. These are the vectors of Proto's
// contract-tests/hive_directory_access_state.json.
func TestDirectory_AgentAccessState(t *testing.T) {
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "hive_directory_access_state.json"))
	if err != nil {
		t.Fatal(err)
	}
	type vector struct {
		ID      string          `json:"id"`
		Allowed []string        `json:"allowed"`
		Body    json.RawMessage `json:"body"`
	}
	var vectors struct {
		Directories []vector `json:"directories"`
		Unknown     []vector `json:"unknown_directories"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors.Directories) == 0 || len(vectors.Unknown) == 0 {
		t.Fatal("no vectors")
	}
	check := func(v vector, mayRefuse bool) {
		t.Run(v.ID, func(t *testing.T) {
			list, _, err := decodeDirectory(v.Body)
			if err != nil {
				if !mayRefuse {
					t.Fatal(err)
				}
				return
			}
			allowed := []string{}
			for _, p := range list {
				switch {
				case p.Kind == "agent" && p.Enabled:
					allowed = append(allowed, p.Principal)
				case p.Kind == "user" && !p.Enabled:
					t.Errorf("person %s is disabled", p.Principal)
				}
			}
			if !slices.Equal(allowed, v.Allowed) && len(allowed)+len(v.Allowed) > 0 {
				t.Errorf("allowed = %q, want %q", allowed, v.Allowed)
			}
		})
	}
	for _, v := range vectors.Directories {
		check(v, false)
	}
	for _, v := range vectors.Unknown {
		check(v, true)
	}
}

func TestDirectory_BareListAndStaleOnOutage(t *testing.T) {
	var down atomic.Bool
	d, now := newTestDirectory(t, func(w http.ResponseWriter, _ *http.Request) {
		if down.Load() {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`[{"kind":"agent","principal":"agt_1","username":"a1","agent_access_state":"AGENT_ACCESS_STATE_ACTIVE"}]`))
	})
	ctx := context.Background()
	got, err := d.ListPrincipals(ctx)
	if err != nil || len(got) != 1 || !got[0].Enabled || got[0].Teams == nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	down.Store(true)
	*now = now.Add(time.Hour)
	if got, err := d.ListPrincipals(ctx); err != nil || len(got) != 1 {
		t.Errorf("stale copy: %+v, %v", got, err)
	}
}

func TestDirectory_Errors(t *testing.T) {
	d, _ := newTestDirectory(t, func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	})
	if _, err := d.ListPrincipals(context.Background()); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("404: err = %v, want ErrNotFound", err)
	}
	d, _ = newTestDirectory(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	})
	if _, err := d.ListPrincipals(context.Background()); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("503: err = %v, want ErrRuntimeUnavailable", err)
	}
	d, _ = newTestDirectory(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`not json`))
	})
	if _, err := d.ListPrincipals(context.Background()); err == nil {
		t.Error("bad body: want error")
	}
}
