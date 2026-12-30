// SPDX-License-Identifier: Apache-2.0
package nexusjobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func delegatedRead() domain.DelegatedJobRead {
	return domain.DelegatedJobRead{Viewer: domain.JobViewer{Agent: true, Issuer: "urn:workfort:hive:agents", Subject: "lead"},
		JobID: "j1", Attempt: 2, HiveProjectID: "prj_h", WorkItemID: "wi_1", InstanceID: "ins_1"}
}

// delegatedServer answers every request with status and body, and records them.
func delegatedServer(t *testing.T, status int, header map[string]string, body string) (*Client, *[]string, *map[string]any) {
	t.Helper()
	var seen []string
	last := map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		raw, _ := io.ReadAll(r.Body)
		clear(last)
		_ = json.Unmarshal(raw, &last)
		for k, v := range header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{Token: "k"})
	if err != nil {
		t.Fatal(err)
	}
	c.Configure(domain.NexusSettings{DefaultJobsURL: srv.URL})
	return c, &seen, &last
}

// readAll makes each of the three delegated calls.
func readAll(c *Client, r domain.DelegatedJobRead) map[string]error {
	ctx := context.Background()
	_, e1 := c.ReadJobFor(ctx, r)
	_, e2 := c.StepLogFor(ctx, r, "last", 5)
	_, e3 := c.ArtifactLinkFor(ctx, r, "a b.txt")
	return map[string]error{"read": e1, "log": e2, "artifact": e3}
}

func TestDelegated_Requests(t *testing.T) {
	ctx := context.Background()
	const job = `{"id":"j1","attempt":2,"hive_project_id":"prj_h","state":"done","redacted_by_nexus":true}`
	c, seen, last := delegatedServer(t, 200, map[string]string{"X-Output-Truncated": "true"}, job)
	raw, err := c.ReadJobFor(ctx, delegatedRead())
	if err != nil || string(raw) != job {
		t.Fatalf("job = %s, %v", raw, err)
	}
	want := map[string]any{"acting_kind": "ACTING_PRINCIPAL_KIND_AGENT", "actor_issuer": "urn:workfort:hive:agents", "actor_subject": "lead",
		"operation": "DELEGATED_JOB_READ_OPERATION_READ_JOB", "hive_project_id": "prj_h", "work_item_id": "wi_1", "instance_id": "ins_1", "job_id": "j1", "attempt": float64(2)}
	if got := (*last)["context"]; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("context = %v, want %v", got, want)
	}

	person := delegatedRead()
	person.Viewer = domain.JobViewer{Issuer: "https://id.example/", Subject: "usr"}
	l, err := c.StepLogFor(ctx, person, "go test", 7)
	if err != nil || !l.Truncated || l.Text != job {
		t.Fatalf("log = %+v, %v", l, err)
	}
	dc, _ := (*last)["context"].(map[string]any)
	if dc["acting_kind"] != "ACTING_PRINCIPAL_KIND_HUMAN" || dc["actor_issuer"] != "https://id.example/" || dc["operation"] != "DELEGATED_JOB_READ_OPERATION_READ_LOG" ||
		(*last)["step"] != "go test" || (*last)["tail"] != float64(7) {
		t.Errorf("log request = %v", *last)
	}
	if got := strings.Join(*seen, ","); got != "POST /v1/delegated/jobs/j1/read,POST /v1/delegated/jobs/j1/log" {
		t.Errorf("requests = %s", got)
	}
}

