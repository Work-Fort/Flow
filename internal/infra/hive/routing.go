// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"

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
	var out domain.CandidateSet
	if err := h.c.PostJSON(ctx, ResolveCandidatesPath, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
