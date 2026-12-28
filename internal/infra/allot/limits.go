// SPDX-License-Identifier: Apache-2.0
package allot

import (
	"context"
	"encoding/json"
	"fmt"

	allotv1 "github.com/Work-Fort/Proto/gen/go/workfort/allot/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
)

// IngestPath takes what a sender knows about the use of accounts.
const IngestPath = "/v1/ingest"

var _ domain.QuotaLimitReporter = (*Client)(nil)

// ReportLimit pushes one limit. The request has nothing but limits, since the
// capability allot:limits:push allows nothing else, and names no machine: the
// hub takes the caller's own name. Times are milliseconds since the epoch.
func (a *Client) ReportLimit(ctx context.Context, r domain.QuotaLimitReport) error {
	limit := &allotv1.IngestLimit{
		Provider: r.Provider, Account: r.Account, Model: r.Model, Code: r.Code,
		Ts: r.At.UnixMilli(), RetryAt: r.RetryAt.UnixMilli(),
	}
	if r.TeamID != "" || r.ProjectID != "" || r.InstanceID != "" || r.WorkItemID != "" || r.WorkerRunID != "" {
		limit.Attribution = &allotv1.UsageAttribution{
			FlowTeamId: r.TeamID, FlowProjectId: r.ProjectID, FlowInstanceId: r.InstanceID,
			FlowWorkItemId: r.WorkItemID, FlowWorkerRunId: r.WorkerRunID,
		}
	}
	body, err := wire.Marshal(&allotv1.IngestRequest{Limits: []*allotv1.IngestLimit{limit}})
	if err != nil {
		return fmt.Errorf("encode the limit: %w", err)
	}
	var out allotv1.IngestResponse
	if err := a.c.PostJSON(ctx, IngestPath, json.RawMessage(body), &out); err != nil {
		return err
	}
	if !out.GetOk() || out.GetRefused() > 0 {
		return fmt.Errorf("%w: allot %s did not take the limit: ok %t, refused %d", domain.ErrValidation, IngestPath, out.GetOk(), out.GetRefused())
	}
	return nil
}
