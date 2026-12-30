// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/nexustrust"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
	"github.com/Work-Fort/Flow/internal/wiremap"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// NexusRuntime is what the runtime settings for Nexus control. The Nexus clients
// must ask Gate before each request.
type NexusRuntime struct {
	Gate *nexustrust.Gate
	Live *workflow.NexusLive
	// Seed returns the settings of the startup flags. Like RuntimeSeed, it is only
	// read once per database. nil: they are empty.
	Seed func() (domain.NexusSettings, error)
	// Configure gives the clients their servers.
	Configure func(domain.NexusSettings)
	// Verifier returns the verifier of a webhook subscription, or an error if Flow
	// has no valid secret for it. The secret may appear while Flow runs.
	Verifier func(subscriptionID string) (*stdwebhook.Verifier, error)
}

// nexusSettings puts the runtime settings for Nexus and the approvals into effect.
type nexusSettings struct {
	store domain.Store
	rt    NexusRuntime
	// svc is nil in tests; references and checkShares are its.
	references  func(context.Context) ([]workflow.NexusReference, error)
	checkShares func(context.Context, []string) error
	// approved is told the servers that may be contacted again.
	approved func(ctx context.Context, jobURLs []string)

	subs atomic.Pointer[[]NexusSubscription]

	// changeMu lets one change of the approvals run at a time. reload is set when
	// the ones in Gate may differ from the saved ones.
	changeMu sync.Mutex
	reload   bool

	mu       sync.Mutex
	revision uint64 // of the settings in effect
}

func newNexusSettings(store domain.Store, rt *NexusRuntime) *nexusSettings {
	n := &nexusSettings{store: store}
	if rt != nil {
		n.rt = *rt
	}
	if n.rt.Gate == nil {
		n.rt.Gate = nexustrust.New(nil)
	}
	n.references = func(context.Context) ([]workflow.NexusReference, error) { return nil, nil }
	n.checkShares = func(context.Context, []string) error { return nil }
	n.approved = func(context.Context, []string) {}
	return n
}

func (n *nexusSettings) useService(svc *workflow.Service) {
	n.references, n.checkShares = svc.NexusReferences, svc.CheckDefaultShares
	n.approved = func(ctx context.Context, urls []string) {
		svc.ReconcileNexusJobs(context.WithoutCancel(ctx), urls)
		svc.WakeWaitingWorkers()
	}
}

// subscriptions returns the webhook subscriptions that Flow has a secret for.
func (n *nexusSettings) subscriptions() []NexusSubscription {
	if p := n.subs.Load(); p != nil {
		return *p
	}
	return nil
}

// seed returns the settings and approvals of the first start.
func (n *nexusSettings) seed() (domain.NexusSeed, error) {
	var out domain.NexusSeed
	if n.rt.Seed != nil {
		var err error
		if out.Settings, err = n.rt.Seed(); err != nil {
			return out, fmt.Errorf("initial runtime settings: %w", err)
		}
	}
	var err error
	if out.Settings, err = out.Settings.Canonical(); err != nil {
		return out, fmt.Errorf("initial runtime settings: %w", err)
	}
	out.Origins = domain.SeedNexusOrigins(out.Settings, n.rt.Gate.Uses())
	return out, nil
}

// load puts the saved approvals into effect.
func (n *nexusSettings) load(ctx context.Context) error {
	st, err := n.store.GetNexusOrigins(ctx)
	if err != nil {
		return err
	}
	n.rt.Gate.Set(st.Origins)
	return nil
}

// configure puts the settings of a revision into effect, unless a later one is.
// It returns why a part of them isn't, by setting.
func (n *nexusSettings) configure(revision uint64, s domain.NexusSettings) (failed []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if revision < n.revision {
		return nil
	}
	n.revision = revision
	if n.rt.Configure != nil {
		n.rt.Configure(s)
	}
	if n.rt.Live != nil {
		n.rt.Live.Set(s)
	}
	var subs []NexusSubscription
	for _, id := range s.WebhookSubscriptions {
		if n.rt.Verifier == nil {
			break
		}
		v, err := n.rt.Verifier(id)
		if err != nil {
			// Not err: it may name a file.
			failed = append(failed, "nexus_webhook_subscriptions: there is no secret for "+id)
			continue
		}
		subs = append(subs, NexusSubscription{ID: id, Verifier: v})
	}
	n.subs.Store(&subs)
	if bad := n.untrusted(s); len(bad) > 0 {
		failed = append(failed, bad[0]+" "+domain.ErrUntrustedOrigin.Error())
	}
	return failed
}

