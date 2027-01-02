// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"encoding/json"
	"time"
)

// AdvisoryFeed is what Flow knows of the security advisories of one catalog.
type AdvisoryFeed struct {
	SourceID string
	// URL is the catalog's address that ETag is from.
	URL  string
	ETag string
	// Feed is a JSON workfort.armory.v1.AdvisoryFeed.
	Feed json.RawMessage
	// CheckedAt is when the catalog last said that this is its feed.
	CheckedAt time.Time
}

// TemplateAdvisoryStore keeps the advisories of catalogs and which of them were
// reported for which template.
type TemplateAdvisoryStore interface {
	// GetTemplateImport returns where the template was imported from, or ErrNotFound
	// if Flow doesn't know.
	GetTemplateImport(ctx context.Context, templateID string) (*TemplateImport, error)
	// ListTemplateImports returns the provenance of every imported template, without
	// Kept.
	ListTemplateImports(ctx context.Context) ([]*TemplateImport, error)
	// GetAdvisoryFeed returns the stored feed of a catalog, or ErrNotFound if none was
	// ever read.
	GetAdvisoryFeed(ctx context.Context, sourceID string) (*AdvisoryFeed, error)
	// SaveAdvisoryFeed stores f in place of the catalog's last one.
	SaveAdvisoryFeed(ctx context.Context, f *AdvisoryFeed) error
	// ReportTemplateAdvisory records event once for each advisory and template. It
	// reports whether this call did, and not an earlier one.
	ReportTemplateAdvisory(ctx context.Context, templateID, advisoryID string, event *AuditEvent) (bool, error)
}
