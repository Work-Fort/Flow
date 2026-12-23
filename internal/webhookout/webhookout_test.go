// SPDX-License-Identifier: Apache-2.0
package webhookout_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
	"github.com/Work-Fort/Flow/internal/webhookout"
)

const secret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"

type audits struct {
	mu sync.Mutex
	ev []*domain.AuditEvent
}

func (a *audits) RecordAuditEvent(_ context.Context, e *domain.AuditEvent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ev = append(a.ev, e)
	return nil
}

// TestSender_GivesUpAndAudits: a message that keeps failing past MaxAge is
// given up, audited without its body, and keeps its webhook-id throughout.
func TestSender_GivesUpAndAudits(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	v, _ := stdwebhook.NewVerifier(secret)
	var mu sync.Mutex
	var ids []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 64)
		n, _ := r.Body.Read(body)
		if _, err := v.Verify(r.Header, body[:n]); err != nil {
			t.Errorf("signature: %v", err)
		}
		mu.Lock()
		ids = append(ids, r.Header.Get(stdwebhook.HeaderID))
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	clock := time.Now()
	var cmu sync.Mutex
	now := func() time.Time { cmu.Lock(); defer cmu.Unlock(); return clock }
	v.Now = now // the sender signs with its own clock
	a := &audits{}
	s, err := webhookout.New(webhookout.Config{
		Store: store, Audit: a, Now: now, RetryBase: time.Minute, MaxAge: time.Hour, Poll: 10 * time.Millisecond,
		Subscribers: []domain.WebhookSubscriber{{ID: "sharkfin", URL: srv.URL, Secret: secret, Events: []string{"hold.*"}, Principal: "sharkfin"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	if err := s.Enqueue(ctx, webhookout.Event{Type: "hold.accepted", OrderKey: "hold:a", Body: []byte(`{"secret":"no"}`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Enqueue(ctx, webhookout.Event{Type: "work_item.created", OrderKey: "x", Body: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	// The subscriber sees the first attempt before the sender has read the
	// clock and stored the retry. Moving the clock in between would make the
	// first attempt the last one.
	waitFor("the retry of the first attempt", func() bool {
		due, err := store.DueWebhooks(ctx, now().Add(time.Hour), 10)
		return err == nil && len(due) == 1 && due[0].Attempts == 1
	})
	cmu.Lock()
	clock = clock.Add(2 * time.Hour) // past MaxAge
	cmu.Unlock()
	s.Wake()
	waitFor("the audit of the given-up message", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.ev) > 0
	})
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.ev) != 1 || a.ev[0].Type != domain.AuditEventWebhookFailed {
		t.Fatalf("audit = %+v", a.ev)
	}
	p := string(a.ev[0].Payload)
	if strings.Contains(p, "secret") || !strings.Contains(p, ids[0]) || !strings.Contains(p, "status 500") {
		t.Fatalf("audit payload = %s", p)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ids) != 2 || ids[0] != ids[1] {
		t.Fatalf("webhook-ids = %v, want the same one twice (and no work_item event)", ids)
	}
	if due, _ := store.DueWebhooks(ctx, now().Add(time.Hour), 10); len(due) != 0 {
		t.Fatalf("still due after giving up: %+v", due)
	}
}

func TestSubscriberWants(t *testing.T) {
	s := domain.WebhookSubscriber{Events: []string{"hold.*", "work_item.created"}}
	for typ, want := range map[string]bool{"hold.accepted": true, "hold.released": true, "holder.x": false, "work_item.created": true, "work_item.closed": false} {
		if got := s.Wants(typ); got != want {
			t.Errorf("Wants(%q) = %v, want %v", typ, got, want)
		}
	}
	if !(domain.WebhookSubscriber{Events: []string{"*"}}).Wants("anything") {
		t.Error("* wants everything")
	}
}

func TestNew_RefusesBadSubscribers(t *testing.T) {
	for _, sub := range []domain.WebhookSubscriber{
		{URL: "http://x", Secret: secret, Events: []string{"*"}},
		{ID: "a", URL: "http://x", Secret: "whsec_short", Events: []string{"*"}},
		{ID: "a", URL: "http://x", Secret: secret},
	} {
		if _, err := webhookout.New(webhookout.Config{Subscribers: []domain.WebhookSubscriber{sub}}); err == nil {
			t.Errorf("New(%+v) succeeded", sub)
		}
	}
}
