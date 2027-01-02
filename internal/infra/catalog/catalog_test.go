// SPDX-License-Identifier: Apache-2.0
package catalog

import (
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestClient(t *testing.T) {
	var seen []*http.Request
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/workflows/{id}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("id") {
		case "one":
			_, _ = w.Write([]byte("entry"))
		case "a/b":
			_, _ = w.Write([]byte("escaped"))
		case "moved":
			http.Redirect(w, r, "/api/v1/workflows/one", http.StatusFound)
		case "broken":
			w.WriteHeader(http.StatusInternalServerError)
		case "long":
			_, _ = w.Write(make([]byte, maxEntry+1))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	mux.HandleFunc("GET /b.json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("0123456789")) })
	mux.HandleFunc("GET /zipped.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		z := gzip.NewWriter(w)
		_, _ = z.Write([]byte("x"))
		_ = z.Close()
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r)
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c, ctx := New(), context.Background()
	catalogURL := srv.URL + "/catalog.json"

	for id, want := range map[string]string{"one": "entry", "a/b": "escaped"} {
		if got, err := c.Entry(ctx, catalogURL, id); err != nil || string(got) != want {
			t.Errorf("entry %s = %q, %v", id, got, err)
		}
	}
	for _, id := range []string{"none", "..", ".", ""} {
		if _, err := c.Entry(ctx, catalogURL, id); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("entry %q: %v, want not found", id, err)
		}
	}
	for _, id := range []string{"moved", "broken", "long"} {
		if got, err := c.Entry(ctx, catalogURL, id); err == nil || errors.Is(err, domain.ErrNotFound) {
			t.Errorf("entry %s = %d bytes, %v; want another error", id, len(got), err)
		}
	}
	if got, err := c.Bundle(ctx, catalogURL, "/b.json", 10); err != nil || string(got) != "0123456789" {
		t.Errorf("bundle = %q, %v", got, err)
	}
	if got, err := c.Bundle(ctx, catalogURL, "/b.json", 4); err != nil || string(got) != "01234" {
		t.Errorf("long bundle = %q, %v; want one byte too many", got, err)
	}
	for _, u := range []string{
		"", "b.json", "//127.0.0.1/b.json", srv.URL + "/b.json", "/b.json?x=1", "/b.json?", "/b.json#x", "file:///etc/passwd",
		"https://user:pass@example.org/b.json", "/\\example.org/b.json", "/zipped.json",
		"https://127.0.0.2/b.json", "https://localhost/b.json", "https://[::1]/b.json", "https://169.254.169.254/latest",
	} {
		if got, err := c.Bundle(ctx, catalogURL, u, 10); err == nil {
			t.Errorf("bundle at %q = %q, want it refused", u, got)
		}
	}
	for _, r := range seen {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || !strings.Contains(r.Header.Get("Cache-Control"), "no-cache") || r.Header.Get("Accept-Encoding") != "identity" {
			t.Errorf("%s was sent %v", r.URL, r.Header)
		}
	}
}

// Another host than the catalog's is checked when Flow connects, not by its name.
func TestClientOtherHost(t *testing.T) {
	var asked []netip.Addr
	c := newClient(func(a netip.Addr) bool { asked = append(asked, a); return false })
	if _, err := c.Bundle(context.Background(), "http://127.0.0.1:1/", "https://localhost/b.json", 10); !errors.Is(err, errInternalAddress) {
		t.Errorf("err = %v", err)
	}
	if len(asked) == 0 || !asked[0].IsLoopback() {
		t.Errorf("checked %v", asked)
	}
}
