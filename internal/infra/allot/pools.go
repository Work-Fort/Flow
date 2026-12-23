// SPDX-License-Identifier: Apache-2.0
package allot

import (
	"context"
	"fmt"
	"net/http"
	"time"

	allotv1 "github.com/Work-Fort/Proto/gen/go/workfort/allot/v1"

	"github.com/Work-Fort/Flow/internal/autoswitch"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// PoolsPath lists every account's pool and windows.
const PoolsPath = "/v1/pools"

var _ autoswitch.PoolReader = (*Client)(nil)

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
	var r allotv1.ListPoolsResponse
	if err := svcclient.Decode(data, &r); err != nil {
		return nil, fmt.Errorf("allot %s: %w", PoolsPath, err)
	}
	out := make([]autoswitch.Pool, 0, len(r.GetPools()))
	for _, p := range r.GetPools() {
		if p.GetAccount() == "" {
			continue
		}
		ap := autoswitch.Pool{Provider: p.GetProvider(), Account: p.GetAccount(), Fresh: p.GetFresh(), Refused: p.GetLimited(), ReadAt: time.UnixMilli(p.GetUpdatedAt()).UTC()}
		if p.Headroom != nil {
			ap.Remaining, ap.Known = *p.Headroom, true
		}
		if p.GetLimited() && p.RetryAt != nil {
			ap.BackAt = later(ap.BackAt, *p.RetryAt)
		}
		for _, w := range p.GetWindows() {
			if w.Remaining != nil && *w.Remaining < autoswitch.EmptyBelow && w.ResetsAt != nil {
				ap.BackAt = later(ap.BackAt, *w.ResetsAt)
			}
		}
		for _, w := range p.GetWindows() {
			if w.GetPrimary() && w.ResetsAt != nil {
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
