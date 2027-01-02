// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
	"github.com/Work-Fort/Flow/internal/workflow/bundle"
)

const maxTemplateImportBody = 16 << 10

var importStatus = map[string]int{
	workflow.ImportInvalidRequest:     http.StatusUnprocessableEntity,
	workflow.ImportSourceNotApproved:  http.StatusNotFound,
	workflow.ImportEntryNotFound:      http.StatusNotFound,
	workflow.ImportEntryMismatch:      http.StatusConflict,
	workflow.ImportBundleMismatch:     http.StatusConflict,
	workflow.ImportInstallsPaused:     http.StatusConflict,
	workflow.ImportKeyTaken:           http.StatusConflict,
	workflow.ImportInvalidBundle:      http.StatusUnprocessableEntity,
	workflow.ImportUnsupportedVersion: http.StatusUnprocessableEntity,
	workflow.ImportSourceUnavailable:  http.StatusBadGateway,
}

// registerTemplateImportRoute serves POST /v1/templates/import
// (workfort.flow.v1.ImportTemplateRequest).
func registerTemplateImportRoute(mux *http.ServeMux, importer workflow.TemplateImporter, authz *AuthzService) {
	mux.HandleFunc("POST /v1/templates/import", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if err := authz.Authorize(ctx, "template:write", policy.ProjectRef{}); err != nil {
			writeDomainError(w, err)
			return
		}
		var req flowv1.ImportTemplateRequest
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTemplateImportBody))
		if err != nil || !strictJSON(body, &req) {
			writeImportRefused(w, &workflow.ImportRefused{Code: workflow.ImportInvalidRequest, Detail: "the body is not a valid import request, or has a field that it can't have"})
			return
		}
		res, err := importer.Import(ctx, &req)
		if err != nil {
			var refused *workflow.ImportRefused
			if errors.As(err, &refused) {
				writeImportRefused(w, refused)
				return
			}
			log.Error("template import", "err", err)
			writeProblem(w, http.StatusInternalServerError, "the workflow could not be imported")
			return
		}
		out, err := importResponse(res)
		if err != nil {
			log.Error("template import", "err", err)
			writeProblem(w, http.StatusInternalServerError, "the answer could not be written")
			return
		}
		status := http.StatusOK
		if res.Created {
			status = http.StatusCreated
			recordTemplateImport(ctx, importer.Store, res)
		}
		writeProto(w, status, out)
	})
}

// strictJSON decodes body into m. Unlike wire.Unmarshal it refuses a key that m doesn't
// have, a repeated one and one that isn't in snake_case.
func strictJSON(body []byte, m proto.Message) bool {
	var keys map[string]json.RawMessage
	if protojson.Unmarshal(body, m) != nil || json.Unmarshal(body, &keys) != nil {
		return false
	}
	for k := range keys {
		if m.ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name(k)) == nil {
			return false
		}
	}
	return true
}

func writeImportRefused(w http.ResponseWriter, e *workflow.ImportRefused) {
	status := importStatus[e.Code]
	p := &commonv1.Problem{Title: http.StatusText(status), Status: int32(status), Detail: e.Detail, Code: e.Code} //nolint:gosec // an HTTP status
	for _, x := range e.Problems {
		p.Errors = append(p.Errors, &commonv1.ProblemError{Message: x.Message, Location: x.Location})
	}
	writeProblemProto(w, status, p)
}

func writeProblemProto(w http.ResponseWriter, status int, p *commonv1.Problem) {
	b, err := wire.Marshal(p)
	if err != nil { // such as text that isn't UTF-8
		writeProblem(w, status, p.GetCode())
		return
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// recordTemplateImport writes who added which published workflow to the audit log.
func recordTemplateImport(ctx context.Context, store domain.Store, res *workflow.ImportResult) {
	raw, err := json.Marshal(map[string]any{
		"template_id": res.Template.ID, "template_key": res.Template.Key, "source_id": res.Import.SourceID, "entry_id": res.Import.EntryID,
		"entry_version": res.Import.EntryVersion, "entry_digest": res.Import.EntryDigest, "bundle_digest": res.Import.BundleDigest,
	})
	if err == nil {
		actor := resolveActorFromContext(ctx, "")
		err = store.RecordAuditEvent(context.WithoutCancel(ctx), &domain.AuditEvent{Type: domain.AuditEventTemplateImported, AgentID: actor, AgentName: actor, Payload: raw})
	}
	if err != nil {
		log.Error("record audit event", "event", domain.AuditEventTemplateImported, "err", err)
	}
}

func importResponse(res *workflow.ImportResult) (*flowv1.ImportTemplateResponse, error) {
	imp := res.Import
	out := &flowv1.ImportTemplateResponse{
		EntryDigest: imp.EntryDigest, BundleDigest: imp.BundleDigest, Summary: res.Summary, TemplateKey: res.Key, KeyTaken: res.KeyTaken,
		Provenance: &flowv1.TemplateProvenance{
			SourceId: imp.SourceID, SourceName: imp.SourceName, EntryId: imp.EntryID, EntryLabel: imp.EntryLabel, EntryVersion: imp.EntryVersion,
			EntryDigest: imp.EntryDigest, BundleDigest: imp.BundleDigest,
		},
	}
	if res.Template == nil {
		return out, nil
	}
	out.Provenance.ImportedAt = timestamppb.New(imp.ImportedAt)
	detail, err := templateDetail(res.Template)
	out.Template = detail
	return out, err
}

// addTemplateSetup adds what an imported template leaves to choose.
func addTemplateSetup(ctx context.Context, store domain.Store, t *domain.WorkflowTemplate, out *templateDetailResponse) error {
	if !t.Imported {
		return nil
	}
	imp, err := store.GetTemplateImport(ctx, t.ID)
	if err != nil {
		return err
	}
	slots, rules, err := bundle.Setup(imp.Kept)
	if err != nil {
		return err
	}
	for _, s := range slots {
		out.Slots = append(out.Slots, templateSlotResponse{Key: s.Key, Kind: s.Kind, Label: s.Label, Description: s.Description, Optional: s.Optional})
	}
	out.StarterRules = rules
	return nil
}

// templateDetail is the answer of GET /v1/templates/{id} as its message, which doesn't
// have everything that the answer has.
func templateDetail(t *domain.WorkflowTemplate) (*flowv1.WorkflowTemplateDetail, error) {
	raw, err := json.Marshal(templateToResponse(t))
	if err != nil {
		return nil, err
	}
	var out flowv1.WorkflowTemplateDetail
	return &out, wire.Unmarshal(raw, &out)
}
