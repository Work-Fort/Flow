// SPDX-License-Identifier: Apache-2.0
package provisioning

import (
	"context"
	"errors"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"google.golang.org/protobuf/proto"
)

// Names of the services, as in ComponentPlan.service.
const (
	ServiceHive     = "hive"
	ServiceCombine  = "combine"
	ServiceSharkfin = "sharkfin"
	ServiceFlow     = "flow"
)

var (
	// ErrUnsupported is returned when a service doesn't have the route: it is
	// older. Its other routes are never used instead.
	ErrUnsupported = errors.New("the service does not support this")
	// ErrNoAnswer is returned when it isn't known whether the call took effect.
	ErrNoAnswer = errors.New("no usable answer from the service")
)

// Caller calls the provisioning routes of another service. Refusals are *Error;
// the other errors wrap ErrUnsupported or ErrNoAnswer.
type Caller interface {
	Call(ctx context.Context, service, path string, req, resp proto.Message) error
}

// noServices is the Caller of a Flow that has no other service configured.
type noServices struct{}

func (noServices) Call(_ context.Context, service, _ string, _, _ proto.Message) error {
	return NotConfigured(service)
}

// NotConfigured is the refusal of a Caller that doesn't know service.
func NotConfigured(service string) *Error {
	return Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE, "%s is not configured", service)
}
