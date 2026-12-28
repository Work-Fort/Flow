// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

type staticPrincipals []domain.Principal

func (p staticPrincipals) ListPrincipals(context.Context) ([]domain.Principal, error) {
	return p, nil
}

var testDirectory = staticPrincipals{
	{Kind: "user", Principal: "sub-kaz", Username: "kaz"},
	{Kind: "agent", Principal: "agt_flow_dev", Username: "flow-dev"},
}

// deviceLauncher answers spawns with errs in turn, then succeeds, reporting a
// lease for each remote device asked for.
type deviceLauncher struct {
	*inspectingLauncher
	errs []error
}

func (l *deviceLauncher) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	l.inspectingLauncher.mu.Lock()
	var err error
	if len(l.errs) > 0 {
		err, l.errs = l.errs[0], l.errs[1:]
	}
	l.inspectingLauncher.mu.Unlock()
	if err != nil {
		l.fakeLauncher.mu.Lock()
		l.fakeLauncher.spawns = append(l.fakeLauncher.spawns, spec)
		l.fakeLauncher.mu.Unlock()
		return domain.WorkerHandle{}, err
	}
	h, err := l.inspectingLauncher.SpawnWorker(ctx, spec)
	for _, d := range spec.RemoteDevices {
		h.RemoteDevices = append(h.RemoteDevices, domain.RemoteDeviceLease{DeviceID: "rdev_1", Kind: d.Kind, Owner: d.Owner, Serial: "R5CT", Label: "Pixel 5", LeaseID: "lse_1"})
	}
	return h, err
}

type deviceFixture struct {
	*livenessFixture
	dl    *deviceLauncher
	clock time.Time
}

func newDeviceFixture(t *testing.T, runtimeCfg, fields string, dir domain.PrincipalDirectory, errs ...error) *deviceFixture {
	t.Helper()
	lf := newLivenessFixture(t, runtimeCfg, fields)
	f := &deviceFixture{livenessFixture: lf, dl: &deviceLauncher{inspectingLauncher: lf.l, errs: errs}, clock: time.Now()}
	f.svc = New(f.store, nil, evaluators.New()).WithForges(f.forges).WithChat(f.chat).WithWorkers(f.dl, WorkerDefaults{Image: "img"}).WithWorkerLiveness(time.Second, 0)
	if dir != nil {
		f.svc.WithPrincipals(dir)
	}
	f.svc.workers.sync, f.svc.workers.lastLogSettle = true, time.Millisecond
	f.svc.workers.now = func() time.Time { return f.clock }
	return f
}

func (f *deviceFixture) spawns() []domain.WorkerSpec {
	f.l.fakeLauncher.mu.Lock()
	defer f.l.fakeLauncher.mu.Unlock()
	return append([]domain.WorkerSpec(nil), f.l.fakeLauncher.spawns...)
}

func (f *deviceFixture) systemComments(t *testing.T) []string {
	t.Helper()
	list, err := f.store.ListWorkItemComments(context.Background(), "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range list {
		if c.Kind == domain.CommentKindSystem {
			out = append(out, c.Body)
		}
	}
	return out
}

const deviceRuntime = `{"routing_agent":"flow-dev","remote_devices":[{"kind":"adb","owner":"requester"}]}`

func TestRemoteDevices_NoneConfiguredChangesNothing(t *testing.T) {
	f := newDeviceFixture(t, `{}`, `{"combine_repo":"flow","requester":"kaz"}`, testDirectory)
	f.transition(t, "trn_df_start")
	sp := f.spawns()
	if len(sp) != 1 || sp[0].RemoteDevices != nil || sp[0].Principal != "" {
		t.Fatalf("spawns = %+v", sp)
	}
	f.transition(t, "trn_df_review")
	types := auditTypes(t, f.store, "ins_wk")
	if types[domain.AuditEventRemoteDeviceAttached] != 0 || types[domain.AuditEventRemoteDeviceReleased] != 0 || len(f.systemComments(t)) != 0 {
		t.Fatalf("device records without devices: %v", types)
	}
}

