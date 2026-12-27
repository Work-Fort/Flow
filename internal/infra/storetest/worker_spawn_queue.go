// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunKeepWorkspace checks that the wish to keep a workspace is stored.
func RunKeepWorkspace(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx, now := open(t), context.Background(), time.Now().UTC()
	for _, keep := range []bool{true, false} {
		q := &domain.QueuedSpawn{WorkItemID: "wi", InstanceID: "ins", Token: "t", QueuedAt: now, NextRetryAt: now, KeepWorkspace: keep}
		if err := s.PutQueuedSpawn(ctx, q); err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateQueuedSpawn(ctx, q); err != nil {
			t.Fatal(err)
		}
		if got, err := s.GetQueuedSpawn(ctx, "wi"); err != nil || got.KeepWorkspace != keep {
			t.Errorf("queued spawn = %+v, %v; want keep %v", got, err, keep)
		}
		q.KeepWorkspace = !keep // the workspace turned out to be gone
		if err := s.UpdateQueuedSpawn(ctx, q); err != nil {
			t.Fatal(err)
		}
		if got, err := s.GetQueuedSpawn(ctx, "wi"); err != nil || got.KeepWorkspace == keep {
			t.Errorf("updated queued spawn = %+v, %v; want keep %v", got, err, !keep)
		}
		rec := &domain.WorkerTeardown{WorkItemID: "wi", InstanceID: "ins", Token: "t", NextRetryAt: now, KeepWorkspace: keep, SaveWork: !keep}
		if err := s.PutWorkerTeardown(ctx, rec); err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateWorkerTeardown(ctx, rec); err != nil {
			t.Fatal(err)
		}
		if list, err := s.ListPendingWorkerTeardowns(ctx); err != nil || len(list) != 1 || list[0].KeepWorkspace != keep || list[0].SaveWork == keep {
			t.Errorf("teardowns = %+v, %v; want keep %v", list, err, keep)
		}
	}
}

