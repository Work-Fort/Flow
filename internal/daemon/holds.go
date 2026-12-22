// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	adjutantv1 "github.com/Work-Fort/Proto/gen/go/workfort/adjutant/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// Caller kinds of a hold's actor and delegate.
const (
	holdKindUser    = "user"
	holdKindAgent   = "agent"
	holdKindService = "service"
)

// errHoldForbidden is every refused hold request.
var errHoldForbidden = fmt.Errorf("%w: forbidden", domain.ErrPermissionDenied)

// errHoldCallerUnknown refuses a key caller to hold or release while Flow
// cannot yet tell a person from an agent (Hive's agent list never loaded).
var errHoldCallerUnknown = errors.New(holdCallerUnknownMsg)

const holdCallerUnknownMsg = "Flow can't check yet whether this caller is a person; try again"

// HoldControl authorizes and runs hold requests for REST and MCP. Holding and
// releasing are for people only: agents and services are always refused,
// whatever the policy grants them, unless a service with
// agent_control:delegate acts for a person who may do it.
type HoldControl struct {
	svc   *workflow.Service
	authz *AuthzService
	names *reservedNames // agents and services; may be nil
}

// NewHoldControl returns a HoldControl. names may be nil.
func NewHoldControl(svc *workflow.Service, authz *AuthzService, names *reservedNames) *HoldControl {
	return &HoldControl{svc: svc, authz: authz, names: names}
}

// callerKind classifies an authenticated caller.
func (c *HoldControl) callerKind(ctx context.Context, id flowauth.Identity) string {
	if id.AuthMethod == "mtls" {
		return holdKindService
	}
	if c.names != nil {
		for _, n := range []string{id.Username, id.Subject} {
			if containsFold(c.names.services, strings.TrimSpace(n)) {
				return holdKindService
			}
		}
	}
	if id.Agent || c.reserved(ctx, id.Username) || c.reserved(ctx, id.Subject) {
		return holdKindAgent
	}
	return holdKindUser
}

// personKnown reports whether a caller classified as a person is surely one.
// OIDC says so itself; any other caller (an API key under a plain name) is a
// person only once Hive's agent list has loaded at least once.
func (c *HoldControl) personKnown(ctx context.Context, id flowauth.Identity) bool {
	if id.AuthMethod == "oidc" {
		return true
	}
	return c.names.agentsLoaded(ctx)
}

func (c *HoldControl) reserved(ctx context.Context, name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	if strings.HasPrefix(name, "bot_") || strings.HasPrefix(name, "system:") {
		return true
	}
	if c.svc != nil {
		// Workers can never hold or release, whatever Hive says. When the
		// instances can't be read, nobody counts as a person.
		workers, err := c.svc.WorkerNames(ctx)
		if err != nil || containsFold(workers, name) {
			return true
		}
	}
	return c.names != nil && c.names.isReserved(ctx, name)
}

func (c *HoldControl) authorize(ctx context.Context, capability string, target policy.ProjectRef) error {
	if c.authz == nil {
		return nil
	}
	return c.authz.Authorize(ctx, capability, target)
}

// targetProject is the project a hold target belongs to: a worker's work
// item's project, nothing for a persistent agent.
func (c *HoldControl) targetProject(ctx context.Context, kind, id string) policy.ProjectRef {
	if kind == domain.HoldTargetWorker && c.authz != nil {
		return c.authz.ResolveWorkItemProject(ctx, strings.TrimPrefix(id, "wkr_"))
	}
	return policy.ProjectRef{}
}

func holdActorOf(id flowauth.Identity, kind string) domain.HoldActor {
	return domain.HoldActor{ID: id.Subject, Username: id.CanonicalName(), Kind: kind, Subject: id.Subject}
}

