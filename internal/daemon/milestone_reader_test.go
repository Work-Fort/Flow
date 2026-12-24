// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"testing"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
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
