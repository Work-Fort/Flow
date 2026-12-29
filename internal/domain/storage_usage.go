// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"cmp"
	"context"
	"math"
	"slices"
)

// Kinds of a storage bucket.
const (
	StorageBucketProject  = "project"
	StorageBucketInstance = "instance"
)

// StoredAttachment is a reference from a work item to an object that Flow keeps
// in its media store.
type StoredAttachment struct {
	StorageKey string
	// InstanceID is the instance of the work item, or empty if there is none.
	InstanceID string
	// SizeBytes is nil when Flow doesn't know the size.
	SizeBytes *int64
	// Deletable is whether no gate subject keeps the attachment.
	Deletable bool
}

// StorageUsageStore reads what Flow stores.
type StorageUsageStore interface {
	// ListStoredAttachments returns the attachments in Flow's media store, as
	// they were at one moment. Copies of Nexus artifacts are among them; the
	// artifacts that only Nexus has are not.
	ListStoredAttachments(ctx context.Context) ([]StoredAttachment, error)
}

// StorageBucket is what one project or instance stores.
type StorageBucket struct {
	Kind, ID, Name string
	// LiveBytes is nil when no size is known.
	LiveBytes *int64
	// ReclaimableBytes is nil when it is unknown or not for the caller.
	ReclaimableBytes *int64
}

// CompareStorageBuckets orders buckets by size, the largest first and unknown
// ones last, then by kind and ID.
func CompareStorageBuckets(a, b StorageBucket) int {
	size := func(b StorageBucket) int64 {
		if b.LiveBytes == nil {
			return -1
		}
		return *b.LiveBytes
	}
	return cmp.Or(cmp.Compare(size(b), size(a)), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
}

// StoredObjects are references to stored objects, by storage key.
type StoredObjects map[string][]StoredAttachment

// NewStoredObjects groups the references in list that keep accepts (nil: all).
func NewStoredObjects(list []StoredAttachment, keep func(StoredAttachment) bool) StoredObjects {
	out := StoredObjects{}
	for _, a := range list {
		if keep == nil || keep(a) {
			out[a.StorageKey] = append(out[a.StorageKey], a)
		}
	}
	return out
}

// objectSize is the size that refs give their object, or nil. It depends on
// refs alone, so it tells nothing of a reference that isn't among them.
func objectSize(refs []StoredAttachment) *int64 {
	var size *int64
	for _, r := range refs {
		if r.SizeBytes != nil && (size == nil || *r.SizeBytes > *size) {
			size = r.SizeBytes
		}
	}
	return size
}

// addBytes returns a+b, or false when an int64 can't hold it. Neither is
// negative.
func addBytes(a, b int64) (int64, bool) {
	if a > math.MaxInt64-b {
		return 0, false
	}
	return a + b, true
}

// LiveBytes adds up the known sizes, each object once. The sum is nil when
// there are objects but no size is known, or when an int64 can't hold it.
// complete is whether the sum is there and has every size.
func (o StoredObjects) LiveBytes() (sum *int64, complete bool) {
	var total int64
	known := 0
	for _, refs := range o {
		if size := objectSize(refs); size != nil {
			var ok bool
			if total, ok = addBytes(total, *size); !ok {
				return nil, false
			}
			known++
		}
	}
	if known == 0 && len(o) > 0 {
		return nil, false
	}
	return &total, known == len(o)
}

// ReclaimableBytes adds up the known sizes of the objects of o that nothing
// would refer to once every deletable attachment in o is deleted. all has every
// reference there is, those outside of o included. The sum is nil when an int64
// can't hold it.
func (o StoredObjects) ReclaimableBytes(all StoredObjects) *int64 {
	var total int64
	for key, refs := range o {
		size := objectSize(refs)
		if size == nil || len(all[key]) > len(refs) ||
			slices.ContainsFunc(refs, func(r StoredAttachment) bool { return !r.Deletable }) {
			continue
		}
		var ok bool
		if total, ok = addBytes(total, *size); !ok {
			return nil
		}
	}
	return &total
}