// actors decides who acts on a hold of target for capability: the caller
// when they are a person, or the person a delegate service names in ref.
// The actor's own permission is always checked.
func (c *HoldControl) actors(ctx context.Context, capability, kind, targetID string, ref *commonv1.ActorRef) (actor, delegate domain.HoldActor, err error) {
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok || strings.TrimSpace(id.CanonicalName()) == "" {
		return actor, delegate, errHoldForbidden
	}
	target := c.targetProject(ctx, kind, targetID)
	callerKind := c.callerKind(ctx, id)
	// A target never holds or releases itself, whatever else it may do.
	if kind == domain.HoldTargetAgent && (strings.EqualFold(id.Username, targetID) || strings.EqualFold(id.Subject, targetID)) {
		return actor, delegate, errHoldForbidden
	}
	named := ref != nil && (strings.TrimSpace(ref.GetUsername()) != "" || strings.TrimSpace(ref.GetSubject()) != "" || strings.TrimSpace(ref.GetId()) != "")
	if callerKind == holdKindUser {
		if named && !sameActor(id, ref) {
			return actor, delegate, errHoldForbidden // only a delegate names someone else
		}
		if !c.personKnown(ctx, id) {
			return actor, delegate, errHoldCallerUnknown
		}
		if err := c.authorize(ctx, capability, target); err != nil {
			return actor, delegate, err
		}
		return holdActorOf(id, holdKindUser), delegate, nil
	}
	// An agent or service: only as a delegate for a person.
	if !named || c.authz == nil || !c.authz.PolicyActive() {
		return actor, delegate, errHoldForbidden
	}
	if err := c.authorize(ctx, policy.CapAgentControlDelegate, target); err != nil {
		return actor, delegate, err
	}
	if k := strings.TrimSpace(ref.GetKind()); k != "" && !strings.EqualFold(k, holdKindUser) && !strings.EqualFold(k, "person") {
		return actor, delegate, errHoldForbidden
	}
	person := flowauth.Identity{Subject: strings.TrimSpace(cmpOr(ref.GetSubject(), ref.GetId())), Username: strings.TrimSpace(ref.GetUsername())}
	if person.Subject == "" {
		person.Subject = person.Username
	}
	if c.reserved(ctx, person.Username) || c.reserved(ctx, person.Subject) ||
		strings.EqualFold(person.Username, targetID) || strings.EqualFold(person.Subject, targetID) {
		return actor, delegate, errHoldForbidden
	}
	if err := c.authorize(flowauth.ContextWithIdentity(ctx, person), capability, target); err != nil {
		return actor, delegate, err
	}
	return holdActorOf(person, holdKindUser), holdActorOf(id, callerKind), nil
}

func cmpOr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func sameActor(id flowauth.Identity, ref *commonv1.ActorRef) bool {
	for _, n := range []string{ref.GetUsername(), ref.GetSubject(), ref.GetId()} {
		if n = strings.TrimSpace(n); n != "" && n != id.Username && n != id.Subject {
			return false
		}
	}
	return true
}

// Create holds a target. created is false when the target's open hold is
// returned instead.
func (c *HoldControl) Create(ctx context.Context, req *flowv1.CreateHoldRequest) (*flowv1.Hold, bool, error) {
	kind, tid := strings.TrimSpace(req.GetTargetKind()), strings.TrimSpace(req.GetTargetId())
	if err := domain.ValidateHoldTarget(kind, tid); err != nil {
		return nil, false, err
	}
	actor, delegate, err := c.actors(ctx, policy.CapAgentControlHold, kind, tid, req.GetActor())
	if err != nil {
		return nil, false, err
	}
	h, created, err := c.svc.CreateHold(ctx, workflow.CreateHoldInput{
		TargetKind: kind, TargetID: tid, Reason: req.GetReason(), Actor: actor, Delegate: delegate,
	})
	if err != nil {
		return nil, false, err
	}
	return holdProto(h), created, nil
}

// readTarget checks agent_control:read on a target.
func (c *HoldControl) readTarget(ctx context.Context, kind, id string) error {
	if _, ok := flowauth.IdentityFromContext(ctx); !ok && c.authz != nil && c.authz.PolicyActive() {
		return errHoldForbidden
	}
	return c.authorize(ctx, policy.CapAgentControlRead, c.targetProject(ctx, kind, id))
}

