// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Proto/wire"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/notifications"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

// newProvisioningEngine returns the engine that sets up projects. Each service
// is called as Flow itself; one that isn't configured is unavailable in plans.
func newProvisioningEngine(cfg ServerConfig, hive svcclient.Config, authz *AuthzService, part provisioning.FlowPart, hub *notifications.Hub) *provisioning.Engine {
	callers := provisioning.HTTPCaller{}
	for name, c := range map[string]svcclient.Config{
		provisioning.ServiceHive:    hive,
		provisioning.ServiceCombine: cfg.CombineAPI,
		provisioning.ServiceSharkfin: {
			BaseURL: cfg.Sharkfin.BaseURL, Token: cfg.Sharkfin.APIKey, ClientCert: cfg.Sharkfin.ClientCertFile, ClientKey: cfg.Sharkfin.ClientKeyFile, CACert: cfg.Sharkfin.CACertFile,
		},
	} {
		if c.BaseURL == "" {
			continue
		}
		c.Name = name
		client, err := svcclient.New(c)
		if err != nil {
			log.Warn("project setup can't use a service", "service", name, "err", err)
			continue
		}
		callers[name] = client
	}
	return provisioning.New(provisioning.Config{
		Store: cfg.Store, Services: callers, Flow: part, Authorize: authz.AuthorizeProvisioningActor, NewID: NewID,
		CheckBoard: func(ctx context.Context, id string) error {
			_, err := cfg.Store.GetTemplate(ctx, templateIDOf(ctx, cfg.Store, id))
			return err
		},
		Publish: func(run *domain.ProvisioningRun, ev *flowv1.ProjectProvisioningProgressEvent) {
			frame, err := wire.Marshal(ev)
			if err != nil {
				log.Error("encode provisioning event", "run", run.ID, "err", err)
				return
			}
			owner := *run
			hub.Publish(&domain.Notification{Kind: notifications.KindProvisioning, Provisioning: &domain.ProvisioningProgress{Run: &owner, Frame: frame}})
		},
	})
}