func TestRemoteDevices_RequesterResolvedAttachAndReleaseRecorded(t *testing.T) {
	f := newDeviceFixture(t, deviceRuntime, `{"combine_repo":"flow","requester":"kaz"}`, testDirectory)
	f.transition(t, "trn_df_start")
	sp := f.spawns()
	if len(sp) != 1 {
		t.Fatalf("spawns = %d", len(sp))
	}
	want := []domain.RemoteDeviceSelector{{Kind: "adb", Owner: "sub-kaz"}}
	if fmt.Sprint(sp[0].RemoteDevices) != fmt.Sprint(want) || sp[0].Principal != "agt_flow_dev" {
		t.Fatalf("devices = %+v, principal = %q", sp[0].RemoteDevices, sp[0].Principal)
	}
	evs, _ := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{WorkflowID: "ins_wk", EventType: string(domain.AuditEventRemoteDeviceAttached)})
	if len(evs) != 1 || !strings.Contains(string(evs[0].Payload), `"lease_id":"lse_1"`) || !strings.Contains(string(evs[0].Payload), `"vm_name":"worker-wi_wk"`) {
		t.Fatalf("attach audits = %d %s", len(evs), payloadOf(evs))
	}

	f.transition(t, "trn_df_review") // teardown: Nexus released the device
	// A second teardown pass must not record it again.
	f.svc.recordRemoteDeviceRelease(context.Background(), nil, "wi_wk", "ins_wk", "")
	types := auditTypes(t, f.store, "ins_wk")
	if types[domain.AuditEventRemoteDeviceReleased] != 1 {
		t.Fatalf("release audits = %d", types[domain.AuditEventRemoteDeviceReleased])
	}
	c := f.systemComments(t)
	if len(c) != 2 || !strings.Contains(c[0], "attached") || !strings.Contains(c[0], "lse_1") || !strings.Contains(c[1], "released") {
		t.Fatalf("timeline = %q", c)
	}
}

func TestRemoteDevices_ItemFieldWins(t *testing.T) {
	f := newDeviceFixture(t, deviceRuntime,
		`{"combine_repo":"flow","requester":"kaz","remote_devices":[{"kind":"adb","owner":"sub-other","serial":"ABC"}]}`, testDirectory)
	f.transition(t, "trn_df_start")
	sp := f.spawns()
	want := []domain.RemoteDeviceSelector{{Kind: "adb", Owner: "sub-other", Serial: "ABC"}}
	if len(sp) != 1 || fmt.Sprint(sp[0].RemoteDevices) != fmt.Sprint(want) {
		t.Fatalf("spawns = %+v", sp)
	}

	// An empty list turns the config's devices off for the item.
	g := newDeviceFixture(t, deviceRuntime, `{"combine_repo":"flow","requester":"kaz","remote_devices":[]}`, testDirectory)
	g.transition(t, "trn_df_start")
	if sp := g.spawns(); len(sp) != 1 || len(sp[0].RemoteDevices) != 0 || sp[0].Principal != "" {
		t.Fatalf("spawns = %+v", sp)
	}
}

func TestRemoteDevices_PrincipalFallsBackToRepoDev(t *testing.T) {
	f := newDeviceFixture(t, `{"remote_devices":[{"kind":"adb","owner":"sub-kaz"}]}`, `{"combine_repo":"flow"}`, nil)
	f.transition(t, "trn_df_start")
	if sp := f.spawns(); len(sp) != 1 || sp[0].Principal != "flow-dev" || sp[0].RemoteDevices[0].Owner != "sub-kaz" {
		t.Fatalf("spawns = %+v", sp)
	}
}

