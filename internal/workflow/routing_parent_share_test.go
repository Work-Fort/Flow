// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// accountCandidates is a Hive answer with one auth_share candidate per
// credential_ref, with the ID "<ref>:m".
func accountCandidates(refs ...string) string {
	var cands []map[string]any
	for _, ref := range refs {
		cands = append(cands, map[string]any{"id": ref + ":m", "tier": "subscription", "credential_source": "auth_share",
			"allot":   map[string]string{"provider": "openai", "account": ref, "group": "g"},
			"profile": map[string]string{"runtime": "native", "model": "m", "credential_ref": ref}})
	}
	b, _ := json.Marshal(map[string]any{"strategy": "s", "candidates": cands})
	return string(b)
}

// mountLauncher refuses to mount the account folders in refused.
type mountLauncher struct {
	*limitedLauncher
	refused map[string]bool
	asked   []string // credential shares of every attempt
}

func (l *mountLauncher) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	l.asked = append(l.asked, spec.CredentialShare)
	if l.refused[spec.CredentialShare] {
		return domain.WorkerHandle{}, fmt.Errorf("create worker vm: %w: no such folder", domain.ErrCredentialShareRefused)
	}
	return l.limitedLauncher.SpawnWorker(ctx, spec)
}

// newParentShareFixture mounts accounts from the share "auth". Like Nexus, its
// runtime cannot keep a workspace.
func newParentShareFixture(t *testing.T, runtimeCfg string, refs ...string) (*routingFixture, *mountLauncher) {
	t.Helper()
	f := newRoutingFixture(t, runtimeCfg)
	f.hive.set = accountCandidates(refs...)
	f.svc.workers.defaults.AuthParentShare = "auth"
	f.svc.workers.releaser = nil
	l := &mountLauncher{limitedLauncher: f.ll, refused: map[string]bool{}}
	f.svc.workers.launcher = l
	return f, l
}

func TestParentShare_Precedence(t *testing.T) {
	for name, tc := range map[string]struct {
		instance string
		daemon   map[string]string
		parent   string
		want     string // the credential share; "" for none
	}{
		"off":                          {`{}`, nil, "", "acct"},
		"parent":                       {`{}`, nil, "auth", "auth/acct"},
		"daemon mapping over parent":   {`{}`, map[string]string{"acct": "daemon"}, "auth", "daemon"},
		"instance mapping over daemon": {`{"credential_source_shares":{"acct":"inst"}}`, map[string]string{"acct": "daemon"}, "auth", "inst"},
		"instance suppresses":          {`{"credential_source_shares":{"acct":""}}`, nil, "auth", ""},
		"mapping of another account":   {`{}`, map[string]string{"other": "daemon"}, "auth", "auth/acct"},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := newParentShareFixture(t, tc.instance, "acct")
			f.svc.workers.defaults.AuthParentShare = tc.parent
			f.svc.workers.defaults.CredentialSourceShares = tc.daemon
			f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
			want := []string{"workfort-auth-claude", "tools"}
			if tc.want != "" {
				want = append(want, tc.want)
			}
			s := f.spec(t, "wi_a")
			folder := ""
			if strings.HasPrefix(tc.want, "auth/") {
				folder = tc.want
			}
			if !slices.Equal(s.Shares, want) || s.CredentialShare != folder {
				t.Errorf("shares = %v, credential share = %q, want %v", s.Shares, s.CredentialShare, want)
			}
		})
	}
}

func TestParentShare_OnlyTheChosenFolder(t *testing.T) {
	f, _ := newParentShareFixture(t, `{"routing_shares":["tools","auth","auth/a","auth/c"]}`, "a", "b")
	f.allot.answer = selectID("b:m")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if s := f.spec(t, "wi_a"); !slices.Equal(s.Shares, []string{"tools", "auth/b"}) {
		t.Errorf("shares = %v", s.Shares)
	}

	// Without routing the bare parent is left out, too.
	g, _ := newParentShareFixture(t, `{"routing":false,"shares":["tools"," auth "]}`, "a")
	g.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if s := g.spec(t, "wi_a"); !slices.Equal(s.Shares, []string{"tools"}) {
		t.Errorf("unrouted shares = %v", s.Shares)
	}

	// Nor can a mapping mount it.
	h, _ := newParentShareFixture(t, `{"credential_source_shares":{"a":"auth"}}`, "a", "b")
	h.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	wantIDs(t, "offered", h.allot.offered(t), "b:m")
}

