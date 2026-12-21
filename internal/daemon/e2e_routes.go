// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// registerE2ERoutes adds the routes that only the e2e build has: the stand-ins
// for what production does elsewhere (the database policy row) or does not do
// yet (a worker trace capability issuer).
func registerE2ERoutes(mux *http.ServeMux, svc *workflow.Service) {
	mux.HandleFunc("PUT /v1/_e2e/trace-policy/{instance}", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enabled                 bool                `json:"enabled"`
			Repo                    string              `json:"repo"`
			WorkItemID              string              `json:"work_item_id"`
			Images                  []domain.TraceImage `json:"images"`
			MaxBytes                int64               `json:"max_bytes"`
			RetentionDays           int                 `json:"retention_days"`
			IncompleteRetentionDays int                 `json:"incomplete_retention_days"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeProblem(w, http.StatusBadRequest, "bad body")
			return
		}
		err := svc.SetTracePolicy(r.Context(), &domain.WorkerTracePolicy{
			InstanceID: r.PathValue("instance"), Enabled: body.Enabled, Repo: body.Repo, WorkItemID: body.WorkItemID,
			Images: body.Images, MaxBytes: body.MaxBytes, RetentionDays: body.RetentionDays, IncompleteRetentionDays: body.IncompleteRetentionDays,
		})
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/_e2e/items/{id}/trace-capability", func(w http.ResponseWriter, r *http.Request) {
		capability, err := svc.IssueTraceCapability(r.Context(), r.PathValue("id"))
		if err != nil {
			writeProblem(w, http.StatusNotFound, err.Error())
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"capability": capability})
	})
	mux.HandleFunc("POST /v1/_e2e/prune-traces", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Now time.Time `json:"now"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Now.IsZero() {
			body.Now = time.Now()
		}
		n, err := svc.PruneTracesAt(r.Context(), body.Now)
		if err != nil {
			writeProblem(w, http.StatusInternalServerError, err.Error())
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]int{"deleted": n})
	})
}
