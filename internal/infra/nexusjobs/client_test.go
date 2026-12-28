// SPDX-License-Identifier: Apache-2.0
package nexusjobs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestClient(t *testing.T) {
	var seen []string
	mux := http.NewServeMux()
	auth := func(r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
	}
	mux.HandleFunc("POST /v1/jobs", func(w http.ResponseWriter, r *http.Request) {
		auth(r)
		var doc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&doc)
		if doc["id"] == "taken" {
			http.Error(w, `{"title":"a job with this id already exists; ids are never reused"}`, http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"$schema":"https://nexus.example/schemas/JobDetail.json","id":"j1","state":"pending","spec":{"build":{"profile":"go"},"steps":null,"engine_state":{"name":"s"},"lease":null,"placed_by":null,"cluster_job":false,"cluster_machines":0},"run":{},"spans":[]}`))
	})
	mux.HandleFunc("GET /v1/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		auth(r)
		if r.PathValue("id") != "j1" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"id":"j1","state":"failed","error":"step_failed","spec":{"build":{}},
			"run":{"error_detail":"exit 2","build":{"commit":"abc","collected":true,
			"artifacts":[{"name":"bin/a","bytes":3,"sha256":"ff"}]}}}`))
	})
	mux.HandleFunc("GET /v1/jobs/{id}/artifacts/content", func(w http.ResponseWriter, r *http.Request) {
		auth(r)
		if r.URL.Query().Get("name") != "bin/a b" {
			http.Error(w, "unknown", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("abc"))
	})
	mux.HandleFunc("POST /v1/admin/webhooks/{id}/replay", func(w http.ResponseWriter, r *http.Request) {
		auth(r)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"webhook":"` + r.PathValue("id") + `","queued":4}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("nxk_one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{BaseURL: srv.URL + "/", TokenFile: tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.WebBaseURL(); got != srv.URL {
		t.Fatalf("WebBaseURL = %q, want %q", got, srv.URL)
	}
	ctx := context.Background()

	st, err := c.SubmitJob(ctx, json.RawMessage(`{"id":"j1"}`))
	if err != nil || st.ID != "j1" || st.State != "pending" || !st.Build {
		t.Fatalf("submit = %+v, %v", st, err)
	}
	if _, err := c.SubmitJob(ctx, json.RawMessage(`{"id":"taken"}`)); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Fatalf("submit taken: %v", err)
	}
	st, err = c.GetJob(ctx, "j1")
	if err != nil || st.State != "failed" || st.Error != "step_failed" || st.ErrorDetail != "exit 2" ||
		!st.ArtifactsCollected || len(st.Artifacts) != 1 || st.Artifacts[0].Name != "bin/a" {
		t.Fatalf("get = %+v, %v", st, err)
	}
	if _, err := c.GetJob(ctx, "nope"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get missing: %v", err)
	}
	rc, err := c.OpenArtifact(ctx, "j1", "bin/a b")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "abc" {
		t.Fatalf("artifact = %q", b)
	}
	if _, err := c.OpenArtifact(ctx, "j1", "gone"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing artifact: %v", err)
	}
	if err := os.WriteFile(tokenFile, []byte("nxk_two"), 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := c.ReplayWebhook(ctx, "wh_1", "msg_1_000000000009")
	if err != nil || n != 4 {
		t.Fatalf("replay = %d, %v", n, err)
	}
	if last := seen[len(seen)-1]; last != "POST /v1/admin/webhooks/wh_1/replay?after=msg_1_000000000009 Bearer nxk_two" {
		t.Fatalf("replay request = %q", last)
	}
	if seen[0] != "POST /v1/jobs Bearer nxk_one" {
		t.Fatalf("submit request = %q", seen[0])
	}
}

// TestClient_OpenArtifactFollowsMemberRedirect: Nexus (v0.50.0) answers an
// artifact of a job that ran on a member with a same-origin 307 to its
// peer proxy; the client follows it and keeps its bearer token.
func TestClient_OpenArtifactFollowsMemberRedirect(t *testing.T) {
	var seen []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/jobs/{id}/artifacts/content", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		http.Redirect(w, r, "/v1/peers/member-1/v1/jobs/m-1/artifacts/content?name="+r.URL.Query().Get("name"), http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("GET /v1/peers/member-1/v1/jobs/m-1/artifacts/content", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "Bearer nxk_one" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("apk-bytes"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("nxk_one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{BaseURL: srv.URL, TokenFile: tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	rc, err := c.OpenArtifact(context.Background(), "flow-wi_1-1", "app.apk")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "apk-bytes" {
		t.Fatalf("artifact = %q (requests %v)", b, seen)
	}
	want := []string{
		"/v1/jobs/flow-wi_1-1/artifacts/content?name=app.apk Bearer nxk_one",
		"/v1/peers/member-1/v1/jobs/m-1/artifacts/content?name=app.apk Bearer nxk_one",
	}
	if len(seen) != 2 || seen[0] != want[0] || seen[1] != want[1] {
		t.Fatalf("requests = %q, want %q", seen, want)
	}
}

// A subscription lives on one node: a replay goes on to the next node until
// one has it, and the error names every node when none does.
func TestClient_ReplayFindsTheNode(t *testing.T) {
	var seen []string
	node := func(name, sub string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, name+" "+r.URL.RequestURI())
			if r.URL.Path != "/v1/admin/webhooks/"+sub+"/replay" {
				http.Error(w, "no such webhook", http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"queued":2}`))
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	one, two := node("one", "wh_1"), node("two", "wh_2")
	c, err := New(Config{BaseURL: one, NodeURLs: []string{one + "/", two, two}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sub  string
		want []string
	}{
		{"wh_1", []string{"one /v1/admin/webhooks/wh_1/replay?after=m"}},
		{"wh_2", []string{"one /v1/admin/webhooks/wh_2/replay?after=m", "two /v1/admin/webhooks/wh_2/replay?after=m"}},
	} {
		seen = nil
		if n, err := c.ReplayWebhook(context.Background(), tc.sub, "m"); err != nil || n != 2 || !slices.Equal(seen, tc.want) {
			t.Errorf("%s: %d, %v, asked %q; want %q", tc.sub, n, err, seen, tc.want)
		}
	}
	if _, err := c.ReplayWebhook(context.Background(), "wh_3", ""); !errors.Is(err, domain.ErrNotFound) ||
		!strings.Contains(err.Error(), one) || !strings.Contains(err.Error(), two) {
		t.Errorf("unknown subscription: %v", err)
	}
}

func TestClient_SinkReceipt(t *testing.T) {
	for name, c := range map[string]struct {
		run  string
		want *domain.NexusSinkReceipt
	}{
		"receipt":        {`"sink_receipt":{"type":"web-bundle","ref":"p/a@c","digest":"dd"}`, &domain.NexusSinkReceipt{Type: "web-bundle", Ref: "p/a@c", Digest: "dd"}},
		"none":           {`"sink_receipt":null`, nil},
		"unreadable":     {`"sink_receipt":{"type":7}`, nil},
		"bundle receipt": {`"bundle_receipt":{"project_id":"p","digest":"dd"}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"id":"j1","state":"done","spec":{"build":{}},"run":{"build":{"commit":"abc","collected":true},` + c.run + `}}`))
			}))
			defer srv.Close()
			cl, err := New(Config{BaseURL: srv.URL, Token: "t"})
			if err != nil {
				t.Fatal(err)
			}
			st, err := cl.GetJob(context.Background(), "j1")
			if err != nil {
				t.Fatal(err)
			}
			if st.Commit != "abc" || !reflect.DeepEqual(st.SinkReceipt, c.want) {
				t.Fatalf("job = %+v, receipt %+v", st, st.SinkReceipt)
			}
		})
	}
}

func TestClient_StepLog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/v1/jobs/j1/steps/last/log?tail=5":
			w.Header().Set("X-Output-Truncated", "true")
			_, _ = w.Write([]byte("a\xffb\n"))
		case "/v1/jobs/j1/steps/go%20test/log":
			_, _ = w.Write([]byte("all\n"))
		default:
			http.Error(w, "no log", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c, err := New(Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if l, err := c.StepLog(ctx, "j1", "last", 5); err != nil || l.Text != "a\uFFFDb\n" || !l.Truncated {
		t.Fatalf("log = %+v, %v", l, err)
	}
	if l, err := c.StepLog(ctx, "j1", "go test", 0); err != nil || l.Text != "all\n" || l.Truncated {
		t.Fatalf("whole log = %+v, %v", l, err)
	}
	if _, err := c.StepLog(ctx, "j2", "last", 5); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("no log yet: %v", err)
	}
}

func TestClient_JobStatus(t *testing.T) {
	art := []domain.NexusArtifact{{Name: "a", Bytes: 10737418240, SHA256: "ff"}}
	for name, tc := range map[string]struct {
		body string
		want domain.NexusJobStatus
	}{
		"tool job": {`{"id":"j1","state":"running","spec":{"steps":[{"tool":"t","args":["a"]}],"quiet":false},"run":{"steps":[{}]}}`,
			domain.NexusJobStatus{ID: "j1", State: "running"}},
		"null build": {`{"id":"j1","state":"pending","spec":{"build":null},"run":{"build":null}}`,
			domain.NexusJobStatus{ID: "j1", State: "pending"}},
		"bytes as a number": {`{"id":"j1","state":"done","spec":{"build":{}},"run":{"build":{"artifacts":[{"name":"a","bytes":10737418240,"sha256":"ff"}],"artifacts_removed":true}}}`,
			domain.NexusJobStatus{ID: "j1", State: "done", Build: true, Artifacts: art, ArtifactsCollected: true, ArtifactsRemoved: true}},
		"bytes as a string": {`{"id":"j1","state":"done","spec":{"build":{}},"run":{"build":{"artifacts":[{"name":"a","bytes":"10737418240","sha256":"ff"}]}}}`,
			domain.NexusJobStatus{ID: "j1", State: "done", Build: true, Artifacts: art, ArtifactsCollected: true}},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.body)) }))
			defer srv.Close()
			cl, err := New(Config{BaseURL: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			if st, err := cl.GetJob(context.Background(), "j1"); err != nil || !reflect.DeepEqual(*st, tc.want) {
				t.Fatalf("status = %+v, %v; want %+v", st, err, tc.want)
			}
		})
	}
}

func TestClient_JobRemoteDevices(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/remote-devices" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"devices":[
			{"id":"rdev_1","kind":"adb","serial":"A","owner":"o","lease":null},
			{"id":"rdev_2","kind":"adb","serial":"B","owner":"o","lease":{"lease_id":"l2","device_id":"rdev_2","job_id":"j2","leased_at":"2026-12-24T10:00:00Z"}},
			{"id":"rdev_3","kind":"adb","serial":"C","owner":"o","lease":{"lease_id":"l3","device_id":"rdev_3","job_id":"j1","leased_at":"2026-12-24T10:00:00Z"}}]}`))
	}))
	defer srv.Close()
	c, err := New(Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.JobRemoteDevices(context.Background(), "j1")
	if err != nil || len(got) != 1 || got[0].DeviceID != "rdev_3" || got[0].LeaseID != "l3" || got[0].Serial != "C" || got[0].LeasedAt == nil {
		t.Fatalf("leases = %+v, %v", got, err)
	}
	status = http.StatusForbidden
	if _, err := c.JobRemoteDevices(context.Background(), "j1"); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("refused list: %v", err)
	}
}

