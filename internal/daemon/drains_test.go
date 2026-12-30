// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// slowListStore holds up ListInstances until release is closed.
type slowListStore struct {
	domain.Store
	release chan struct{}
}

func (s *slowListStore) ListInstances(ctx context.Context, teamID string) ([]*domain.WorkflowInstance, error) {
	<-s.release
	return s.Store.ListInstances(ctx, teamID)
}

// The auto start at daemon start is waited for from the moment the daemon is
// built, before it has looked at any instance.
func TestDrains_WaitForAutoStart(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &slowListStore{Store: db, release: make(chan struct{})}
	bg, cancel := context.WithCancel(context.Background())
	defer cancel()
	drains := &Drains{}
	if _, _, _, _, _, err := buildMux(ServerConfig{Evaluators: evaluators.New(), Store: store, Health: NewHealthService(),
		Policy: mustPolicy(t, `{}`), BackgroundCtx: bg, Drains: drains}); err != nil {
		t.Fatal(err)
	}
	short, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	if drains.Wait(short) {
		t.Error("Wait returned while the auto start still listed the instances")
	}
	close(store.release)
	long, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	if !drains.Wait(long) {
		t.Error("Wait did not return after the auto start")
	}
}
