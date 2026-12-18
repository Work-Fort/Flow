// SPDX-License-Identifier: Apache-2.0
package domain

// WorkItemSearchFilter selects work items for WorkItemStore.SearchWorkItems.
//
// An empty Query returns the most recently updated items. A non-empty Query
// matches case-insensitively and ranks an exact ID match first, then an ID
// prefix match, then a title substring match; a Query without the "wi_"
// prefix also matches IDs as if it had one. Ties are broken by updated_at
// descending, then ID ascending.
type WorkItemSearchFilter struct {
	// InstanceIDs restricts the search; it is required (empty matches nothing).
	InstanceIDs []string
	Query       string
	Limit       int
}
