// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// webhookDelivery is one request a fake subscriber got.
type webhookDelivery struct {
	ID, Type, PreviousState, HoldID, State string
	SignatureOK                            bool
	Status                                 int
}

// fakeSubscriber is a Standard Webhooks receiver that checks signatures
// itself (v1, HMAC-SHA256 over "<id>.<timestamp>.<body>") and answers 500 to
// the first failFirst deliveries.
type fakeSubscriber struct {
	srv       *httptest.Server
	key       []byte
	mu        sync.Mutex
	failFirst int
	got       []webhookDelivery
}

func newFakeSubscriber(t *testing.T, secret string, failFirst int) *fakeSubscriber {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSubscriber{key: key, failFirst: failFirst}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		id, ts := r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp")
		m := hmac.New(sha256.New, f.key)
		fmt.Fprintf(m, "%s.%s.", id, ts)
		m.Write(body)
		want := "v1," + base64.StdEncoding.EncodeToString(m.Sum(nil))
		sec, _ := strconv.ParseInt(ts, 10, 64)
		d := webhookDelivery{ID: id, SignatureOK: hmac.Equal([]byte(r.Header.Get("webhook-signature")), []byte(want)) &&
			time.Since(time.Unix(sec, 0)).Abs() < 5*time.Minute}
		var env struct {
			Type string `json:"type"`
			Data struct {
				Meta struct {
					Source string `json:"source"`
				} `json:"meta"`
				Hold          holdBody `json:"hold"`
				PreviousState string   `json:"previous_state"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &env); err != nil || env.Data.Meta.Source != "flow" {
			d.SignatureOK = false
		}
		d.Type, d.PreviousState, d.HoldID, d.State = env.Type, env.Data.PreviousState, env.Data.Hold.HoldID, env.Data.Hold.State
		f.mu.Lock()
		d.Status = http.StatusNoContent
		if f.failFirst > 0 {
			f.failFirst--
			d.Status = http.StatusInternalServerError
		}
		f.got = append(f.got, d)
		f.mu.Unlock()
		w.WriteHeader(d.Status)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSubscriber) deliveries() []webhookDelivery {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]webhookDelivery(nil), f.got...)
}

// waitDeliveries waits until f has n deliveries.
func (f *fakeSubscriber) waitDeliveries(t *testing.T, n int) []webhookDelivery {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if got := f.deliveries(); len(got) >= n {
			return got
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("got %d deliveries, want %d: %+v", len(f.deliveries()), n, f.deliveries())
	return nil
}

// TestHoldWebhooks covers the outgoing hold events: Standard Webhooks
// signatures, the retry of a 500 with the same webhook-id, a hold's events
// in order (the release waits for the retried accept), and that a
// subscriber gets neither event types it did not subscribe to nor holds its
// principal may not read.
func TestHoldWebhooks(t *testing.T) {
	const secret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "secret")
	if err := os.WriteFile(secretFile, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	all := newFakeSubscriber(t, secret, 1)      // every hold event; the first answer is a 500
	released := newFakeSubscriber(t, secret, 0) // hold.released only
	other := newFakeSubscriber(t, secret, 0)    // work item events only
	blind := newFakeSubscriber(t, secret, 0)    // principal may not read holds
	subs := fmt.Sprintf(`
- {id: sharkfin, url: %q, secret_file: %q, events: ["hold.*"], principal: sharkfin}
- {id: hive, url: %q, secret_file: %q, events: [hold.released], principal: hive}
- {id: other, url: %q, secret_file: %q, events: ["work_item.*"], principal: sharkfin}
- {id: blind, url: %q, secret_file: %q, events: ["*"], principal: nobody}
`, all.srv.URL, secretFile, released.srv.URL, secretFile, other.srv.URL, secretFile, blind.srv.URL, secretFile)
	subsFile := filepath.Join(dir, "subscribers.yaml")
	if err := os.WriteFile(subsFile, []byte(subs), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(writePolicy(t, `{
			"flow": [
				{"project": "*", "principals": ["alice"], "capabilities": ["agent_control:hold", "agent_control:release", "agent_control:read"]},
				{"project": "*", "principals": ["sharkfin", "hive"], "capabilities": ["agent_control:read"]}
			]
		}`)),
		harness.WithEnvExtraArgs("--webhook-subscribers-file", subsFile, "--webhook-retry-base", "300ms"),
	)
	t.Cleanup(func() { env.Cleanup(t) })
	alice := env.JWKS.SignJWT("sub-alice", "alice", "Alice", "user")

	create := map[string]any{"target_kind": "agent", "target_id": "agt_webhooks", "reason": "look at it"}
	h := decodeHold(t, expectStatus(t, env, "alice creates", alice, "POST", "/v1/holds", create, http.StatusCreated))
	// Release right away: the hold.released event must wait for the retry
	// of hold.accepted.
	expectStatus(t, env, "alice releases", alice, "POST", "/v1/holds/"+h.HoldID+"/release",
		map[string]any{"generation": h.Generation}, http.StatusOK)

	got := all.waitDeliveries(t, 3)
	for _, d := range got {
		if !d.SignatureOK {
			t.Errorf("delivery %+v: signature or body does not verify", d)
		}
		if d.HoldID != h.HoldID {
			t.Errorf("delivery %+v: hold %s, want %s", d, d.HoldID, h.HoldID)
		}
	}
	if got[0].Type != "hold.accepted" || got[0].Status != http.StatusInternalServerError || got[0].PreviousState != "" {
		t.Fatalf("first delivery = %+v, want hold.accepted answered 500", got[0])
	}
	if got[1].ID != got[0].ID || got[1].Type != "hold.accepted" || got[1].Status != http.StatusNoContent {
		t.Fatalf("second delivery = %+v, want the retry of %s", got[1], got[0].ID)
	}
	if got[2].Type != "hold.released" || got[2].State != "released" || got[2].PreviousState != "accepted" || got[2].ID == got[0].ID {
		t.Fatalf("third delivery = %+v, want hold.released after accepted with a new webhook-id", got[2])
	}

	rel := released.waitDeliveries(t, 1)
	if rel[0].Type != "hold.released" || !rel[0].SignatureOK {
		t.Fatalf("hold.released subscriber got %+v", rel[0])
	}
	time.Sleep(time.Second) // give stray deliveries a chance to arrive
	if n := len(all.deliveries()); n != 3 {
		t.Errorf("hold.* subscriber got %d deliveries, want 3: %+v", n, all.deliveries())
	}
	if n := len(released.deliveries()); n != 1 {
		t.Errorf("hold.released subscriber got %d deliveries, want 1: %+v", n, released.deliveries())
	}
	if got := other.deliveries(); len(got) != 0 {
		t.Errorf("work_item.* subscriber got hold events: %+v", got)
	}
	if got := blind.deliveries(); len(got) != 0 {
		t.Errorf("subscriber whose principal may not read holds got %+v", got)
	}
}
