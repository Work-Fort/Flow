// SPDX-License-Identifier: Apache-2.0
package pylon

import (
	"context"
	"fmt"
	"net/http"

	pylonv1 "github.com/Work-Fort/Proto/gen/go/workfort/pylon/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
)

var _ domain.CatalogSources = (*Origins)(nil)

// CatalogSources returns the catalogs that the fort approves now. An empty list is a
// valid answer: nothing is approved.
func (o *Origins) CatalogSources(ctx context.Context) ([]domain.CatalogSource, error) {
	const path = "/api/catalog-sources"
	status, _, body, err := o.client.GetWithStatus(ctx, path, o.header)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%w: pylon GET %s answered %d", domain.ErrRuntimeUnavailable, path, status)
	}
	var list pylonv1.ListCatalogSourcesResponse
	if err := wire.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("%w: decode pylon's catalog sources: %w", domain.ErrRuntimeUnavailable, err)
	}
	out := make([]domain.CatalogSource, 0, len(list.GetCatalogSources()))
	for _, s := range list.GetCatalogSources() {
		out = append(out, domain.CatalogSource{ID: s.GetId(), Name: s.GetName(), URL: s.GetUrl()})
	}
	return out, nil
}
