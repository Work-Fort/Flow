// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestRuntimeImage_FollowsProfileRuntime(t *testing.T) {
	for _, tc := range []struct{ name, cfg, candidate, asked, want string }{
		{"acp, tool set of the usual image", `{}`, "claude-a:opus", "claude-acp||acp", "adjutant-acp"},
		{"native, tool set of the usual image", `{}`, "or:opus", "native||acp", "adjutant-native"},
		{"tool_set wins over the pinned image", `{"image":"pinned","tool_set":" video "}`, "or:opus", "native|video|", "native-video"},
		{"image_by_runtime is ignored", `{"image_by_runtime":{"native":"old"}}`, "or:opus", "native||acp", "adjutant-native"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRoutingFixture(t, tc.cfg)
			f.allot.answer = selectID(tc.candidate)
			f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
			if got := f.spec(t, "wi_a").Image; got != tc.want || !slices.Equal(f.images.reqs, []string{tc.asked}) {
				t.Errorf("image = %q, asked %q; want %q, %q", got, f.images.reqs, tc.want, tc.asked)
			}
			if p := spawnedPayload(t, f.store, "wi_a"); p["image_fallback"] != nil {
				t.Errorf("worker_spawned = %v", p)
			}
		})
	}
}

// Only when Hive cannot say does a worker run on the pinned image.
func TestRuntimeImage_PinWhenHiveCannotSay(t *testing.T) {
	f := newRoutingFixture(t, `{"image":"pinned","tool_set":"dev"}`)
	f.images.err = errors.New("hive api error 503")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if got := f.spec(t, "wi_a").Image; got != "pinned" {
		t.Errorf("image = %q", got)
	}
	if p := spawnedPayload(t, f.store, "wi_a"); p["image_fallback"] != "hive api error 503" {
		t.Errorf("worker_spawned = %v", p)
	}

	// An answer without an image counts as none.
	g := newRoutingFixture(t, `{"image":"pinned","tool_set":"dev"}`)
	g.images.images["claude-acp/dev"] = ""
	g.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if got := g.spec(t, "wi_a").Image; got != "pinned" {
		t.Errorf("image = %q", got)
	}
}

// Without a fitting image the item waits with one notice, and never runs on the
// pinned image.
func TestRuntimeImage_WaitsWhenNoneFits(t *testing.T) {
	f := newRoutingFixture(t, `{"image":"pinned","tool_set":"office","notify_channel":"flow"}`)
	f.allot.answer = selectID("or:opus")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	const reason = "no native image for tool set office"
	waits := func(when string) {
		t.Helper()
		info := f.info(t, "wi_a")
		if info.State != WorkerStateWaitingImage || info.SpawnQueue == nil || info.SpawnQueue.LastError != reason {
			t.Fatalf("%s: info = %+v, queue = %+v", when, info, info.SpawnQueue)
		}
		if n := f.noticesFor("wi_a"); len(n) != 1 || !strings.Contains(n[0], reason) {
			t.Fatalf("%s: notices = %q", when, n)
		}
		wantIDs(t, when+": attempts", f.ll.attempts)
	}
	waits("at first")

	// It is not due before the interval has passed.
	asked := len(f.images.reqs)
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	if len(f.images.reqs) != asked {
		t.Fatal("Hive was asked again too early")
	}
	due := func() {
		f.clock = f.clock.Add(imageRecheckInterval + time.Second)
		f.svc.retryQueuedSpawns(spawnWake{})
	}
	due()
	if len(f.images.reqs) != asked+1 {
		t.Fatalf("Hive was asked %d times, want %d", len(f.images.reqs), asked+1)
	}
	waits("still none")

	// Hive being down meanwhile changes nothing.
	f.hive.err = fmt.Errorf("hive: %w", domain.ErrRuntimeUnavailable)
	due()
	waits("Hive down")
	f.hive.err = nil

	// It holds nobody back, and starts once Hive has the image.
	f.images.images["native/office"] = "native-office"
	due()
	if got := f.spec(t, "wi_a").Image; got != "native-office" {
		t.Errorf("image = %q", got)
	}
	if _, err := f.store.GetQueuedSpawn(context.Background(), "wi_a"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("still queued: %v", err)
	}
	if n := auditTypes(t, f.store, "ins_wk"); n[domain.AuditEventWorkerSpawnFailed] != 0 || n[domain.AuditEventWorkerSpawned] != 1 {
		t.Errorf("audits = %v", n)
	}
}

// A restart asks Hive at once and keeps the workspace of a worker that ran.
func TestRuntimeImage_RestartKeepsWorkspace(t *testing.T) {
	f := newRoutingFixture(t, `{"tool_set":"dev"}`)
	f.allot.answer = func(req domain.QuotaSelectRequest) (string, error) {
		return selectID(req.Candidates[len(req.Candidates)-1].ID)(req)
	}
	delete(f.images.images, "claude-acp/dev")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	f.die("wi_a", domain.WorkerExitLimitReached) // the next candidate runs claude-acp
	if info := f.info(t, "wi_a"); info.State != WorkerStateWaitingImage {
		t.Fatalf("info = %+v, queue = %+v", info, info.SpawnQueue)
	}
	f.images.images["claude-acp/dev"] = "adjutant-acp"
	if _, err := f.svc.RestartItemWorker(context.Background(), "wi_a", "human"); err != nil {
		t.Fatal(err)
	}
	if s := f.spec(t, "wi_a"); !s.KeepWorkspace || s.Image != "adjutant-acp" || s.Env[envAllotAccount] == "" {
		t.Errorf("spec = %+v", s)
	}
}
