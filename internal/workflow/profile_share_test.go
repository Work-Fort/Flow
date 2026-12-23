// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// profileCandidates is a Hive answer with the candidate "<ref>:m" for each
// "<ref>=<credential_share>".
func profileCandidates(t *testing.T, source string, pairs ...[2]string) string {
	t.Helper()
	var cands []map[string]any
	for _, p := range pairs {
		cands = append(cands, map[string]any{"id": p[0] + ":m", "credential_source": source, "credential_share": p[1],
			"allot":   map[string]string{"provider": "p", "account": p[0], "group": "g"},
			"profile": map[string]string{"runtime": "native", "model": "m", "credential_ref": p[0]}})
	}
	b, err := json.Marshal(map[string]any{"strategy": "s", "candidates": cands})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newProfileShareFixture(t *testing.T, runtimeCfg string, pairs ...[2]string) *routingFixture {
	t.Helper()
	f := newRoutingFixture(t, runtimeCfg)
	f.hive.set = profileCandidates(t, "auth_share", pairs...)
	f.svc.workers.limitsResources = true
	return f
}

// What Hive names is mounted as it is, whatever Flow's settings would say.
func TestProfileShare_Mounted(t *testing.T) {
	for name, tc := range map[string]struct {
		instance     string
		daemon       map[string]string
		parent       string
		hive         string
		want, folder string
		profile      string
	}{
		"bare":                  {`{}`, nil, "", "acct", "acct", "", "acct"},
		"with a parent":         {`{}`, nil, "", "p/acct", "p/acct", "p/acct", "p/acct"},
		"bare beside a parent":  {`{}`, nil, "auth", "acct", "acct", "", "acct"},
		"another parent":        {`{}`, nil, "auth", "p/acct", "p/acct", "p/acct", "p/acct"},
		"over a daemon mapping": {`{}`, map[string]string{"acct": "tools"}, "", "p/acct", "p/acct", "p/acct", "p/acct"},
		"over an instance's":    {`{"credential_source_shares":{"acct":"tools"}}`, nil, "", "acct", "acct", "", "acct"},
		"suppressed":            {`{"credential_source_shares":{"acct":""}}`, nil, "", "acct", "", "", ""},
		"not named":             {`{}`, nil, "auth", "", "auth/acct", "auth/acct", ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newProfileShareFixture(t, tc.instance, [2]string{"acct", tc.hive})
			f.svc.workers.limitsResources = false
			d := &f.svc.workers.defaults
			d.AuthParentShare, d.CredentialSourceShares, d.Shares = tc.parent, tc.daemon, []string{"base"}
			f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
			want := []string{"base"}
			if tc.want != "" {
				want = append(want, tc.want)
			}
			if s := f.spec(t, "wi_a"); !slices.Equal(s.Shares, want) || s.CredentialShare != tc.folder || s.ProfileShare != tc.profile {
				t.Errorf("shares = %v, credential share %q, profile share %q", s.Shares, s.CredentialShare, s.ProfileShare)
			}
		})
	}
}

// The credential of no other account is mounted, whichever name the base shares
// have for it.
func TestProfileShare_OnlyTheChosenOne(t *testing.T) {
	f := newProfileShareFixture(t, `{"routing_shares":["tools","p","p/a","p/c","a","mapped-a","b"]}`, [2]string{"a", "p/a"}, [2]string{"x", "p/x"}, [2]string{"b", "p/b"})
	f.svc.workers.limitsResources = false
	f.svc.workers.defaults.CredentialSourceShares = map[string]string{"x": "mapped-a"}
	f.allot.answer = selectID("b:m")
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	if s := f.spec(t, "wi_a"); !slices.Equal(s.Shares, []string{"tools", "p/b"}) {
		t.Errorf("shares = %v", s.Shares)
	}
}

func TestProfileShare_BadNamesAreSkipped(t *testing.T) {
	f := newProfileShareFixture(t, `{}`, [2]string{"a", "p/.."}, [2]string{"b", "p/*"}, [2]string{"c", "p/q/c"}, [2]string{"d", "/d"}, [2]string{"e", " e"}, [2]string{"f", "auth"}, [2]string{"ok", "p/ok"})
	f.svc.workers.defaults.AuthParentShare = "auth"
	f.startWith(t, "wi_a", "", `{"combine_repo":"flow"}`)
	wantIDs(t, "offered", f.allot.offered(t), "ok:m")
}

