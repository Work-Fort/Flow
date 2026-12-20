// SPDX-License-Identifier: Apache-2.0
package svcclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// ProbeHealth asks a service's GET /v1/health whether it is up. Any answer but
// a server error (5xx) will do, so it works without credentials, with a
// service that is merely degraded, and with one that has no such endpoint.
func ProbeHealth(ctx context.Context, hc *http.Client, baseURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/v1/health", nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10)) // lets the connection be reused
	if resp.StatusCode >= http.StatusInternalServerError {
		return fmt.Errorf("health check answered HTTP %d", resp.StatusCode)
	}
	return nil
}
