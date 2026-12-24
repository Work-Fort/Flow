// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// MemoryReviewPath is Hive's list of the memory a reviewer sees.
const MemoryReviewPath = "/v1/memory/review"

var _ domain.AgentMemorySource = (*MemoryClient)(nil)

// MemoryClient reads Hive's GET /v1/memory/review, which needs memory:read.
type MemoryClient struct {
	c *svcclient.Client
}

// NewMemoryClient builds a MemoryClient; cfg.Name defaults to "hive".
func NewMemoryClient(cfg svcclient.Config) (*MemoryClient, error) {
	if cfg.Name == "" {
		cfg.Name = "hive"
	}
	c, err := svcclient.New(cfg)
	if err != nil {
		return nil, err
	}
	return &MemoryClient{c: c}, nil
}

// AgentMemory implements domain.AgentMemorySource.
func (m *MemoryClient) AgentMemory(ctx context.Context, agentID string) (int, int, error) {
	if agentID == "" {
		return 0, 0, fmt.Errorf("hive agent memory: agent ID is required: %w", domain.ErrValidation)
	}
	path := MemoryReviewPath + "?" + url.Values{"level": {domain.MemoryReviewAgent}, "owner": {agentID}}.Encode()
	code, _, data, err := m.c.GetWithStatus(ctx, path, nil)
	if err != nil {
		return 0, 0, err
	}
	if code != http.StatusOK {
		return 0, 0, m.c.StatusError(path, code, data)
	}
	var review hivev1.MemoryReview
	if err := svcclient.Decode(data, &review); err != nil {
		return 0, 0, fmt.Errorf("decode hive memory review of %s: %w", agentID, err)
	}
	// The wire form leaves an empty list and a zero out: the level and the
	// owner tell an agent without memory from an answer about something else.
	if review.GetLevel() != domain.MemoryReviewAgent || review.GetOwnerId() != agentID {
		return 0, 0, fmt.Errorf("decode hive memory review: the answer is not the memory of agent %s", agentID)
	}
	return len(review.GetDocuments()), int(review.GetUnreadable()), nil
}
