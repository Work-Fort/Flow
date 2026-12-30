// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

const (
	// setupGrantsContract names the routes below in the service manifest, and
	// setupGrantsPath is where they are served.
	setupGrantsContract = "workfort.common.v1.delegation_opt_in"
	setupGrantsPath     = "/v1/policy/setup-grants"

	defaultSetupGrants = 100
	maxSetupGrants     = 500
)

// setupGrantsAPI lets the policy administrator manage the setup grants for newly
// created teams (workfort/common/v1/delegation_opt_in.proto).
type setupGrantsAPI struct {
	store domain.Store
	authz *AuthzService
}

func registerSetupGrantRoutes(mux *http.ServeMux, store domain.Store, authz *AuthzService) {
	a := &setupGrantsAPI{store: store, authz: authz}
	mux.HandleFunc("GET "+setupGrantsPath+"/rules", a.admin(func(r *http.Request, _ flowauth.Identity) (proto.Message, error) {
		return a.rules(r.Context())
	}))
	mux.HandleFunc("GET "+setupGrantsPath+"/grants", a.admin(func(r *http.Request, _ flowauth.Identity) (proto.Message, error) {
		return a.grants(r)
	}))
	mux.HandleFunc("POST "+setupGrantsPath+"/rules/enable", setupGrantCall(a, a.enable))
	mux.HandleFunc("POST "+setupGrantsPath+"/rules/disable", setupGrantCall(a, a.disable))
	mux.HandleFunc("POST "+setupGrantsPath+"/grants/revoke", setupGrantCall(a, a.revoke))
	mux.HandleFunc("POST "+setupGrantsPath+"/grants/bulk-revoke", setupGrantCall(a, a.bulkRevoke))
}

// admin serves a call of the policy administrator. Not a delegated one, and nobody
// while no policy is active: setup grants are part of the policy.
func (a *setupGrantsAPI) admin(serve func(*http.Request, flowauth.Identity) (proto.Message, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := flowauth.IdentityFromContext(r.Context())
		if !ok || id.Subject == "" || id.External || id.RestrictedScope != "" || !a.authz.PolicyActive() ||
			a.authz.Authorize(r.Context(), policy.CapPolicySuperAdmin, policy.ProjectRef{}) != nil {
			writeProblem(w, http.StatusForbidden, "setup grants need "+policy.CapPolicySuperAdmin)
			return
		}
		out, err := serve(r, id)
		var coded *provisioning.Error
		switch {
		case err == nil:
			w.Header().Set("Cache-Control", "no-store")
			writeProto(w, http.StatusOK, out)
		case errors.As(err, &coded):
			writeProvisioningErr(w, err)
		case errors.Is(err, domain.ErrValidation):
			writeProblem(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, domain.ErrNotFound):
			writeProblem(w, http.StatusNotFound, "no such setup grant was issued")
		default:
			log.Error("setup grants", "route", r.Pattern, "err", err)
			writeProblem(w, http.StatusInternalServerError, "internal error")
		}
	}
}

// setupGrantCall serves a call with a body.
func setupGrantCall[T any, P interface {
	*T
	proto.Message
}](a *setupGrantsAPI, run func(context.Context, flowauth.Identity, P) (proto.Message, error)) http.HandlerFunc {
	return a.admin(func(r *http.Request, id flowauth.Identity) (proto.Message, error) {
		req := P(new(T))
		if err := readProvisioning(nil, r, req); err != nil {
			return nil, badSetupGrant("the request body is not valid")
		}
		return run(r.Context(), id, req)
	})
}

func badSetupGrant(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{domain.ErrValidation}, args...)...)
}

// checkSetupGrantNames accepts only an exact service name and operations of Flow
// that are spelled out.
func checkSetupGrantNames(service string, operations []string) error {
	if service == "" || strings.ContainsAny(service, "*?[] \t\r\n") || strings.HasPrefix(service, "group:") || strings.HasPrefix(service, "team:") {
		return badSetupGrant("service_principal must be the exact name of one service")
	}
	if len(operations) == 0 {
		return badSetupGrant("operations must name at least one operation")
	}
	for i, op := range operations {
		if !slices.Contains(policy.ProvisioningOperations(), op) {
			return badSetupGrant("%q is not an operation that setup grants can give here", op)
		}
		if slices.Contains(operations[:i], op) {
			return badSetupGrant("operation %q is named twice", op)
		}
	}
	return nil
}

