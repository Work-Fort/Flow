// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

const brokerURL = "https://broker.example"

// routedNexus is the default Nexus and a broker at brokerURL.
type routedNexus struct {
	*fakeNexus
	broker *brokerNexus
}

type brokerNexus struct{ *fakeNexus }

func (brokerNexus) WebBaseURL() string { return brokerURL }

func (r *routedNexus) ForURL(u string) (domain.NexusJobs, error) {
	switch {
	case u == "":
		return r, nil
	case u == brokerURL && r.broker != nil:
		return r.broker, nil
	}
	return nil, fmt.Errorf("%w: %q is not listed", domain.ErrValidation, u)
}

// route connects f to a broker besides its default Nexus.
func (f *nexusFixture) route() *routedNexus {
	r := &routedNexus{fakeNexus: f.nexus, broker: &brokerNexus{newFakeNexus()}}
	f.svc.nexus.client = r
	return r
}

func (f *nexusFixture) setRuntime(t *testing.T, config string) {
	t.Helper()
	inst, err := f.store.GetInstance(context.Background(), f.inst)
	if err != nil {
		t.Fatal(err)
	}
	for i := range inst.IntegrationConfigs {
		if inst.IntegrationConfigs[i].AdapterType == "runtime" {
			inst.IntegrationConfigs[i].Config = json.RawMessage(config)
		}
	}
	if err := f.store.UpdateInstance(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
}

const routedProfiles = `{"worker_identity":["app-dev"],"job_profiles":["app-web",
	{"name":"app-test","large":"app-test-xl","nexus_url":" https://broker.example/ "},
	{"name":"app-evil","nexus_url":"https://evil.example"}]}`

// TestWorkerJob_BrokerProfile: everything about a job happens at the Nexus of
// its profile, also after the profile has changed.
func TestWorkerJob_BrokerProfile(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	r := f.route()
	f.setRuntime(t, routedProfiles)
	ctx := context.Background()

	req := f.jobRequest()
	if j, err := f.svc.RunWorkerJob(ctx, req); err != nil || j.NexusURL != "" || len(f.nexus.submitted) != 1 || len(r.broker.submitted) != 0 {
		t.Fatalf("job of the default Nexus = %+v, %v", j, err)
	}
	req.Profile, req.Large, req.IdempotencyKey = "app-test", true, "k"
	r.broker.submitErr = errors.New("timeout")
	if _, err := f.svc.RunWorkerJob(ctx, req); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Fatalf("broker down: %v", err)
	}
	r.broker.submitErr = nil

	// The repeat goes to the broker, whatever the profile says by now.
	f.setRuntime(t, `{"worker_identity":["app-dev"],"job_profiles":["app-test"]}`)
	j, err := f.svc.RunWorkerJob(ctx, req)
	if err != nil || j.NexusURL != brokerURL || j.Profile != "app-test-xl" || len(f.nexus.submitted) != 1 || len(r.broker.submitted) != 1 {
		t.Fatalf("job of the broker = %+v, %v", j, err)
	}
	if got := f.job(t, j.JobID); got.NexusURL != brokerURL {
		t.Fatalf("stored job = %+v", got)
	}

	art := r.broker.artifact(j.JobID, "report.txt", []byte("ok"))
	r.broker.finish(j.JobID, "done", []domain.NexusArtifact{art})
	calls := f.nexus.getCalls
	if got, err := f.svc.GetWorkerJob(ctx, f.item.ID, j.JobID, 0); err != nil || got.State != "done" || len(got.Artifacts) != 1 {
		t.Fatalf("job = %+v, %v", got, err)
	}
	if l, err := f.svc.WorkerJobLog(ctx, f.item.ID, j.JobID, "", 5); err != nil || l.Text != j.JobID+" last 5" {
		t.Fatalf("log = %+v, %v", l, err)
	}
	_, rc, err := f.svc.OpenWorkerJobArtifact(ctx, f.item.ID, j.JobID, "report.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "ok" || f.nexus.getCalls != calls || len(f.nexus.opened) != 0 {
		t.Fatalf("artifact = %q; the default Nexus was asked", b)
	}
	f.event(t, NexusEventFinished, j.JobID, "done", NexusEventData{Links: map[string]string{"web": "/#/job/x"}})
	if got := f.job(t, j.JobID); got.WebURL != brokerURL+"/#/job/x" || !got.Settled {
		t.Fatalf("job after its event = %+v", got)
	}

	// Once the daemon no longer lists the broker, nothing goes elsewhere.
	r.broker = nil
	if _, err := f.svc.WorkerJobLog(ctx, f.item.ID, j.JobID, "", 5); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("log without the broker: %v", err)
	}
	if _, _, err := f.svc.OpenWorkerJobArtifact(ctx, f.item.ID, j.JobID, "report.txt"); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("artifact without the broker: %v", err)
	}
	if f.nexus.getCalls != calls || len(f.nexus.opened) != 0 {
		t.Error("the default Nexus was asked for a job of the broker")
	}
}

