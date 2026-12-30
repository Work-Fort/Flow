// SPDX-License-Identifier: Apache-2.0
package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const testWebhookSecret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"

type idleNexus struct{}

func (idleNexus) SubmitJob(context.Context, json.RawMessage) (*domain.NexusJobStatus, error) {
	return &domain.NexusJobStatus{State: "pending"}, nil
}
func (idleNexus) GetJob(context.Context, string) (*domain.NexusJobStatus, error) {
	return nil, domain.ErrNotFound
}
func (idleNexus) CancelJob(context.Context, string) (*domain.NexusJobStatus, error) {
	return nil, domain.ErrNotFound
}

func (idleNexus) JobRemoteDevices(context.Context, string) ([]domain.RemoteDeviceLease, error) {
	return nil, nil
}

func (idleNexus) OpenArtifact(context.Context, string, string) (io.ReadCloser, error) {
	return nil, domain.ErrNotFound
}
func (idleNexus) ReplayWebhook(context.Context, string, string) (int, error) { return 0, nil }

func nexusWebhookServer(t *testing.T, configured bool) (*httptest.Server, domain.Store, *stdwebhook.Verifier) {
	t.Helper()
	v, err := stdwebhook.NewVerifier(testWebhookSecret)
	if err != nil {
		t.Fatal(err)
	}
	var subs []daemon.NexusSubscription
	if configured {
		subs = []daemon.NexusSubscription{{ID: "wh_flow", Verifier: v}}
	}
	srv, store := nexusWebhookServerFor(t, subs)
	return srv, store, v
}

func nexusWebhookServerFor(t *testing.T, subs []daemon.NexusSubscription) (*httptest.Server, domain.Store) {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := daemon.NexusWebhookConfig{Store: store, Subscriptions: func() []daemon.NexusSubscription { return subs }, Service: workflow.New(store, nil, evaluators.New()).WithNexus(idleNexus{})}
	srv := httptest.NewServer(daemon.HandleNexusWebhook(cfg))
	t.Cleanup(srv.Close)
	return srv, store
}

