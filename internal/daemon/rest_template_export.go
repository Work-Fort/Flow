// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/proto"

	armoryv1 "github.com/Work-Fort/Proto/gen/go/workfort/armory/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	pylonv1 "github.com/Work-Fort/Proto/gen/go/workfort/pylon/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
	"github.com/Work-Fort/Flow/internal/workflow/bundle"
)

// maxShareBody is room for every text of a workflow twice, and some more.
const maxShareBody = 4 * bundle.MaxBytes

// templateSharing serves what the page to share a template needs. None of it reads a work
// item, sends anything to a catalog or takes a credential for one.
type templateSharing struct {
	store   domain.Store
	checker bundle.Checker
	svc     *workflow.Service
	sources domain.CatalogSources // nil without Pylon
	authz   *AuthzService
}

func registerTemplateSharingRoutes(mux *http.ServeMux, s templateSharing) {
	mux.HandleFunc("POST /v1/templates/{id}/export", s.export)
	mux.HandleFunc("GET /v1/templates/{id}/share/{part}", s.getDraft)
	mux.HandleFunc("PUT /v1/templates/{id}/share/{part}", s.putDraft)
	mux.HandleFunc("GET /v1/catalog-sources", s.catalogSources)
}

// template answers for a caller who may not share, and for a template that isn't there.
func (s templateSharing) template(w http.ResponseWriter, r *http.Request) *domain.WorkflowTemplate {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if err := s.authz.Authorize(ctx, "template:write", policy.ProjectRef{}); err != nil {
		writeDomainError(w, err)
		return nil
	}
	err := s.authz.Authorize(ctx, "template:read", policy.ProjectRef{})
	var t *domain.WorkflowTemplate
	if err == nil {
		t, err = s.store.GetTemplate(ctx, templateIDOf(ctx, s.store, r.PathValue("id")))
	}
	switch {
	case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrPermissionDenied):
		writeShareRefused(w, http.StatusNotFound, "template_not_found", "there is no such template that you can read", nil)
		return nil
	case err != nil:
		writeDomainError(w, err)
		return nil
	}
	return t
}

// export is POST /v1/templates/{id}/export (workfort.flow.v1.ExportTemplateRequest).
func (s templateSharing) export(w http.ResponseWriter, r *http.Request) {
	t := s.template(w, r)
	if t == nil {
		return
	}
	ctx := r.Context()
	invalid := func(detail string, problems []bundle.Problem) {
		writeShareRefused(w, http.StatusUnprocessableEntity, "invalid_request", detail, problems)
	}
	var req flowv1.ExportTemplateRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxShareBody))
	switch {
	case err != nil || !strictJSON(body, &req):
		invalid("the body is not a valid export request, or has a field that it can't have", nil)
		return
	case req.InstanceId != nil && req.GetInstanceId() == "":
		invalid("instance_id is empty", []bundle.Problem{{Location: "instance_id", Message: "is empty"}})
		return
	case req.InstanceId == nil && req.GetIncludeStarterRules():
		invalid("include_starter_rules needs instance_id", []bundle.Problem{{Location: "instance_id", Message: "is missing"}})
		return
	}
	share := bundle.Share{Template: t, IncludeRules: req.GetIncludeStarterRules(), Replacements: req.GetReplacements(), Principals: s.principals(ctx)}
	if req.InstanceId != nil {
		share.Instance, err = s.store.GetInstance(ctx, instanceIDOf(ctx, s.store, req.GetInstanceId()))
		if err == nil {
			err = s.authz.Authorize(ctx, "instance:read", s.authz.ResolveInstanceProject(ctx, share.Instance.ID))
		}
		switch {
		case errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrPermissionDenied), err == nil && share.Instance.TemplateID != t.ID:
			writeShareRefused(w, http.StatusNotFound, "instance_not_found", "there is no such board of this template that you can read", nil)
			return
		case err != nil:
			writeDomainError(w, err)
			return
		}
	}
	out, err := s.checker.Share(share)
	var bad *bundle.Invalid
	var misfits *bundle.Misfits
	switch {
	case errors.As(err, &misfits):
		invalid("the changes to the text don't fit", misfits.Problems)
	case errors.As(err, &bad):
		problems := make([]bundle.Problem, len(bad.Problems))
		for i, p := range bad.Problems { // its messages could quote the template
			problems[i] = bundle.Problem{Location: p.Location, Message: "can't be in a shared workflow"}
		}
		writeShareRefused(w, http.StatusUnprocessableEntity, "invalid_bundle", "the template can't be a shared workflow", problems)
	case err != nil:
		log.Error("template export", "template", t.ID, "err", err)
		writeProblem(w, http.StatusInternalServerError, "the workflow could not be exported")
	default:
		writeProto(w, http.StatusOK, out)
	}
}