// TestDelegated_RefusalIsFinal: an older Nexus, a refusal and a redirect each
// get one request and no other way to the job; the answer isn't passed on.
func TestDelegated_RefusalIsFinal(t *testing.T) {
	for status, want := range map[int]error{
		301: domain.ErrPermissionDenied, 307: domain.ErrPermissionDenied, 400: domain.ErrPermissionDenied, 403: domain.ErrPermissionDenied,
		404: domain.ErrPermissionDenied, 405: domain.ErrPermissionDenied, 409: domain.ErrPermissionDenied, 204: domain.ErrPermissionDenied,
		500: domain.ErrRuntimeUnavailable, 501: domain.ErrRuntimeUnavailable, 503: domain.ErrRuntimeUnavailable,
	} {
		body := "s3cret"
		if status == 204 {
			body = ""
		}
		c, seen, _ := delegatedServer(t, status, map[string]string{"Location": "/v1/jobs/j1"}, body)
		for op, err := range readAll(c, delegatedRead()) {
			if !errors.Is(err, want) || strings.Contains(err.Error(), "s3cret") || errors.Is(err, domain.ErrNotFound) {
				t.Errorf("%d %s: %v", status, op, err)
			}
		}
		if len(*seen) != 3 {
			t.Errorf("%d: requests = %v", status, *seen)
		}
		for _, s := range *seen {
			if !strings.HasPrefix(s, "POST /v1/delegated/jobs/j1/") {
				t.Errorf("%d: request %s", status, s)
			}
		}
	}
}

func TestDelegated_IncompleteContext(t *testing.T) {
	c, seen, _ := delegatedServer(t, 200, nil, `{}`)
	for name, change := range map[string]func(*domain.DelegatedJobRead){
		"no project": func(r *domain.DelegatedJobRead) { r.HiveProjectID = "" },
		"no attempt": func(r *domain.DelegatedJobRead) { r.Attempt = 0 },
		"no issuer":  func(r *domain.DelegatedJobRead) { r.Viewer.Issuer = "" },
		"no subject": func(r *domain.DelegatedJobRead) { r.Viewer.Subject = "" },
	} {
		r := delegatedRead()
		change(&r)
		for op, err := range readAll(c, r) {
			if !errors.Is(err, domain.ErrPermissionDenied) {
				t.Errorf("%s %s: %v", name, op, err)
			}
		}
	}
	if len(*seen) != 0 {
		t.Errorf("requests = %v", *seen)
	}
}

func TestDelegated_OtherJobInAnswer(t *testing.T) {
	for _, body := range []string{
		`{"id":"j2","attempt":2,"hive_project_id":"prj_h"}`, `{"id":"j1","attempt":3,"hive_project_id":"prj_h"}`,
		`{"id":"j1","attempt":2,"hive_project_id":"prj_x"}`, `{"id":"j1","attempt":2}`, `no json`,
	} {
		c, _, _ := delegatedServer(t, 200, nil, body)
		if raw, err := c.ReadJobFor(context.Background(), delegatedRead()); !errors.Is(err, domain.ErrRuntimeUnavailable) || raw != nil {
			t.Errorf("%s: %s, %v", body, raw, err)
		}
	}
}

func TestDelegated_ArtifactLink(t *testing.T) {
	sha, later := strings.Repeat("ab", 32), time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	link := func(name, sha, url, expires string) string {
		return fmt.Sprintf(`{"name":%q,"sha256":%q,"bytes":"3","url":%q,"expires_at":%q}`, name, sha, url, expires)
	}
	const url = "https://storage.example/x?sig=s3cret"
	c, _, last := delegatedServer(t, 200, nil, link("a b.txt", sha, url, later))
	l, err := c.ArtifactLinkFor(context.Background(), delegatedRead(), "a b.txt")
	if err != nil || l.URL != url || l.SHA256 != sha || l.Bytes != 3 || l.ExpiresAt.IsZero() || (*last)["name"] != "a b.txt" {
		t.Fatalf("link = %+v, %v", l, err)
	}
	for name, body := range map[string]string{
		"another artifact": link("b.txt", sha, url, later),
		"no digest":        link("a b.txt", "", url, later),
		"no URL":           link("a b.txt", sha, "", later),
		"relative URL":     link("a b.txt", sha, "/v1/jobs/j1?sig=s3cret", later),
		"expired":          link("a b.txt", sha, url, "2020-01-01T00:00:00Z"),
		"no expiry":        fmt.Sprintf(`{"name":"a b.txt","sha256":%q,"bytes":"3","url":%q}`, sha, url),
		"the file itself":  "s3cret bytes",
	} {
		c, _, _ := delegatedServer(t, 200, nil, body)
		l, err := c.ArtifactLinkFor(context.Background(), delegatedRead(), "a b.txt")
		if !errors.Is(err, domain.ErrRuntimeUnavailable) || l != nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: %+v, %v", name, l, err)
		}
	}
}
