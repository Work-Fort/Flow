// SPDX-License-Identifier: Apache-2.0
package domain

import "slices"

// BlockGraph holds the blocks/blocked_by links between work items.
type BlockGraph struct {
	// Blockers maps an item to the items blocking it.
	Blockers map[string][]string
	// Blocked maps an item to the items it blocks.
	Blocked map[string][]string
}

// NewBlockGraph builds the graph of links, ignoring those that are not
// blocking links between items. A link stored in one direction only counts
// like one stored both ways.
func NewBlockGraph(links []ExternalLink) *BlockGraph {
	g := &BlockGraph{Blockers: map[string][]string{}, Blocked: map[string][]string{}}
	for i := range links {
		blocker, blocked, ok := links[i].BlockedPair()
		if !ok || blocker == "" || blocked == "" || blocker == blocked || slices.Contains(g.Blockers[blocked], blocker) {
			continue
		}
		g.Blockers[blocked] = append(g.Blockers[blocked], blocker)
		g.Blocked[blocker] = append(g.Blocked[blocker], blocked)
	}
	return g
}

// Path returns a shortest chain of items from one to another in which each
// item blocks the next, both ends included, or nil when there is none.
func (g *BlockGraph) Path(from, to string) []string {
	prev := map[string]string{from: ""}
	for queue := []string{from}; len(queue) > 0; queue = queue[1:] {
		id := queue[0]
		if id == to {
			var path []string
			for ; id != ""; id = prev[id] {
				path = append(path, id)
			}
			slices.Reverse(path)
			return path
		}
		for _, next := range g.Blocked[id] {
			if _, seen := prev[next]; !seen {
				prev[next] = id
				queue = append(queue, next)
			}
		}
	}
	return nil
}

// BlockedPair returns the blocking and the blocked item of a blocks or
// blocked_by link between items; ok is false for any other link.
func (l *ExternalLink) BlockedPair() (blocker, blocked string, ok bool) {
	if l.Adapter != RuleLinkAdapter {
		return "", "", false
	}
	switch l.ServiceType {
	case LinkTypeBlocks:
		return l.WorkItemID, l.ExternalID, true
	case LinkTypeBlockedBy:
		return l.ExternalID, l.WorkItemID, true
	}
	return "", "", false
}

// Inverse returns the reverse of a link between items, without a URL.
func (l *ExternalLink) Inverse() ExternalLink {
	return ExternalLink{WorkItemID: l.ExternalID, ServiceType: InverseLinkType(l.ServiceType), Adapter: l.Adapter, ExternalID: l.WorkItemID}
}