func setupGrantActor(id flowauth.Identity) domain.SetupGrantActor {
	by := domain.SetupGrantActor{ID: id.Subject, Username: id.Username, Kind: principalKind(id)}
	if id.AuthMethod == "oidc" {
		by.Issuer = id.Issuer
	}
	return by
}

func setupGrantActorProto(by domain.SetupGrantActor) *commonv1.ActorRef {
	if by == (domain.SetupGrantActor{}) {
		return nil
	}
	out := &commonv1.ActorRef{Id: by.ID, Username: by.Username, Kind: by.Kind}
	if by.Issuer != "" {
		out.Subject, out.Issuer = by.ID, &by.Issuer
	}
	return out
}

func setupGrantRulesProto(rules []domain.SetupGrantRule) []*commonv1.SetupGrantRule {
	var out []*commonv1.SetupGrantRule
	for _, r := range rules {
		out = append(out, &commonv1.SetupGrantRule{
			ServicePrincipal: r.Service, Operation: r.Operation, State: commonv1.SetupGrantRuleState(r.State),
			Cutoff:           &commonv1.SetupGrantCutoff{DirectoryEpoch: r.Cutoff.Epoch, OptInAfterSeq: proto.Uint64(r.Cutoff.Seq), CutoffDigest: r.Cutoff.Digest},
			SuspensionReason: commonv1.SetupGrantSuspensionReason(r.Suspension), Revision: r.Revision,
			UpdatedBy: setupGrantActorProto(r.UpdatedBy), UpdatedAt: timestamppb.New(r.UpdatedAt), ActiveGrantCount: r.ActiveGrants,
		})
	}
	return out
}

func setupGrantProto(g domain.SetupGrant) *commonv1.SetupGrant {
	out := &commonv1.SetupGrant{
		ServicePrincipal: g.Service, Operation: g.Operation, TeamId: g.TeamID, State: commonv1.SetupGrantState(g.State),
		RuleRevision: g.RuleRevision, IssuedAt: timestamppb.New(g.IssuedAt),
	}
	if g.State == domain.SetupGrantRevoked {
		out.RevokedAt, out.RevokedBy = timestamppb.New(g.RevokedAt), setupGrantActorProto(g.RevokedBy)
	}
	return out
}

func (a *setupGrantsAPI) rules(ctx context.Context) (proto.Message, error) {
	rules, revision, err := a.store.ListSetupGrantRules(ctx)
	if err != nil {
		return nil, err
	}
	return &commonv1.ListSetupGrantRulesResponse{Rules: setupGrantRulesProto(rules), Operations: policy.ProvisioningOperations(), Revision: &revision}, nil
}

// setupGrantChange is what the requests to enable and to disable have in common.
type setupGrantChange interface {
	proto.Message
	GetIdempotencyKey() string
	GetServicePrincipal() string
	GetOperations() []string
	GetNote() string
}

// change saves a change of the rules, or answers a repeated one. cutoff is called
// after the checks that need no transaction.
func (a *setupGrantsAPI) change(ctx context.Context, id flowauth.Identity, req setupGrantChange, base *int64, enable bool, resp proto.Message,
	cutoff func() (*domain.SetupGrantCutoff, error), respond func([]*commonv1.SetupGrantRule, int64) proto.Message) (proto.Message, error) {
	if !provisioning.ValidKey(req.GetIdempotencyKey()) {
		return nil, badSetupGrant("idempotency_key must have 1 to %d characters", provisioning.MaxKeyLength)
	}
	if err := checkSetupGrantNames(req.GetServicePrincipal(), req.GetOperations()); err != nil {
		return nil, err
	}
	hash, err := provisioning.Fingerprint(req)
	if err != nil {
		return nil, err
	}
	in := domain.SetupGrantRuleChange{
		Replay:      domain.SetupGrantReplayKey{Issuer: id.Issuer, Subject: id.Subject, Key: req.GetIdempotencyKey()},
		RequestHash: hash, Service: req.GetServicePrincipal(), Operations: req.GetOperations(), BaseRevision: base, Enable: enable,
		By: setupGrantActor(id), At: time.Now(),
		Respond: func(rules []domain.SetupGrantRule, revision int64) (string, error) {
			b, err := wire.Marshal(respond(setupGrantRulesProto(rules), revision))
			return string(b), err
		},
	}
	// A repeated request gets its first answer, also while Hive is down.
	first, answer, err := a.store.GetSetupGrantReplay(ctx, in.Replay)
	switch {
	case err == nil && first != hash:
		err = domain.ErrProvisioningKeyUsed
	case errors.Is(err, domain.ErrNotFound):
		if in.Cutoff, err = cutoff(); err != nil {
			return nil, err
		}
		event := domain.AuditEventSetupGrantsDisabled
		if enable {
			event = domain.AuditEventSetupGrantsEnabled
		}
		in.Audit = func(revision int64) *domain.AuditEvent {
			payload := map[string]any{"by": id.CanonicalName(), "service_principal": in.Service, "operations": in.Operations, "revision": revision, "note": req.GetNote()}
			if in.Cutoff != nil {
				payload["directory_epoch"], payload["opt_in_after_seq"] = in.Cutoff.Epoch, in.Cutoff.Seq
			}
			return setupGrantEvent(event, id.Subject, payload)
		}
		answer, _, err = a.store.ChangeSetupGrantRules(ctx, in)
	}
	switch {
	case errors.Is(err, domain.ErrProvisioningKeyUsed):
		return nil, provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT, "%v", err)
	case errors.Is(err, domain.ErrStaleRevision):
		return nil, staleSetupGrants()
	case err != nil:
		return nil, err
	}
	return resp, wire.Unmarshal([]byte(answer), resp)
}

