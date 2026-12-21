// SPDX-License-Identifier: Apache-2.0
package allot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/Work-Fort/Flow/internal/autoswitch"
)

// PoolsPath lists every account's pool and windows.
const PoolsPath = "/v1/pools"

var _ autoswitch.PoolReader = (*Client)(nil)

type poolsResponse struct {
	Pools []struct {
		Provider  string   `json:"provider"`
		Account   string   `json:"account"`
		Fresh     bool     `json:"fresh"`
		Headroom  *float64 `json:"headroom"`
		UpdatedAt int64    `json:"updatedAt"`
		Windows   []struct {
			Primary  bool   `json:"primary"`
			ResetsAt *int64 `json:"resetsAt"`
		} `json:"windows"`
	} `json:"pools"`
}

// Pools reads GET /v1/pools. Times are milliseconds since the epoch; a pool
// without a headroom counts as empty.
func (a *Client) Pools(ctx context.Context) ([]autoswitch.Pool, error) {
	code, _, data, err := a.c.GetWithStatus(ctx, PoolsPath, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, a.c.StatusError(PoolsPath, code, data)
	}
	var r poolsResponse
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("allot %s: %w", PoolsPath, err)
	}
	out := make([]autoswitch.Pool, 0, len(r.Pools))
	for _, p := range r.Pools {
		if p.Account == "" {
			continue
		}
		ap := autoswitch.Pool{Provider: p.Provider, Account: p.Account, Fresh: p.Fresh, ReadAt: time.UnixMilli(p.UpdatedAt).UTC()}
		if p.Headroom != nil {
			ap.Remaining = *p.Headroom
		}
		for _, w := range p.Windows {
			if w.Primary && w.ResetsAt != nil {
				t := time.UnixMilli(*w.ResetsAt).UTC()
				ap.ResetsAt = &t
				break
			}
		}
		out = append(out, ap)
	}
	return out, nil
}
