// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/wiremap"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// maxPeerIntakeBody has room for the longest valid submission, escaped.
const maxPeerIntakeBody = 256 << 10

var (
	errUnauthenticated = errors.New("sign in first")
	errPeerRequest     = fmt.Errorf("%w: the request is not valid", domain.ErrValidation)
)

// peerIntakeAPI serves workfort.flow.v1/peer_intake.proto: what other forts hand
// over, and what this fort decides about it.
type peerIntakeAPI struct {
	store domain.Store
	svc   *workflow.Service
	authz *AuthzService
}

func registerPeerIntakeRoutes(mux *http.ServeMux, store domain.Store, svc *workflow.Service, authz *AuthzService) {
	a := peerIntakeAPI{store: store, svc: svc, authz: authz}
	mux.HandleFunc("POST /v1/instances/{id}/peer-intake", a.submit)
	mux.HandleFunc("GET /v1/instances/{id}/peer-intake/{handoff_id}", a.receipt)
	mux.HandleFunc("GET /v1/instances/{id}/peer-intakes", a.list)
	mux.HandleFunc("POST /v1/instances/{id}/peer-intakes/{intake_id}/accept", a.accept)
	mux.HandleFunc("POST /v1/instances/{id}/peer-intakes/{intake_id}/decline", a.decline)
}

// peer checks the caller of the routes for peers, on every request: the policy
// has to name peer:intake for them, and the instance has to list them.
func (a peerIntakeAPI) peer(r *http.Request) (instanceID, sender string, peer *workflow.PeerMapping, err error) {
	ctx := r.Context()
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok || id.Subject == "" {
		return "", "", nil, errUnauthenticated
	}
	instanceID = instanceIDOf(ctx, a.store, r.PathValue("id"))
	if err := a.authz.authorizeStrict(ctx, id, policy.CapPeerIntake, a.authz.ResolveInstanceProject(ctx, instanceID)); err != nil {
		return "", "", nil, err
	}
	peer, err = a.svc.PeerOf(ctx, instanceID, id.Subject)
	return instanceID, id.Subject, peer, err
}

// local checks the caller of the routes for this fort. A peer of any instance is
// refused, whatever else the policy gives it.
func (a peerIntakeAPI) local(r *http.Request, capabilities ...string) (instanceID string, err error) {
	ctx := r.Context()
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok || id.Subject == "" {
		return "", errUnauthenticated
	}
	names := []string{id.Subject}
	for _, n := range []string{id.Username, id.CanonicalName()} {
		if n != "" {
			names = append(names, n)
		}
	}
	if isPeer, err := a.svc.IsPeer(ctx, names...); err != nil {
		return "", err
	} else if isPeer {
		return "", fmt.Errorf("%w: a peer has no local rights", domain.ErrPermissionDenied)
	}
	instanceID = instanceIDOf(ctx, a.store, r.PathValue("id"))
	for _, c := range capabilities {
		if err := a.authz.Authorize(ctx, c, a.authz.ResolveInstanceProject(ctx, instanceID)); err != nil {
			return "", err
		}
	}
	return instanceID, nil
}

// readPeerIntake decodes a body strictly: an unknown or repeated member is refused.
func readPeerIntake(w http.ResponseWriter, r *http.Request, m proto.Message) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPeerIntakeBody))
	if err == nil {
		err = protojson.Unmarshal(body, m)
	}
	if err != nil {
		return errPeerRequest
	}
	return nil
}

