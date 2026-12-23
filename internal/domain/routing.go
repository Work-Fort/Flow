// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Credential sources of a routing candidate (Hive's credential_source).
const (
	// CredentialSourceAuthShare: the credential is a Nexus host share,
	// named by the profile's credential_ref.
	CredentialSourceAuthShare = "auth_share"
	// CredentialSourceSecret: the credential comes from the project's
	// secrets, never from an auth share.
	CredentialSourceSecret = "secret"
)

// credentialRefPattern is also what Hive enforces.
var credentialRefPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// ValidCredentialRef reports whether ref may name an account's folder in the
// parent auth share or the keeper's folder. Nothing else may become part of a
// path.
func ValidCredentialRef(ref string) bool {
	return len(ref) <= 128 && credentialRefPattern.MatchString(ref)
}

// credentialShareParentPattern is the form of a parent auth share's name.
var credentialShareParentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ValidCredentialShare reports whether share has a form in which Hive names the
// share of an account: <credential_ref>, or <parent share>/<credential_ref>.
func ValidCredentialShare(share string) bool {
	parent, folder, ok := strings.Cut(share, "/")
	if !ok {
		return ValidCredentialRef(share)
	}
	return credentialShareParentPattern.MatchString(parent) && ValidCredentialRef(folder)
}

// ErrCredentialShareRefused means the chosen account's folder of the parent auth
// share does not exist, so nobody has signed the account in yet. A share that is
// set up wrongly is an ordinary error instead.
var ErrCredentialShareRefused = errors.New("credential folder missing")

// CandidateAllot identifies a routing candidate's Allot account and quota
// group.
type CandidateAllot struct {
	Provider string `json:"provider"`
	Account  string `json:"account"`
	Group    string `json:"group"`
}

// CandidateProfile holds the fields of a candidate's dispatch profile that Flow
// reads. The full profile is kept verbatim in RoutingCandidate.ProfileJSON.
type CandidateProfile struct {
	Account       string `json:"account"`
	AccountKind   string `json:"account_kind"`
	Runtime       string `json:"runtime"`
	Harness       string `json:"harness"`
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	BaseURL       string `json:"base_url"`
	CredentialRef string `json:"credential_ref"`
}

// RoutingCandidate is one account/model a worker may run on, as Hive returned
// it. Flow reads a few fields and forwards the rest verbatim: Raw to Allot and
// ProfileJSON to the worker, so fields Flow does not know survive.
type RoutingCandidate struct {
	// ID is opaque to Flow.
	ID               string
	Tier             string
	CredentialSource string
	// CredentialShare is the exact share to mount for the candidate's account
	// (Hive v0.104.0). It is empty for secrets, unknown sources and older Hives.
	CredentialShare string
	Allot           CandidateAllot
	Profile         CandidateProfile
	// ProfileJSON is the candidate's profile object as Hive sent it.
	ProfileJSON json.RawMessage
	// Raw is the whole candidate object as Hive sent it.
	Raw json.RawMessage
}

