// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	adjutantv1 "github.com/Work-Fort/Proto/gen/go/workfort/adjutant/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
)

// maxHoldBody is how much of a hold request Flow reads.
const maxHoldBody = 64 << 10

// registerHoldRoutes registers the hold endpoints. Their bodies are
// workfort.flow.v1 messages, so they are plain handlers.
func registerHoldRoutes(mux *http.ServeMux, holds *HoldControl) {
	mux.HandleFunc("POST /v1/holds", func(w http.ResponseWriter, r *http.Request) {
		var req flowv1.CreateHoldRequest
		if !readHoldBody(w, r, &req) {
			return
		}
		h, created, err := holds.Create(r.Context(), &req)
		if err != nil {
			answerHoldError(w, err)
			return
		}
		status := http.StatusOK // the target's open hold
		if created {
			status = http.StatusCreated
		}
		writeProto(w, status, h)
	})
	mux.HandleFunc("POST /v1/delegated/holds", func(w http.ResponseWriter, r *http.Request) {
		var req flowv1.CreateDelegatedHoldRequest
		if !readHoldBody(w, r, &req) {
			return
		}
		h, created, err := holds.CreateDelegated(r.Context(), &req)
		if err != nil {
			answerHoldError(w, err)
			return
		}
		status := http.StatusOK // the target's open hold
		if created {
			status = http.StatusCreated
		}
		writeProto(w, status, h)
	})
	mux.HandleFunc("POST /v1/delegated/holds/{id}/release", func(w http.ResponseWriter, r *http.Request) {
		var req flowv1.ReleaseDelegatedHoldRequest
		if !readHoldBody(w, r, &req) {
			return
		}
		h, err := holds.ReleaseDelegated(r.Context(), r.PathValue("id"), &req)
		if err != nil {
			answerHoldError(w, err)
			return
		}
		writeProto(w, http.StatusOK, h)
	})
	mux.HandleFunc("GET /v1/holds/{id}", func(w http.ResponseWriter, r *http.Request) {
		wait, ok := holdWait(w, r)
		if !ok {
			return
		}
		h, err := holds.WaitGet(r.Context(), r.PathValue("id"), wait, r.Header.Get(headerRunnerAttempt))
		if err != nil {
			answerHoldError(w, err)
			return
		}
		writeProto(w, http.StatusOK, h)
	})
	mux.HandleFunc("GET /v1/holds", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("active") != "true" {
			writeProblem(w, http.StatusBadRequest, "only active=true is supported")
			return
		}
		if q.Get("target") == "" {
			writeProblem(w, http.StatusBadRequest, "target=<kind>:<id> is required")
			return
		}
		wait, ok := holdWait(w, r)
		if !ok {
			return
		}
		resp, err := holds.WaitActive(r.Context(), q.Get("target"), wait, r.Header.Get(headerRunnerAttempt))
		if err != nil {
			answerHoldError(w, err)
			return
		}
		writeProto(w, http.StatusOK, resp)
	})
	mux.HandleFunc("POST /v1/holds/{id}/runner-status", func(w http.ResponseWriter, r *http.Request) {
		var st adjutantv1.RunnerControlStatus
		if !readHoldBody(w, r, &st) {
			return
		}
		h, err := holds.RunnerStatus(r.Context(), r.PathValue("id"), &st)
		if err != nil {
			answerHoldError(w, err)
			return
		}
		writeProto(w, http.StatusOK, h)
	})
	mux.HandleFunc("POST /v1/holds/{id}/release", func(w http.ResponseWriter, r *http.Request) {
		var req flowv1.ReleaseHoldRequest
		if !readHoldBody(w, r, &req) {
			return
		}
		h, err := holds.Release(r.Context(), r.PathValue("id"), &req)
		if err != nil {
			answerHoldError(w, err)
			return
		}
		writeProto(w, http.StatusOK, h)
	})
}

// holdWait reads a long-poll's wait: seconds ("30") or a duration ("30s"),
// at most 30 seconds.
func holdWait(w http.ResponseWriter, r *http.Request) (time.Duration, bool) {
	v := strings.TrimSpace(r.URL.Query().Get("wait"))
	if v == "" {
		return 0, true
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		n, nerr := strconv.Atoi(v)
		d, err = time.Duration(n)*time.Second, nerr
	}
	if err != nil || d < 0 || d > maxHoldWait {
		writeProblem(w, http.StatusBadRequest, "wait must be at most 30s")
		return 0, false
	}
	// The server's write timeout is no longer than the longest wait.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d + 15*time.Second))
	return d, true
}

func readHoldBody(w http.ResponseWriter, r *http.Request, m proto.Message) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxHoldBody+1))
	if err != nil || len(body) > maxHoldBody {
		writeProblem(w, http.StatusBadRequest, "request body could not be read")
		return false
	}
	if len(body) == 0 {
		body = []byte("{}")
	}
	if err := wire.Unmarshal(body, m); err != nil {
		writeProblem(w, http.StatusBadRequest, "request body is not a hold request")
		return false
	}
	return true
}

func answerHoldError(w http.ResponseWriter, err error) {
	if c := holdConflictProto(err); c != nil {
		writeProto(w, http.StatusConflict, c)
		return
	}
	switch {
	case errors.Is(err, errHoldCallerUnknown):
		writeProblem(w, http.StatusServiceUnavailable, holdCallerUnknownMsg)
	case errors.Is(err, domain.ErrPermissionDenied):
		writeProblem(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrValidation):
		writeDomainError(w, err)
	default:
		writeProblem(w, http.StatusInternalServerError, "hold request failed")
	}
}
