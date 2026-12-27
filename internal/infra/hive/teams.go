// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// TeamsPath is Hive's directory of teams with their members and projects.
const TeamsPath = "/v1/directory/teams"

var _ domain.TeamDirectory = (*TeamClient)(nil)

// TeamClient reads Hive's GET /v1/directory/teams.
type TeamClient struct {
	c *svcclient.Client
	// last is the newest directory that came with an ETag. It only counts again
	// when Hive answers 304 to that ETag.
	last atomic.Pointer[taggedDirectory]
}

type taggedDirectory struct {
	etag string // as in the header
	dir  *hivev1.TeamDirectory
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
	header := http.Header{"Cache-Control": {"no-cache"}}
	last := t.last.Load()
	if last != nil {
		header.Set("If-None-Match", last.etag)
	}
	code, answer, data, err := t.c.GetWithStatus(ctx, TeamsPath, header)
	switch {
	case err != nil:
		return nil, err
	case code == http.StatusNotModified && last != nil:
		return directoryTeams(last.dir), nil
	case code != http.StatusOK:
		return nil, t.c.StatusError(TeamsPath, code, data)
	}
	var dir hivev1.TeamDirectory
	if err := svcclient.Decode(data, &dir); err != nil {
		return nil, fmt.Errorf("decode hive team directory: %w", err)
	}
	// The wire form leaves an empty list out: the etag or the count tells an
	// empty directory from an answer that is none.
	n := len(dir.GetTeams())
	if n == 0 && dir.GetEtag() == "" && dir.TeamCount == nil {
		return nil, errors.New("decode hive team directory: the answer is not a team directory")
	}
	if dir.TeamCount != nil && int(dir.GetTeamCount()) != n {
		return nil, fmt.Errorf("decode hive team directory: %d teams in the answer, but it counts %d", n, dir.GetTeamCount())
	}
	etag := answer.Get("ETag")
	if etag == "" && dir.GetEtag() != "" {
		etag = strconv.Quote(dir.GetEtag())
	}
	if etag == "" {
		t.last.Store(nil)
	} else {
		t.last.Store(&taggedDirectory{etag: etag, dir: &dir})
	}
	return directoryTeams(&dir), nil
}

// directoryTeams returns the teams of dir. The caller may change them.
func directoryTeams(dir *hivev1.TeamDirectory) []domain.DirectoryTeam {
	out := make([]domain.DirectoryTeam, 0, len(dir.GetTeams()))
	for _, t := range dir.GetTeams() {
		team := domain.DirectoryTeam{ID: t.GetId(), Slug: t.GetSlug()}
		for _, m := range t.GetMembers() {
			team.Members = append(team.Members, domain.DirectoryMember{Kind: m.GetKind(), Principal: m.GetPrincipal(), Username: m.GetUsername()})
		}
		for _, p := range t.GetProjects() {
			team.Projects = append(team.Projects, domain.DirectoryProject{ID: p.GetId(), Name: p.GetName(), LeadAgentIDs: slices.Clone(p.GetLeadAgentIds())})
		}
		out = append(out, team)
	}
	return out
}
