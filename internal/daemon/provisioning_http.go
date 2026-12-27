// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/proto"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

// maxProvisioningBody bounds a request of the provisioning routes.
const maxProvisioningBody = 1 << 20

// readProvisioning decodes a request body. A body that doesn't parse is refused with
// INVALID_CONTEXT, the only code with status 400.
func readProvisioning(w http.ResponseWriter, r *http.Request, m proto.Message) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxProvisioningBody))
	if err == nil {
		err = wire.Unmarshal(body, m)
	}
	if err != nil {
		return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT, "the request body is not valid")
	}
	return nil
}

func writeProvisioning(w http.ResponseWriter, status int, m proto.Message) {
	body, err := wire.Marshal(m)
	if err != nil {
		log.Error("encode provisioning answer", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// writeProvisioningErr answers with a ProvisioningError. The text of an error
// without a code is only logged.
func writeProvisioningErr(w http.ResponseWriter, err error) {
	var e *provisioning.Error
	switch {
	case errors.As(err, &e):
		writeProvisioning(w, provisioning.HTTPStatus(e.Code), e.Proto())
	case errors.Is(err, domain.ErrNotFound):
		writeProvisioning(w, http.StatusNotFound, &commonv1.ProvisioningError{Message: "not found"})
	case errors.Is(err, domain.ErrValidation):
		writeProvisioning(w, http.StatusUnprocessableEntity, &commonv1.ProvisioningError{Message: err.Error()})
	case errors.Is(err, domain.ErrPermissionDenied):
		writeProvisioning(w, http.StatusForbidden, &commonv1.ProvisioningError{
			Code: commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED, Message: "not allowed"})
	default:
		log.Error("provisioning call failed", "err", err)
		writeProvisioning(w, http.StatusInternalServerError, &commonv1.ProvisioningError{Message: "internal error"})
	}
}

// signedInPerson returns the caller if they are a person who signed in directly,
// the only ones who may use the routes for people.
func signedInPerson(ctx context.Context) (flowauth.Identity, error) {
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok || id.AuthMethod != "oidc" || id.Agent || id.External || id.Issuer == "" || id.Issuer == flowauth.AgentIssuer || id.Subject == "" {
		return id, provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED, "only a person who is signed in directly may do this")
	}
	return id, nil
}

// authorizeStrict is Authorize that fails closed: without an active policy, and
// for bootstrap admins, the policy itself has to give capability.
func (a *AuthzService) authorizeStrict(ctx context.Context, id flowauth.Identity, capability string, target policy.ProjectRef) error {
	pol := a.current()
	if pol == nil || !a.policyFor(ctx, pol, id).Can(id.Subject, a.policyUsername(id), id.Groups, capability, target, a.resolveCallerProject(ctx, id)) {
		return fmt.Errorf("%w: %s is not given explicitly", domain.ErrPermissionDenied, capability)
	}
	return nil
}
