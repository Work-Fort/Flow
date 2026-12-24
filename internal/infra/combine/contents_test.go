// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func browseAdapter(t *testing.T, h http.HandlerFunc) *Adapter {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	a, err := New(Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestAdapter_ListTags(t *testing.T) {
	for body, want := range map[string][]string{
		`[{"name":"v0.1.0","sha":"a"},{"name":"v0.2.0","sha":"b"}]`: {"v0.1.0", "v0.2.0"},
		`{"tags":[{"name":"v0.1.0","sha":"a"}]}`:                    {"v0.1.0"},
		`[]`:                                                        {},
		`null`:                                                      {},
	} {
		got, err := browseAdapter(t, answer(200, body)).ListTags(context.Background(), "app")
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: got %v, %v", body, got, err)
		}
	}
	if _, err := browseAdapter(t, answer(404, `{}`)).ListTags(context.Background(), "app"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing repo: err = %v", err)
	}
}

func TestAdapter_ListAddedFiles(t *testing.T) {
	const files = `"files":[{"path":"a","status":"added","is_truncated":true},{"path":"b","status":"modified"},` +
		`{"path":"c","status":"deleted"},{"path":"d","old_path":"e","status":"renamed"}]`
	var query string
	a := browseAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Path + "?" + r.URL.RawQuery
		// Only hunks are missing: all files are listed.
		_, _ = w.Write([]byte(`{"mode":"two_dot","diff":{"truncated":true,"total_files":4,` + files + `}}`))
	})
	got, err := a.ListAddedFiles(context.Background(), "app", "v1", "v2")
	if err != nil || !slices.Equal(got, []string{"a", "d"}) {
		t.Errorf("got %v, %v", got, err)
	}
	if want := "/api/v1/repos/app/compare?base=v1&head=v2&mode=two_dot"; query != want {
		t.Errorf("request = %s, want %s", query, want)
	}
	for _, body := range []string{`{}`, `{"diff":{"truncated":true,"total_files":5,` + files + `}}`} {
		if got, err := browseAdapter(t, answer(200, body)).ListAddedFiles(context.Background(), "app", "v1", "v2"); !errors.Is(err, domain.ErrInvalidState) {
			t.Errorf("incomplete list %s: got %v, %v", body, got, err)
		}
	}
}

func TestAdapter_ReadFile(t *testing.T) {
	const total = 2*maxFileLines + 1
	requests := 0
	a := browseAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		q := r.URL.Query()
		start, _ := strconv.Atoi(q.Get("start"))
		end, _ := strconv.Atoi(q.Get("end"))
		if q.Get("ref") != "v2" || q.Get("path") != "dir/x.sql" || end-start >= maxFileLines {
			t.Errorf("request = %s", r.URL)
		}
		var lines []string
		for i := start; i <= min(end, total); i++ {
			lines = append(lines, fmt.Sprintf(`{"line":%d,"content":"line %d"}`, i, i))
		}
		_, _ = fmt.Fprintf(w, `{"total_lines":%d,"eof":%t,"lines":[%s]}`, total, end >= total, strings.Join(lines, ","))
	})
	got, err := a.ReadFile(context.Background(), "app", "v2", "dir/x.sql")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	if len(lines) != total || lines[maxFileLines] != fmt.Sprintf("line %d", maxFileLines+1) || lines[total-1] != fmt.Sprintf("line %d", total) || requests != 3 {
		t.Errorf("read %d lines in %d requests", len(lines), requests)
	}

	for name, body := range map[string]string{
		"binary":    `{"is_binary":true,"eof":true}`,
		"cut line":  `{"eof":true,"lines":[{"line":1,"content":"CREATE","truncated":true}]}`,
		"no ending": `{"eof":false,"lines":[]}`,
	} {
		if got, err := browseAdapter(t, answer(200, body)).ReadFile(context.Background(), "app", "v2", "x"); !errors.Is(err, domain.ErrInvalidState) {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
}
