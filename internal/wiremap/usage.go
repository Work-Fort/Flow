// SPDX-License-Identifier: Apache-2.0
package wiremap

import (
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// UsageToProto returns the ranges of c. The exact counts stay behind.
func UsageToProto(c domain.UsageCounts) *flowv1.GetFlowUsageActivityResponse {
	bucket := func(n int64) commonv1.FlowActivityBucket {
		return commonv1.FlowActivityBucket(domain.ActivityBucketOf(n))
	}
	return &flowv1.GetFlowUsageActivityResponse{
		FlowItemsCreated:  bucket(c.ItemsCreated),
		FlowItemsWorkedOn: bucket(c.ItemsWorkedOn),
		FlowStepChanges:   bucket(c.StepChanges),
	}
}