func TestWorkerJob_RefusesUnlistedURL(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	f.setRuntime(t, routedProfiles)
	try := func(profile string) {
		t.Helper()
		req := f.jobRequest()
		req.Profile = profile
		if _, err := f.svc.RunWorkerJob(context.Background(), req); !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "nexus_url") && !strings.Contains(err.Error(), "not listed") {
			t.Errorf("%s: %v, want ErrValidation", profile, err)
		}
	}
	try("app-test") // a client of one Nexus only
	r := f.route()
	try("app-evil")
	if len(f.nexus.submitted)+len(r.broker.submitted) != 0 {
		t.Fatal("a job was submitted")
	}
	if jobs, err := f.svc.ListWorkerJobs(context.Background(), f.item.ID); err != nil || len(jobs) != 0 {
		t.Fatalf("jobs = %v, %v", jobs, err)
	}
}

func TestCheckInstanceRuntimeConfig_JobProfileURLs(t *testing.T) {
	f, _ := newWorkerJobFixture(t)
	check := func(config string) error {
		return f.svc.CheckInstanceRuntimeConfig([]domain.IntegrationConfig{{AdapterType: "runtime", Config: json.RawMessage(config)}})
	}
	f.route()
	for _, ok := range []string{`{}`, `{"job_profiles":["a"]}`, `{"job_profiles":["a",{"name":"b","nexus_url":"https://broker.example/"}]}`, `{"job_profiles":[{"name":"b","nexus_url":""}]}`} {
		if err := check(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	if err := check(routedProfiles); !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "app-evil") {
		t.Errorf("unlisted URL: %v", err)
	}
	f.svc.nexus = nil
	if err := check(routedProfiles); err != nil {
		t.Errorf("without Nexus: %v", err)
	}
}

const brokerHook = `{"nexus_url":"https://broker.example/","job":{"build":{"profile":"go","repo":"app","ref":"{{field.combine_branch}}"}},
	"on_success":"build_ok","on_failure":"build_failed"}`

// TestNexus_BrokerHook: a submit_job hook's job goes to its nexus_url, and so
// do a sync and the copy of its artifacts.
func TestNexus_BrokerHook(t *testing.T) {
	f := newNexusFixture(t, brokerHook)
	r := f.route()
	broker := r.broker
	const id = "flow-wi_abc123-1"

	broker.submitErr = errors.New("timeout")
	f.move(t, "trn_start")
	if j := f.job(t, id); j.State != domain.NexusJobSubmitFailed || j.NexusURL != brokerURL {
		t.Fatalf("job = %+v", j)
	}
	broker.submitErr = nil
	sync := func() {
		t.Helper()
		if _, _, _, err := f.svc.SyncNexusJobs(context.Background(), f.item.ID); err != nil {
			t.Fatal(err)
		}
		f.svc.waitNexus()
	}
	// While the daemon doesn't list the broker, the job is sent nowhere.
	r.broker = nil
	sync()
	if j := f.job(t, id); j.State != domain.NexusJobSubmitFailed || len(f.nexus.submitted) != 0 {
		t.Fatalf("job without its broker = %+v", j)
	}
	r.broker = broker
	sync()
	if len(broker.submitted) != 1 || len(f.nexus.submitted) != 0 {
		t.Fatalf("submitted = %v, default %v", broker.submitted, f.nexus.submitted)
	}
	broker.finish(id, "done", []domain.NexusArtifact{broker.artifact(id, "report.txt", []byte("all passed\n"))})
	sync()
	if w := f.itemNow(t); w.CurrentStepID != stepOK {
		t.Fatalf("item is at %s", w.CurrentStepID)
	}
	if len(broker.opened) != 1 || len(f.nexus.opened) != 0 || f.nexus.getCalls != 0 {
		t.Fatalf("artifacts opened = %v, default %v, %d reads", broker.opened, f.nexus.opened, f.nexus.getCalls)
	}
}

func TestNexus_HookRefusesUnlistedURL(t *testing.T) {
	f := newNexusFixture(t, strings.Replace(brokerHook, "broker.example", "evil.example", 1))
	r := f.route()
	f.move(t, "trn_start")
	f.svc.waitNexus()
	j := f.job(t, "flow-wi_abc123-1")
	if j.State != domain.NexusJobSubmitFailed || !strings.Contains(j.Error, "evil.example") || len(j.Spec) != 0 || len(f.nexus.submitted)+len(r.broker.submitted) != 0 {
		t.Fatalf("job = %+v", j)
	}
}
