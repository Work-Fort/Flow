// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/encoding/protojson"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/schedules"
)

const maxResourceShareBody = 16 << 10

// resourceShareAPI serves POST /v1/resource-share-events.
type resourceShareAPI struct {
	svc   *schedules.Service
	authz *AuthzService
	// principals is Hive's directory, or nil without Hive.
	principals domain.PrincipalDirectory
	// runsWorkers reports whether ephemeral workers run as an agent.
	runsWorkers func(ctx context.Context, agentID string) (bool, error)
}

func registerResourceShareRoutes(mux *http.ServeMux, a resourceShareAPI) {
	mux.HandleFunc("POST /v1/resource-share-events", a.create)
}

// resourceShareSource returns the name of the calling service, which it proved
// with a client certificate or an API key. An OIDC token isn't enough, because
// people and agents may choose names in it.
func resourceShareSource(ctx context.Context) (string, bool) {
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok || id.Username != id.Subject || id.Agent || id.AgentKey || id.External || id.RestrictedScope != "" ||
		id.AuthMethod != "mtls" && id.AuthMethod != "key" {
		return "", false
	}
	return id.Subject, schedules.OwnsResourceKind(id.Subject, "")
}

func (a resourceShareAPI) create(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	source, ok := resourceShareSource(ctx)
	if !ok {
		writeProblem(w, http.StatusForbidden, "only a service that owns shared resources may report them")
		return
	}
	if err := a.authz.Authorize(ctx, policy.CapWakeResourceShare, policy.ProjectRef{}); err != nil {
		writeDomainError(w, err)
		return
	}
	// Unknown fields are refused, so that a prompt or a source_service is never
	// silently ignored.
	var req flowv1.CreateResourceShareEventRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxResourceShareBody))
	if err != nil || protojson.Unmarshal(body, &req) != nil {
		writeProblem(w, http.StatusBadRequest, "request body is not valid")
		return
	}
	e := schedules.ResourceShare{
		ResourceShareKey: domain.ResourceShareKey{
			SourceService: source, ResourceID: req.GetResourceId(), RecipientAgentID: req.GetRecipientAgentId(), Version: req.GetVersion(),
		},
		Action: req.GetAction(), ResourceKind: req.GetResourceKind(), Sharer: req.GetSharer(), Scope: req.GetScope(), OnlineOnly: req.GetOnlineOnly(),
	}
	if at := req.GetExpiresAt(); at != nil {
		if at.CheckValid() != nil {
			writeProblem(w, http.StatusBadRequest, "expires_at is not valid")
			return
		}
		t := at.AsTime()
		e.ExpiresAt = &t
	}
	if err := e.Validate(); err != nil {
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	}
	if !schedules.OwnsResourceKind(source, e.ResourceKind) {
		writeProblem(w, http.StatusForbidden, fmt.Sprintf("%s does not own resources of the kind %s", source, e.ResourceKind))
		return
	}
	if err := a.checkRecipient(ctx, &e); err != nil {
		if errors.Is(err, domain.ErrValidation) {
			writeProblem(w, http.StatusBadRequest, err.Error())
			return
		}
		log.Warn("resource share recipient not checked", "agent", e.RecipientAgentID, "err", err)
		writeProblem(w, http.StatusServiceUnavailable, "the recipient can't be checked now; try again")
		return
	}
	status, wakeID, err := a.svc.ShareResource(ctx, e)
	if err != nil {
		log.Error("resource share event", "source", source, "err", err)
		writeDomainError(w, err)
		return
	}
	writeProto(w, http.StatusOK, &flowv1.CreateResourceShareEventResponse{Status: status, WakeId: wakeID})
}

// checkRecipient refuses a recipient that isn't the canonical ID of an agent, and
// sets e.Ephemeral. A revocation goes on when Hive or the instances can't be
// read: it must cancel a waiting notice, and never starts anything.
func (a resourceShareAPI) checkRecipient(ctx context.Context, e *schedules.ResourceShare) error {
	if strings.HasPrefix(e.RecipientAgentID, domain.ClusterWorkerPrincipalPrefix) || strings.HasPrefix(e.RecipientAgentID, domain.LocalWorkerPrincipalPrefix) {
		e.Ephemeral = true
		return nil
	}
	revoked := e.Action == domain.ResourceRevoked
	if a.principals != nil {
		list, err := a.principals.ListPrincipals(ctx)
		switch {
		case errors.Is(err, domain.ErrNotFound): // a Hive without a directory
		case err != nil && !revoked:
			return err
		case err == nil && !slices.ContainsFunc(list, func(p domain.Principal) bool { return p.Kind == "agent" && p.Principal == e.RecipientAgentID }):
			return fmt.Errorf("%w: recipient_agent_id is not the canonical ID of an agent", domain.ErrValidation)
		}
	}
	if a.runsWorkers == nil {
		return nil
	}
	ephemeral, err := a.runsWorkers(ctx, e.RecipientAgentID)
	if err != nil && !revoked {
		return err
	}
	e.Ephemeral = ephemeral
	return nil
}
