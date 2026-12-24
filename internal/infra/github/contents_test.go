// SPDX-License-Identifier: Apache-2.0
package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestAdapter_RepoReader(t *testing.T) {
	ctx := context.Background()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/o/r/tags", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			_, _ = w.Write([]byte(`[{"name":"v0.1.0"}]`))
			return
		}
		_, _ = w.Write([]byte("[" + strings.Repeat(`{"name":"x"},`, 99) + `{"name":"v0.2.0"}]`))
	})
	mux.HandleFunc("GET /repos/o/r/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		if ref := r.URL.Query().Get("ref"); ref != "v1+a" {
			t.Errorf("ref = %q", ref)
		}
		switch p := r.PathValue("path"); p {
		case "":
			_, _ = w.Write([]byte(`[{"name":"go.mod","type":"file"},{"name":"cmd","type":"dir"}]`))
		case "many":
			_, _ = fmt.Fprint(w, "[", strings.Repeat(`{"name":"f","type":"file"},`, 999), `{"name":"f","type":"file"}]`)
		case "d/a.sql":
			_, _ = w.Write([]byte(`{"encoding":"base64","content":"U0VMRUNU\nIDE7\n"}`))
		case "big.sql":
			_, _ = w.Write([]byte(`{"encoding":"none","content":""}`))
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ad, err := New(Config{APIBaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if tags, err := ad.ListTags(ctx, "o/r"); err != nil || len(tags) != 101 || tags[99] != "v0.2.0" || tags[100] != "v0.1.0" {
		t.Errorf("tags = %v, %v", tags, err)
	}
	if names, err := ad.ListFiles(ctx, "o/r", "v1+a", ""); err != nil || !slices.Equal(names, []string{"go.mod"}) {
		t.Errorf("root = %v, %v", names, err)
	}
	if _, err := ad.ListFiles(ctx, "o/r", "v1+a", "gone"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing directory: %v", err)
	}
	if _, err := ad.ListFiles(ctx, "o/r", "v1+a", "many"); !errors.Is(err, domain.ErrInvalidState) {
		t.Errorf("cut-off directory: %v", err)
	}
	if b, err := ad.ReadFile(ctx, "o/r", "v1+a", "d/a.sql"); err != nil || string(b) != "SELECT 1;" {
		t.Errorf("file = %q, %v", b, err)
	}
	if _, err := ad.ReadFile(ctx, "o/r", "v1+a", "big.sql"); !errors.Is(err, domain.ErrInvalidState) {
		t.Errorf("file without content: %v", err)
	}
}
