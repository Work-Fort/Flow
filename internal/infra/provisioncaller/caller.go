// SPDX-License-Identifier: Apache-2.0

// Package provisioncaller calls the provisioning routes of the other services.
package provisioncaller

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

// Caller calls the services over HTTP, as Flow itself.
type Caller map[string]*svcclient.Client

var _ provisioning.Caller = Caller(nil)

// New returns a Caller of the named services. Those without a base URL are not
// configured; those that can't be addressed are logged and left out.
func New(services map[string]svcclient.Config) Caller {
	callers := Caller{}
	for name, c := range services {
		if c.BaseURL == "" {
			continue
		}
		c.Name = name
		client, err := svcclient.New(c)
		if err != nil {
			log.Warn("project setup can't use a service", "service", name, "err", err)
			continue
		}
		callers[name] = client
	}
	return callers
}

// Call implements provisioning.Caller. All of these routes are POSTs.
func (h Caller) Call(ctx context.Context, service, path string, req, resp proto.Message) error {
	c := h[service]
	if c == nil {
		return provisioning.NotConfigured(service)
	}
	body, err := wire.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode %s request: %w", service, err)
	}
	status, data, err := c.PostJSONWithStatus(ctx, path, json.RawMessage(body))
	if err != nil {
		return fmt.Errorf("%w: %s: %v", provisioning.ErrNoAnswer, service, err)
	}
	if status >= 200 && status <= 299 {
		if err := wire.Unmarshal(data, resp); err != nil {
			return fmt.Errorf("%w: %s: the answer can't be read", provisioning.ErrNoAnswer, service)
		}
		return nil
	}
	var refused commonv1.ProvisioningError
	if wire.Unmarshal(data, &refused) == nil {
		// The status has to be the one of the code, so that an answer of a proxy
		// or of another route isn't taken for a refusal.
		if e := provisioning.FromProto(&refused); e != nil && provisioning.HTTPStatus(e.Code) == status {
			return e
		}
	}
	switch {
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return fmt.Errorf("%w: %s answers %d", provisioning.ErrUnsupported, service, status)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED, "%s refused the call", service)
	case status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests:
		// Refused before any effect, without a code that says why.
		return &provisioning.Error{Message: fmt.Sprintf("%s refused the request (%d)", service, status)}
	}
	return fmt.Errorf("%w: %s answers %d", provisioning.ErrNoAnswer, service, status)
}