// RunWorkerSpawnQueue runs the WorkerSpawnQueueStore contract tests.
func RunWorkerSpawnQueue(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	put := func(id, token string, queuedAt time.Time, nodes ...string) {
		t.Helper()
		if err := s.PutQueuedSpawn(ctx, &domain.QueuedSpawn{WorkItemID: id, InstanceID: "ins", Nodes: nodes, Token: token, QueuedAt: queuedAt, NextRetryAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	put("wi_new", "t1", now)
	put("wi_old", "t2", now.Add(-time.Hour), "http://n1", "http://n2")

	list, err := s.ListQueuedSpawns(ctx)
	if err != nil || len(list) != 2 || list[0].WorkItemID != "wi_old" || list[1].WorkItemID != "wi_new" {
		t.Fatalf("list = %v, %v; want oldest first", list, err)
	}
	q := list[0]
	if !slices.Equal(q.Nodes, []string{"http://n1", "http://n2"}) || len(list[1].Nodes) != 0 || !q.QueuedAt.Equal(now.Add(-time.Hour)) {
		t.Fatalf("round trip = %+v", q)
	}

	q.Attempts, q.LastError, q.Notified, q.NextRetryAt, q.Nodes = 3, "full", true, now.Add(time.Minute), []string{"http://n3"}
	q.WaitingFor = domain.SpawnWaitProvider
	if err := s.UpdateQueuedSpawn(ctx, q); err != nil {
		t.Fatal(err)
	}
	stale := *q
	stale.Token, stale.Attempts = "other", 9
	if err := s.UpdateQueuedSpawn(ctx, &stale); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetQueuedSpawn(ctx, "wi_old")
	if err != nil || got.Attempts != 3 || got.WaitingFor != domain.SpawnWaitProvider || got.LastError != "full" || !got.Notified || !got.NextRetryAt.Equal(now.Add(time.Minute)) || !slices.Equal(got.Nodes, q.Nodes) {
		t.Fatalf("after update = %+v, %v", got, err)
	}

	put("wi_old", "t3", now)
	if got, err := s.GetQueuedSpawn(ctx, "wi_old"); err != nil || got.Token != "t3" || got.Attempts != 0 || got.Notified || got.WaitingFor != domain.SpawnWaitSlot {
		t.Fatalf("after replace = %+v, %v", got, err)
	}
	if err := s.DeleteQueuedSpawnToken(ctx, "wi_old", "t2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetQueuedSpawn(ctx, "wi_old"); err != nil {
		t.Fatalf("delete with an old token removed the record: %v", err)
	}
	if err := s.DeleteQueuedSpawnToken(ctx, "wi_new", "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetQueuedSpawn(ctx, "wi_new"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("after delete by token: err = %v, want ErrNotFound", err)
	}
	for range 2 { // deleting a missing record is fine
		if err := s.DeleteQueuedSpawn(ctx, "wi_old"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.UpdateQueuedSpawn(ctx, got); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetQueuedSpawn(ctx, "wi_old"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("after delete: err = %v, want ErrNotFound", err)
	}

	// A stop stores its teardown and drops the item's start, whatever its token.
	put("wi_stop", "t1", now)
	put("wi_other", "t1", now)
	rec := &domain.WorkerTeardown{WorkItemID: "wi_stop", InstanceID: "ins", Token: "td", NextRetryAt: now, SaveWork: true}
	for range 2 { // also without a start, and over an earlier teardown
		if err := s.PutWorkerTeardownDropStart(ctx, rec); err != nil {
			t.Fatal(err)
		}
		if got, err := s.GetWorkerTeardown(ctx, "wi_stop"); err != nil || got.Token != "td" || !got.SaveWork {
			t.Fatalf("teardown = %+v, %v", got, err)
		}
		if _, err := s.GetQueuedSpawn(ctx, "wi_stop"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("start of a stopped worker: err = %v, want ErrNotFound", err)
		}
	}
	if _, err := s.GetQueuedSpawn(ctx, "wi_other"); err != nil {
		t.Fatalf("the start of another item was dropped: %v", err)
	}
}

// RunExcludedCandidates checks that the routing candidates a queued start
// skips, and the accounts that need a sign-in, are stored, replaced and cleared.
func RunExcludedCandidates(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx, now := open(t), context.Background(), time.Now().UTC()
	q := &domain.QueuedSpawn{WorkItemID: "wi", InstanceID: "ins", Token: "t", QueuedAt: now, NextRetryAt: now,
		WaitingFor: domain.SpawnWaitBudget, KeepWorkspace: true, ExcludedCandidates: []string{"acct-a:m", "acct-b:m"}, SignInShares: domain.SignInShares{"auth/a": {}}, ReadmittedCandidates: 1}
	if err := s.PutQueuedSpawn(ctx, q); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetQueuedSpawn(ctx, "wi")
	if err != nil || !slices.Equal(got.ExcludedCandidates, q.ExcludedCandidates) || !sameSignIns(got.SignInShares, q.SignInShares) || got.WaitingFor != domain.SpawnWaitBudget || !got.KeepWorkspace || got.ReadmittedCandidates != 1 {
		t.Fatalf("after put = %+v, %v", got, err)
	}
	got.ExcludedCandidates = append(got.ExcludedCandidates, "acct-c:m")
	got.SignInShares = got.SignInShares.With("b", now)
	got.ReadmittedCandidates = 2
	if err := s.UpdateQueuedSpawn(ctx, got); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListQueuedSpawns(ctx)
	if err != nil || len(list) != 1 || !slices.Equal(list[0].ExcludedCandidates, []string{"acct-a:m", "acct-b:m", "acct-c:m"}) || !sameSignIns(list[0].SignInShares, domain.SignInShares{"auth/a": {}, "b": now}) || list[0].ReadmittedCandidates != 2 {
		t.Fatalf("after update = %+v, %v", list, err)
	}
	got.ExcludedCandidates, got.SignInShares, got.ReadmittedCandidates = nil, nil, 0
	if err := s.UpdateQueuedSpawn(ctx, got); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetQueuedSpawn(ctx, "wi"); err != nil || len(got.ExcludedCandidates)+len(got.SignInShares)+got.ReadmittedCandidates != 0 {
		t.Fatalf("after clearing = %+v, %v", got, err)
	}
	// A record put without exclusions has none.
	if err := s.PutQueuedSpawn(ctx, &domain.QueuedSpawn{WorkItemID: "wi2", InstanceID: "ins", Token: "t", QueuedAt: now, NextRetryAt: now}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetQueuedSpawn(ctx, "wi2"); err != nil || len(got.ExcludedCandidates)+len(got.SignInShares)+got.ReadmittedCandidates != 0 {
		t.Fatalf("plain record = %+v, %v", got, err)
	}
}

func sameSignIns(a, b domain.SignInShares) bool {
	return maps.EqualFunc(a, b, func(x, y time.Time) bool { return x.Equal(y) })
}
