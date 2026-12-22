// SPDX-License-Identifier: Apache-2.0
package sqlite_test

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestWorkItemPatchAndUIConfig(t *testing.T) {
	storetest.RunWorkItemPatchAndUIConfig(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestWorkerSpawnQueue(t *testing.T) {
	storetest.RunWorkerSpawnQueue(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
	storetest.RunKeepWorkspace(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
	storetest.RunExcludedCandidates(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestWorkerLogs(t *testing.T) {
	storetest.RunWorkerLogs(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestWorkItemSearch(t *testing.T) {
	storetest.RunWorkItemSearch(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestWorkerTraces(t *testing.T) {
	storetest.RunWorkerTraces(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestExternalEdits(t *testing.T) {
	storetest.RunExternalEdits(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestHolds(t *testing.T) {
	storetest.RunHolds(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestHoldDelivery(t *testing.T) {
	storetest.RunHoldDelivery(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func TestWebhookOutbox(t *testing.T) {
	storetest.RunWebhookOutbox(t, func(t *testing.T) domain.Store {
		s, err := sqlite.Open("")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}
