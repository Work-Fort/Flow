// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"
	"net/http"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/wiremap"
)

func registerUsageRoutes(mux *http.ServeMux, store domain.UsageStore, authz *AuthzService) {
	mux.Handle("GET /v1/usage/activity", handleUsageActivity(store, authz))
}

// handleUsageActivity answers with ranges only. An error is never answered with
// a range, so that the caller can't take unknown for zero.
func handleUsageActivity(store domain.UsageStore, authz *AuthzService) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Without an active policy nobody may read it.
		if authz == nil || !authz.PolicyActive() {
			writeProblem(w, http.StatusForbidden, "forbidden")
			return
		}
		if !authz.AuthorizeHTTP(w, r, policy.CapUsageRead, policy.ProjectRef{}) {
			return
		}
		req, err := usageActivityRequest(r)
		if err != nil {
			writeProblem(w, http.StatusBadRequest, err.Error())
			return
		}
		counts, err := store.CountUsage(r.Context(), req.GetWindowStart().AsTime(), req.GetWindowEnd().AsTime())
		if err != nil {
			log.Error("read usage", "err", err)
			writeProblem(w, http.StatusInternalServerError, "usage could not be read")
			return
		}
		writeProto(w, http.StatusOK, wiremap.UsageToProto(counts))
	})
}

func usageActivityRequest(r *http.Request) (*flowv1.GetFlowUsageActivityRequest, error) {
	q := r.URL.Query()
	var window [2]time.Time
	for i, name := range []string{"window_start", "window_end"} {
		t, err := time.Parse(time.RFC3339, q.Get(name))
		if err != nil {
			return nil, fmt.Errorf("%s must be an RFC 3339 time", name)
		}
		window[i] = t
	}
	if !window[0].Before(window[1]) {
		return nil, fmt.Errorf("window_start must be before window_end")
	}
	return &flowv1.GetFlowUsageActivityRequest{
		WindowStart: timestamppb.New(window[0]), WindowEnd: timestamppb.New(window[1]),
	}, nil
}