func TestParentShare_BadNamesAreSkipped(t *testing.T) {
	bad := []string{"..", ".", "a/b", "/a", "../a", "Upper", "-a", ".a", "a b", " a", "a\n", "*", strings.Repeat("a", 129)}
	long := strings.Repeat("a", 128)
	f, _ := newParentShareFixture(t, `{}`, append(slices.Clone(bad), long, "a..b")...)
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	wantIDs(t, "offered", f.allot.offered(t), long+":m", "a..b:m")
	if s := f.spec(t, "wi_a"); s.CredentialShare != "auth/"+long {
		t.Errorf("credential share = %q", s.CredentialShare)
	}

	// An explicit mapping needs no folder name, and nothing is started on bad
	// names alone.
	g, _ := newParentShareFixture(t, `{"credential_source_shares":{"Upper":"mapped"}}`, "Upper")
	g.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if s := g.spec(t, "wi_a"); !slices.Contains(s.Shares, "mapped") {
		t.Errorf("shares = %v", s.Shares)
	}
	h, _ := newParentShareFixture(t, `{}`, "..")
	h.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	wantIDs(t, "attempts", h.ll.attempts)
	if s := h.info(t, "wi_a").State; s != "spawn_failed" {
		t.Errorf("state = %s", s)
	}
}

func TestParentShare_Allowlist(t *testing.T) {
	for name, tc := range map[string]struct {
		allow string
		want  []string
	}{
		"every folder":    {"share:auth/*=prj_1", []string{"a:m", "b:m"}},
		"one folder":      {"share:auth/b=prj_1", []string{"b:m"}},
		"another project": {"share:auth/*=prj_x,share:auth/a=prj_1", []string{"a:m"}},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := newParentShareFixture(t, `{}`, "a", "b")
			res, err := domain.ParseWorkerResources(tc.allow, nil)
			if err != nil {
				t.Fatal(err)
			}
			f.svc.workers.defaults.Resources = res
			f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
			wantIDs(t, "offered", f.allot.offered(t), tc.want...)
		})
	}
	f, _ := newParentShareFixture(t, `{}`, "a")
	f.svc.workers.defaults.Resources, _ = domain.ParseWorkerResources("share:auth=prj_1", nil)
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if info := f.info(t, "wi_a"); info.State != "spawn_failed" || len(f.ll.attempts) != 0 {
		t.Errorf("the bare parent allowed a folder: %+v", info)
	}
}

// wantSignInWait checks that wi_a waits, with a single notice, and that passes
// at any time start nothing.
func wantSignInWait(t *testing.T, f *routingFixture, l *mountLauncher, accounts ...string) {
	t.Helper()
	asked := len(l.asked)
	for range 3 {
		f.svc.retryQueuedSpawns(spawnWake{all: true})
		f.clock = f.clock.Add(accountRecheckInterval + time.Second)
	}
	info := f.info(t, "wi_a")
	if info.State != WorkerStateWaitingSignIn || info.SpawnQueue == nil || !strings.Contains(info.SpawnQueue.LastError, "a sign-in") {
		t.Fatalf("info = %+v, queue = %+v", info, info.SpawnQueue)
	}
	if len(l.asked) != asked {
		t.Errorf("a waiting start was attempted again: %v", l.asked)
	}
	var notices []string
	for _, m := range f.noticesFor("wi_a") {
		if strings.Contains(m, "a sign-in") {
			notices = append(notices, m)
		}
	}
	if len(notices) != 1 || len(f.noticesFor("wi_a")) != 1 || !strings.Contains(notices[0], "flow items worker restart wi_a") {
		t.Fatalf("notices = %q", f.noticesFor("wi_a"))
	}
	for _, a := range accounts {
		if !strings.Contains(notices[0], "`"+a+"`") {
			t.Errorf("notice lacks %s: %s", a, notices[0])
		}
	}
	if n := auditTypes(t, f.store, "ins_wk"); n[domain.AuditEventWorkerSpawnFailed] != 0 {
		t.Errorf("audits = %v", n)
	}
}

