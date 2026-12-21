// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// TraceCapabilityHeader carries a worker's append capability. It is accepted
// nowhere else, and is never logged, stored or returned.
const TraceCapabilityHeader = "X-Flow-Trace-Capability"

// maxTraceBody is how much of an append request Flow reads.
const maxTraceBody = 2 << 20

// registerWorkerTraceRoutes registers the worker trace endpoints. Their bodies
// are workfort.flow.v1 messages (see Proto's wire package), so they are plain
// handlers rather than Huma operations.
func registerWorkerTraceRoutes(mux *http.ServeMux, svc *workflow.Service, authz *AuthzService) {
	mux.Handle("POST /v1/items/{id}/traces", handleTraceAppend(svc))
	mux.Handle("GET /v1/items/{id}/traces", handleTraceList(svc, authz))
}

func writeProto(w http.ResponseWriter, status int, m proto.Message) {
	b, err := wire.Marshal(m)
	if err != nil {
		writeProblem(w, http.StatusInternalServerError, "response could not be encoded")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// handleTraceAppend: the caller is authorized before the body is read, and
// every answer that is not a success or a typed rejection is the same 403 or a
// problem without event content.
func handleTraceAppend(svc *workflow.Service) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		att, err := svc.AuthorizeTraceAppend(ctx, r.PathValue("id"), r.Header.Get(TraceCapabilityHeader), callerIDs(ctx))
		if err != nil {
			writeProblem(w, http.StatusForbidden, "forbidden")
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxTraceBody+1))
		if err != nil {
			writeProblem(w, http.StatusBadRequest, "request body could not be read")
			return
		}
		if len(body) > maxTraceBody {
			answerTraceError(w, svc.AppendWorkerTraceTooLarge(ctx, att))
			return
		}
		var req flowv1.AppendWorkerTraceRequest
		if err := wire.Unmarshal(body, &req); err != nil {
			writeProblem(w, http.StatusBadRequest, "request body is not an AppendWorkerTraceRequest") // the parser's text may quote the body
			return
		}
		resp, err := svc.AppendWorkerTrace(ctx, att, &req)
		if err != nil {
			answerTraceError(w, err)
			return
		}
		writeProto(w, http.StatusOK, resp)
	})
}

func answerTraceError(w http.ResponseWriter, err error) {
	var appendErr *workflow.TraceAppendError
	var large *workflow.TraceTooLargeError
	switch {
	case errors.As(err, &appendErr):
		writeProto(w, http.StatusConflict, &flowv1.WorkerTraceAppendError{
			Code: appendErr.Code, Message: appendErr.Error(), AcceptedThroughSeq: appendErr.AcceptedSeq,
		})
	case errors.As(err, &large):
		writeProto(w, http.StatusRequestEntityTooLarge, &flowv1.AppendWorkerTraceResponse{AcceptedThroughSeq: large.AcceptedSeq})
	case errors.Is(err, workflow.ErrTraceForbidden):
		writeProblem(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, workflow.ErrTraceBadRequest):
		writeProblem(w, http.StatusBadRequest, err.Error())
	default:
		writeProblem(w, http.StatusInternalServerError, "worker trace not stored")
	}
}

func handleTraceList(svc *workflow.Service, authz *AuthzService) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, id := r.Context(), r.PathValue("id")
		// A restricted read: without an active policy nobody may do it.
		if authz == nil || !authz.PolicyActive() {
			writeProblem(w, http.StatusForbidden, "forbidden")
			return
		}
		if !authz.AuthorizeHTTP(w, r, policy.CapWorkerTraceRead, authz.ResolveWorkItemProject(ctx, id)) {
			return
		}
		q := r.URL.Query()
		req := &flowv1.ListWorkerTraceRequest{AttemptId: q.Get("attempt_id"), PageToken: q.Get("page_token")}
		if v := q.Get("page_size"); v != "" {
			n, err := strconv.ParseInt(v, 10, 32)
			if err != nil || n < 0 {
				writeProblem(w, http.StatusBadRequest, "page_size must be a number")
				return
			}
			req.PageSize = int32(n)
		}
		reader := ""
		if ids := callerIDs(ctx); len(ids) > 0 {
			reader = ids[0]
		}
		resp, err := svc.ListWorkerTrace(ctx, id, reader, req)
		if err != nil {
			if errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrValidation) {
				writeDomainError(w, err)
				return
			}
			writeProblem(w, http.StatusInternalServerError, "worker trace could not be read")
			return
		}
		writeProto(w, http.StatusOK, resp)
	})
}