// TestClient_ForURL: jobs go to the listed URLs only, and replays are asked of
// all of them.
func TestClient_ForURL(t *testing.T) {
	var seen []string
	node := func(name string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, name+" "+r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
			switch {
			case strings.HasSuffix(r.URL.Path, "/log"), strings.HasSuffix(r.URL.Path, "/content"):
				_, _ = w.Write([]byte("from " + name))
			case strings.HasSuffix(r.URL.Path, "/replay"):
				if name != "broker" {
					http.Error(w, "no such webhook", http.StatusNotFound)
					return
				}
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"queued":1}`))
			case r.Method == http.MethodPost:
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"j1","state":"pending"}`))
			default:
				_, _ = w.Write([]byte(`{"id":"j1","state":"running"}`))
			}
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	def, broker, other := node("default"), node("broker"), node("other")
	c, err := New(Config{BaseURL: def, Brokers: []Broker{{URL: " " + broker + "/ ", Scopes: []string{"prj_a"}}}, NodeURLs: []string{other}, Token: "k"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	for _, u := range []string{other, "https://evil.example", broker + "/x", broker + "@evil.example", strings.Replace(broker, "http:", "https:", 1), "169.254.169.254"} {
		if got, err := c.ForURL(u); !errors.Is(err, domain.ErrValidation) || got != nil {
			t.Errorf("ForURL(%q) = %v, %v, want ErrValidation", u, got, err)
		}
	}
	if len(seen) != 0 {
		t.Fatalf("requests to refused URLs: %q", seen)
	}

	for u, want := range map[string]string{"": "default", def: "default", broker: "broker", broker + "/": "broker"} {
		seen = nil
		r, err := c.ForURL(u)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.SubmitJob(ctx, json.RawMessage(`{"id":"j1"}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := r.GetJob(ctx, "j1"); err != nil {
			t.Fatal(err)
		}
		if l, err := r.StepLog(ctx, "j1", "last", 0); err != nil || l.Text != "from "+want {
			t.Fatalf("log = %+v, %v", l, err)
		}
		rc, err := r.OpenArtifact(ctx, "j1", "a")
		if err != nil {
			t.Fatal(err)
		}
		_ = rc.Close()
		if len(seen) != 4 {
			t.Fatalf("requests = %q", seen)
		}
		for _, s := range seen {
			if !strings.HasPrefix(s, want+" ") || !strings.HasSuffix(s, " Bearer k") {
				t.Errorf("ForURL(%q): request %q, want it at %s with the key", u, s, want)
			}
		}
	}

	seen = nil
	if n, err := c.ReplayWebhook(ctx, "wh_1", ""); err != nil || n != 1 || len(seen) != 2 {
		t.Fatalf("replay = %d, %v, asked %q", n, err, seen)
	}
}

func TestNew_RefusesBadURLs(t *testing.T) {
	for _, u := range []string{"", "nexus.example:7070", "ftp://nexus.example", "https://"} {
		if _, err := New(Config{BaseURL: u}); err == nil {
			t.Errorf("BaseURL %q was accepted", u)
		}
		if _, err := New(Config{BaseURL: "https://nexus.example", Brokers: []Broker{{URL: u, Scopes: []string{"prj_a"}}}}); err == nil {
			t.Errorf("broker %q was accepted", u)
		}
	}
}

func TestNew_RefusesBadScopes(t *testing.T) {
	const def, broker = "https://nexus.example", "https://broker.example"
	for name, b := range map[string]Broker{
		"no scope":     {URL: broker},
		"empty scope":  {URL: broker, Scopes: []string{"prj_a", ""}},
		"wildcard":     {URL: broker, Scopes: []string{"*"}},
		"key":          {URL: broker, Scopes: []string{"voidable"}},
		"prefix alone": {URL: broker, Scopes: []string{"prj_"}},
		"default":      {URL: def + "/", Scopes: []string{"prj_a"}},
	} {
		if _, err := New(Config{BaseURL: def, Brokers: []Broker{b}}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestClient_ForURLFor: a broker only takes the jobs of the projects and
// instances named for it, whatever is named for another one.
func TestClient_ForURLFor(t *testing.T) {
	const def, a, b = "https://nexus.example", "https://a.example", "https://b.example"
	c, err := New(Config{BaseURL: def, Brokers: []Broker{
		{URL: a, Scopes: []string{"prj_a"}}, {URL: b, Scopes: []string{"prj_b"}}, {URL: a + "/", Scopes: []string{"ins_x"}}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		url, project, instance string
		want                   error
	}{
		{"", "", "ins_1", nil},
		{def, "prj_c", "ins_1", nil},
		{a, "prj_a", "ins_1", nil},
		{a + "/", "prj_c", "ins_x", nil},
		{b, "prj_b", "ins_1", nil},
		{a, "prj_b", "ins_1", domain.ErrPermissionDenied},
		{b, "prj_a", "ins_x", domain.ErrPermissionDenied},
		{a, "", "", domain.ErrPermissionDenied},
		{a, "prj_", "ins_", domain.ErrPermissionDenied},
		{a, "PRJ_A", "ins_1", domain.ErrPermissionDenied},
		{"https://evil.example", "prj_a", "ins_x", domain.ErrValidation},
	} {
		got, err := c.ForURLFor(tc.url, tc.project, tc.instance)
		if !errors.Is(err, tc.want) || (err == nil) != (got != nil) {
			t.Errorf("ForURLFor(%q, %q, %q) = %v, %v; want %v", tc.url, tc.project, tc.instance, got, err, tc.want)
			continue
		}
		if want := domain.NormalizeNexusURL(tc.url); err == nil && want != "" && got.(domain.NexusWebBase).WebBaseURL() != want {
			t.Errorf("ForURLFor(%q) calls %q", tc.url, got.(domain.NexusWebBase).WebBaseURL())
		}
	}
	// A stored job is read without a scope.
	if _, err := c.ForURL(a); err != nil {
		t.Error(err)
	}
}