// registerProvisioningRoutes serves the runs of the person who is signed in
// (workfort.flow.v1/project_provisioning.proto).
func registerProvisioningRoutes(mux *http.ServeMux, e *provisioning.Engine) {
	const runs = "/v1/project-provisionings"
	who := func(w http.ResponseWriter, r *http.Request) (provisioning.Person, bool) {
		id, err := signedInPerson(r.Context())
		if err != nil {
			writeProvisioningErr(w, err)
			return provisioning.Person{}, false
		}
		return personOf(id), true
	}
	createdStatus := func(created bool) int {
		if created {
			return http.StatusCreated
		}
		return http.StatusOK
	}

	mux.HandleFunc("POST /v1/project-plans", func(w http.ResponseWriter, r *http.Request) {
		var req flowv1.PlanProjectRequest
		p, ok := who(w, r)
		if !ok {
			return
		}
		err := readProvisioning(w, r, &req)
		if err == nil {
			var resp *flowv1.PlanProjectResponse
			if resp, err = e.Plan(r.Context(), p, &req); err == nil {
				writeProvisioning(w, http.StatusCreated, resp)
				return
			}
		}
		writeProvisioningErr(w, err)
	})
	mux.HandleFunc("POST "+runs, func(w http.ResponseWriter, r *http.Request) {
		var req flowv1.StartProjectProvisioningRequest
		p, ok := who(w, r)
		if !ok {
			return
		}
		err := readProvisioning(w, r, &req)
		if err == nil {
			run, created, startErr := e.Start(r.Context(), p, &req)
			if err = startErr; err == nil {
				writeProvisioning(w, createdStatus(created), &flowv1.StartProjectProvisioningResponse{Run: run})
				return
			}
		}
		writeProvisioningErr(w, err)
	})
	mux.HandleFunc("GET "+runs, func(w http.ResponseWriter, r *http.Request) {
		p, ok := who(w, r)
		if !ok {
			return
		}
		req, err := listProvisioningsQuery(r)
		if err == nil {
			var resp *flowv1.ListProjectProvisioningsResponse
			if resp, err = e.List(r.Context(), p, req); err == nil {
				writeProvisioning(w, http.StatusOK, resp)
				return
			}
		}
		writeProvisioningErr(w, err)
	})
	mux.HandleFunc("GET "+runs+"/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := who(w, r)
		if !ok {
			return
		}
		run, err := e.Get(r.Context(), p, r.PathValue("run_id"))
		if err != nil {
			writeProvisioningErr(w, err)
			return
		}
		writeProvisioning(w, http.StatusOK, &flowv1.GetProjectProvisioningResponse{Run: run})
	})
	mux.HandleFunc("POST "+runs+"/{run_id}/steps/{step_id}/retry", func(w http.ResponseWriter, r *http.Request) {
		var req flowv1.RetryProjectStepRequest
		p, ok := who(w, r)
		if !ok {
			return
		}
		err := readProvisioning(w, r, &req)
		if err == nil {
			run, retryErr := e.Retry(r.Context(), p, r.PathValue("run_id"), r.PathValue("step_id"), &req)
			if err = retryErr; err == nil {
				writeProvisioning(w, http.StatusOK, &flowv1.RetryProjectStepResponse{Run: run})
				return
			}
		}
		writeProvisioningErr(w, err)
	})
	mux.HandleFunc("POST "+runs+"/{run_id}/steps/{step_id}/confirmation", func(w http.ResponseWriter, r *http.Request) {
		var req flowv1.RefreshProjectStepConfirmationRequest
		p, ok := who(w, r)
		if !ok {
			return
		}
		err := readProvisioning(w, r, &req)
		if err == nil {
			c, created, refreshErr := e.RefreshConfirmation(r.Context(), p, r.PathValue("run_id"), r.PathValue("step_id"), &req)
			if err = refreshErr; err == nil {
				writeProvisioning(w, createdStatus(created), &flowv1.RefreshProjectStepConfirmationResponse{Confirmation: c})
				return
			}
		}
		writeProvisioningErr(w, err)
	})
	mux.HandleFunc("POST "+runs+"/{run_id}/steps/{step_id}/confirm", func(w http.ResponseWriter, r *http.Request) {
		var req flowv1.ConfirmProjectStepRequest
		p, ok := who(w, r)
		if !ok {
			return
		}
		err := readProvisioning(w, r, &req)
		if err == nil {
			run, confirmErr := e.Confirm(r.Context(), p, r.PathValue("run_id"), r.PathValue("step_id"), &req)
			if err = confirmErr; err == nil {
				writeProvisioning(w, http.StatusOK, &flowv1.ConfirmProjectStepResponse{Run: run})
				return
			}
		}
		writeProvisioningErr(w, err)
	})
	mux.HandleFunc("POST "+runs+"/{run_id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		var req flowv1.CancelProjectProvisioningRequest
		p, ok := who(w, r)
		if !ok {
			return
		}
		err := readProvisioning(w, r, &req)
		if err == nil {
			run, cancelErr := e.Cancel(r.Context(), p, r.PathValue("run_id"), &req)
			if err = cancelErr; err == nil {
				writeProvisioning(w, http.StatusOK, &flowv1.CancelProjectProvisioningResponse{Run: run})
				return
			}
		}
		writeProvisioningErr(w, err)
	})
}

func personOf(id flowauth.Identity) provisioning.Person {
	return provisioning.Person{Issuer: id.Issuer, Subject: id.Subject}
}

func listProvisioningsQuery(r *http.Request) (*flowv1.ListProjectProvisioningsRequest, error) {
	q := r.URL.Query()
	req := &flowv1.ListProjectProvisioningsRequest{PageToken: q.Get("page_token")}
	if v := q.Get("page_size"); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("%w: page_size is not a number", domain.ErrValidation)
		}
		req.PageSize = int32(n)
	}
	if v := q.Get("active_only"); v != "" {
		only, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("%w: active_only must be true or false", domain.ErrValidation)
		}
		req.ActiveOnly = only
	}
	return req, nil
}
