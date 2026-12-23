// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"fmt"
	"net/http"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// ModelIssuesPath is Hive's endpoint of models that are no longer offered.
const ModelIssuesPath = "/v1/model-issues"

// Compile-time check.
var _ domain.ModelIssueSource = (*ModelIssueClient)(nil)

// ModelIssueClient reads Hive's GET /v1/model-issues.
type ModelIssueClient struct {
	c *svcclient.Client
}

// NewModelIssueClient builds a ModelIssueClient; cfg.Name defaults to "hive".
func NewModelIssueClient(cfg svcclient.Config) (*ModelIssueClient, error) {
	if cfg.Name == "" {
		cfg.Name = "hive"
	}
	c, err := svcclient.New(cfg)
	if err != nil {
		return nil, err
	}
	return &ModelIssueClient{c: c}, nil
}

// ListModelIssues implements domain.ModelIssueSource. Any failure, a 404 from
// a Hive without the endpoint and a 403 included, is an error (wrapping
// domain.ErrNotFound and domain.ErrPermissionDenied): never a shorter list.
func (m *ModelIssueClient) ListModelIssues(ctx context.Context) ([]domain.ModelIssue, error) {
	code, _, data, err := m.c.GetWithStatus(ctx, ModelIssuesPath, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, m.c.StatusError(ModelIssuesPath, code, data)
	}
	// The wire form leaves an empty list out, so an object without one means
	// that there are no issues.
	var r hivev1.ListModelIssuesResponse
	if err := svcclient.Decode(data, &r); err != nil {
		return nil, fmt.Errorf("decode hive model issues: %w", err)
	}
	out := make([]domain.ModelIssue, 0, len(r.GetIssues()))
	for _, i := range r.GetIssues() {
		is := domain.ModelIssue{
			ID: i.GetId(), Account: i.GetAccount(), Model: i.GetModel(), DisplayName: i.GetDisplayName(),
			Reason: i.GetReason(), Since: svcclient.Time(i.GetSince()), URL: i.GetUrl(),
		}
		for _, t := range i.GetTeams() {
			is.Teams = append(is.Teams, domain.ModelIssueTeam{ID: t.GetId(), Name: t.GetName(), InheritingAgents: int(t.GetInheritingAgents())})
		}
		for _, a := range i.GetAgents() {
			is.Agents = append(is.Agents, domain.ModelIssueAgent{ID: a.GetId(), Name: a.GetName(), TeamID: a.GetTeamId()})
		}
		out = append(out, is)
	}
	return out, nil
}
