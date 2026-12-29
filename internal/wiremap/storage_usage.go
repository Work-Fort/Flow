// SPDX-License-Identifier: Apache-2.0
package wiremap

import (
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// StorageTotals are the Fort-wide counts; nil is unknown.
type StorageTotals struct {
	LiveBytes, ReclaimableBytes *int64
}

// StorageUsage is an answer about what Flow stores.
type StorageUsage struct {
	Service string
	AsOf    time.Time
	// Complete is whether the answer has every count, of all it should cover.
	Complete bool
	// Totals is nil when the caller may not read them.
	Totals           *StorageTotals
	VisibleLiveBytes *int64
	Buckets          []domain.StorageBucket
	NextPageToken    string
}

// StorageUsageToProto returns the wire form of u. The bytes that wait for
// garbage collection and those in locked backups are left out, which means
// unknown: Flow records neither a failed deletion nor the backups of its store.
func StorageUsageToProto(u StorageUsage) *commonv1.StorageUsage {
	out := &commonv1.StorageUsage{
		Service: u.Service, AsOf: timeToProto(u.AsOf), Incomplete: !u.Complete, FortTotalsWithheld: u.Totals == nil,
		VisibleLiveBytes: u.VisibleLiveBytes, NextPageToken: u.NextPageToken,
	}
	if out.Incomplete {
		out.IncompleteReason = commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_NOT_MEASURED
	}
	if u.Totals != nil {
		out.FortTotals = &commonv1.StorageTotals{LiveBytes: u.Totals.LiveBytes, EstimatedReclaimableBytes: u.Totals.ReclaimableBytes}
	}
	for _, b := range u.Buckets {
		out.Buckets = append(out.Buckets, &commonv1.StorageBucket{
			Kind: b.Kind, Id: b.ID, Name: b.Name, LiveBytes: b.LiveBytes, EstimatedReclaimableBytes: b.ReclaimableBytes,
		})
	}
	return out
}
