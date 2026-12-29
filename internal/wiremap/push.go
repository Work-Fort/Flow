// SPDX-License-Identifier: Apache-2.0
package wiremap

import (
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
)

// PushRegistrationToProto leaves out the wake token and the endpoint.
func PushRegistrationToProto(r domain.PushRegistration) *flowv1.PushRegistrationMetadata {
	m := &flowv1.PushRegistrationMetadata{
		RegistrationId: r.ID,
		Generation:     r.Generation,
		Transport:      flowv1.PushTransport_PUSH_TRANSPORT_RELAY,
		CreatedAt:      timestamppb.New(r.CreatedAt),
	}
	if r.Transport == domain.PushTransportUnifiedPush {
		m.Transport = flowv1.PushTransport_PUSH_TRANSPORT_UNIFIEDPUSH
	}
	if r.DeviceLabel != "" {
		m.DeviceLabel = &r.DeviceLabel
	}
	if r.ExpiresAt != nil {
		m.ExpiresAt = timestamppb.New(*r.ExpiresAt)
	}
	return m
}