// UnmarshalJSON keeps the candidate and its profile verbatim.
func (c *RoutingCandidate) UnmarshalJSON(b []byte) error {
	var v struct {
		ID               string          `json:"id"`
		Tier             string          `json:"tier"`
		CredentialSource string          `json:"credential_source"`
		CredentialShare  string          `json:"credential_share"`
		Allot            CandidateAllot  `json:"allot"`
		Profile          json.RawMessage `json:"profile"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*c = RoutingCandidate{ID: v.ID, Tier: v.Tier, CredentialSource: v.CredentialSource, CredentialShare: v.CredentialShare, Allot: v.Allot,
		Raw: bytes.Clone(b)}
	if p := bytes.TrimSpace(v.Profile); len(p) > 0 && !bytes.Equal(p, []byte("null")) {
		if err := json.Unmarshal(p, &c.Profile); err != nil {
			return fmt.Errorf("candidate %q profile: %w", v.ID, err)
		}
		c.ProfileJSON = bytes.Clone(p)
	}
	return nil
}

// MarshalJSON writes the candidate as Hive sent it, when it came from Hive.
func (c RoutingCandidate) MarshalJSON() ([]byte, error) {
	if len(c.Raw) > 0 {
		return c.Raw, nil
	}
	profile := c.ProfileJSON
	if len(profile) == 0 {
		b, err := json.Marshal(c.Profile)
		if err != nil {
			return nil, err
		}
		profile = b
	}
	return json.Marshal(struct {
		ID               string          `json:"id"`
		Tier             string          `json:"tier,omitempty"`
		CredentialSource string          `json:"credential_source"`
		CredentialShare  string          `json:"credential_share,omitempty"`
		Allot            CandidateAllot  `json:"allot"`
		Profile          json.RawMessage `json:"profile"`
	}{c.ID, c.Tier, c.CredentialSource, c.CredentialShare, c.Allot, profile})
}

// CandidateRequest asks for the routing candidates of an agent.
type CandidateRequest struct {
	// Agent is a Hive agent ID or identity handle.
	Agent string `json:"agent"`
	// Model optionally overrides the profile's canonical model.
	Model string `json:"model,omitempty"`
}

// CandidateSet is Hive's answer: the policy-filtered candidates in Hive's
// deterministic order (subscription first, then overflow). AvoidColdStart is
// nil when Allot's default applies.
type CandidateSet struct {
	AgentID        string             `json:"agent_id"`
	CanonicalModel string             `json:"canonical_model"`
	Strategy       string             `json:"strategy"`
	AvoidColdStart *bool              `json:"avoid_cold_start,omitempty"`
	Candidates     []RoutingCandidate `json:"candidates"`
}

// CandidateResolver resolves the routing candidates of an agent (Hive).
type CandidateResolver interface {
	ResolveCandidates(ctx context.Context, req CandidateRequest) (*CandidateSet, error)
}

// QuotaSelectRequest asks Allot to pick one of the candidates.
type QuotaSelectRequest struct {
	Project        string             `json:"project,omitempty"`
	Priority       string             `json:"priority,omitempty"`
	Strategy       string             `json:"strategy,omitempty"`
	AvoidColdStart *bool              `json:"avoid_cold_start,omitempty"`
	Candidates     []RoutingCandidate `json:"candidates"`
}

// QuotaSelection is Allot's answer. Selected is the opaque ID of the chosen
// candidate (empty when Allot denied). ResetsAt is zero when Allot did not say when quota returns.
type QuotaSelection struct {
	Allow    bool
	Selected string
	Verdict  string
	Reason   string
	ResetsAt time.Time
	// Fresh, Stale and Ranked are kept as Allot sent them, for the audit.
	Fresh  json.RawMessage
	Stale  json.RawMessage
	Ranked json.RawMessage
}

// UnmarshalJSON accepts selected as a candidate summary object (allot-hub
// v0.26.0+, its id is kept), a bare ID string or null, and resetsAt as an
// RFC 3339 string or Unix time (seconds, or milliseconds for large values).
func (q *QuotaSelection) UnmarshalJSON(b []byte) error {
	var v struct {
		Allow    bool            `json:"allow"`
		Selected json.RawMessage `json:"selected"`
		Verdict  string          `json:"verdict"`
		Reason   string          `json:"reason"`
		ResetsAt json.RawMessage `json:"resetsAt"`
		Fresh    json.RawMessage `json:"fresh"`
		Stale    json.RawMessage `json:"stale"`
		Ranked   json.RawMessage `json:"ranked"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	selected, err := parseSelectedID(v.Selected)
	if err != nil {
		return fmt.Errorf("selected: %w", err)
	}
	at, err := parseFlexibleTime(v.ResetsAt)
	if err != nil {
		return fmt.Errorf("resetsAt: %w", err)
	}
	*q = QuotaSelection{Allow: v.Allow, Selected: selected, Verdict: v.Verdict, Reason: v.Reason, ResetsAt: at,
		Fresh: v.Fresh, Stale: v.Stale, Ranked: v.Ranked}
	return nil
}

// parseSelectedID returns the candidate ID of Allot's selected field: the id of
// a candidate summary object, a bare string, or "" for null or absent.
func parseSelectedID(raw json.RawMessage) (string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "", nil
	}
	switch raw[0] {
	case '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", err
		}
		return s, nil
	case '{':
		var o struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &o); err != nil {
			return "", err
		}
		return o.ID, nil
	default:
		return "", fmt.Errorf("want object, string or null, got %s", raw)
	}
}

func parseFlexibleTime(raw json.RawMessage) (time.Time, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return time.Time{}, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return time.Time{}, err
		}
		if s = strings.TrimSpace(s); s == "" {
			return time.Time{}, nil
		}
		return time.Parse(time.RFC3339Nano, s)
	}
	n, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		return time.Time{}, err
	}
	if n <= 0 {
		return time.Time{}, nil
	}
	if n >= 1e12 {
		return time.UnixMilli(int64(n)).UTC(), nil
	}
	return time.Unix(int64(n), 0).UTC(), nil
}

// QuotaSelector picks the candidate with quota to spare (Allot).
type QuotaSelector interface {
	Select(ctx context.Context, req QuotaSelectRequest) (*QuotaSelection, error)
}

// Verdict recorded when Flow could not ask Allot and took Hive's first
// candidate.
const VerdictFailOpen = "fail_open"

// WorkerRouting records which candidate a worker runs on and why. Launchers
// ignore it; Flow audits it.
type WorkerRouting struct {
	CandidateID string
	Provider    string
	Account     string
	Group       string
	Model       string
	Runtime     string
	Tier        string
	Strategy    string
	Verdict     string
	Reason      string
	Fresh       json.RawMessage
	Stale       json.RawMessage
	// ImageFallback says why the worker runs on its usual image instead of the
	// one Hive names for the runtime; empty when it does not.
	ImageFallback string
	// NoImage are the ExcludedCandidates that were skipped only because Hive
	// has no image for their runtime.
	NoImage []string
}
