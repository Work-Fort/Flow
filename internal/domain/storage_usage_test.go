// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"math"
	"testing"
)

func TestStoredObjectsOverflow(t *testing.T) {
	stored := func(sizes ...int64) StoredObjects {
		var list []StoredAttachment
		for i, n := range sizes {
			list = append(list, StoredAttachment{StorageKey: string(rune('a' + i)), SizeBytes: &n, Deletable: true})
		}
		return NewStoredObjects(list, nil)
	}
	fits := stored(math.MaxInt64-1, 1, 0)
	if sum, complete := fits.LiveBytes(); sum == nil || *sum != math.MaxInt64 || !complete {
		t.Errorf("live = %v, %v", sum, complete)
	}
	if sum := fits.ReclaimableBytes(fits); sum == nil || *sum != math.MaxInt64 {
		t.Errorf("reclaimable = %v", sum)
	}
	for _, over := range []StoredObjects{stored(math.MaxInt64, 1), stored(math.MaxInt64, math.MaxInt64, 2)} {
		if sum, complete := over.LiveBytes(); sum != nil || complete {
			t.Errorf("live = %v, %v", *sum, complete)
		}
		if sum := over.ReclaimableBytes(over); sum != nil {
			t.Errorf("reclaimable = %d", *sum)
		}
	}
	// The same object twice is no overflow.
	size := int64(math.MaxInt64)
	twice := NewStoredObjects([]StoredAttachment{{StorageKey: "a", SizeBytes: &size}, {StorageKey: "a", SizeBytes: &size}}, nil)
	if sum, complete := twice.LiveBytes(); sum == nil || *sum != size || !complete {
		t.Errorf("shared object: %v, %v", sum, complete)
	}
}
