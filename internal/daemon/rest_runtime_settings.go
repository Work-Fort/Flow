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

const maxRuntimeSettingsBody = 256 << 10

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
	mux.HandleFunc("GET /v1/settings/nexus-origins", a.handleGetOrigins)
	mux.HandleFunc("PATCH /v1/settings/nexus-origins", a.handlePatchOrigins)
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

// getOrigins returns the approved Nexus servers. Those who edit the settings may see
// what they can choose from.
func (a *runtimeSettingsAPI) getOrigins(ctx context.Context) (*flowv1.GetTrustedNexusOriginsResponse, error) {
	if _, err := a.caller(ctx, policy.CapSettingsRead); err != nil {
		if _, err := a.caller(ctx, policy.CapPolicyOperate); err != nil {
			return nil, originsAccess(err)
		}
	}
	return a.settings.nexus.snapshot(ctx)
}

// patchOrigins is patch for the approvals.
func (a *runtimeSettingsAPI) patchOrigins(ctx context.Context, read func() ([]byte, error)) (*flowv1.GetTrustedNexusOriginsResponse, error) {
	actor, err := a.caller(ctx, policy.CapPolicyOperate)
	if err != nil {
		return nil, originsAccess(err)
	}
	var req flowv1.PatchTrustedNexusOriginsRequest
	body, err := read()
	if err == nil {
		err = protojson.Unmarshal(body, &req)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: the request has an unknown field or a value that is not valid", domain.ErrValidation)
	}
	if err := a.settings.nexus.changeOrigins(ctx, actor, wiremap.NexusOriginsPatchFromProto(&req), a.settings.now); err != nil {
		return nil, err
	}
	a.settings.apply(0) // it may have waited for the approval
	return a.settings.nexus.snapshot(ctx)
}

var errOriginsAccess = fmt.Errorf("%w: seeing the approved Nexus servers needs settings:read or policy:operate, and changing them policy:operate, from a policy rule for all projects", domain.ErrPermissionDenied)

func originsAccess(err error) error {
	if errors.Is(err, domain.ErrPermissionDenied) {
		return errOriginsAccess
	}
	return err
}

func (a *runtimeSettingsAPI) handleGetOrigins(w http.ResponseWriter, r *http.Request) {
	out, err := a.getOrigins(r.Context())
	if err != nil {
		writeRuntimeSettingsErr(w, err)
		return
	}
	writeProvisioning(w, http.StatusOK, out)
}

func (a *runtimeSettingsAPI) handlePatchOrigins(w http.ResponseWriter, r *http.Request) {
	out, err := a.patchOrigins(r.Context(), func() ([]byte, error) {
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
	case errors.Is(err, errOriginsAccess):
		status, code, detail = http.StatusForbidden, "permission_denied", err.Error()
	case errors.Is(err, domain.ErrPermissionDenied):
		status, code = http.StatusForbidden, "permission_denied"
		detail = "reading the runtime settings needs settings:read, and changing them settings:write too, from a policy rule for all projects; policy:operate includes both"
	case errors.Is(err, domain.ErrStaleRevision), errors.Is(err, domain.ErrNotFound):
		status, code, detail = http.StatusConflict, "stale_revision", domain.ErrStaleRevision.Error()
	case errors.Is(err, domain.ErrUntrustedOrigin):
		status, code, detail = http.StatusUnprocessableEntity, "untrusted_origin", err.Error()+"; somebody with policy:operate can approve it"
	case errors.Is(err, domain.ErrSettingInUse):
		status, code, detail = http.StatusUnprocessableEntity, "in_use", err.Error()
	case errors.Is(err, domain.ErrRuntimeUnavailable):
		status, code, detail = http.StatusServiceUnavailable, "unavailable", "Flow is busy starting work; try again"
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