func TestRemoteDevices_UnresolvableRequesterFailsWithNotice(t *testing.T) {
	for name, tc := range map[string]struct {
		fields string
		dir    domain.PrincipalDirectory
	}{
		"no directory":     {`{"combine_repo":"flow","requester":"kaz"}`, nil},
		"unknown person":   {`{"combine_repo":"flow","requester":"nobody"}`, testDirectory},
		"no requester":     {`{"combine_repo":"flow"}`, testDirectory},
		"agent, no person": {`{"combine_repo":"flow","requester":"flow-dev"}`, testDirectory},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDeviceFixture(t, deviceRuntime, tc.fields, tc.dir)
			f.transition(t, "trn_df_start")
			if sp := f.spawns(); len(sp) != 0 {
				t.Fatalf("spawned without an owner: %+v", sp)
			}
			if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerSpawnFailed]; n != 1 {
				t.Fatalf("spawn_failed audits = %d", n)
			}
			msgs := f.chat.all()
			if len(msgs) != 1 || !strings.Contains(msgs[0], "failed to start") || !strings.Contains(msgs[0], "owner") {
				t.Fatalf("notices = %q", msgs)
			}
			item, _ := f.store.GetWorkItem(context.Background(), "wi_wk")
			if item.CurrentStepID != "stp_df_in_progress" {
				t.Fatalf("step = %s", item.CurrentStepID)
			}
		})
	}
}

func TestRemoteDevices_BusyDeviceWaitsAndRetriesWithOneNotice(t *testing.T) {
	busy := fmt.Errorf("create worker vm: %w: nexus conflict: leased", domain.ErrRemoteDeviceBusy)
	f := newDeviceFixture(t, deviceRuntime, `{"combine_repo":"flow","requester":"kaz"}`, testDirectory, busy, busy, busy)
	f.transition(t, "trn_df_start")

	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_wk")
	if err != nil || q.WaitingFor != domain.SpawnWaitDevice {
		t.Fatalf("queued = %+v, %v", q, err)
	}
	info, err := f.svc.InspectItemWorker(context.Background(), "wi_wk")
	if err != nil || info.State != WorkerStateWaitingDevice {
		t.Fatalf("state = %v, %v", info, err)
	}
	// Not due yet: a pass does not try again.
	f.svc.retryQueuedSpawns(spawnWake{})
	if n := len(f.spawns()); n != 1 {
		t.Fatalf("attempts = %d, want 1", n)
	}
	for range 3 {
		f.clock = f.clock.Add(time.Hour)
		f.svc.retryQueuedSpawns(spawnWake{})
	}
	if n := len(f.spawns()); n != 4 {
		t.Fatalf("attempts = %d, want 4", n)
	}
	if _, err := f.store.GetQueuedSpawn(context.Background(), "wi_wk"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("still queued after the start: %v", err)
	}
	msgs := f.chat.all()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "leased to someone else") {
		t.Fatalf("notices = %q, want one waiting notice", msgs)
	}
	types := auditTypes(t, f.store, "ins_wk")
	if types[domain.AuditEventWorkerSpawned] != 1 || types[domain.AuditEventRemoteDeviceAttached] != 1 || types[domain.AuditEventWorkerSpawnFailed] != 0 {
		t.Fatalf("audits = %v", types)
	}
}

func TestRemoteDevices_MissingOrDeniedDeviceFailsAtOnce(t *testing.T) {
	for _, cause := range []error{domain.ErrRemoteDeviceNotFound, domain.ErrRemoteDeviceDenied} {
		t.Run(cause.Error(), func(t *testing.T) {
			f := newDeviceFixture(t, deviceRuntime, `{"combine_repo":"flow","requester":"kaz"}`, testDirectory,
				fmt.Errorf("create worker vm: %w: nexus", cause))
			f.transition(t, "trn_df_start")
			if _, err := f.store.GetQueuedSpawn(context.Background(), "wi_wk"); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("queued: %v", err)
			}
			if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerSpawnFailed]; n != 1 {
				t.Fatalf("spawn_failed audits = %d", n)
			}
			if msgs := f.chat.all(); len(msgs) != 1 || !strings.Contains(msgs[0], cause.Error()) {
				t.Fatalf("notices = %q", msgs)
			}
		})
	}
}

