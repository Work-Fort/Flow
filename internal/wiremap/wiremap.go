// SPDX-License-Identifier: Apache-2.0

// Package wiremap translates between the types of the domain and the generated
// wire types (Work-Fort/Proto). Adapters, handlers and services use it where a
// message enters or leaves Flow, so that the domain knows no wire type.
//
// The enums of both sides have the same numbers, which TestEnums checks, so they
// are converted directly.
package wiremap

import (
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"
)

// timeToProto returns nil for the zero time.
func timeToProto(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

// timeFromProto returns the zero time for nil.
func timeFromProto(ts *timestamppb.Timestamp) time.Time {
	if ts == nil {
		return time.Time{}
	}
	return ts.AsTime()
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