func TestParentShare_RefusedMount(t *testing.T) {
	t.Run("another candidate", func(t *testing.T) {
		f, l := newParentShareFixture(t, `{}`, "a", "b")
		l.refused["auth/a"] = true
		f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
		wantIDs(t, "asked", l.asked, "auth/a", "auth/b")
		wantIDs(t, "queue", f.queued(t))
		if msgs := f.noticesFor("wi_a"); len(msgs) != 0 || f.info(t, "wi_a").State != domain.WorkerStateRunning {
			t.Errorf("notices = %q", msgs)
		}
		if p := spawnedPayload(t, f.store, "wi_a"); p["credential_share"] != "auth/b" || fmt.Sprint(p["sign_in_shares"]) != "[auth/a]" {
			t.Errorf("worker_spawned = %v", p)
		}
	})
	t.Run("no other candidate", func(t *testing.T) {
		f, l := newParentShareFixture(t, `{}`, "a", "b")
		l.refused["auth/a"], l.refused["auth/b"] = true, true
		f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
		wantIDs(t, "asked", l.asked, "auth/a", "auth/b")
		wantSignInWait(t, f, l, "a", "b")

		// An outage of Hive does not end the wait or repeat the notice.
		f.hive.err = domain.ErrRuntimeUnavailable
		f.svc.retryQueuedSpawns(spawnWake{})
		f.hive.err = nil
		wantSignInWait(t, f, l)

		// After the sign-in a restart starts it.
		l.refused = nil
		if _, err := f.svc.RestartItemWorker(context.Background(), "wi_a", "human"); err != nil {
			t.Fatal(err)
		}
		if s := f.spec(t, "wi_a"); s.CredentialShare != "auth/a" || f.info(t, "wi_a").State != domain.WorkerStateRunning {
			t.Errorf("spec = %+v", s)
		}
	})
	t.Run("a new account ends the wait", func(t *testing.T) {
		f, l := newParentShareFixture(t, `{}`, "a")
		l.refused["auth/a"] = true
		f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
		wantSignInWait(t, f, l, "a")
		f.hive.set = accountCandidates("a", "new")
		f.svc.retryQueuedSpawns(spawnWake{})
		wantIDs(t, "asked", l.asked, "auth/a", "auth/new")
	})
}

func TestParentShare_WorkerWithoutSignIn(t *testing.T) {
	t.Run("another candidate", func(t *testing.T) {
		f, l := newParentShareFixture(t, `{}`, "a", "b")
		f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
		f.die("wi_a", 77)
		wantIDs(t, "asked", l.asked, "auth/a", "auth/b")
		wantIDs(t, "removals", f.l.teardowns, "wi_a@")
		if s := f.spec(t, "wi_a"); s.KeepWorkspace || f.info(t, "wi_a").State != domain.WorkerStateRunning {
			t.Errorf("spec = %+v", s)
		}
		if d := f.deathPayload(t, domain.AuditEventWorkerExited); d.SignInShare != "auth/a" {
			t.Errorf("worker_exited = %+v", d)
		}
		if msgs := f.noticesFor("wi_a"); len(msgs) != 0 {
			t.Errorf("notices = %q", msgs)
		}
		f.die("wi_a", 77)
		wantSignInWait(t, f, l, "a", "b")
	})
	t.Run("several models of one account", func(t *testing.T) {
		f, l := newParentShareFixture(t, `{}`, "a")
		f.hive.set = strings.Replace(accountCandidates("a", "a"), `"id":"a:m"`, `"id":"a:m2"`, 1)
		f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
		f.die("wi_a", 77)
		wantIDs(t, "asked", l.asked, "auth/a")
		wantSignInWait(t, f, l, "a")
	})
	t.Run("survives a restart of Flow", func(t *testing.T) {
		f, l := newParentShareFixture(t, `{}`, "a")
		f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
		f.die("wi_a", 77)
		f.restartFlow(false)
		f.svc.workers.defaults.AuthParentShare, f.svc.workers.launcher = "auth", l
		wantSignInWait(t, f, l, "a")
	})
	t.Run("the others are out of quota", func(t *testing.T) {
		f, l := newParentShareFixture(t, `{}`, "a", "b")
		f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
		f.die("wi_a", 77)
		f.allot.answer = func(domain.QuotaSelectRequest) (string, error) { return `{"allow":false,"reason":"weekly limit"}`, nil }
		if _, err := f.svc.RestartItemWorker(context.Background(), "wi_a", "human"); err != nil {
			t.Fatal(err)
		}
		if s := f.info(t, "wi_a").State; s != WorkerStateWaitingBudget {
			t.Fatalf("state = %s", s)
		}
		// When quota returns, an account without a sign-in is still skipped.
		q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a")
		if err != nil {
			t.Fatal(err)
		}
		q.SignInShares = domain.SignInShares{"auth/a": {}}
		if err := f.store.UpdateQueuedSpawn(context.Background(), q); err != nil {
			t.Fatal(err)
		}
		f.allot.answer = selectFirstOffered
		f.clock = q.NextRetryAt.Add(time.Second)
		f.svc.retryQueuedSpawns(spawnWake{})
		wantIDs(t, "offered", f.allot.offered(t), "b:m")
		if l.asked[len(l.asked)-1] != "auth/b" {
			t.Errorf("asked = %v", l.asked)
		}
	})
	t.Run("setting off", func(t *testing.T) {
		f, l := newParentShareFixture(t, `{}`, "a", "b")
		f.svc.workers.defaults.AuthParentShare = ""
		f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
		f.die("wi_a", 77)
		wantIDs(t, "asked", l.asked, "") // a crash, as before
		if msgs := f.noticesFor("wi_a"); len(msgs) != 1 || !strings.Contains(msgs[0], "exit code 77") {
			t.Errorf("notices = %q", msgs)
		}
	})
}
