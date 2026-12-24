// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"testing"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
)

func TestIsTeamMember(t *testing.T) {
	team := domain.DirectoryTeam{Members: []domain.DirectoryMember{
		{Kind: "user", Principal: "sub-1", Username: "kim"}, {Kind: "agent", Principal: "agt_1"},
	}}
	for _, c := range []struct {
		id   flowauth.Identity
		want bool
	}{
		{flowauth.Identity{Subject: "sub-1", Username: "renamed"}, true},
		{flowauth.Identity{Subject: "x", Username: "kim"}, true},
		{flowauth.Identity{Subject: "agt_1"}, true},
		{flowauth.Identity{Subject: "x", Username: "Kim"}, false},
		{flowauth.Identity{Subject: "x", Username: "sub-1"}, false},
		{flowauth.Identity{Subject: "x"}, false}, // no username on either side
		{flowauth.Identity{}, false},
		{flowauth.Identity{Subject: "sub-1", Username: "kim", External: true}, false},
	} {
		if got := isTeamMember(team, c.id); got != c.want {
			t.Errorf("%+v = %v, want %v", c.id, got, c.want)
		}
	}
}

// A project of Hive's directory is Flow's by ID first, then by key or name.
func TestDirectoryProject(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()
	if err := store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Name: "sdlc"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*domain.Project{
		{ID: "prj_1fef743d", Key: "alpha", Name: "Alpha App", ChannelName: "#alpha", VocabularyID: "voc_sdlc"},
		{ID: "prj_2fef743d", Key: "beta", Name: "Beta App", ChannelName: "#beta", VocabularyID: "voc_sdlc"},
	} {
		if err := store.CreateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	r := newMilestoneReader(store, NewAuthzService(store, nil))
	const hiveID = "prj_0f939c19530cdd8d"
	alpha := policy.ProjectRef{ID: "prj_1fef743d", Name: "Alpha App"}
	for name, c := range map[string]struct {
		in   domain.DirectoryProject
		want policy.ProjectRef
		ok   bool
	}{
		"by ID, not name": {domain.DirectoryProject{ID: "prj_1fef743d", Name: "beta"}, alpha, true},
		"by key":          {domain.DirectoryProject{ID: hiveID, Name: "alpha"}, alpha, true},
		"by name":         {domain.DirectoryProject{ID: hiveID, Name: "Alpha App"}, alpha, true},
		"name without ID": {domain.DirectoryProject{Name: "alpha"}, alpha, true},
		"unknown":         {domain.DirectoryProject{ID: hiveID, Name: "gamma"}, policy.ProjectRef{Name: "gamma"}, true},
		"no name":         {domain.DirectoryProject{ID: hiveID}, policy.ProjectRef{}, false},
		"empty":           {domain.DirectoryProject{}, policy.ProjectRef{}, false},
	} {
		if got, ok := r.directoryProject(ctx, c.in); got != c.want || ok != c.ok {
			t.Errorf("%s: %+v, %v, want %+v, %v", name, got, ok, c.want, c.ok)
		}
	}
	store.Close()
	if got, ok := r.directoryProject(ctx, domain.DirectoryProject{ID: hiveID, Name: "alpha"}); ok {
		t.Errorf("failed lookup gives %+v", got)
	}
}
