// SPDX-License-Identifier: Apache-2.0

// Package hive provides a Flow IdentityProvider backed by the Hive identity service.
package hive

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	hiveclient "github.com/Work-Fort/Hive/client"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// Adapter implements domain.IdentityProvider using the Hive REST API.
type Adapter struct {
	client *hiveclient.Client
	agents *agentAPI
}

// New creates a new Adapter. baseURL is the Hive daemon URL (e.g.,
// "http://127.0.0.1:17000"). token is an OIDC Bearer JWT or hvk_ scoped key.
func New(baseURL, token string) *Adapter {
	return &Adapter{
		client: hiveclient.New(baseURL, token),
		agents: &agentAPI{http: &http.Client{Timeout: 30 * time.Second}, baseURL: trimBaseURL(baseURL), token: token},
	}
}

// NewWithConfig creates an Adapter that addresses Hive directly with the
// svcclient connection settings: TLS 1.3 mTLS client certificates (then no
// Bearer token is sent), a custom CA bundle, and a Bearer token that is fixed
// or re-read from TokenFile on every request (so rotation needs no restart).
func NewWithConfig(cfg svcclient.Config) (*Adapter, error) {
	baseURL := trimBaseURL(cfg.BaseURL)
	if baseURL == "" {
		return nil, errors.New("hive base URL is required")
	}
	if (cfg.ClientCert == "") != (cfg.ClientKey == "") {
		return nil, errors.New("hive client certificate and key must be set together")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = svcclient.DefaultTimeout
	}
	var hc *http.Client
	var err error
	if cfg.ClientCert != "" {
		hc, err = flowauth.NewMTLSHTTPClient(cfg.ClientCert, cfg.ClientKey, cfg.CACert, timeout)
	} else {
		hc, err = flowauth.NewHTTPClient(cfg.CACert, timeout)
	}
	if err != nil {
		return nil, fmt.Errorf("hive HTTP client: %w", err)
	}
	if cfg.Transport != nil {
		hc.Transport = cfg.Transport
	}
	var bearer string
	switch tokenFile := strings.TrimSpace(cfg.TokenFile); {
	case cfg.ClientCert != "":
		// mTLS authenticates; no Bearer token.
	case tokenFile != "":
		base := hc.Transport
		if base == nil {
			base = http.DefaultTransport
		}
		hc.Transport = &tokenFileTransport{path: tokenFile, base: base}
	default:
		bearer = strings.TrimSpace(cfg.Token)
	}
	return &Adapter{
		client: hiveclient.New(baseURL, bearer, hiveclient.WithHTTPClient(hc)),
		agents: &agentAPI{http: hc, baseURL: baseURL, token: bearer},
	}, nil
}

// tokenFileTransport sets Authorization: Bearer from a file re-read on every
// request.
type tokenFileTransport struct {
	path string
	base http.RoundTripper
}

func (t *tokenFileTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	b, err := os.ReadFile(t.path)
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("read hive token file: %w", err)
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return t.base.RoundTrip(req)
	}
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+tok)
	return t.base.RoundTrip(r)
}

// ResolveAgent fetches the agent and their role assignments from Hive, and
// returns a Flow domain IdentityAgent. Returns domain.ErrNotFound if Hive
// returns 404.
func (a *Adapter) ResolveAgent(ctx context.Context, agentID string) (*domain.IdentityAgent, error) {
	awr, err := a.agents.getAgent(ctx, agentID)
	if err != nil {
		return nil, mapHiveError(err, agentID, "agent")
	}
	roles := make([]domain.IdentityRole, 0, len(awr.GetRoles()))
	for _, ar := range awr.GetRoles() {
		roles = append(roles, domain.IdentityRole{ID: ar.GetRoleId()})
	}
	return &domain.IdentityAgent{
		ID:     awr.GetId(),
		Name:   awr.GetName(),
		TeamID: awr.GetTeamId(),
		Roles:  roles,
	}, nil
}

// ResolveRole fetches a single role by ID. Returns domain.ErrNotFound if Hive
// returns 404.
func (a *Adapter) ResolveRole(ctx context.Context, roleID string) (*domain.IdentityRole, error) {
	r, err := a.agents.getRole(ctx, roleID)
	if err != nil {
		return nil, mapHiveError(err, roleID, "role")
	}
	return &domain.IdentityRole{
		ID:       r.GetId(),
		Name:     r.GetName(),
		ParentID: r.GetParentId(),
	}, nil
}

// GetTeamMembers returns all agents in the given team. Each agent has no roles
// populated — use ResolveAgent for role-aware lookups.
func (a *Adapter) GetTeamMembers(ctx context.Context, teamID string) ([]domain.IdentityAgent, error) {
	agents, err := a.agents.listAgents(ctx, map[string]string{"team_id": teamID})
	if err != nil {
		return nil, fmt.Errorf("hive list agents for team %s: %w", teamID, err)
	}
	out := make([]domain.IdentityAgent, 0, len(agents))
	for _, ag := range agents {
		out = append(out, domain.IdentityAgent{
			ID:     ag.GetId(),
			Name:   ag.GetName(),
			TeamID: ag.GetTeamId(),
		})
	}
	return out, nil
}

// GetAgentRoles returns the roles assigned to the agent. Unlike ResolveAgent,
// role Name and ParentID are not populated — only IDs are returned, which is
// sufficient for permission checks.
func (a *Adapter) GetAgentRoles(ctx context.Context, agentID string) ([]domain.IdentityRole, error) {
	awr, err := a.agents.getAgent(ctx, agentID)
	if err != nil {
		return nil, mapHiveError(err, agentID, "agent")
	}
	roles := make([]domain.IdentityRole, 0, len(awr.GetRoles()))
	for _, ar := range awr.GetRoles() {
		roles = append(roles, domain.IdentityRole{ID: ar.GetRoleId()})
	}
	return roles, nil
}

