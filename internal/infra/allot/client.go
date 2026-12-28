// SPDX-License-Identifier: Apache-2.0

// Package allot implements domain.QuotaSelector and domain.QuotaLimitReporter
// against the REST API of Allot, now Supply Depot.
package allot

import (
	"context"
	"time"

	allotv1 "github.com/Work-Fort/Proto/gen/go/workfort/allot/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// SelectPath is Allot's candidate selection endpoint.
const SelectPath = "/v1/select"

// Client calls Allot.
type Client struct {
	c *svcclient.Client
}

// New builds a Client; cfg.Name defaults to "allot".
func New(cfg svcclient.Config) (*Client, error) {
	if cfg.Name == "" {
		cfg.Name = "allot"
	}
	c, err := svcclient.New(cfg)
	if err != nil {
		return nil, err
	}
	return &Client{c: c}, nil
}

// Select asks Allot to choose one of the candidates, which are sent as Hive
// returned them.
func (a *Client) Select(ctx context.Context, req domain.QuotaSelectRequest) (*domain.QuotaSelection, error) {
	if req.Candidates == nil {
		req.Candidates = []domain.RoutingCandidate{}
	}
	var out allotv1.SelectAccountResponse
	if err := a.c.PostJSON(ctx, SelectPath, req, &out); err != nil {
		return nil, err
	}
	return selection(&out), nil
}

// DecodeSelection reads the body of an answer to POST /v1/select.
func DecodeSelection(data []byte) (*domain.QuotaSelection, error) {
	var out allotv1.SelectAccountResponse
	if err := svcclient.Decode(data, &out); err != nil {
		return nil, err
	}
	return selection(&out), nil
}

func selection(r *allotv1.SelectAccountResponse) *domain.QuotaSelection {
	s := &domain.QuotaSelection{
		Allow: r.GetAllow(), Selected: r.GetSelected().GetId(), Verdict: r.GetVerdict(), Reason: r.GetReason(),
		Fresh: r.GetFresh(), Stale: r.GetStale(),
	}
	if ms := r.GetResetsAt(); ms > 0 {
		s.ResetsAt = time.UnixMilli(ms).UTC()
	}
	return s
}
