// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
)

// GetStorageUsage returns one page of what Flow stores, as far as the caller may
// read it (workfort/common/v1/storage_usage.proto).
func (c *APIClient) GetStorageUsage(ctx context.Context, req *commonv1.GetStorageUsageRequest) (*commonv1.StorageUsage, error) {
	q := url.Values{}
	if v := req.GetBucketKind(); v != "" {
		q.Set("bucket_kind", v)
	}
	if v := req.GetPageToken(); v != "" {
		q.Set("page_token", v)
	}
	if n := req.GetPageSize(); n > 0 {
		q.Set("page_size", strconv.Itoa(int(n)))
	}
	path := "/v1/storage/usage"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var res commonv1.StorageUsage
	if err := c.protoCall(ctx, http.MethodGet, path, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}
