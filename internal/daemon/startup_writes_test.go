// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/Work-Fort/Flow/internal/audit"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// API writes succeed while all cleanups run at the same time on one SQLite file,
// and don't have to wait until a big one is done.
func TestAPIWritesDuringCleanups(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "flow.db")
	store, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: "ins_s", TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "t", Name: "sdlc",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc", Name: "voc", ReleaseEvent: "done"}); err != nil {
		t.Fatal(err)
	}
	days := 7
	if err := store.CreateProject(ctx, &domain.Project{ID: "prj", Name: "busy", ChannelName: "#busy", VocabularyID: "voc", RetentionDays: &days}); err != nil {
		t.Fatal(err)
	}

	const old = 8000
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(15000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const upTo = `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?) `
	longAgo := time.Now().Add(-30 * 24 * time.Hour).UTC()
	for _, seed := range []string{
		`INSERT INTO audit_events (id, occurred_at, event_type, agent_id, workflow_id, project)
			SELECT 'ae_' || i, ?, 'lease_renewed', 'a' || i, 'w' || i, 'busy' FROM n`,
		`INSERT INTO agent_wakes (wake_id, agent_id, fired_at, expires_at, created_at)
			SELECT 'wak_' || i, 'a' || i, ?2, ?2, ?2 FROM n`,
	} {
		if _, err := db.Exec(upTo+seed, old, longAgo); err != nil {
			t.Fatal(err)
		}
	}
	oldEvents := func() (n int) {
		if err := db.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE project = 'busy'`).Scan(&n); err != nil {
			t.Error(err)
		}
		return n
	}

	mux := http.NewServeMux()
	registerInstanceRoutes(humago.New(mux, huma.DefaultConfig("test", "1.0.0")), store, workflow.New(store, nil, evaluators.New()), nil)

	var cleanups sync.WaitGroup
	cleanup := func(name string, f func(context.Context) error) {
		cleanups.Go(func() {
			if err := f(ctx); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
	cleanup("audit events", func(ctx context.Context) error {
		_, err := audit.NewRetentionPruner(audit.RetentionConfig{Projects: store, Audit: store}).PruneOnce(ctx)
		return err
	})
	cleanup("wakes", func(ctx context.Context) error {
		_, err := store.PurgeAgentWakes(ctx, time.Now(), time.Now().Add(-schedules.DefaultAckedRetention))
		return err
	})
	cleanup("push registrations", func(ctx context.Context) error { return store.PruneExpiredPushRegistrations(ctx, time.Now()) })
	cleanup("webhooks", func(ctx context.Context) error { _, err := store.PruneWebhooks(ctx, time.Now()); return err })
	done := make(chan struct{})
	go func() { cleanups.Wait(); close(done) }()

	between := false // a write got its turn while the audit events were being deleted
	for i, running := 0, true; running; i++ {
		select {
		case <-done:
			running = false
		default:
		}
		req := httptest.NewRequest(http.MethodPatch, "/v1/instances/ins_s", strings.NewReader(fmt.Sprintf(`{"name":"sdlc %d"}`, i)))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("PATCH %d = %d %s", i, rr.Code, rr.Body)
		}
		if n := oldEvents(); n > 0 && n < old {
			between = true
		}
	}
	if !between {
		t.Error("API writes had to wait until all old audit events were deleted")
	}
	if n := oldEvents(); n != 0 {
		t.Errorf("%d old audit events left", n)
	}
}
