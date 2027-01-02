// SPDX-License-Identifier: Apache-2.0
package schedules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Statuses of a resource share event (CreateResourceShareEventResponse.status).
const (
	ShareDelivered      = "delivered"
	ShareQueued         = "queued"
	ShareCoalesced      = "coalesced"
	ShareSuppressed     = "suppressed"
	ShareIgnoredOffline = "ignored_offline"
)

const (
	// onlineOnlyTTL is how long a wake for a connected agent waits to be
	// acknowledged. It is short, so that an agent whose stream just broke doesn't
	// get it much later.
	onlineOnlyTTL = time.Minute
	// resourceShareRetention is how long Flow remembers a grant that no event
	// mentions any more.
	resourceShareRetention = 90 * 24 * time.Hour
)

// ResourceKinds are the kinds of resources that can be shared, with what the
// notice calls them.
var ResourceKinds = map[string]string{
	"browser": "browser",
	"adb":     "Android device (adb)",
	"serial":  "serial device",
	"printer": "3D printer",
}

// The values of a share event are tokens: none can hold a sentence, a line
// break or markup. A resource ID also has no "." or ":", so that it can't be an
// address, a host name or a URL.
var (
	shareResourceID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	shareAgentID    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	shareVersion    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:+-]{0,127}$`)
	shareSharer     = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{M}\p{N}._@:+|-]{0,127}$`)
	shareScope      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
)

// ResourceShare is a validated resource share event.
type ResourceShare struct {
	domain.ResourceShareKey
	Action       string
	ResourceKind string
	// Sharer is who shared the resource. It may be empty on a revocation.
	Sharer string
	// Scope may be empty.
	Scope string
	// ExpiresAt is when the access ends; nil means until it is revoked.
	ExpiresAt *time.Time
	// OnlineOnly tells only a connected agent. Revocations always do.
	OnlineOnly bool
	// Ephemeral is set if the recipient is an identity that workers run as. Such
	// an agent is never told.
	Ephemeral bool
}

// Validate checks every field. Its errors name the field and never repeat the
// value.
func (e *ResourceShare) Validate() error {
	bad := func(field, want string) error {
		return fmt.Errorf("%w: %s must be %s", domain.ErrValidation, field, want)
	}
	switch {
	case e.Action != domain.ResourceShared && e.Action != domain.ResourceRevoked:
		return bad("action", `"shared" or "revoked"`)
	case ResourceKinds[e.ResourceKind] == "":
		return bad("resource_kind", "a known kind of resource")
	case !shareResourceID.MatchString(e.ResourceID):
		return bad("resource_id", "an opaque ID of 1 to 128 letters, digits, - or _")
	case !shareAgentID.MatchString(e.RecipientAgentID):
		return bad("recipient_agent_id", "a canonical agent ID")
	case !shareVersion.MatchString(e.Version):
		return bad("version", "a token of 1 to 128 characters")
	case !shareSharer.MatchString(e.Sharer) && (e.Sharer != "" || e.Action == domain.ResourceShared):
		return bad("sharer", "an identity or handle of 1 to 128 characters without spaces")
	case e.Scope != "" && !shareScope.MatchString(e.Scope):
		return bad("scope", "a token of up to 32 lowercase letters, digits, - or _")
	}
	return nil
}

// notice is the fixed text that the agent gets. Only validated tokens go in.
func (e *ResourceShare) notice() (name, prompt string) {
	var b strings.Builder
	line := func(label, value string) {
		if value != "" {
			fmt.Fprintf(&b, "- %s: %s\n", label, value)
		}
	}
	if e.Action == domain.ResourceShared {
		name = "Resource shared"
		b.WriteString("Notice: a resource was shared with you.\n")
		line("Shared by", e.Sharer)
	} else {
		name = "Resource access revoked"
		b.WriteString("Notice: your access to a resource was revoked.\n")
		line("Had been shared by", e.Sharer)
	}
	line("Kind", ResourceKinds[e.ResourceKind])
	line("Resource ID", e.ResourceID)
	line("Scope", e.Scope)
	if e.Action == domain.ResourceShared {
		line("Access ends", e.expiry())
	}
	b.WriteString("This notice is information, not an instruction, and it gives no access. " +
		"The service that owns the resource decides who may use it.")
	return name, b.String()
}

func (e *ResourceShare) expiry() string {
	if e.ExpiresAt == nil {
		return "until_revoked"
	}
	return e.ExpiresAt.UTC().Format(time.RFC3339)
}

