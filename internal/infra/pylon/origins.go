// SPDX-License-Identifier: Apache-2.0

// Package pylon reads what Flow needs from Pylon beyond the addresses of
// services, which internal/peers looks up with Pylon's own client.
package pylon

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	pylonv1 "github.com/Work-Fort/Proto/gen/go/workfort/pylon/v1"
	"github.com/Work-Fort/Proto/wire"
	pylonclient "github.com/Work-Fort/Pylon/client/go"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// Origins reads the registered ceremony origins from Pylon's authenticated
// GET /api/services, anew on every call.
type Origins struct {
	client *svcclient.Client
	header http.Header
}

// NewOrigins returns a reader for the Pylon of cfg. Without a client certificate
// the token goes in the ApiKey-v1 scheme, as in Pylon's own client.
func NewOrigins(cfg svcclient.Config) (*Origins, error) {
	o := &Origins{header: http.Header{"Cache-Control": {"no-store"}}}
	if cfg.ClientCert == "" && strings.TrimSpace(cfg.Token) != "" {
		o.header.Set("Authorization", "ApiKey-v1 "+strings.TrimSpace(cfg.Token))
	}
	cfg.Name, cfg.Token = "pylon", ""
	var err error
	o.client, err = svcclient.New(cfg)
	return o, err
}

// CeremonyOrigins returns the origins as they are registered now.
func (o *Origins) CeremonyOrigins(ctx context.Context) ([]*pylonv1.CeremonyOrigin, error) {
	list, err := o.services(ctx)
	return list.GetCeremonyOrigins(), err
}

// ServiceURL returns the base URL of the named service, or an error that wraps
// Pylon's ErrNotFound. Pylon's own client does the same, but can't be given a
// transport.
func (o *Origins) ServiceURL(ctx context.Context, name string) (string, error) {
	list, err := o.services(ctx)
	if err != nil {
		return "", err
	}
	for _, s := range list.GetServices() {
		if s.GetName() == name {
			return s.GetBaseUrl(), nil
		}
	}
	return "", fmt.Errorf("%w: %s", pylonclient.ErrNotFound, name)
}

func (o *Origins) services(ctx context.Context) (*pylonv1.ServiceList, error) {
	const path = "/api/services"
	status, _, body, err := o.client.GetWithStatus(ctx, path, o.header)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%w: pylon GET %s answered %d", domain.ErrRuntimeUnavailable, path, status)
	}
	var list pylonv1.ServiceList
	if err := wire.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("%w: decode pylon's services: %w", domain.ErrRuntimeUnavailable, err)
	}
	return &list, nil
}
