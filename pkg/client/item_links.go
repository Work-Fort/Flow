// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"net/http"
	"net/url"
)

// ItemLinkInput identifies a link of a work item. A link between work items
// has Adapter "flow", the other item's ID as ExternalID, and ServiceType
// "blocks", "blocked_by", "required_approval" or "related".
type ItemLinkInput struct {
	Adapter     string `json:"adapter"`
	ServiceType string `json:"service_type"`
	ExternalID  string `json:"external_id"`
	// URL is ignored by [APIClient.UnlinkItem].
	URL string `json:"url,omitempty"`
}

// ItemLink is a link of a work item.
type ItemLink struct {
	ID         string `json:"id"`
	WorkItemID string `json:"work_item_id"`
	// RequiredApproval: the blocked item waits for the approval of the
	// blocking one, not only for its end.
	RequiredApproval bool `json:"required_approval,omitempty"`
	ItemLinkInput
}

// LinkItem adds or updates a link of a work item. Blocking links are kept
// on both items and need work_item:write on the blocked item and
// work_item:read on the blocker; Flow refuses (422) one that would close a
// cycle.
func (c *APIClient) LinkItem(ctx context.Context, itemID string, in ItemLinkInput) (*ItemLink, error) {
	var out ItemLink
	if _, err := c.DoJSON(ctx, http.MethodPost, itemPath(itemID, "/links"), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UnlinkItem removes a link of a work item, from both items if it links two
// (with the permissions of [APIClient.LinkItem]).
func (c *APIClient) UnlinkItem(ctx context.Context, itemID string, in ItemLinkInput) error {
	q := url.Values{"adapter": {in.Adapter}, "service_type": {in.ServiceType}, "external_id": {in.ExternalID}}
	_, err := c.DoJSON(ctx, http.MethodDelete, itemPath(itemID, "/links?"+q.Encode()), nil, nil)
	return err
}
