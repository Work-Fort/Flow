// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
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
	var out domain.CandidateSet
	if err := h.c.PostJSON(ctx, ResolveCandidatesPath, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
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
