// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// TeamsPath is Hive's directory of teams with their members and projects.
const TeamsPath = "/v1/directory/teams"

var _ domain.TeamDirectory = (*TeamClient)(nil)

// TeamClient reads Hive's GET /v1/directory/teams.
type TeamClient struct {
	c *svcclient.Client
}

// NewTeamClient builds a TeamClient; cfg.Name defaults to "hive".
func NewTeamClient(cfg svcclient.Config) (*TeamClient, error) {
	if cfg.Name == "" {
		cfg.Name = "hive"
	}
	c, err := svcclient.New(cfg)
	if err != nil {
		return nil, err
	}
	return &TeamClient{c: c}, nil
}

// ListTeams implements domain.TeamDirectory.
func (t *TeamClient) ListTeams(ctx context.Context) ([]domain.DirectoryTeam, error) {
	code, _, data, err := t.c.GetWithStatus(ctx, TeamsPath, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, t.c.StatusError(TeamsPath, code, data)
	}
	var out struct {
		// A pointer tells a missing list from an empty one.
		Teams *[]domain.DirectoryTeam `json:"teams"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("decode hive team directory: %w", err)
	}
	if out.Teams == nil {
		return nil, fmt.Errorf("decode hive team directory: no teams list in the answer")
	}
	return *out.Teams, nil
}
