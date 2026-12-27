// SPDX-License-Identifier: Apache-2.0
package provisioning

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/infra/svcclient"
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

// HTTPCaller calls the services over HTTP, as Flow itself.
type HTTPCaller map[string]*svcclient.Client

// Call implements Caller. All of these routes are POSTs.
func (h HTTPCaller) Call(ctx context.Context, service, path string, req, resp proto.Message) error {
	c := h[service]
	if c == nil {
		return Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE, "%s is not configured", service)
	}
	body, err := wire.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode %s request: %w", service, err)
	}
	status, data, err := c.PostJSONWithStatus(ctx, path, json.RawMessage(body))
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrNoAnswer, service, err)
	}
	if status >= 200 && status <= 299 {
		if err := wire.Unmarshal(data, resp); err != nil {
			return fmt.Errorf("%w: %s: the answer can't be read", ErrNoAnswer, service)
		}
		return nil
	}
	var refused commonv1.ProvisioningError
	if wire.Unmarshal(data, &refused) == nil {
		// The status has to be the one of the code, so that an answer of a proxy
		// or of another route isn't taken for a refusal.
		if e := FromProto(&refused); e != nil && HTTPStatus(e.Code) == status {
			return e
		}
	}
	switch {
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return fmt.Errorf("%w: %s answers %d", ErrUnsupported, service, status)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED, "%s refused the call", service)
	case status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests:
		// Refused before any effect, without a code that says why.
		return &Error{Message: fmt.Sprintf("%s refused the request (%d)", service, status)}
	}
	return fmt.Errorf("%w: %s answers %d", ErrNoAnswer, service, status)
}