// Get returns a hold by ID.
func (c *HoldControl) Get(ctx context.Context, id string) (*flowv1.Hold, error) {
	h, err := c.svc.GetHold(ctx, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	if err := c.readTarget(ctx, h.TargetKind, h.TargetID); err != nil {
		return nil, err
	}
	return holdProto(h), nil
}

// Active answers whether target ("<kind>:<id>") has an open hold.
func (c *HoldControl) Active(ctx context.Context, target string) (*flowv1.ActiveHoldResponse, error) {
	kind, id, err := domain.ParseHoldTarget(target)
	if err != nil {
		return nil, err
	}
	if err := c.readTarget(ctx, kind, id); err != nil {
		return nil, err
	}
	h, err := c.svc.ActiveHold(ctx, kind, id)
	if err != nil {
		return nil, err
	}
	if h == nil {
		return &flowv1.ActiveHoldResponse{Active: proto.Bool(false)}, nil
	}
	return &flowv1.ActiveHoldResponse{Active: proto.Bool(true), Hold: holdProto(h)}, nil
}

// Release releases a hold. A refused release is a *domain.HoldConflictError.
func (c *HoldControl) Release(ctx context.Context, id string, req *flowv1.ReleaseHoldRequest) (*flowv1.Hold, error) {
	h, err := c.svc.GetHold(ctx, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	actor, delegate, err := c.actors(ctx, policy.CapAgentControlRelease, h.TargetKind, h.TargetID, req.GetActor())
	if err != nil {
		return nil, err
	}
	released, err := c.svc.ReleaseHold(ctx, h.ID, req.GetGeneration(), actor, delegate)
	if err != nil {
		return nil, err
	}
	return holdProto(released), nil
}

// holdConflictProto is the HoldConflict of err, or nil.
func holdConflictProto(err error) *flowv1.HoldConflict {
	var hc *domain.HoldConflictError
	if !errors.As(err, &hc) {
		return nil
	}
	return &flowv1.HoldConflict{Code: hc.Code, Hold: holdProto(hc.Hold)}
}

func actorProto(a domain.HoldActor) *commonv1.ActorRef {
	if a.IsZero() {
		return nil
	}
	return &commonv1.ActorRef{Id: a.ID, Username: a.Username, Kind: a.Kind, Subject: a.Subject}
}

func deliveryProto(d domain.HoldDelivery) *flowv1.HoldDelivery {
	if d.Status == "" {
		return nil
	}
	p := &flowv1.HoldDelivery{Status: d.Status, Detail: d.Detail, VmHoldGeneration: d.VMGeneration}
	if d.UpdatedAt != nil {
		p.UpdatedAt = timestamppb.New(*d.UpdatedAt)
	}
	return p
}

// holdProto converts a stored hold.
func holdProto(h *domain.Hold) *flowv1.Hold {
	if h == nil {
		return nil
	}
	p := &flowv1.Hold{
		HoldId: h.ID, Generation: h.Generation,
		Target: &flowv1.HoldTarget{Kind: h.TargetKind, Id: h.TargetID},
		State:  h.State, Actor: actorProto(h.Actor), Delegate: actorProto(h.Delegate), Reason: h.Reason,
		CreatedAt: timestamppb.New(h.CreatedAt), UpdatedAt: timestamppb.New(h.UpdatedAt),
		ReleasedBy: actorProto(h.ReleasedBy), ReleasedDelegate: actorProto(h.ReleasedDelegate),
		Runner: deliveryProto(h.Runner), Vm: deliveryProto(h.VM), Origin: h.Origin,
	}
	if h.ReleasedAt != nil {
		p.ReleasedAt = timestamppb.New(*h.ReleasedAt)
	}
	return p
}

// maxHoldWait caps a hold long-poll.
const maxHoldWait = 30 * time.Second

// headerRunnerAttempt carries a persistent runner's incarnation on its
// long-polls (#adjutant#1489).
const headerRunnerAttempt = "X-Flow-Runner-Attempt"

// isRunner reports whether the caller is the runner of a hold target.
func (c *HoldControl) isRunner(ctx context.Context, kind, id string) bool {
	who, ok := flowauth.IdentityFromContext(ctx)
	if !ok || c.svc == nil {
		return false
	}
	return c.svc.IsHoldRunner(ctx, kind, id, who.Username, who.Subject, who.CanonicalName())
}

// runnerOrReader allows a target's runner, or a caller with
// agent_control:read. A persistent agent's runner attempt is recorded.
func (c *HoldControl) runnerOrReader(ctx context.Context, kind, id, attempt string) error {
	if c.isRunner(ctx, kind, id) {
		if kind == domain.HoldTargetAgent && attempt != "" {
			if err := c.svc.RecordRunnerIncarnation(ctx, id, attempt); err != nil {
				return err
			}
		}
		return nil
	}
	return c.readTarget(ctx, kind, id)
}

// WaitActive answers whether target has an open hold, waiting up to wait for
// one to open. attempt is the runner's X-Flow-Runner-Attempt.
func (c *HoldControl) WaitActive(ctx context.Context, target string, wait time.Duration, attempt string) (*flowv1.ActiveHoldResponse, error) {
	kind, id, err := domain.ParseHoldTarget(target)
	if err != nil {
		return nil, err
	}
	if err := c.runnerOrReader(ctx, kind, id, attempt); err != nil {
		return nil, err
	}
	h, err := c.svc.WaitActiveHold(ctx, kind, id, min(wait, maxHoldWait))
	if err != nil {
		return nil, err
	}
	if h == nil {
		return &flowv1.ActiveHoldResponse{Active: proto.Bool(false)}, nil
	}
	return &flowv1.ActiveHoldResponse{Active: proto.Bool(true), Hold: holdProto(h)}, nil
}

// WaitGet returns a hold, waiting up to wait for its state to change.
func (c *HoldControl) WaitGet(ctx context.Context, id string, wait time.Duration, attempt string) (*flowv1.Hold, error) {
	h, err := c.svc.GetHold(ctx, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	if err := c.runnerOrReader(ctx, h.TargetKind, h.TargetID, attempt); err != nil {
		return nil, err
	}
	if wait > 0 {
		if h, err = c.svc.WaitHold(ctx, h.ID, min(wait, maxHoldWait)); err != nil {
			return nil, err
		}
	}
	return holdProto(h), nil
}

// attemptKey is an AgentAttempt in domain.HoldAttempt.Key form.
func attemptKey(a *commonv1.AgentAttempt) string {
	if w := a.GetWorker(); w != nil {
		if w.GetSpawnAttemptId() == "" {
			return ""
		}
		return "worker:" + w.GetSpawnAttemptId() + "/" + w.GetVmId()
	}
	if r := a.GetAgent(); r != nil && r.GetIncarnationId() != "" {
		return "agent:" + r.GetIncarnationId()
	}
	return ""
}

// RunnerStatus applies a runner's ack to hold id. Only the target's runner
// may send it, for the hold's generation and the target's current attempt.
func (c *HoldControl) RunnerStatus(ctx context.Context, id string, st *adjutantv1.RunnerControlStatus) (*flowv1.Hold, error) {
	h, err := c.svc.GetHold(ctx, strings.TrimSpace(id))
	if err != nil {
		return nil, err
	}
	if !c.isRunner(ctx, h.TargetKind, h.TargetID) {
		return nil, errHoldForbidden
	}
	if hid := strings.TrimSpace(st.GetHoldId()); hid != "" && hid != h.ID {
		return nil, fmt.Errorf("%w: hold_id does not match the path", domain.ErrValidation)
	}
	updated, err := c.svc.ApplyRunnerAck(ctx, workflow.RunnerAck{
		HoldID: h.ID, Generation: st.GetGeneration(), Attempt: attemptKey(st.GetAttempt()),
		Status: strings.ToLower(strings.TrimSpace(st.GetStatus())), Reason: st.GetReason(), Detail: st.GetDetail(),
	})
	if err != nil {
		return nil, err
	}
	return holdProto(updated), nil
}
