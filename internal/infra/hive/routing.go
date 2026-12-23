// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	hiveclient "github.com/Work-Fort/Hive/client"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// ResolveCandidatesPath is Hive's candidate resolution endpoint (Hive v0.36.0).
const ResolveCandidatesPath = "/v1/profiles/resolve-candidates"

// CandidateClient implements domain.CandidateResolver against Hive. It keeps
// each candidate and its profile verbatim (see domain.RoutingCandidate).
type CandidateClient struct {
	c *svcclient.Client
}

// NewCandidateClient builds a CandidateClient; cfg.Name defaults to "hive".
func NewCandidateClient(cfg svcclient.Config) (*CandidateClient, error) {
	if cfg.Name == "" {
		cfg.Name = "hive"
	}
	c, err := svcclient.New(cfg)
	if err != nil {
		return nil, err
	}
	return &CandidateClient{c: c}, nil
}

// ResolveCandidates returns the policy-filtered, ordered candidates of an agent.
func (h *CandidateClient) ResolveCandidates(ctx context.Context, req domain.CandidateRequest) (*domain.CandidateSet, error) {
	var raw json.RawMessage
	if err := h.c.PostJSON(ctx, ResolveCandidatesPath, req, &raw); err != nil {
		return nil, err
	}
	out, err := decodeCandidates(raw)
	if err != nil {
		return nil, fmt.Errorf("decode hive response: %w", err)
	}
	return out, nil
}

// decodeCandidates reads workfort.hive.v1.ResolveCandidatesResponse. Each
// candidate and its profile are kept as sent too, for Allot and the worker.
func decodeCandidates(data []byte) (*domain.CandidateSet, error) {
	var r hivev1.ResolveCandidatesResponse
	if err := svcclient.Decode(data, &r); err != nil {
		return nil, err
	}
	var sent struct {
		Candidates []json.RawMessage `json:"candidates"`
	}
	if err := json.Unmarshal(data, &sent); err != nil {
		return nil, err
	}
	if len(sent.Candidates) != len(r.GetCandidates()) {
		return nil, errors.New("candidates could not be matched to their JSON")
	}
	out := &domain.CandidateSet{
		AgentID: r.GetAgentId(), CanonicalModel: r.GetCanonicalModel(), Strategy: r.GetStrategy(), AvoidColdStart: r.AvoidColdStart,
	}
	for i, c := range r.GetCandidates() {
		var profile struct {
			Profile json.RawMessage `json:"profile"`
		}
		if err := json.Unmarshal(sent.Candidates[i], &profile); err != nil {
			return nil, err
		}
		if string(profile.Profile) == "null" {
			profile.Profile = nil
		}
		q, p := c.GetAllot(), c.GetProfile()
		out.Candidates = append(out.Candidates, domain.RoutingCandidate{
			ID: c.GetId(), Tier: c.GetTier(), CredentialSource: c.GetCredentialSource(), CredentialShare: c.GetCredentialShare(),
			Allot: domain.CandidateAllot{Provider: q.GetProvider(), Account: q.GetAccount(), Group: q.GetGroup()},
			Profile: domain.CandidateProfile{
				Account: p.GetAccount(), AccountKind: p.GetAccountKind(), Runtime: p.GetRuntime(), Harness: p.GetHarness(),
				Provider: p.GetProvider(), Model: p.GetModel(), BaseURL: p.GetBaseUrl(), CredentialRef: p.GetCredentialRef(),
			},
			ProfileJSON: profile.Profile, Raw: sent.Candidates[i],
		})
	}
	return out, nil
}

// ResolveRuntimeImage returns Hive's image for a runtime and a tool set (Hive
// v0.91.0). The error wraps domain.ErrNotFound when no image fits.
func (a *Adapter) ResolveRuntimeImage(ctx context.Context, req *hivev1.ResolveRuntimeImageRequest) (*hivev1.RuntimeImage, error) {
	img, err := a.client.ResolveRuntimeImage(ctx, req)
	if errors.Is(err, hiveclient.ErrNotFound) {
		return nil, fmt.Errorf("%w: %w", domain.ErrNotFound, err)
	}
	if err != nil {
		return nil, fmt.Errorf("resolve %s image: %w", req.GetRuntime(), err)
	}
	return img, nil
}