// ClaimAgent implements domain.HiveAgentClient — delegates to the Hive
// client. Maps hiveclient.ErrConflict to domain.ErrPoolExhausted so the
// scheduler can retry-vs-surface on a single sentinel.
//
// Per-endpoint disambiguation: Hive's /claim only returns 409 on
// pool-exhausted; /release and /renew only return 409 on workflow-id
// mismatch (see hive/lead/internal/daemon/rest_huma.go:34-37). This
// adapter exploits that to map ErrConflict differently per method.
func (a *Adapter) ClaimAgent(ctx context.Context, role, project, workflowID string, ttlSeconds int) (*domain.HiveAgent, error) {
	ag, err := a.agents.claimAgent(ctx, role, project, workflowID, ttlSeconds)
	if err != nil {
		if hasStatus(err, http.StatusConflict) {
			return nil, domain.ErrPoolExhausted
		}
		return nil, fmt.Errorf("hive claim agent: %w", err)
	}
	return &domain.HiveAgent{
		ID:             ag.GetId(),
		Name:           ag.GetName(),
		LeaseExpiresAt: svcclient.Time(ag.GetLeaseExpiresAt()),
	}, nil
}

// ReleaseAgent implements domain.HiveAgentClient — maps 409 to
// domain.ErrWorkflowMismatch (the only 409 case at /release).
func (a *Adapter) ReleaseAgent(ctx context.Context, id, workflowID string) error {
	if _, err := a.agents.call(ctx, http.MethodPost, agentPath(id)+"/release", map[string]string{"workflow_id": workflowID}); err != nil {
		if hasStatus(err, http.StatusConflict) {
			return domain.ErrWorkflowMismatch
		}
		if hasStatus(err, http.StatusNotFound) {
			return fmt.Errorf("agent %s: %w", id, domain.ErrNotFound)
		}
		return fmt.Errorf("hive release agent %s: %w", id, err)
	}
	return nil
}

// RenewAgentLease implements domain.HiveAgentClient.
func (a *Adapter) RenewAgentLease(ctx context.Context, id, workflowID string, ttlSeconds int) error {
	body := map[string]any{"workflow_id": workflowID, "lease_ttl_seconds": ttlSeconds}
	if _, err := a.agents.call(ctx, http.MethodPost, agentPath(id)+"/renew", body); err != nil {
		if hasStatus(err, http.StatusConflict) {
			return domain.ErrWorkflowMismatch
		}
		if hasStatus(err, http.StatusNotFound) {
			return fmt.Errorf("agent %s: %w", id, domain.ErrNotFound)
		}
		return fmt.Errorf("hive renew lease %s: %w", id, err)
	}
	return nil
}

// ListAgents implements domain.HiveAgentClient by proxying to
// hiveclient.ListAgentsByAssignment. Idle agents arrive with a zero
// LeaseExpiresAt; we convert that to nil *time.Time so JSON callers
// see no field instead of "0001-01-01T00:00:00Z".
func (a *Adapter) ListAgents(ctx context.Context, filter domain.HiveAgentFilter) ([]domain.HiveAgentRecord, error) {
	agents, err := a.agents.listAgents(ctx, map[string]string{
		"team_id": filter.TeamID, "assigned": filter.Assigned, "workflow_id": filter.WorkflowID,
		"role": filter.Role, "project": filter.Project,
	})
	if err != nil {
		return nil, fmt.Errorf("hive list agents: %w", err)
	}
	out := make([]domain.HiveAgentRecord, 0, len(agents))
	for _, ag := range agents {
		rec := domain.HiveAgentRecord{
			ID:                ag.GetId(),
			Name:              ag.GetName(),
			TeamID:            ag.GetTeamId(),
			Model:             ag.GetModel(),
			Runtime:           ag.GetRuntime(),
			CurrentRole:       ag.GetAssignedRole(),
			CurrentProject:    ag.GetCurrentProject(),
			CurrentWorkflowID: ag.GetCurrentWorkflowId(),
		}
		if t := svcclient.Time(ag.GetLeaseExpiresAt()); !t.IsZero() {
			rec.LeaseExpiresAt = &t
		}
		out = append(out, rec)
	}
	return out, nil
}

// GetAgentSwitch implements domain.AgentSwitchReader. It returns nil when
// Hive is too old to switch agents.
func (a *Adapter) GetAgentSwitch(ctx context.Context, agentID string) (*domain.AgentSwitch, error) {
	ag, err := a.agents.getAgent(ctx, agentID)
	if err != nil {
		return nil, mapHiveError(err, agentID, "agent")
	}
	sw := ag.GetSwitch()
	if sw == nil {
		return nil, nil
	}
	return &domain.AgentSwitch{Enabled: sw.GetEnabled(), Step: sw.GetStep()}, nil
}

// Compile-time assertions.
var _ domain.IdentityProvider = (*Adapter)(nil)
var _ domain.HiveAgentClient = (*Adapter)(nil)
var _ domain.AgentSwitchReader = (*Adapter)(nil)

// mapHiveError converts a Hive client error to a domain error where the
// mapping is well-defined (404 → ErrNotFound). Other errors pass through
// wrapped with context.
//
// The Hive client uses sentinel errors via Unwrap — errors.Is is correct here.
// Do not inspect APIError.StatusCode directly.
func mapHiveError(err error, id, kind string) error {
	if hasStatus(err, http.StatusNotFound) {
		return fmt.Errorf("%s %s: %w", kind, id, domain.ErrNotFound)
	}
	return fmt.Errorf("hive %s %s: %w", kind, id, err)
}