func TestWithJobRemoteDevices(t *testing.T) {
	devices := []domain.RemoteDeviceSelector{{Kind: "adb", Owner: "sub-kaz"}}
	spec := json.RawMessage(`{"id":"flow-wi-1","image":"x"}`)
	got, err := withJobRemoteDevices(spec, devices, "agt_flow_dev")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	_ = json.Unmarshal(got, &doc)
	if doc["principal"] != "agt_flow_dev" || len(jobRemoteDevices(got)) != 1 {
		t.Fatalf("doc = %s", got)
	}
	if same, _ := withJobRemoteDevices(spec, nil, "agt"); string(same) != string(spec) {
		t.Fatalf("spec changed without devices: %s", same)
	}
	own := json.RawMessage(`{"remote_devices":[{"kind":"adb","owner":"x"}]}`)
	if same, _ := withJobRemoteDevices(own, devices, "agt"); string(same) != string(own) {
		t.Fatalf("job's own remote_devices replaced: %s", same)
	}
}

func payloadOf(evs []*domain.AuditEvent) string {
	var b strings.Builder
	for _, e := range evs {
		b.Write(e.Payload)
	}
	return b.String()
}

// newDeviceJobFixture is a Nexus fixture whose item asks for a phone, with a
// short device retry delay.
func newDeviceJobFixture(t *testing.T, busy int) *nexusFixture {
	t.Helper()
	f := newNexusFixture(t, buildHook)
	f.item.Fields = json.RawMessage(`{"notify_channel":"app","combine_branch":"feat/x","combine_repo":"app",
		"remote_devices":[{"kind":"adb","owner":"sub-kaz"}]}`)
	if err := f.store.UpdateWorkItem(context.Background(), f.item); err != nil {
		t.Fatal(err)
	}
	f.nexus.busy = busy
	f.svc.WithNexusDeviceRetryDelay(10 * time.Millisecond)
	return f
}

func (f *nexusFixture) deviceWaitNotices() int {
	n := 0
	for _, m := range f.chat.all() {
		if strings.Contains(m.Content, "remote device is leased") {
			n++
		}
	}
	return n
}

func TestNexusJob_BusyDeviceRetriedAutomaticallyWithOneNotice(t *testing.T) {
	f := newDeviceJobFixture(t, 3)
	f.move(t, "trn_start")
	f.svc.waitNexusDeviceRetries()

	j := f.job(t, "flow-wi_abc123-1")
	if j.State != "pending" || j.Error != "" {
		t.Fatalf("job = %+v, want it submitted after the busy answers", j)
	}
	if len(f.nexus.submitted) != 1 || f.nexus.busy != 0 {
		t.Fatalf("submitted = %v busy left = %d", f.nexus.submitted, f.nexus.busy)
	}
	if n := f.deviceWaitNotices(); n != 1 {
		t.Fatalf("device-wait notices = %d, want 1: %v", n, f.chat.all())
	}
	if n := f.submitFailedNotices(); len(n) != 0 {
		t.Fatalf("a busy device posted a submit-failure notice: %+v", n)
	}
	if e := stringField(f.itemNow(t).Fields, "last_hook_error"); e != "" {
		t.Fatalf("last_hook_error = %q, want none for a device wait", e)
	}
	if f.audited(t, domain.AuditEventNexusJobSubmitFailed) {
		t.Fatal("device wait audited as a submit failure")
	}
	if !f.audited(t, domain.AuditEventRemoteDeviceAttached) {
		t.Fatal("attach not audited")
	}
}