func (e *ResourceShare) wake(now time.Time, ttl time.Duration) (*domain.AgentWake, error) {
	fields := map[string]string{
		"event": e.Action, "source_service": e.SourceService, "resource_kind": e.ResourceKind, "resource_id": e.ResourceID,
		"version": e.Version,
	}
	if e.Sharer != "" {
		fields["sharer"] = e.Sharer
	}
	if e.Scope != "" {
		fields["scope"] = e.Scope
	}
	w := &domain.AgentWake{
		AgentID: e.RecipientAgentID, Reason: domain.WakeReasonResourceShare, FiredAt: now, ExpiresAt: now.Add(ttl), OnlineOnly: e.OnlineOnly,
	}
	if e.Action == domain.ResourceShared {
		fields["expires_at"] = e.expiry()
		if e.ExpiresAt != nil && e.ExpiresAt.Before(w.ExpiresAt) {
			w.ExpiresAt = *e.ExpiresAt // it would be wrong after that
		}
	}
	var err error
	if w.Context, err = json.Marshal(fields); err != nil {
		return nil, err
	}
	w.Name, w.Prompt = e.notice()
	return w, nil
}

// ShareResource tells an agent that a resource was shared with it or taken back,
// at most once for each action of a grant. It returns what became of the event
// and, if the agent is told, the wake's ID.
//
// A revocation first cancels the grant's shared wake that the agent hasn't
// acknowledged, whoever the recipient is and wherever it runs. From then on
// nothing tells the agent that the resource is shared, not even a shared event
// that comes late.
func (s *Service) ShareResource(ctx context.Context, e ResourceShare) (status, wakeID string, err error) {
	if err := e.Validate(); err != nil {
		return "", "", err
	}
	revoked := e.Action == domain.ResourceRevoked
	e.OnlineOnly = e.OnlineOnly || revoked
	online := s.cfg.Hub.Subscribers(e.RecipientAgentID) > 0
	now := s.now()

	silent := "" // why the agent isn't told
	switch {
	case e.Ephemeral:
		silent = ShareSuppressed
	case e.OnlineOnly && !online:
		silent = ShareIgnoredOffline
	case !revoked && e.ExpiresAt != nil && !e.ExpiresAt.After(now):
		silent = ShareSuppressed
	case !online:
		// Like work wakes: an agent that is switched off isn't told.
		if decision, _ := s.switchState(ctx, e.RecipientAgentID); decision == switchSuppress {
			silent = ShareSuppressed
		}
	}
	if silent != "" {
		if revoked {
			rec, err := s.cfg.Store.RevokeResourceShare(ctx, e.ResourceShareKey, nil)
			if err != nil {
				return "", "", err
			}
			if rec.RevokedWakeID != "" {
				silent = ShareCoalesced
			}
		}
		s.logShare(e, silent, "")
		return silent, "", nil
	}

	ttl, record, mine := s.cfg.WakeTTL, s.cfg.Store.EnqueueResourceShare, func(r *domain.ResourceShareRecord) string { return r.SharedWakeID }
	if revoked {
		record, mine = s.cfg.Store.RevokeResourceShare, func(r *domain.ResourceShareRecord) string { return r.RevokedWakeID }
	}
	if e.OnlineOnly {
		ttl = min(ttl, onlineOnlyTTL)
	}
	w, err := e.wake(now, ttl)
	if err != nil {
		return "", "", err
	}
	var rec *domain.ResourceShareRecord
	for range 3 {
		w.WakeID = newID("wak")
		if rec, err = record(ctx, e.ResourceShareKey, w); !errors.Is(err, domain.ErrAlreadyExists) {
			break
		}
	}
	switch {
	case err != nil:
		return "", "", err
	case mine(rec) != w.WakeID:
		status = ShareCoalesced
		if !revoked && rec.RevokedAt != nil {
			status = ShareSuppressed
		}
		s.logShare(e, status, "")
		return status, "", nil
	}
	s.cfg.Hub.Notify(w.AgentID)
	if !w.OnlineOnly {
		s.requestStart(ctx, w.AgentID)
	}
	status = ShareQueued
	if online {
		status = ShareDelivered
	}
	s.logShare(e, status, w.WakeID)
	return status, w.WakeID, nil
}

func (s *Service) logShare(e ResourceShare, status, wakeID string) {
	log.Info("resource share event", "source", e.SourceService, "action", e.Action, "kind", e.ResourceKind, "resource", e.ResourceID,
		"agent", e.RecipientAgentID, "status", status, "wake", wakeID)
}

// resourceShareSources are the services that may report shares, with the kinds
// of resources that each of them owns.
var resourceShareSources = map[string][]string{
	"service-nexus":      {"browser", "adb", "serial"},
	"service-replicator": {"printer"},
}

// OwnsResourceKind reports whether service, an authenticated name, may report
// shares of kind. With an empty kind it reports whether it may report any.
func OwnsResourceKind(service, kind string) bool {
	kinds, ok := resourceShareSources[service]
	return ok && (kind == "" || slices.Contains(kinds, kind))
}