func TestProfileShare_Owners(t *testing.T) {
	for name, tc := range map[string]struct {
		own    string // as in ownResources
		source string
		shares [2]string
		want   []string // the candidates that may be used
		audits int
	}{
		"no records":                     {"", "auth_share", [2]string{"p/a", "b"}, []string{"a:m", "b:m"}, 1},
		"another owner":                  {"!share:p/a", "auth_share", [2]string{"p/a", "p/b"}, []string{"b:m"}, 1},
		"another owner of the bare name": {"!share:a", "auth_share", [2]string{"p/a", "p/b"}, []string{"b:m"}, 1},
		"own bare name":                  {"share:a,!share:b", "auth_share", [2]string{"p/a", "p/b"}, []string{"a:m"}, 0},
		"others own every folder":        {"!share:p/*", "auth_share", [2]string{"p/a", "p/b"}, nil, 0},
		"Hive names none":                {"", "auth_share", [2]string{"", ""}, nil, 0},
		"not an auth share":              {"", "other", [2]string{"a", "b"}, []string{"a:m", "b:m"}, 0}, // mounts none
	} {
		t.Run(name, func(t *testing.T) {
			f := newProfileShareFixture(t, `{}`)
			f.hive.set = profileCandidates(t, tc.source, [2]string{"a", tc.shares[0]}, [2]string{"b", tc.shares[1]})
			if tc.own != "" {
				f.ownResources(t, tc.own)
			}
			for _, item := range []string{"wi_a", "wi_b"} { // the second use is not audited
				f.startWith(t, item, "", `{"combine_repo":"flow"}`)
			}
			if tc.want == nil {
				if info := f.info(t, "wi_a"); info.State != "spawn_failed" || len(f.ll.attempts) != 0 {
					t.Errorf("started: %+v", info)
				}
			} else {
				wantIDs(t, "offered", f.allot.offered(t), tc.want...)
				if s := f.spec(t, "wi_a"); s.Resources == nil {
					t.Fatal("no resources")
				} else if s.ProfileShare != "" && s.Resources.CheckShare(s.ProfileShare) != nil {
					t.Errorf("the launcher would refuse %q", s.ProfileShare)
				}
			}
			if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerShareImplicitlyUsed]; n != tc.audits {
				t.Errorf("%d audit events, want %d", n, tc.audits)
			}
		})
	}
}

// An owner recorded between the choice of the account and the start counts.
func TestProfileShare_OwnersAtTheStart(t *testing.T) {
	ctx := context.Background()
	f := newResourceFixture(t, "")
	f.add(t, "ins_a", "prj_a", `{}`)
	spec := domain.WorkerSpec{InstanceID: "ins_a", ProfileShare: "p/acct"}
	if s, err := f.svc.withResources(ctx, spec); err != nil || s.Resources.CheckShare("p/acct") != nil || s.Resources.CheckShare("p/other") == nil {
		t.Errorf("before: %v", err)
	}
	f.own(t, "share:acct=project:prj_b")
	if s, err := f.svc.withResources(ctx, spec); err != nil || s.Resources.CheckShare("p/acct") == nil {
		t.Errorf("after: %v", err)
	}
}

func TestCheckWorkerResources_Implicit(t *testing.T) {
	ctx := context.Background()
	f := newResourceFixture(t, "")
	f.svc.workers.defaults.Routing = &RoutingDefaults{Resolver: &fakeResolver{set: profileCandidates(t, "auth_share", [2]string{"x", "p/x"}, [2]string{"y", "p/y"}, [2]string{"z", "z"}, [2]string{"old", ""})}}
	f.own(t, "share:x=instance:ins_a", "share:p/y=project:prj_b", "drive:a-state=instance:ins_a", "drive:a-secrets=instance:ins_a")
	f.add(t, "ins_a", "prj_a", `{"repo":"a"}`)
	instances, err := f.store.ListInstances(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.svc.CheckWorkerResources(ctx, instances)
	if err != nil {
		t.Fatal(err)
	}
	lines := func(list []WorkerResourceUse) (out []string) {
		for _, r := range list {
			out = append(out, fmt.Sprintf("%s %s:%s %s", r.InstanceID, r.Kind, r.Name, r.Source))
		}
		return out
	}
	wantIDs(t, "implicit", lines(report.Implicit), "ins_a share:z candidate z:m")
	wantIDs(t, "refused", lines(report.Refused), "ins_a share:p/y candidate y:m", "ins_a share:old candidate old:m")
}
