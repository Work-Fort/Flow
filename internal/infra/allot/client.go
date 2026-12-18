// SPDX-License-Identifier: Apache-2.0

// Package allot implements domain.QuotaSelector against Allot's REST API.
package allot

import (
	"context"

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
	var out domain.QuotaSelection
	if err := a.c.PostJSON(ctx, SelectPath, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