func (a peerIntakeAPI) submit(w http.ResponseWriter, r *http.Request) {
	instanceID, sender, peer, err := a.peer(r)
	if err != nil {
		writePeerIntakeErr(w, err)
		return
	}
	var req flowv1.SubmitPeerIntakeRequest
	if err := readPeerIntake(w, r, &req); err != nil {
		writePeerIntakeErr(w, err)
		return
	}
	in, created, err := a.svc.SubmitPeerIntake(r.Context(), instanceID, sender, peer, wiremap.PeerSubmissionFromProto(&req))
	if err != nil {
		writePeerIntakeErr(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeProvisioning(w, status, wiremap.PeerIntakeReceiptToProto(in))
}

func (a peerIntakeAPI) receipt(w http.ResponseWriter, r *http.Request) {
	instanceID, sender, peer, err := a.peer(r)
	if err != nil {
		writePeerIntakeErr(w, err)
		return
	}
	in, err := a.svc.PeerIntakeReceipt(r.Context(), instanceID, sender, peer, r.PathValue("handoff_id"))
	if err != nil {
		writePeerIntakeErr(w, err)
		return
	}
	writeProvisioning(w, http.StatusOK, wiremap.PeerIntakeReceiptToProto(in))
}

// peerIntakeCursor names the last intake of a page of one list.
func peerIntakeCursor(f domain.PeerIntakeFilter, seq int64) string {
	return base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%s|%d|%d", f.InstanceID, f.State, seq))
}

func (a peerIntakeAPI) list(w http.ResponseWriter, r *http.Request) {
	instanceID, err := a.local(r, policy.CapWorkItemRead)
	if err != nil {
		writePeerIntakeErr(w, err)
		return
	}
	f, size, err := peerIntakeQuery(r, instanceID)
	if err != nil {
		writePeerIntakeErr(w, err)
		return
	}
	f.Limit = size + 1
	list, err := a.svc.ListPeerIntakes(r.Context(), f)
	if err != nil {
		writePeerIntakeErr(w, err)
		return
	}
	out := &flowv1.ListPeerIntakesResponse{}
	if len(list) > size {
		list = list[:size]
		out.NextPageToken = peerIntakeCursor(f, list[size-1].Seq)
	}
	for _, in := range list {
		out.Intakes = append(out.Intakes, wiremap.PeerIntakeToProto(in))
	}
	writeProvisioning(w, http.StatusOK, out)
}

func peerIntakeQuery(r *http.Request, instanceID string) (f domain.PeerIntakeFilter, size int, err error) {
	q := r.URL.Query()
	f = domain.PeerIntakeFilter{InstanceID: instanceID}
	if q.Has("state") {
		state, ok := flowv1.PeerIntakeState_value[q.Get("state")]
		if !ok {
			return f, 0, errPeerRequest
		}
		f.State = domain.PeerIntakeState(state)
	}
	if v := q.Get("page_size"); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n < 0 {
			return f, 0, errPeerRequest
		}
		size = int(n)
	}
	if size == 0 {
		size = 50
	}
	size = min(size, 200)
	if token := q.Get("page_token"); token != "" {
		raw, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil {
			return f, 0, errPeerRequest
		}
		seq, err := strconv.ParseInt(string(raw[strings.LastIndexByte(string(raw), '|')+1:]), 10, 64)
		if err != nil || seq < 1 || peerIntakeCursor(f, seq) != token {
			return f, 0, errPeerRequest
		}
		f.BeforeSeq = seq
	}
	return f, size, nil
}

// decision checks the rights to decide, and returns the intake to decide.
func (a peerIntakeAPI) decision(r *http.Request) (*domain.PeerIntake, workflow.PeerDecision, error) {
	ctx := r.Context()
	instanceID, err := a.local(r, policy.CapWorkItemRead, policy.CapWorkItemWrite)
	if err != nil {
		return nil, workflow.PeerDecision{}, err
	}
	in, err := a.store.GetPeerIntake(ctx, instanceID, r.PathValue("intake_id"))
	if err != nil {
		return nil, workflow.PeerDecision{}, err
	}
	by := approverOf(ctx, a.svc)
	return in, workflow.PeerDecision{InstanceID: in.InstanceID, IntakeID: in.ID, By: by.Principal, Kind: by.Kind}, nil
}

func (a peerIntakeAPI) accept(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	in, d, err := a.decision(r)
	if err == nil && in.Submission.Kind == domain.PeerIntakeFixOffer {
		err = a.authz.Authorize(ctx, policy.CapWorkItemTransition, a.authz.ResolveInstanceProject(ctx, in.InstanceID))
	}
	var req flowv1.AcceptPeerIntakeRequest
	if err == nil {
		err = readPeerIntake(w, r, &req)
	}
	if err != nil {
		writePeerIntakeErr(w, err)
		return
	}
	d.ImportID, d.Priority, d.MilestoneID, d.Bucket = req.GetImportId(), domain.Priority(req.GetPriority()), req.GetMilestoneId(), domain.Bucket(req.GetBucket())
	d.CheckMilestone = func(ctx context.Context) error {
		if err := checkNewItemMilestone(ctx, a.store, a.authz, in.InstanceID, req.GetMilestoneId()); err != nil {
			return errPeerRequest // doesn't tell which milestones there are
		}
		return nil
	}
	in, item, err := a.svc.AcceptPeerIntake(ctx, d)
	if err != nil {
		writePeerIntakeErr(w, err)
		return
	}
	out := &flowv1.AcceptPeerIntakeResponse{Intake: wiremap.PeerIntakeToProto(in)}
	if item != nil {
		if out.WorkItem, err = wiremap.WorkItemToProto(item); err != nil {
			writePeerIntakeErr(w, err)
			return
		}
	}
	writeProvisioning(w, http.StatusOK, out)
}

func (a peerIntakeAPI) decline(w http.ResponseWriter, r *http.Request) {
	_, d, err := a.decision(r)
	var req flowv1.DeclinePeerIntakeRequest
	if err == nil {
		err = readPeerIntake(w, r, &req)
	}
	if err != nil {
		writePeerIntakeErr(w, err)
		return
	}
	d.PublicNote = req.GetPublicNote()
	in, err := a.svc.DeclinePeerIntake(r.Context(), d)
	if err != nil {
		writePeerIntakeErr(w, err)
		return
	}
	writeProvisioning(w, http.StatusOK, wiremap.PeerIntakeToProto(in))
}

// writePeerIntakeErr answers with a Problem. A peer reads these too, so none says
// more than its code does; the log has the rest.
func writePeerIntakeErr(w http.ResponseWriter, err error) {
	var mismatch *domain.RevisionImportMismatchError
	status, code, detail := http.StatusInternalServerError, "internal", "internal error"
	switch {
	case errors.Is(err, errUnauthenticated):
		status, code, detail = http.StatusUnauthorized, "unauthenticated", errUnauthenticated.Error()
	case errors.Is(err, domain.ErrPermissionDenied):
		status, code, detail = http.StatusForbidden, "permission_denied", "you are not allowed to do this"
	case errors.Is(err, domain.ErrValidation):
		status, code, detail = http.StatusBadRequest, "invalid_request", err.Error()
	case errors.Is(err, domain.ErrPeerIntakeConflict):
		status, code, detail = http.StatusConflict, "idempotency_conflict", domain.ErrPeerIntakeConflict.Error()
	case errors.Is(err, domain.ErrPeerIntakeDecided):
		status, code, detail = http.StatusConflict, "already_decided", domain.ErrPeerIntakeDecided.Error()
	case errors.Is(err, domain.ErrPeerTemplateUnsupported):
		status, code, detail = http.StatusUnprocessableEntity, "template_unsupported", err.Error()
	case errors.Is(err, domain.ErrRevisionImportNotFound):
		status, code, detail = http.StatusUnprocessableEntity, "import_not_found", domain.ErrRevisionImportNotFound.Error()
	case errors.Is(err, domain.ErrRevisionNotQuarantined):
		status, code, detail = http.StatusUnprocessableEntity, "import_not_quarantined", domain.ErrRevisionNotQuarantined.Error()
	case errors.As(err, &mismatch):
		status, code, detail = http.StatusUnprocessableEntity, "import_mismatch", err.Error()
	case errors.Is(err, domain.ErrCombineUnavailable):
		log.Warn("peer intake: combine can't be read", "err", err)
		status, code, detail = http.StatusServiceUnavailable, "combine_unavailable", domain.ErrCombineUnavailable.Error()
	case errors.Is(err, domain.ErrNotFound):
		status, code, detail = http.StatusNotFound, "not_found", "there is no such intake"
	default:
		log.Error("peer intake request failed", "err", err)
	}
	p := &commonv1.Problem{Title: http.StatusText(status), Status: int32(status), Detail: detail, Code: code}
	if mismatch != nil {
		for _, f := range mismatch.Fields {
			p.Errors = append(p.Errors, &commonv1.ProblemError{Location: f, Message: "is not what was offered or configured"})
		}
	}
	writePeerProblem(w, status, p)
}

func writePeerProblem(w http.ResponseWriter, status int, p *commonv1.Problem) {
	body, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(p)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
