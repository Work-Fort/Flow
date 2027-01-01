// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
)

// AutoSwitchMode is the stored form of the auto switch's mode.
type AutoSwitchMode string

// Modes of the auto switch.
const (
	AutoSwitchOff    AutoSwitchMode = "off"
	AutoSwitchDryRun AutoSwitchMode = "dry-run"
	AutoSwitchOn     AutoSwitchMode = "on"
)

// RuntimeSettings are the settings that an operator can change while Flow runs.
type RuntimeSettings struct {
	AutoSwitch                AutoSwitchMode
	WakeController            bool
	AdvertiseNotificationPath bool
	// WorkerTimeoutSeconds is how long a run of a worker may take, unless its
	// instance says otherwise. 0 is unlimited. Like Nexus, it came later than the
	// others and has a seed of its own.
	WorkerTimeoutSeconds uint32
	Nexus                NexusSettings
}

// DefaultWorkerTimeoutSeconds is the worker timeout of a Fort that never set one.
const DefaultWorkerTimeoutSeconds uint32 = 2 * 60 * 60

// NexusSettings are the defaults of workers and the Nexus servers. Secrets and
// paths on the host are never among them.
type NexusSettings struct {
	VMImage      string
	Network      string
	WorkerShares []string
	// URLs are the nodes that workers start on.
	URLs []string
	// DefaultJobsURL takes the jobs of every project; ScopedJobsURLs only those of
	// their scopes. The place in a list never means anything.
	DefaultJobsURL string
	ScopedJobsURLs []NexusJobDestination
	// WebhookSubscriptions are the IDs (wh_...) of Flow's subscriptions.
	WebhookSubscriptions []string
}

// NexusJobDestination is a Nexus that takes the jobs of some projects (prj_...)
// and instances (ins_...).
type NexusJobDestination struct {
	URL    string   `json:"url"`
	Scopes []string `json:"scopes"`
}

// JobURLs returns the job destinations, the default first.
func (s NexusSettings) JobURLs() []string {
	var out []string
	if s.DefaultJobsURL != "" {
		out = append(out, s.DefaultJobsURL)
	}
	for _, d := range s.ScopedJobsURLs {
		out = append(out, d.URL)
	}
	return out
}

// TakesJobs reports whether jobs of the instance and its project may go to url.
func (s NexusSettings) TakesJobs(url, projectID, instanceID string) bool {
	if url == "" {
		return false
	}
	return url == s.DefaultJobsURL || slices.ContainsFunc(s.ScopedJobsURLs, func(d NexusJobDestination) bool {
		return d.URL == url && (projectID != "" && slices.Contains(d.Scopes, projectID) || instanceID != "" && slices.Contains(d.Scopes, instanceID))
	})
}

// Equal reports whether the settings are the same; a nil list is an empty one.
func (s RuntimeSettings) Equal(o RuntimeSettings) bool {
	return reflect.DeepEqual(s.normal(), o.normal())
}

func (s RuntimeSettings) normal() RuntimeSettings {
	s.Nexus = s.Nexus.clone()
	return s
}

// clone returns a copy that shares no list with s, with nil for empty lists.
func (s NexusSettings) clone() NexusSettings {
	list := func(l []string) []string { return append([]string(nil), l...) }
	s.WorkerShares, s.URLs, s.WebhookSubscriptions = list(s.WorkerShares), list(s.URLs), list(s.WebhookSubscriptions)
	var dest []NexusJobDestination
	for _, d := range s.ScopedJobsURLs {
		dest = append(dest, NexusJobDestination{URL: d.URL, Scopes: list(d.Scopes)})
	}
	s.ScopedJobsURLs = dest
	return s
}