func postNexusEvent(t *testing.T, url string, v *stdwebhook.Verifier, id string, body []byte, at time.Time) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	req.Header.Set(stdwebhook.HeaderID, id)
	req.Header.Set(stdwebhook.HeaderTimestamp, strconv.FormatInt(at.Unix(), 10))
	req.Header.Set(stdwebhook.HeaderSignature, v.Sign(id, at, body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestNexusWebhook_NotConfigured(t *testing.T) {
	srv, _, v := nexusWebhookServer(t, false)
	if got := postNexusEvent(t, srv.URL, v, "msg_flow_000000000001", []byte(`{}`), time.Now()); got != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", got)
	}
}

func TestNexusWebhook_VerifiesAndDropsRepeats(t *testing.T) {
	srv, store, v := nexusWebhookServer(t, true)
	body := []byte(`{"type":"job.started","timestamp":"2026-12-16T18:00:00Z","data":{"job_id":"someone-elses","state":"running"}}`)
	now := time.Now()

	if got := postNexusEvent(t, srv.URL, v, "msg_flow_000000000001", body, now); got != http.StatusNoContent {
		t.Fatalf("first delivery: %d", got)
	}
	if got := postNexusEvent(t, srv.URL, v, "msg_flow_000000000001", body, now.Add(time.Second)); got != http.StatusOK {
		t.Fatalf("repeat: %d, want 200", got)
	}
	if last, _ := store.LastNexusWebhookEvent(context.Background(), "wh_flow"); last != "msg_flow_000000000001" {
		t.Fatalf("last stored = %q", last)
	}

	other, _ := stdwebhook.NewVerifier("whsec_" + "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0")
	for name, c := range map[string]struct {
		id   string
		v    *stdwebhook.Verifier
		at   time.Time
		want int
	}{
		"wrong secret":       {"msg_flow_000000000002", other, now, http.StatusUnauthorized},
		"stale timestamp":    {"msg_flow_000000000002", v, now.Add(-time.Hour), http.StatusUnauthorized},
		"other subscription": {"msg_other_000000000002", v, now, http.StatusUnprocessableEntity},
	} {
		if got := postNexusEvent(t, srv.URL, c.v, c.id, body, c.at); got != c.want {
			t.Errorf("%s: status %d, want %d", name, got, c.want)
		}
	}
	if got := postNexusEvent(t, srv.URL, v, "msg_flow_000000000003", []byte(`not json`), now); got != http.StatusBadRequest {
		t.Errorf("bad body: %d", got)
	}
	if got := postNexusEvent(t, srv.URL, v, "msg_flow_000000000004", []byte(`{"type":"job.later"}`), now); got != http.StatusNoContent {
		t.Errorf("unknown type: %d", got)
	}
}

// Two subscriptions, each with its own secret: a delivery is checked with the
// secret of the subscription its webhook-id names, and deduplicated per
// subscription.
func TestNexusWebhook_SeveralSubscriptions(t *testing.T) {
	verifier := func(secret string) *stdwebhook.Verifier {
		v, err := stdwebhook.NewVerifier(secret)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	va, vb := verifier(testWebhookSecret), verifier("whsec_c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0")
	// wh_a_b extends wh_a, so its webhook-ids match both prefixes.
	srv, store := nexusWebhookServerFor(t, []daemon.NexusSubscription{{ID: "wh_a", Verifier: va}, {ID: "wh_a_b", Verifier: vb}})
	body, now := []byte(`{"type":"job.started","data":{"job_id":"someone-elses","state":"running"}}`), time.Now()
	for _, c := range []struct {
		name string
		id   string
		v    *stdwebhook.Verifier
		want int
	}{
		{"first", "msg_a_000000000001", va, http.StatusNoContent},
		{"second", "msg_a_b_000000000001", vb, http.StatusNoContent},
		{"first again", "msg_a_000000000001", va, http.StatusOK},
		{"second again", "msg_a_b_000000000001", vb, http.StatusOK},
		{"first with the second's secret", "msg_a_000000000002", vb, http.StatusUnauthorized},
		{"second with the first's secret", "msg_a_b_000000000002", va, http.StatusUnauthorized},
		{"unknown", "msg_c_000000000001", va, http.StatusUnprocessableEntity},
		{"longer ID", "msg_ab_000000000001", va, http.StatusUnprocessableEntity},
		{"no webhook-id", "", va, http.StatusUnauthorized},
	} {
		if got := postNexusEvent(t, srv.URL, c.v, c.id, body, now); got != c.want {
			t.Errorf("%s: status %d, want %d", c.name, got, c.want)
		}
	}
	for sub, want := range map[string]string{"wh_a": "msg_a_000000000001", "wh_a_b": "msg_a_b_000000000001"} {
		if last, err := store.LastNexusWebhookEvent(context.Background(), sub); err != nil || last != want {
			t.Errorf("last of %s = %q, %v; want %q", sub, last, err, want)
		}
	}
}

// Nexus sends ProtoJSON, which writes 64-bit integers as strings.
func TestNexusWebhook_ArtifactsReadyWithStringBytes(t *testing.T) {
	srv, store, v := nexusWebhookServer(t, true)
	body := []byte(`{"type":"job.artifacts_ready","timestamp":"2026-12-20T11:00:00Z","data":{"job_id":"someone-elses","state":"collecting",` +
		`"links":{"api":"https://nexus.example/v1/jobs/j","web":"https://nexus.example/#/job/j"},` +
		`"artifacts":[{"name":"bin/app","bytes":"447987621","sha256":"ab","url":"https://nexus.example/a"}],"artifact_bytes":"447987621"}}`)
	if got := postNexusEvent(t, srv.URL, v, "msg_flow_000000000001", body, time.Now()); got != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", got)
	}
	if last, _ := store.LastNexusWebhookEvent(context.Background(), "wh_flow"); last != "msg_flow_000000000001" {
		t.Fatalf("last stored = %q", last)
	}
}

// An unreadable event is answered 400 and logged with the feed, the event
// type and the error, not the body.
func TestNexusWebhook_LogsUnreadable(t *testing.T) {
	logs := captureLogs(t)
	srv, _, v := nexusWebhookServer(t, true)
	body := []byte(`{"type":"job.finished","timestamp":"2026-12-20T11:00:00Z","data":{"job_id":"j","error":{"SECRET-TEXT":1}}}`)
	if got := postNexusEvent(t, srv.URL, v, "msg_flow_000000000001", body, time.Now()); got != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", got)
	}
	out := logs.String()
	if !strings.Contains(out, "feed=nexus_job_webhook") || !strings.Contains(out, "event=job.finished") || !strings.Contains(out, "err=") {
		t.Fatalf("log = %q", out)
	}
	if strings.Contains(out, "SECRET-TEXT") {
		t.Fatalf("log has the body: %q", out)
	}
}