func TestNexusJob_BusyDeviceRetryStopsWhenItemLeaves(t *testing.T) {
	f := newDeviceJobFixture(t, 1_000_000)
	f.svc.WithNexusDeviceRetryDelay(50 * time.Millisecond)
	f.move(t, "trn_start")
	if j := f.job(t, "flow-wi_abc123-1"); j.State != domain.NexusJobWaitingDevice {
		t.Fatalf("job = %+v, want waiting_for_device", j)
	}
	f.move(t, "trn_back")
	f.svc.waitNexusDeviceRetries()
	if j := f.job(t, "flow-wi_abc123-1"); !j.Settled || len(f.nexus.submitted) != 0 {
		t.Fatalf("job = %+v submitted = %v, want settled without a submit", j, f.nexus.submitted)
	}
	if n := f.deviceWaitNotices(); n != 1 {
		t.Fatalf("device-wait notices = %d, want 1", n)
	}
}

func TestNexusJob_MissingOrDeniedDeviceFailsAtOnce(t *testing.T) {
	for name, err := range map[string]error{
		"404": fmt.Errorf("%w: no device", domain.ErrNotFound),
		"403": fmt.Errorf("%w: device:use denied", domain.ErrPermissionDenied),
	} {
		t.Run(name, func(t *testing.T) {
			f := newDeviceJobFixture(t, 0)
			f.nexus.submitErr = err
			f.move(t, "trn_start")
			f.svc.waitNexusDeviceRetries()
			if j := f.job(t, "flow-wi_abc123-1"); j.State != domain.NexusJobSubmitFailed {
				t.Fatalf("job = %+v, want submit_failed", j)
			}
			if stringField(f.itemNow(t).Fields, "last_hook_error") == "" || f.deviceWaitNotices() != 0 {
				t.Fatal("want a hook error and no device-wait notice")
			}
		})
	}
}

func TestDeviceRetryBackoff(t *testing.T) {
	b := deviceRetryBackoff{First: time.Second, Max: 5 * time.Second}
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second} {
		if got := b.delay(i); got != want {
			t.Errorf("delay(%d) = %v, want %v", i, got, want)
		}
	}
}

// The attach of a job records the leases Nexus lists, or what was asked for
// when the list cannot be read.
func TestNexusJob_AttachRecordsLeases(t *testing.T) {
	const job = "flow-wi_abc123-1"
	for name, tc := range map[string]struct {
		leases []domain.RemoteDeviceLease
		err    error
		want   domain.RemoteDeviceLease
	}{
		"listed":     {leases: []domain.RemoteDeviceLease{{DeviceID: "rdev_1", Kind: "adb", LeaseID: "lse_1"}}, want: domain.RemoteDeviceLease{DeviceID: "rdev_1", Kind: "adb", LeaseID: "lse_1"}},
		"unreadable": {err: domain.ErrPermissionDenied, want: domain.RemoteDeviceLease{Kind: "adb", Owner: "sub-kaz"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDeviceJobFixture(t, 0)
			f.nexus.leases, f.nexus.leasesErr = map[string][]domain.RemoteDeviceLease{job: tc.leases}, tc.err
			f.move(t, "trn_start")
			evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{WorkflowID: f.item.InstanceID, EventType: string(domain.AuditEventRemoteDeviceAttached)})
			if err != nil || len(evs) != 1 {
				t.Fatalf("attach audits = %+v, %v", evs, err)
			}
			var p struct {
				JobID         string                     `json:"job_id"`
				RemoteDevices []domain.RemoteDeviceLease `json:"remote_devices"`
			}
			if err := json.Unmarshal(evs[0].Payload, &p); err != nil {
				t.Fatal(err)
			}
			if p.JobID != job || len(p.RemoteDevices) != 1 || p.RemoteDevices[0] != tc.want {
				t.Fatalf("payload = %+v, want lease %+v", p, tc.want)
			}
			if j := f.job(t, job); j.State != "pending" {
				t.Fatalf("job = %+v", j)
			}
		})
	}
}
