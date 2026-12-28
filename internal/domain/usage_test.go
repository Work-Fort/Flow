// SPDX-License-Identifier: Apache-2.0
package domain

import "testing"

func TestActivityBucketOf(t *testing.T) {
	for n, want := range map[int64]ActivityBucket{
		0: ActivityBucketZero,
		1: ActivityBucketOneToFive, 5: ActivityBucketOneToFive,
		6: ActivityBucketSixToTwenty, 20: ActivityBucketSixToTwenty,
		21: ActivityBucketTwentyOneToHundred, 100: ActivityBucketTwentyOneToHundred,
		101: ActivityBucketOverHundred, 1 << 40: ActivityBucketOverHundred,
	} {
		if got := ActivityBucketOf(n); got != want {
			t.Errorf("ActivityBucketOf(%d) = %d, want %d", n, got, want)
		}
	}
}
