// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"encoding/json"
	"time"
)

// TemplateImport says which published workflow a template was created from. The
// digests name the exact bytes that Flow checked.
type TemplateImport struct {
	TemplateID   string
	SourceID     string
	SourceName   string
	EntryID      string
	EntryLabel   string
	EntryVersion string
	EntryDigest  string
	BundleDigest string
	// Key is the key that the import asked for. The template may have another by now.
	Key string
	// Kept is what the workflow has beyond the template, which nothing runs: its
	// slots and suggested rules, as a JSON workfort.flow.v1.WorkflowBundle.
	Kept       json.RawMessage
	ImportedAt time.Time
}

// TemplateImportStore keeps the provenance of imported templates.
type TemplateImportStore interface {
	// ImportTemplate creates t and its provenance in one transaction, and sets
	// imp.TemplateID. It never changes a template: a key that is in use, or the
	// same import made before, is ErrAlreadyExists.
	ImportTemplate(ctx context.Context, t *WorkflowTemplate, imp *TemplateImport) error
	// FindTemplateImport returns the import with this source, entry, entry digest
	// and key whose template still exists, or ErrNotFound.
	FindTemplateImport(ctx context.Context, sourceID, entryID, entryDigest, key string) (*TemplateImport, error)
	// GetTemplateImport returns where a template came from, or ErrNotFound for one
	// that wasn't imported.
	GetTemplateImport(ctx context.Context, templateID string) (*TemplateImport, error)
}

// CatalogSource is a catalog that the fort approves.
type CatalogSource struct {
	ID   string
	Name string
	URL  string
}

// CatalogSources reads the approved catalogs, anew on every call.
type CatalogSources interface {
	CatalogSources(ctx context.Context) ([]CatalogSource, error)
}

// WorkflowCatalog reads published workflows from a catalog, without credentials,
// caches or redirects.
type WorkflowCatalog interface {
	// Entry returns the JSON of the entry as it is published now, or ErrNotFound.
	Entry(ctx context.Context, catalogURL, entryID string) ([]byte, error)
	// Bundle returns the bytes at bundleURL, as the entry gives it. It reads at most
	// one byte more than max, so that a longer file is noticed.
	Bundle(ctx context.Context, catalogURL, bundleURL string, max int64) ([]byte, error)
	// Advisories returns the JSON of the catalog's whole advisory feed and its ETag, or
	// no body if the feed still has the ETag etag. A catalog without one is ErrNotFound.
	Advisories(ctx context.Context, catalogURL, etag string) (body []byte, newETag string, err error)
}

// Parts of a share draft, each with the Proto message that its body is.
const (
	ShareListing = "listing" // workfort.armory.v1.CatalogWorkflow
	ShareTexts   = "texts"   // workfort.flow.v1.ExportTemplateRequest
	ShareNames   = "names"   // workfort.flow.v1.ExportTemplateRequest
)

// ShareDraftStore keeps what a person entered to share a template, so that it is still
// there when they come back. Principals are as for UserPreferenceStore.
type ShareDraftStore interface {
	// GetShareDraft returns one part as JSON, or ErrNotFound.
	GetShareDraft(ctx context.Context, principal, templateID, part string) (json.RawMessage, error)
	// PutShareDraft stores one part. A template that doesn't exist is ErrNotFound.
	PutShareDraft(ctx context.Context, principal, templateID, part string, body json.RawMessage) error
}