func staleSetupGrants() error {
	return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE, "the setup grant rules changed, load them again")
}

func (a *setupGrantsAPI) enable(ctx context.Context, id flowauth.Identity, req *commonv1.EnableSetupGrantsRequest) (proto.Message, error) {
	if req.BaseRevision == nil {
		return nil, badSetupGrant("base_revision is required")
	}
	return a.change(ctx, id, req, req.BaseRevision, true, &commonv1.EnableSetupGrantsResponse{}, func() (*domain.SetupGrantCutoff, error) {
		return a.cutoff(ctx, req)
	}, func(rules []*commonv1.SetupGrantRule, revision int64) proto.Message {
		return &commonv1.EnableSetupGrantsResponse{Rules: rules, Revision: revision}
	})
}

// cutoff asks Hive for the end of its team history, unless every operation of req
// is on already. The transaction that saves it checks base_revision again, so the
// rules read here are still the current ones then.
func (a *setupGrantsAPI) cutoff(ctx context.Context, req *commonv1.EnableSetupGrantsRequest) (*domain.SetupGrantCutoff, error) {
	rules, revision, err := a.store.ListSetupGrantRules(ctx)
	if err != nil {
		return nil, err
	}
	if revision != req.GetBaseRevision() {
		return nil, staleSetupGrants()
	}
	if !slices.ContainsFunc(req.GetOperations(), func(op string) bool {
		return !slices.ContainsFunc(rules, func(r domain.SetupGrantRule) bool {
			return r.Service == req.GetServicePrincipal() && r.Operation == op && r.State == domain.SetupGrantRuleEnabled
		})
	}) {
		return nil, nil
	}
	if a.authz.teams == nil {
		return nil, directoryUnreadable(errors.New("no team directory is configured"))
	}
	dir, err := a.authz.readDirectory(ctx, true)
	if err != nil {
		return nil, directoryUnreadable(err)
	}
	if !dir.HasHistory() || dir.Contradictory() {
		return nil, provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE, "Hive doesn't prove yet in which order teams were created")
	}
	return &domain.SetupGrantCutoff{Epoch: dir.Epoch, Seq: *dir.Watermark, Digest: dir.Digest}, nil
}

func (a *setupGrantsAPI) disable(ctx context.Context, id flowauth.Identity, req *commonv1.DisableSetupGrantsRequest) (proto.Message, error) {
	return a.change(ctx, id, req, req.BaseRevision, false, &commonv1.DisableSetupGrantsResponse{}, func() (*domain.SetupGrantCutoff, error) {
		return nil, nil
	}, func(rules []*commonv1.SetupGrantRule, revision int64) proto.Message {
		return &commonv1.DisableSetupGrantsResponse{Rules: rules, Revision: revision}
	})
}

// revocation is what both ways to revoke have in common.
func (a *setupGrantsAPI) revocation(ctx context.Context, id flowauth.Identity, in domain.SetupGrantRevocation, note string) ([]domain.SetupGrantKey, error) {
	in.By, in.At = setupGrantActor(id), time.Now()
	in.Audit = func(revoked []domain.SetupGrantKey) *domain.AuditEvent {
		grants := make([]map[string]string, len(revoked))
		for i, k := range revoked {
			grants[i] = map[string]string{"operation": k.Operation, "team_id": k.TeamID}
		}
		return setupGrantEvent(domain.AuditEventSetupGrantsRevoked, id.Subject, map[string]any{
			"by": id.CanonicalName(), "service_principal": in.Service, "grants": grants, "all_teams": in.AllTeams, "note": note,
		})
	}
	revoked, _, err := a.store.RevokeSetupGrants(ctx, in)
	return revoked, err
}

