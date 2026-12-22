// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunWebhookOutbox runs the contract tests of the outgoing webhook outbox:
// order per subscriber and key, backoff, delivered and given-up messages.
func RunWebhookOutbox(t *testing.T, open func(t *testing.T) domain.Store) {
	st, ctx := open(t), context.Background()
	s, ok := st.(domain.WebhookOutboxStore)
	if !ok {
		t.Fatal("store has no webhook outbox")
	}
	now := time.Now().UTC()
	msg := func(id, sub, key string) *domain.WebhookMessage {
		return &domain.WebhookMessage{WebhookID: id, SubscriberID: sub, OrderKey: key, EventType: "hold.accepted",
			Body: []byte(`{"type":"hold.accepted"}`), NextAttemptAt: now, CreatedAt: now}
	}
	a1, a2, b1, c1 := msg("msg_a1", "sharkfin", "hold:a"), msg("msg_a2", "sharkfin", "hold:a"), msg("msg_b1", "sharkfin", "hold:b"), msg("msg_c1", "hive", "hold:a")
	if err := s.EnqueueWebhooks(ctx, []*domain.WebhookMessage{a1, a2, b1, c1}); err != nil {
		t.Fatal(err)
	}
	if a1.Seq == 0 || a2.Seq <= a1.Seq {
		t.Fatalf("seqs = %d, %d", a1.Seq, a2.Seq)
	}
	ids := func(want ...string) {
		t.Helper()
		due, err := s.DueWebhooks(ctx, now.Add(time.Second), 10)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range due {
			got = append(got, m.WebhookID)
		}
		if len(got) != len(want) {
			t.Fatalf("due = %v, want %v", got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("due = %v, want %v", got, want)
			}
		}
	}
	// a2 waits for a1; other keys and subscribers don't.
	ids("msg_a1", "msg_b1", "msg_c1")
	due, _ := s.DueWebhooks(ctx, now.Add(time.Second), 1)
	if len(due) != 1 || string(due[0].Body) != `{"type":"hold.accepted"}` || due[0].SubscriberID != "sharkfin" || due[0].Status != domain.WebhookPending {
		t.Fatalf("due[0] = %+v", due)
	}
	// A retry later keeps a2 waiting and a1 out of the due list.
	if err := s.RetryWebhook(ctx, a1.Seq, 1, now.Add(time.Hour), "status 500"); err != nil {
		t.Fatal(err)
	}
	ids("msg_b1", "msg_c1")
	if err := s.FinishWebhook(ctx, a1.Seq, domain.WebhookDelivered, "", 2); err != nil {
		t.Fatal(err)
	}
	ids("msg_a2", "msg_b1", "msg_c1")
	// A given-up message lets the next one go too.
	if err := s.FinishWebhook(ctx, a2.Seq, domain.WebhookFailed, "status 500", 9); err != nil {
		t.Fatal(err)
	}
	ids("msg_b1", "msg_c1")
	// Not due before its time.
	if due, err := s.DueWebhooks(ctx, now.Add(-time.Minute), 10); err != nil || len(due) != 0 {
		t.Fatalf("early due = %v, %v", due, err)
	}
	// Pruning deletes old delivered and failed messages, never pending ones
	// or newer ones.
	old := now.Add(-48 * time.Hour)
	oldMsg := func(id string) *domain.WebhookMessage {
		m := msg(id, "sharkfin", "hold:"+id)
		m.CreatedAt, m.NextAttemptAt = old, old
		return m
	}
	od, of, op := oldMsg("msg_old_delivered"), oldMsg("msg_old_failed"), oldMsg("msg_old_pending")
	if err := s.EnqueueWebhooks(ctx, []*domain.WebhookMessage{od, of, op}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishWebhook(ctx, od.Seq, domain.WebhookDelivered, "", 1); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishWebhook(ctx, of.Seq, domain.WebhookFailed, "status 500", 9); err != nil {
		t.Fatal(err)
	}
	n, err := s.PruneWebhooks(ctx, now.Add(-24*time.Hour))
	if err != nil || n != 2 {
		t.Fatalf("prune = %d, %v; want 2 (old delivered and failed)", n, err)
	}
	// The old pending one is still due (after b1 and c1 by seq); a1 and a2 (new) survive.
	ids("msg_b1", "msg_c1", "msg_old_pending")
	if n, err := s.PruneWebhooks(ctx, now.Add(-24*time.Hour)); err != nil || n != 0 {
		t.Fatalf("second prune = %d, %v", n, err)
	}
	if n, err := s.PruneWebhooks(ctx, now.Add(time.Minute)); err != nil || n != 2 {
		t.Fatalf("prune of new = %d, %v; want 2 (a1, a2)", n, err)
	}
	ids("msg_b1", "msg_c1", "msg_old_pending")
}
