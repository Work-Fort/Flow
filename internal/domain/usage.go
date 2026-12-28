// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"
)

// UsageCounts is how much all of Flow was used in a window, whoever did it:
// people, agents or automation. The exact counts never leave Flow; callers get
// the ActivityBucket of each.
type UsageCounts struct {
	// ItemsCreated are the work items created.
	ItemsCreated int64
	// ItemsWorkedOn are the distinct work items with a step change, a gate
	// decision, or a comment or review that isn't a system comment.
	ItemsWorkedOn int64
	// StepChanges are the committed step changes, each one counted.
	StepChanges int64
}

// UsageStore counts how much Flow is used, from the records it keeps anyway.
type UsageStore interface {
	// CountUsage counts what happened from start until just before end.
	CountUsage(ctx context.Context, start, end time.Time) (UsageCounts, error)
}

// ActivityBucket is the range of a count of work items or step changes.
type ActivityBucket int32

// The numbers are those of workfort.common.v1.FlowActivityBucket.
const (
	ActivityBucketZero               ActivityBucket = 1 // 0
	ActivityBucketOneToFive          ActivityBucket = 2 // 1 to 5
	ActivityBucketSixToTwenty        ActivityBucket = 3 // 6 to 20
	ActivityBucketTwentyOneToHundred ActivityBucket = 4 // 21 to 100
	ActivityBucketOverHundred        ActivityBucket = 5 // 101 or more
)

// ActivityBucketOf returns the range that n is in.
func ActivityBucketOf(n int64) ActivityBucket {
	switch {
	case n <= 0:
		return ActivityBucketZero
	case n <= 5:
		return ActivityBucketOneToFive
	case n <= 20:
		return ActivityBucketSixToTwenty
	case n <= 100:
		return ActivityBucketTwentyOneToHundred
	default:
		return ActivityBucketOverHundred
	}
}
