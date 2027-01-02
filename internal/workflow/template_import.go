// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/charmbracelet/log"
	"golang.org/x/mod/semver"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow/bundle"
)

// Reasons why an import is refused (template_import.proto).
const (
	ImportInvalidRequest     = "invalid_request"
	ImportSourceNotApproved  = "source_not_approved"
	ImportEntryNotFound      = "entry_not_found"
	ImportEntryMismatch      = "entry_digest_mismatch"
	ImportBundleMismatch     = "bundle_digest_mismatch"
	ImportInstallsPaused     = "installs_paused"
	ImportKeyTaken           = "key_taken"
	ImportInvalidBundle      = "invalid_bundle"
	ImportUnsupportedVersion = "unsupported_flow_version"
	ImportSourceUnavailable  = "source_unavailable"
)

// ImportRefused is why a published workflow wasn't imported.
type ImportRefused struct {
	Code   string
	Detail string
	// Problems of the workflow, for ImportInvalidBundle.
	Problems []bundle.Problem
}

func (e *ImportRefused) Error() string { return e.Code + ": " + e.Detail }

func refuseImport(code, format string, args ...any) error {
	return &ImportRefused{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// TemplateImporter creates templates from the workflows in approved catalogs.
type TemplateImporter struct {
	Store domain.Store
	// Sources are the approved catalogs; nil without Pylon, and then nothing can be
	// imported.
	Sources    domain.CatalogSources
	Catalog    domain.WorkflowCatalog
	Evaluators domain.Evaluators
	// Version is Flow's own. One that is no semantic version, as in a development
	// build, counts as new enough.
	Version string
}

// ImportResult is what an import did, or what a dry run would do.
type ImportResult struct {
	// Import has the provenance, without ImportedAt for a dry run.
	Import  domain.TemplateImport
	Summary *flowv1.TemplateImportSummary
	// Template is nil for a dry run.
	Template *domain.WorkflowTemplate
	// Key is the one that the template has or would get.
	Key string
	// Created: this call created the template. KeyTaken: see the contract.
	Created, KeyTaken bool
}

// Import checks the published workflow that req names and, unless it is a dry run,
// creates one inert template from it. It reads the approved catalogs, the entry and the
// workflow again on every call. A refusal is an *ImportRefused.
func (i TemplateImporter) Import(ctx context.Context, req *flowv1.ImportTemplateRequest) (*ImportResult, error) {
	if err := checkImportRequest(req); err != nil {
		return nil, err
	}
	src, err := i.source(ctx, req.GetSourceId())
	if err != nil {
		return nil, err
	}
	imp, b, err := i.published(ctx, src, req)
	if err != nil {
		return nil, err
	}
	if problems := (bundle.Checker{Evaluators: i.Evaluators}).Check(b); len(problems) > 0 {
		return nil, &ImportRefused{Code: ImportInvalidBundle, Detail: "the workflow breaks the rules for portable workflows", Problems: problems}
	}
	if imp.Kept, err = bundle.Kept(b); err != nil {
		return nil, err
	}
	if imp.Key = b.GetKey(); req.KeyOverride != nil {
		imp.Key = req.GetKeyOverride()
	}
	res := &ImportResult{Import: *imp, Summary: bundle.Summary(b), Key: imp.Key}
	if found, err := i.same(ctx, res, req.GetDryRun()); err != nil || found {
		return res, err
	}
	if req.GetDryRun() {
		_, err := i.Store.GetTemplateByKey(ctx, imp.Key)
		if res.KeyTaken = err == nil; err != nil && !errors.Is(err, domain.ErrNotFound) {
			return nil, err
		}
		return res, nil
	}
	t := bundle.Template(b, newID)
	t.Key = imp.Key
	switch err := i.Store.ImportTemplate(ctx, t, &res.Import); {
	case errors.Is(err, domain.ErrAlreadyExists):
		// Either another template has the key, or the same import ran at the same time.
		if found, err := i.same(ctx, res, false); err != nil || found {
			return res, err
		}
		return nil, refuseImport(ImportKeyTaken, "a template with the key %q exists; choose another one with key_override", imp.Key)
	case err != nil:
		return nil, err
	}
	if res.Template, err = i.Store.GetTemplate(ctx, t.ID); err != nil {
		return nil, err
	}
	res.Created = true
	return res, nil
}

// same looks for the template that the same import created before, and puts it in res.
func (i TemplateImporter) same(ctx context.Context, res *ImportResult, dryRun bool) (bool, error) {
	imp, err := i.Store.FindTemplateImport(ctx, res.Import.SourceID, res.Import.EntryID, res.Import.EntryDigest, res.Import.Key)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	t, err := i.Store.GetTemplate(ctx, imp.TemplateID)
	if errors.Is(err, domain.ErrNotFound) { // deleted since
		return false, nil
	}
	if err != nil {
		return false, err
	}
	res.Key = t.Key
	if !dryRun {
		res.Import, res.Template = *imp, t
	}
	return true, nil
}

func checkImportRequest(req *flowv1.ImportTemplateRequest) error {
	for name, v := range map[string]string{"source_id": req.GetSourceId(), "entry_id": req.GetEntryId()} {
		if strings.TrimSpace(v) == "" || len(v) > 200 || v == "." || v == ".." || strings.ContainsFunc(v, func(r rune) bool { return !unicode.IsGraphic(r) }) {
			return refuseImport(ImportInvalidRequest, "%s is missing or malformed", name)
		}
	}
	if !bundle.ValidDigest(req.GetExpectedDigest()) {
		return refuseImport(ImportInvalidRequest, "expected_digest must be sha256: and 64 lowercase hex characters")
	}
	if req.ExpectedBundleDigest != nil && !bundle.ValidDigest(req.GetExpectedBundleDigest()) {
		return refuseImport(ImportInvalidRequest, "expected_bundle_digest must be sha256: and 64 lowercase hex characters")
	}
	if req.KeyOverride != nil {
		if err := domain.ValidateKey(req.GetKeyOverride()); err != nil {
			return refuseImport(ImportInvalidRequest, "key_override: %v", err)
		}
	}
	return nil
}

func (i TemplateImporter) source(ctx context.Context, id string) (domain.CatalogSource, error) {
	if i.Sources == nil || i.Catalog == nil {
		return domain.CatalogSource{}, refuseImport(ImportSourceUnavailable, "Flow has no Pylon that says which catalogs are approved")
	}
	list, err := i.Sources.CatalogSources(ctx)
	if err != nil {
		log.Warn("approved catalogs not read", "err", err)
		return domain.CatalogSource{}, refuseImport(ImportSourceUnavailable, "Pylon didn't say which catalogs are approved")
	}
	for _, s := range list {
		if s.ID == id {
			return s, nil
		}
	}
	return domain.CatalogSource{}, refuseImport(ImportSourceNotApproved, "the catalog %q is not one that this fort approves", id)
}

// published reads the entry and its workflow as they are published now, and checks both
// against what the caller looked at.
func (i TemplateImporter) published(ctx context.Context, src domain.CatalogSource, req *flowv1.ImportTemplateRequest) (*domain.TemplateImport, *flowv1.WorkflowBundle, error) {
	unavailable := func(what string, err error) error {
		log.Warn("catalog not usable", "source", src.ID, "entry", req.GetEntryId(), "problem", what, "err", err)
		return refuseImport(ImportSourceUnavailable, "the catalog %s", what)
	}
	raw, err := i.Catalog.Entry(ctx, src.URL, req.GetEntryId())
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil, refuseImport(ImportEntryNotFound, "the catalog doesn't publish the workflow %q, or no longer does", req.GetEntryId())
	}
	if err != nil {
		return nil, nil, unavailable("didn't give the workflow's entry", err)
	}
	entry, err := bundle.DecodeEntry(raw)
	if err != nil {
		return nil, nil, unavailable("gave an entry that Flow can't read", err)
	}
	if entry.GetId() != req.GetEntryId() {
		return nil, nil, unavailable("answered with another workflow", nil)
	}
	entryDigest, err := bundle.EntryDigest(entry)
	if err != nil {
		return nil, nil, unavailable("gave an entry that Flow can't read", err)
	}
	if entryDigest != entry.GetEntryDigest() || entryDigest != req.GetExpectedDigest() {
		return nil, nil, refuseImport(ImportEntryMismatch, "the published entry is not the one that was reviewed; look at it again")
	}
	// The catalog's answer of this moment counts, not what the caller saw. It ends with a
	// fixed version or a waiver. What was imported before stays as it is.
	if scan := entry.GetSecurityScan(); scan.GetInstallsPaused() {
		if id := scan.GetAdvisoryId(); id != "" {
			return nil, nil, refuseImport(ImportInstallsPaused, "the catalog paused new installs of this workflow because of a security problem: %q", id)
		}
		return nil, nil, refuseImport(ImportInstallsPaused, "the catalog paused new installs of this workflow because of a security problem")
	}
	if min := entry.GetMinFlowVersion(); !i.supports(min) {
		return nil, nil, refuseImport(ImportUnsupportedVersion, "the workflow needs Flow %s or newer", min)
	}
	size := int64(entry.GetBundleSizeBytes())
	if size < 1 || size > bundle.MaxBytes || !bundle.ValidDigest(entry.GetBundleDigest()) {
		return nil, nil, unavailable("gave an entry without a usable size or digest of the workflow", nil)
	}
	if req.ExpectedBundleDigest != nil && req.GetExpectedBundleDigest() != entry.GetBundleDigest() {
		return nil, nil, refuseImport(ImportBundleMismatch, "the published workflow is not the one that was reviewed; look at it again")
	}
	file, err := i.Catalog.Bundle(ctx, src.URL, entry.GetBundleUrl(), size)
	if err != nil {
		return nil, nil, unavailable("didn't give the workflow", err)
	}
	if int64(len(file)) != size || bundle.Digest(file) != entry.GetBundleDigest() {
		return nil, nil, refuseImport(ImportBundleMismatch, "the workflow is not the one that its entry names")
	}
	b, err := bundle.Decode(file)
	if err != nil {
		refused := &ImportRefused{Code: ImportInvalidBundle, Detail: "the file is not a portable workflow"}
		if p := (bundle.Problem{}); errors.As(err, &p) {
			refused.Problems = []bundle.Problem{p}
		}
		return nil, nil, refused
	}
	return &domain.TemplateImport{
		SourceID: src.ID, SourceName: src.Name, EntryID: entry.GetId(), EntryLabel: entry.GetLabel(), EntryVersion: entry.GetVersion(),
		EntryDigest: entryDigest, BundleDigest: entry.GetBundleDigest(),
	}, b, nil
}

// supports reports whether this Flow is at least min. Of its own version only the
// release counts, as "v1.2.0-3-gabc" comes after v1.2.0.
func (i TemplateImporter) supports(min string) bool {
	if min == "" {
		return true
	}
	v := func(s string) string { return "v" + strings.TrimPrefix(strings.TrimSpace(s), "v") }
	if !semver.IsValid(v(min)) {
		return false
	}
	own := v(i.Version)
	if !semver.IsValid(own) {
		return true
	}
	own = strings.TrimSuffix(strings.TrimSuffix(own, semver.Build(own)), semver.Prerelease(own))
	return semver.Compare(own, v(min)) >= 0
}
