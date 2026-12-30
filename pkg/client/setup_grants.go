// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
)

// Setup grants for newly created teams (workfort/common/v1/delegation_opt_in.proto).
// Every call needs policy:super_admin.

const setupGrantsPath = "/v1/policy/setup-grants"

// ListSetupGrantRules returns the opt-ins, the operations there are, and the
// revision that EnableSetupGrants needs.
func (c *APIClient) ListSetupGrantRules(ctx context.Context) (*commonv1.ListSetupGrantRulesResponse, error) {
	var res commonv1.ListSetupGrantRulesResponse
	if err := c.protoCall(ctx, http.MethodGet, setupGrantsPath+"/rules", nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// EnableSetupGrants opts in for teams that are created from now on.
func (c *APIClient) EnableSetupGrants(ctx context.Context, req *commonv1.EnableSetupGrantsRequest) (*commonv1.EnableSetupGrantsResponse, error) {
	var res commonv1.EnableSetupGrantsResponse
	if err := c.protoCall(ctx, http.MethodPost, setupGrantsPath+"/rules/enable", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// DisableSetupGrants stops new grants. Issued ones keep working.
func (c *APIClient) DisableSetupGrants(ctx context.Context, req *commonv1.DisableSetupGrantsRequest) (*commonv1.DisableSetupGrantsResponse, error) {
	var res commonv1.DisableSetupGrantsResponse
	if err := c.protoCall(ctx, http.MethodPost, setupGrantsPath+"/rules/disable", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// ListSetupGrants returns one page of issued grants.
func (c *APIClient) ListSetupGrants(ctx context.Context, req *commonv1.ListSetupGrantsRequest) (*commonv1.ListSetupGrantsResponse, error) {
	q := url.Values{}
	for name, v := range map[string]string{
		"service_principal": req.GetServicePrincipal(), "operation": req.GetOperation(), "team_id": req.GetTeamId(), "page_token": req.GetPageToken(),
	} {
		if v != "" {
			q.Set(name, v)
		}
	}
	if req.GetIncludeRevoked() {
		q.Set("include_revoked", "true")
	}
	if n := req.GetLimit(); n > 0 {
		q.Set("limit", strconv.FormatUint(uint64(n), 10))
	}
	path := setupGrantsPath + "/grants"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var res commonv1.ListSetupGrantsResponse
	if err := c.protoCall(ctx, http.MethodGet, path, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// RevokeSetupGrant revokes one grant for good.
func (c *APIClient) RevokeSetupGrant(ctx context.Context, req *commonv1.RevokeSetupGrantRequest) (*commonv1.RevokeSetupGrantResponse, error) {
	var res commonv1.RevokeSetupGrantResponse
	if err := c.protoCall(ctx, http.MethodPost, setupGrantsPath+"/grants/revoke", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// BulkRevokeSetupGrants revokes the grants of some or all teams for good.
func (c *APIClient) BulkRevokeSetupGrants(ctx context.Context, req *commonv1.BulkRevokeSetupGrantsRequest) (*commonv1.BulkRevokeSetupGrantsResponse, error) {
	var res commonv1.BulkRevokeSetupGrantsResponse
	if err := c.protoCall(ctx, http.MethodPost, setupGrantsPath+"/grants/bulk-revoke", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}
