// SPDX-License-Identifier: Apache-2.0
package nexus_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
)

func TestDriver_ProbeNodes(t *testing.T) {
	serve := func(code int) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	up, down := serve(http.StatusOK), serve(http.StatusServiceUnavailable)
	for _, tc := range []struct {
		urls    []string
		up, all int
	}{{[]string{up}, 1, 1}, {[]string{up, down}, 1, 2}, {[]string{down}, 0, 1}} {
		d := nexus.New(nexus.Config{BaseURLs: tc.urls})
		n, total, err := d.ProbeNodes(context.Background())
		if n != tc.up || total != tc.all || (err == nil) != (tc.up == tc.all) {
			t.Errorf("%v: %d of %d, %v", tc.urls, n, total, err)
		}
	}
}
