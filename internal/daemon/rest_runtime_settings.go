// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/encoding/protojson"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/wiremap"
)

const maxRuntimeSettingsBody = 16 << 10

// runtimeSettingsAPI serves workfort.flow.v1/runtime_settings.proto, over REST
// and MCP.
type runtimeSettingsAPI struct {
	settings *runtimeSettings
	authz    *AuthzService
}

func registerRuntimeSettingsRoutes(mux *http.ServeMux, s *runtimeSettings, authz *AuthzService) *runtimeSettingsAPI {
	if s.store == nil {
		return nil
	}
	a := &runtimeSettingsAPI{settings: s, authz: authz}
	mux.HandleFunc("GET /v1/settings/runtime", a.handleGet)
	mux.HandleFunc("PATCH /v1/settings/runtime", a.handlePatch)
	return a
}

// caller returns the name of the caller if the policy itself gives them every
// one of capabilities, for all of Flow. Being a service or a bootstrap admin
// gives nothing, and without a policy nobody has them.
func (a *runtimeSettingsAPI) caller(ctx context.Context, capabilities ...string) (string, error) {
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok || id.CanonicalName() == "" {
		return "", errUnauthenticated
	}
	if id.RestrictedScope != "" {
		return "", domain.ErrPermissionDenied
	}
	for _, c := range capabilities {
		if err := a.authz.authorizeStrict(ctx, id, c, policy.ProjectRef{}); err != nil {
			return "", err
		}
	}
	return id.CanonicalName(), nil
}

func (a *runtimeSettingsAPI) get(ctx context.Context) (*flowv1.GetRuntimeSettingsResponse, error) {
	if _, err := a.caller(ctx, policy.CapSettingsRead); err != nil {
		return nil, err
	}
	return a.settings.snapshot(ctx)
}

// patch reads the body only after the caller's rights are checked. An unknown
// field or mode name is refused, so that it isn't taken for "unchanged".
func (a *runtimeSettingsAPI) patch(ctx context.Context, read func() ([]byte, error)) (*flowv1.GetRuntimeSettingsResponse, error) {
	// The answer has all settings, so changing them needs both.
	actor, err := a.caller(ctx, policy.CapSettingsRead, policy.CapSettingsWrite)
	if err != nil {
		return nil, err
	}
	var req flowv1.PatchRuntimeSettingsRequest
	body, err := read()
	if err == nil {
		err = protojson.Unmarshal(body, &req)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: the request has an unknown field or a value that is not valid", domain.ErrValidation)
	}
	return a.settings.change(ctx, actor, wiremap.RuntimeSettingsPatchFromProto(&req))
}

func (a *runtimeSettingsAPI) handleGet(w http.ResponseWriter, r *http.Request) {
	out, err := a.get(r.Context())
	if err != nil {
		writeRuntimeSettingsErr(w, err)
		return
	}
	writeProvisioning(w, http.StatusOK, out)
}

func (a *runtimeSettingsAPI) handlePatch(w http.ResponseWriter, r *http.Request) {
	out, err := a.patch(r.Context(), func() ([]byte, error) {
		return io.ReadAll(http.MaxBytesReader(w, r.Body, maxRuntimeSettingsBody))
	})
	if err != nil {
		writeRuntimeSettingsErr(w, err)
		return
	}
	writeProvisioning(w, http.StatusOK, out)
}

// runtimeSettingsProblem describes err; an unexpected one is only logged.
func runtimeSettingsProblem(err error) *commonv1.Problem {
	status, code, detail := http.StatusInternalServerError, "internal", "internal error"
	switch {
	case errors.Is(err, errUnauthenticated):
		status, code, detail = http.StatusUnauthorized, "unauthenticated", errUnauthenticated.Error()
	case errors.Is(err, domain.ErrPermissionDenied):
		status, code = http.StatusForbidden, "permission_denied"
		detail = "reading the runtime settings needs settings:read, and changing them settings:write too, from a policy rule for all projects"
	case errors.Is(err, domain.ErrStaleRevision), errors.Is(err, domain.ErrNotFound):
		status, code, detail = http.StatusConflict, "stale_revision", domain.ErrStaleRevision.Error()
	case errors.Is(err, domain.ErrValidation):
		status, code, detail = http.StatusUnprocessableEntity, "invalid_request", err.Error()
	default:
		log.Error("runtime settings request failed", "err", err)
	}
	return &commonv1.Problem{Title: http.StatusText(status), Status: int32(status), Detail: detail, Code: code}
}

func writeRuntimeSettingsErr(w http.ResponseWriter, err error) {
	p := runtimeSettingsProblem(err)
	writePeerProblem(w, int(p.GetStatus()), p)
}