func (a *setupGrantsAPI) revoke(ctx context.Context, id flowauth.Identity, req *commonv1.RevokeSetupGrantRequest) (proto.Message, error) {
	if err := checkSetupGrantNames(req.GetServicePrincipal(), []string{req.GetOperation()}); err != nil {
		return nil, err
	}
	if !policy.IsTeamID(req.GetTeamId()) {
		return nil, badSetupGrant("team_id must be one Hive team ID")
	}
	key := domain.SetupGrantKey{Service: req.GetServicePrincipal(), Operation: req.GetOperation(), TeamID: req.GetTeamId()}
	if _, err := a.revocation(ctx, id, domain.SetupGrantRevocation{Service: key.Service, Operations: []string{key.Operation}, TeamIDs: []string{key.TeamID}}, req.GetNote()); err != nil {
		return nil, err
	}
	list, err := a.store.ListSetupGrants(ctx, domain.SetupGrantFilter{SetupGrantKey: key, IncludeRevoked: true, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, domain.ErrNotFound
	}
	return &commonv1.RevokeSetupGrantResponse{Grant: setupGrantProto(list[0])}, nil
}

func (a *setupGrantsAPI) bulkRevoke(ctx context.Context, id flowauth.Identity, req *commonv1.BulkRevokeSetupGrantsRequest) (proto.Message, error) {
	if err := checkSetupGrantNames(req.GetServicePrincipal(), req.GetOperations()); err != nil {
		return nil, err
	}
	if req.GetAllTeams() == (len(req.GetTeamIds()) > 0) {
		return nil, badSetupGrant("set either team_ids or all_teams")
	}
	if slices.ContainsFunc(req.GetTeamIds(), func(id string) bool { return !policy.IsTeamID(id) }) {
		return nil, badSetupGrant("team_ids must be Hive team IDs")
	}
	revoked, err := a.revocation(ctx, id, domain.SetupGrantRevocation{
		Service: req.GetServicePrincipal(), Operations: req.GetOperations(), TeamIDs: req.GetTeamIds(), AllTeams: req.GetAllTeams(),
	}, req.GetNote())
	if err != nil {
		return nil, err
	}
	return &commonv1.BulkRevokeSetupGrantsResponse{RevokedCount: uint32(len(revoked))}, nil
}

// grants lists one page. Its fields are those of ListSetupGrantsRequest.
func (a *setupGrantsAPI) grants(r *http.Request) (proto.Message, error) {
	q := r.URL.Query()
	f := domain.SetupGrantFilter{SetupGrantKey: domain.SetupGrantKey{Service: q.Get("service_principal"), Operation: q.Get("operation"), TeamID: q.Get("team_id")}}
	if f.Operation != "" && !slices.Contains(policy.ProvisioningOperations(), f.Operation) {
		return nil, badSetupGrant("%q is not an operation that setup grants can give here", f.Operation)
	}
	var err error
	if v := q.Get("include_revoked"); v != "" {
		if f.IncludeRevoked, err = strconv.ParseBool(v); err != nil {
			return nil, badSetupGrant("include_revoked must be true or false")
		}
	}
	limit := defaultSetupGrants
	if v := q.Get("limit"); v != "" {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return nil, badSetupGrant("limit must be a number")
		}
		if n > 0 {
			limit = int(min(n, maxSetupGrants))
		}
	}
	if v := q.Get("page_token"); v != "" {
		raw, err := base64.RawURLEncoding.DecodeString(v)
		if err != nil || json.Unmarshal(raw, &f.After) != nil || f.After == nil {
			return nil, badSetupGrant("page_token is not valid")
		}
	}
	f.Limit = limit + 1 // one more tells whether there is another page
	list, err := a.store.ListSetupGrants(r.Context(), f)
	if err != nil {
		return nil, err
	}
	out := &commonv1.ListSetupGrantsResponse{}
	if len(list) > limit {
		list = list[:limit]
		raw, err := json.Marshal(list[limit-1].SetupGrantKey)
		if err != nil {
			return nil, err
		}
		out.NextPageToken = base64.RawURLEncoding.EncodeToString(raw)
	}
	for _, g := range list {
		out.Grants = append(out.Grants, setupGrantProto(g))
	}
	return out, nil
}