// nexusServerSettings are the settings with servers, in the order in which they are
// checked.
func nexusServerSettings(s domain.NexusSettings) []struct {
	name    string
	purpose domain.NexusPurpose
	urls    []string
	value   any
} {
	var scoped, def []string
	for _, d := range s.ScopedJobsURLs {
		scoped = append(scoped, d.URL)
	}
	if s.DefaultJobsURL != "" {
		def = []string{s.DefaultJobsURL}
	}
	return []struct {
		name    string
		purpose domain.NexusPurpose
		urls    []string
		value   any
	}{
		{"nexus_urls", domain.NexusPurposeWorkers, s.URLs, s.URLs},
		{"default_nexus_jobs_url", domain.NexusPurposeJobs, def, s.DefaultJobsURL},
		{"scoped_nexus_jobs_urls", domain.NexusPurposeJobs, scoped, s.ScopedJobsURLs},
	}
}

// untrusted returns the settings with a server that isn't approved for its use.
func (n *nexusSettings) untrusted(s domain.NexusSettings) (names []string) {
	for _, set := range nexusServerSettings(s) {
		if slices.ContainsFunc(set.urls, func(u string) bool { return !n.rt.Gate.Allowed(u, set.purpose) }) {
			names = append(names, set.name)
		}
	}
	return names
}

// changeCheck has what a change is checked against, read before the change begins.
type changeCheck struct {
	refs   []workflow.NexusReference
	shares error
}

// touchesNexus reports whether p has a Nexus setting.
func touchesNexus(p domain.RuntimeSettingsPatch) bool {
	return p.NexusVMImage != nil || p.NexusNetwork != nil || p.NexusWorkerShares != nil || p.NexusURLs != nil ||
		p.DefaultNexusJobsURL != nil || p.ScopedNexusJobsURLs != nil || p.NexusWebhookSubscriptions != nil
}

// prepare keeps new references out until release is called, and reads those that
// exist.
func (n *nexusSettings) prepare(ctx context.Context, p domain.RuntimeSettingsPatch) (c changeCheck, release func(), err error) {
	if !touchesNexus(p) {
		return c, func() {}, nil
	}
	if release, err = n.rt.Gate.Exclusive(ctx); err != nil {
		return c, nil, err
	}
	if p.NexusURLs != nil || p.DefaultNexusJobsURL != nil || p.ScopedNexusJobsURLs != nil || p.NexusWebhookSubscriptions != nil {
		if c.refs, err = n.references(ctx); err != nil {
			release()
			return c, nil, err
		}
	}
	if p.NexusWorkerShares != nil {
		if c.shares = n.checkShares(ctx, *p.NexusWorkerShares); c.shares != nil && !errors.Is(c.shares, domain.ErrValidation) {
			release()
			return c, nil, c.shares
		}
	}
	return c, release, nil
}

// check refuses a change from cur to next that isn't approved, shares what some
// instance may not use, or takes away what is still in use.
func (n *nexusSettings) check(c changeCheck, cur, next domain.NexusSettings) error {
	was := map[string]any{}
	for _, set := range nexusServerSettings(cur) {
		was[set.name] = set.value
	}
	bad := n.untrusted(next)
	for _, set := range nexusServerSettings(next) {
		if slices.Contains(bad, set.name) && !sameSetting(was[set.name], set.value) {
			return fmt.Errorf("%s %w", set.name, domain.ErrUntrustedOrigin)
		}
	}
	if c.shares != nil && !slices.Equal(cur.WorkerShares, next.WorkerShares) {
		return c.shares
	}
	for _, r := range c.refs {
		if setting := takesAway(r, cur, next); setting != "" {
			return fmt.Errorf("%s: a value to be removed is %w", setting, domain.ErrSettingInUse)
		}
	}
	return nil
}

func sameSetting(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y) || (string(x) == "null" && string(y) == "[]") || (string(x) == "[]" && string(y) == "null")
}

// takesAway returns the setting that has something r needs in cur but not in next.
func takesAway(r workflow.NexusReference, cur, next domain.NexusSettings) string {
	for _, u := range r.Nodes {
		if slices.Contains(cur.URLs, u) && !slices.Contains(next.URLs, u) {
			return "nexus_urls"
		}
	}
	for _, u := range r.JobURLs {
		if r.Template && r.InstanceID == "" { // any scope will do
			if slices.Contains(cur.JobURLs(), u) && !slices.Contains(next.JobURLs(), u) {
				return jobsSetting(cur, u)
			}
			continue
		}
		if cur.TakesJobs(u, r.ProjectID, r.InstanceID) && !next.TakesJobs(u, r.ProjectID, r.InstanceID) {
			return jobsSetting(cur, u)
		}
	}
	for _, id := range cur.WebhookSubscriptions {
		if (r.AnySubscription || r.Subscription == id) && !slices.Contains(next.WebhookSubscriptions, id) {
			return "nexus_webhook_subscriptions"
		}
	}
	return ""
}

// jobsSetting returns the setting of s that has the job destination u.
func jobsSetting(s domain.NexusSettings, u string) string {
	if u == s.DefaultJobsURL {
		return "default_nexus_jobs_url"
	}
	return "scoped_nexus_jobs_urls"
}

