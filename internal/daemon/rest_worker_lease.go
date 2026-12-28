// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"errors"
	"net/http"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/types/known/timestamppb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

func registerWorkerLeaseRoutes(mux *http.ServeMux, store domain.WorkerLeaseStore, authz *AuthzService) {
	mux.Handle("GET /v1/worker-attempts/{attempt_id}/lease", handleWorkerLease(store, authz))
}

// handleWorkerLease answers from the store on every call. Only a rule that names
// the capability opens it: not "*", being a bootstrap admin or a missing policy.
func handleWorkerLease(store domain.WorkerLeaseStore, authz *AuthzService) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		id, ok := flowauth.IdentityFromContext(r.Context())
		if !ok || authz == nil || authz.authorizeStrict(r.Context(), id, policy.CapWorkerLeaseRead, policy.ProjectRef{}) != nil {
			writeProblem(w, http.StatusForbidden, "forbidden")
			return
		}
		req := &flowv1.GetWorkerAttemptLeaseRequest{AttemptId: r.PathValue("attempt_id")}
		l, err := store.GetWorkerLease(r.Context(), req.GetAttemptId())
		if errors.Is(err, domain.ErrNotFound) {
			writeProblem(w, http.StatusNotFound, "worker attempt not found")
			return
		}
		if err != nil {
			log.Error("read worker lease", "err", err)
			writeProblem(w, http.StatusInternalServerError, "the lease could not be read")
			return
		}
		writeProto(w, http.StatusOK, workerLeaseToProto(l, time.Now()))
	})
}

// workerLeaseToProto leaves out the end of a lease that isn't active, so that a
// reader that looks only at the end refuses it too.
func workerLeaseToProto(l *domain.WorkerLease, now time.Time) *flowv1.WorkerAttemptLease {
	out := &flowv1.WorkerAttemptLease{
		AttemptId: l.AttemptID, AgentId: l.AgentID, LeaseGeneration: l.Generation, NodeId: l.NodeID, DriveId: l.SecretsDriveID,
	}
	if l.ActiveAt(now) {
		out.Active, out.LeaseExpiresAt = true, timestamppb.New(l.ExpiresAt)
	}
	return out
}