var (
	nexusImageRE        = regexp.MustCompile(`^[A-Za-z0-9]+(?:[._:/-]+[A-Za-z0-9]+)*(?:@sha256:[0-9a-f]{64})?$`)
	nexusNameRE         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	nexusShareRE        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*(?:/[A-Za-z0-9_][A-Za-z0-9._-]*)*$`)
	nexusScopeRE        = regexp.MustCompile(`^(?:prj|ins)_[A-Za-z0-9_-]+$`)
	nexusSubscriptionRE = regexp.MustCompile(`^wh_[A-Za-z0-9_-]+$`)
)

// Canonical checks the settings by themselves and returns them with their URLs in
// the canonical form. An error names the setting and the rule, never the value,
// which may be a URL with a password in it.
func (s NexusSettings) Canonical() (NexusSettings, error) {
	s = s.clone()
	bad := func(setting, rule string) error { return fmt.Errorf("%w: %s: %s", ErrValidation, setting, rule) }
	each := func(list []string, valid *regexp.Regexp) bool {
		for i, v := range list {
			if !valid.MatchString(v) || slices.Contains(list[:i], v) {
				return false
			}
		}
		return true
	}
	switch {
	case s.VMImage != "" && (!nexusImageRE.MatchString(s.VMImage) || strings.Contains(s.VMImage, "//")):
		return s, bad("nexus_vm_image", "it must be an image reference without credentials, not a URL or a path")
	case s.Network != "" && !nexusNameRE.MatchString(s.Network):
		return s, bad("nexus_network", "it must be the ID or name of a network")
	case !each(s.WorkerShares, nexusShareRE):
		return s, bad("nexus_worker_shares", "each must be the name of a share, not a path on the host, and be there once")
	case !each(s.WebhookSubscriptions, nexusSubscriptionRE):
		return s, bad("nexus_webhook_subscriptions", "each must be a subscription ID (wh_...) and be there once")
	}
	for i, u := range s.URLs {
		c, ok := CanonicalNexusURL(u)
		if !ok {
			return s, bad("nexus_urls", nexusOriginRule)
		}
		if slices.Contains(s.URLs[:i], c) {
			return s, bad("nexus_urls", "each server must be there once")
		}
		s.URLs[i] = c
	}
	if s.DefaultJobsURL != "" {
		c, ok := CanonicalNexusURL(s.DefaultJobsURL)
		if !ok {
			return s, bad("default_nexus_jobs_url", nexusOriginRule)
		}
		s.DefaultJobsURL = c
	}
	for i := range s.ScopedJobsURLs {
		d := &s.ScopedJobsURLs[i]
		c, ok := CanonicalNexusURL(d.URL)
		switch {
		case !ok:
			return s, bad("scoped_nexus_jobs_urls", nexusOriginRule)
		case c == s.DefaultJobsURL:
			return s, bad("scoped_nexus_jobs_urls", "the default server takes the jobs of every project and can't have scopes")
		case slices.ContainsFunc(s.ScopedJobsURLs[:i], func(o NexusJobDestination) bool { return o.URL == c }):
			return s, bad("scoped_nexus_jobs_urls", "each server must be there once")
		case len(d.Scopes) == 0 || !each(d.Scopes, nexusScopeRE):
			return s, bad("scoped_nexus_jobs_urls", "each server needs the IDs of the projects (prj_...) or instances (ins_...) whose jobs it takes, each once")
		}
		d.URL = c
	}
	return s, nil
}

// Validate refuses a mode that Flow doesn't know.
func (s RuntimeSettings) Validate() error {
	switch s.AutoSwitch {
	case AutoSwitchOff, AutoSwitchDryRun, AutoSwitchOn:
		return nil
	}
	return fmt.Errorf("%w: auto_switch must be off, dry-run or on", ErrValidation)
}

// RuntimeSettingsState is what the database holds.
type RuntimeSettingsState struct {
	Settings RuntimeSettings
	// Revision is 1 for the seed, and every change adds 1.
	Revision  uint64
	UpdatedAt time.Time
	// UpdatedBy is empty for the seed and the imports of later settings.
	UpdatedBy string
	// NexusSeeded is the durable mark that Settings.Nexus was imported.
	NexusSeeded bool
	// WorkerTimeoutSeeded is the same for Settings.WorkerTimeoutSeconds.
	WorkerTimeoutSeeded bool
}

// NexusSeed is what the first start that knows the Nexus settings stores.
type NexusSeed struct {
	Settings NexusSettings // canonical
	Origins  []TrustedNexusOrigin
}

// RuntimeSettingsPatch is a requested change. Nil leaves a setting as it is.
type RuntimeSettingsPatch struct {
	ExpectedRevision          uint64
	AutoSwitch                *AutoSwitchMode
	WakeController            *bool
	AdvertiseNotificationPath *bool
	WorkerTimeoutSeconds      *uint32 // 0 is unlimited

	// A list replaces the whole old one; an empty one clears it.
	NexusVMImage, NexusNetwork *string
	NexusWorkerShares          *[]string
	NexusURLs                  *[]string
	DefaultNexusJobsURL        *string
	ScopedNexusJobsURLs        *[]NexusJobDestination
	NexusWebhookSubscriptions  *[]string
}

// ErrStaleRevision means that a change doesn't name the current revision.
var ErrStaleRevision = errors.New("expected_revision is missing or is not the saved revision; read the settings again")

// Apply returns the settings after p. The revision is checked first.
func (p RuntimeSettingsPatch) Apply(cur RuntimeSettingsState) (RuntimeSettings, error) {
	next := cur.Settings
	if p.ExpectedRevision == 0 || p.ExpectedRevision != cur.Revision {
		return next, ErrStaleRevision
	}
	if p.AutoSwitch != nil {
		next.AutoSwitch = *p.AutoSwitch
	}
	if p.WakeController != nil {
		next.WakeController = *p.WakeController
	}
	if p.AdvertiseNotificationPath != nil {
		next.AdvertiseNotificationPath = *p.AdvertiseNotificationPath
	}
	setIf(&next.WorkerTimeoutSeconds, p.WorkerTimeoutSeconds)
	n := &next.Nexus
	setIf(&n.VMImage, p.NexusVMImage)
	setIf(&n.Network, p.NexusNetwork)
	setIf(&n.WorkerShares, p.NexusWorkerShares)
	setIf(&n.URLs, p.NexusURLs)
	setIf(&n.DefaultJobsURL, p.DefaultNexusJobsURL)
	setIf(&n.ScopedJobsURLs, p.ScopedNexusJobsURLs)
	setIf(&n.WebhookSubscriptions, p.NexusWebhookSubscriptions)
	if err := next.Validate(); err != nil {
		return next, err
	}
	var err error
	next.Nexus, err = n.Canonical()
	return next, err
}

func setIf[T any](to, from *T) {
	if from != nil {
		*to = *from
	}
}

// RuntimeSettingsUpdate is a change to store together with its audit event.
type RuntimeSettingsUpdate struct {
	Settings  RuntimeSettings
	UpdatedAt time.Time
	UpdatedBy string
	Audit     *AuditEvent
}

// RuntimeSettingsStore keeps the runtime settings, one record for all of Flow.
type RuntimeSettingsStore interface {
	// GetRuntimeSettings returns ErrNotFound until the settings are seeded.
	GetRuntimeSettings(ctx context.Context) (*RuntimeSettingsState, error)
	// SeedRuntimeSettings stores s as revision 1 unless the settings were seeded
	// before, whatever their values are, and reports whether it did.
	// The approvals of origins are stored with them.
	SeedRuntimeSettings(ctx context.Context, s RuntimeSettings, origins []TrustedNexusOrigin, at time.Time) (bool, error)
	// ImportNexusSettings stores seed as the next revision of settings that were
	// seeded without the Nexus settings, once per database, in one transaction with
	// its approvals, and reports whether it did. Jobs that were sent to the default
	// Nexus so far are pinned to its URL.
	ImportNexusSettings(ctx context.Context, seed NexusSeed, at time.Time) (bool, error)
	// ImportWorkerTimeout stores seconds as the next revision of settings that were
	// seeded without the worker timeout, once per database, and reports whether it
	// did.
	ImportWorkerTimeout(ctx context.Context, seconds uint32, at time.Time) (bool, error)
	// ChangeRuntimeSettings calls decide with the current state and stores what
	// it returns as the next revision, with the audit event, in one transaction
	// that no other change can overlap. Nothing is stored if decide returns nil
	// or an error. It returns the state afterwards and the event it stored, if any.
	ChangeRuntimeSettings(ctx context.Context, decide func(cur RuntimeSettingsState) (*RuntimeSettingsUpdate, error)) (*RuntimeSettingsState, *AuditEvent, error)
}
