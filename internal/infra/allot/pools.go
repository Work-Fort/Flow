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
		// Limited is set while the provider refuses the account's requests;
		// RetryAt is when Allot expects that to end.
		Limited bool   `json:"limited"`
		RetryAt *int64 `json:"retryAt"`
		Windows []struct {
			Primary   bool     `json:"primary"`
			Remaining *float64 `json:"remaining"`
			ResetsAt  *int64   `json:"resetsAt"`
		} `json:"windows"`
	} `json:"pools"`
}

// Pools reads GET /v1/pools. Times are milliseconds since the epoch; a pool
// without a headroom has Remaining 0, so it takes no agents, but isn't Known.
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
		ap := autoswitch.Pool{Provider: p.Provider, Account: p.Account, Fresh: p.Fresh, Refused: p.Limited, ReadAt: time.UnixMilli(p.UpdatedAt).UTC()}
		if p.Headroom != nil {
			ap.Remaining, ap.Known = *p.Headroom, true
		}
		if p.Limited && p.RetryAt != nil {
			ap.BackAt = later(ap.BackAt, *p.RetryAt)
		}
		for _, w := range p.Windows {
			if w.Remaining != nil && *w.Remaining < autoswitch.EmptyBelow && w.ResetsAt != nil {
				ap.BackAt = later(ap.BackAt, *w.ResetsAt)
			}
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

// later returns the later of t and ms, milliseconds since the epoch.
func later(t *time.Time, ms int64) *time.Time {
	n := time.UnixMilli(ms).UTC()
	if t != nil && t.After(n) {
		return t
	}
	return &n
}