// changeOrigins saves p for actor and puts it into effect. A removal counts at once,
// for requests that are under way too, before it is saved.
func (n *nexusSettings) changeOrigins(ctx context.Context, actor string, p domain.NexusOriginsPatch, now func() time.Time) error {
	p, err := p.Canonical()
	if err != nil {
		return err
	}
	n.changeMu.Lock()
	defer n.changeMu.Unlock()
	cur, err := n.store.GetNexusOrigins(ctx)
	if err != nil {
		return err
	}
	next, _, err := p.Apply(*cur)
	if err != nil {
		return err
	}
	gate := n.rt.Gate
	blocked := map[domain.TrustedNexusOrigin]bool{}
	for _, o := range p.Add {
		blocked[o] = !gate.Allowed(o.URL, o.Purpose)
	}
	if len(p.Remove) > 0 {
		gate.Set(slices.DeleteFunc(slices.Clone(cur.Origins), func(o domain.TrustedNexusOrigin) bool { return !slices.Contains(next, o) }))
		n.reload = true // unless it is saved
		defer n.reloadOrigins()
		// Whatever is just being done with an answer of the server ends first.
		release, err := gate.Exclusive(ctx)
		if err != nil {
			return err
		}
		defer release()
	}
	// Not with ctx: a caller who leaves doesn't leave a change half done.
	st, _, err := n.store.ChangeNexusOrigins(context.WithoutCancel(ctx), func(cur domain.NexusOriginsState) (*domain.NexusOriginsUpdate, error) {
		next, changed, err := p.Apply(cur)
		if err != nil || !changed {
			return nil, err
		}
		payload, err := json.Marshal(map[string]any{
			"actor": actor, "revision": strconv.FormatUint(cur.Revision+1, 10),
			"changes": []settingChange{{"trusted_nexus_origins", wiremap.NexusOriginsJSON(cur.Origins), wiremap.NexusOriginsJSON(next)}},
		})
		if err != nil {
			return nil, fmt.Errorf("encode the audit event: %w", err)
		}
		at := now()
		return &domain.NexusOriginsUpdate{Origins: next, UpdatedAt: at, UpdatedBy: actor,
			Audit: &domain.AuditEvent{Type: domain.AuditEventNexusOriginsUpdated, OccurredAt: at, AgentID: actor, AgentName: actor, Payload: payload}}, nil
	})
	if err != nil {
		return err
	}
	gate.Set(st.Origins)
	n.reload = false
	var again []string
	any := false
	for o, was := range blocked {
		if was && gate.Allowed(o.URL, o.Purpose) {
			any = true
			if o.Purpose == domain.NexusPurposeJobs {
				again = append(again, o.URL)
			}
		}
	}
	if any {
		n.approved(ctx, again)
	}
	return nil
}

// reloadOrigins brings Gate back in line with the saved approvals after a change
// that failed. Until that works, what was to be removed stays denied. changeMu must
// be held.
func (n *nexusSettings) reloadOrigins() {
	if !n.reload {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := n.load(ctx); err != nil {
		log.Warn("approved nexus servers not read; trying again later", "err", err)
		return
	}
	n.reload = false
}

// snapshot returns the approvals and what they block.
func (n *nexusSettings) snapshot(ctx context.Context) (*flowv1.GetTrustedNexusOriginsResponse, error) {
	set, err := n.store.GetRuntimeSettings(ctx)
	if err != nil {
		return nil, err
	}
	refs, err := n.references(ctx)
	if err != nil {
		return nil, err
	}
	st, err := n.store.GetNexusOrigins(ctx)
	if err != nil {
		return nil, err
	}
	uses := n.rt.Gate.Uses()
	jobs, nodes := set.Settings.Nexus.JobURLs(), set.Settings.Nexus.URLs
	urls := map[domain.NexusPurpose][]string{
		domain.NexusPurposeWorkers: slices.Clone(nodes), domain.NexusPurposeJobs: slices.Clone(jobs), domain.NexusPurposeReplay: slices.Concat(jobs, nodes),
	}
	type use struct {
		url     string
		purpose domain.NexusPurpose
	}
	pinned := map[use]uint32{}
	for _, r := range refs {
		if r.Template {
			continue // nothing runs there
		}
		for p, list := range map[domain.NexusPurpose][]string{domain.NexusPurposeWorkers: r.Nodes, domain.NexusPurposeJobs: r.JobURLs} {
			for _, u := range list {
				urls[p] = append(urls[p], u)
				pinned[use{u, p}]++
			}
		}
	}
	var blocked []*flowv1.NexusBlockedUse
	for _, p := range domain.NexusPurposes {
		slices.Sort(urls[p])
		for _, u := range slices.Compact(urls[p]) {
			if missing := domain.MissingNexusApprovals(st.Origins, uses, u, p); len(missing) > 0 {
				blocked = append(blocked, wiremap.NexusBlockedUse(u, p, missing, pinned[use{u, p}]))
			}
		}
	}
	slices.SortStableFunc(blocked, func(a, b *flowv1.NexusBlockedUse) int { return strings.Compare(a.GetUrl(), b.GetUrl()) })
	return wiremap.NexusOriginsToProto(st, uses, blocked), nil
}
