// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	Allot            CandidateAllot
	Profile          CandidateProfile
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
		Allot            CandidateAllot  `json:"allot"`
		Profile          json.RawMessage `json:"profile"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*c = RoutingCandidate{ID: v.ID, Tier: v.Tier, CredentialSource: v.CredentialSource, Allot: v.Allot,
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
		Tier             string          `json:"tier"`
		CredentialSource string          `json:"credential_source"`
		Allot            CandidateAllot  `json:"allot"`
		Profile          json.RawMessage `json:"profile"`
	}{c.ID, c.Tier, c.CredentialSource, c.Allot, profile})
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
	Project        string             `json:"project"`
	Priority       string             `json:"priority"`
	Strategy       string             `json:"strategy"`
	AvoidColdStart *bool              `json:"avoid_cold_start,omitempty"`
	Candidates     []RoutingCandidate `json:"candidates"`
}

// QuotaSelection is Allot's answer. Selected is the opaque ID of the chosen
// candidate. ResetsAt is zero when Allot did not say when quota returns.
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

// UnmarshalJSON accepts resetsAt as an RFC 3339 string or Unix time (seconds,
// or milliseconds for large values).
func (q *QuotaSelection) UnmarshalJSON(b []byte) error {
	var v struct {
		Allow    bool            `json:"allow"`
		Selected string          `json:"selected"`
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
	at, err := parseFlexibleTime(v.ResetsAt)
	if err != nil {
		return fmt.Errorf("resetsAt: %w", err)
	}
	*q = QuotaSelection{Allow: v.Allow, Selected: v.Selected, Verdict: v.Verdict, Reason: v.Reason, ResetsAt: at,
		Fresh: v.Fresh, Stale: v.Stale, Ranked: v.Ranked}
	return nil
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
}
