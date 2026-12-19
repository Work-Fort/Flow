// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"slices"
	"testing"
)

func TestBlockGraph_Path(t *testing.T) {
	link := func(from, typ, to string) ExternalLink {
		return ExternalLink{WorkItemID: from, Adapter: RuleLinkAdapter, ServiceType: typ, ExternalID: to}
	}
	g := NewBlockGraph([]ExternalLink{
		link("a", LinkTypeBlocks, "b"), link("b", LinkTypeBlockedBy, "a"),
		link("c", LinkTypeBlockedBy, "b"), // one direction only
		link("c", LinkTypeBlocks, "a"),    // an existing cycle must not hang the search
		link("c", "related", "d"),
		{WorkItemID: "c", Adapter: "github", ServiceType: LinkTypeBlocks, ExternalID: "d"},
	})
	if len(g.Blockers["b"]) != 1 {
		t.Errorf("blockers of b = %v, want one", g.Blockers["b"])
	}
	for _, c := range []struct {
		from, to string
		want     []string
	}{
		{"a", "c", []string{"a", "b", "c"}}, {"b", "a", []string{"b", "c", "a"}}, {"a", "a", []string{"a"}}, {"a", "d", nil},
	} {
		if got := g.Path(c.from, c.to); !slices.Equal(got, c.want) {
			t.Errorf("Path(%s, %s) = %v, want %v", c.from, c.to, got, c.want)
		}
	}
}