// principals are the people and agents of the fort, as far as they are known now.
func (s templateSharing) principals(ctx context.Context) []domain.Principal {
	dir := s.svc.Principals()
	if dir == nil {
		return nil
	}
	list, err := dir.ListPrincipals(ctx)
	if err != nil {
		log.Warn("template export without the names of people and agents", "err", err)
	}
	return list
}

// shareDraft returns an empty message for a part of a draft, or nil.
func shareDraft(part string) proto.Message {
	switch part {
	case domain.ShareListing:
		return &armoryv1.CatalogWorkflow{}
	case domain.ShareTexts, domain.ShareNames:
		return &flowv1.ExportTemplateRequest{}
	}
	return nil
}

// getDraft is GET /v1/templates/{id}/share/{part}: what the caller entered, or an empty
// message.
func (s templateSharing) getDraft(w http.ResponseWriter, r *http.Request) {
	part := r.PathValue("part")
	t := s.template(w, r)
	if t == nil {
		return
	}
	m := shareDraft(part)
	if m == nil {
		writeProblem(w, http.StatusNotFound, "there is no such part of a draft")
		return
	}
	body, err := s.store.GetShareDraft(r.Context(), preferencePrincipal(r.Context()), t.ID, part)
	if err == nil {
		err = wire.Unmarshal(body, m)
	}
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		log.Error("read share draft", "template", t.ID, "part", part, "err", err)
		writeProblem(w, http.StatusInternalServerError, "the draft could not be read")
		return
	}
	writeProto(w, http.StatusOK, m)
}

// putDraft is PUT /v1/templates/{id}/share/{part}. It keeps what the caller entered as it
// is: only an export checks whether it fits.
func (s templateSharing) putDraft(w http.ResponseWriter, r *http.Request) {
	part := r.PathValue("part")
	t := s.template(w, r)
	if t == nil {
		return
	}
	m := shareDraft(part)
	if m == nil {
		writeProblem(w, http.StatusNotFound, "there is no such part of a draft")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxShareBody))
	if err != nil || !strictJSON(body, m) {
		writeProblem(w, http.StatusUnprocessableEntity, "the body is not a valid "+part+" of a draft")
		return
	}
	stored, err := wire.Marshal(m)
	if err == nil {
		err = s.store.PutShareDraft(r.Context(), preferencePrincipal(r.Context()), t.ID, part, stored)
	}
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeProto(w, http.StatusOK, m)
}

// catalogSources is GET /v1/catalog-sources: the catalogs that the fort approves, as Pylon
// says now. The browser of the person who shares needs the address of one.
func (s templateSharing) catalogSources(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := s.authz.Authorize(r.Context(), "template:write", policy.ProjectRef{}); err != nil {
		writeDomainError(w, err)
		return
	}
	out := &pylonv1.ListCatalogSourcesResponse{}
	if s.sources != nil {
		list, err := s.sources.CatalogSources(r.Context())
		if err != nil {
			log.Warn("approved catalogs not read", "err", err)
			writeProblem(w, http.StatusBadGateway, "Pylon didn't say which catalogs are approved")
			return
		}
		for _, c := range list {
			out.CatalogSources = append(out.CatalogSources, &pylonv1.CatalogSource{Id: c.ID, Name: c.Name, Url: c.URL})
		}
	}
	writeProto(w, http.StatusOK, out)
}

func writeShareRefused(w http.ResponseWriter, status int, code, detail string, problems []bundle.Problem) {
	p := &commonv1.Problem{Title: http.StatusText(status), Status: int32(status), Detail: detail, Code: code} //nolint:gosec // an HTTP status
	for _, x := range problems {
		p.Errors = append(p.Errors, &commonv1.ProblemError{Message: x.Message, Location: x.Location})
	}
	writeProblemProto(w, status, p)
}
