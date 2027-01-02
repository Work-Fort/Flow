// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"errors"
	"net/http"

	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/encoding/protojson"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

var advisoryUnknownStatus = map[string]int{
	workflow.AdvisoryProvenanceUnknown: http.StatusConflict,
	workflow.AdvisoriesUnavailable:     http.StatusServiceUnavailable,
}

// registerTemplateAdvisoriesRoute serves GET /v1/templates/{id}/advisories: a
// workfort.armory.v1.AdvisoryFeed with the advisories that affect the template. Not
// knowing is a problem with a code, never an empty feed.
func registerTemplateAdvisoriesRoute(mux *http.ServeMux, advisories workflow.TemplateAdvisories, authz *AuthzService) {
	mux.HandleFunc("GET /v1/templates/{id}/advisories", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if err := authz.Authorize(ctx, "template:read", policy.ProjectRef{}); err != nil {
			writeDomainError(w, err)
			return
		}
		t, err := advisories.Store.GetTemplate(ctx, templateIDOf(ctx, advisories.Store, r.PathValue("id")))
		if err != nil {
			writeDomainError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		feed, err := advisories.Of(ctx, t.ID)
		if unknown := (*workflow.AdvisoryUnknown)(nil); errors.As(err, &unknown) {
			writeAdvisoryUnknown(w, unknown)
			return
		}
		var body []byte
		if err == nil {
			// The contract of the feed wants an empty list written, too.
			body, err = protojson.MarshalOptions{UseProtoNames: true, EmitDefaultValues: true}.Marshal(feed)
		}
		if err != nil {
			log.Error("template advisories", "template", t.ID, "err", err)
			writeProblem(w, http.StatusInternalServerError, "the advisories could not be read")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
}

func writeAdvisoryUnknown(w http.ResponseWriter, e *workflow.AdvisoryUnknown) {
	status := advisoryUnknownStatus[e.Code]
	b, err := wire.Marshal(&commonv1.Problem{Title: http.StatusText(status), Status: int32(status), Detail: e.Detail, Code: e.Code}) //nolint:gosec // an HTTP status
	if err != nil {
		writeProblem(w, status, e.Code)
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}
