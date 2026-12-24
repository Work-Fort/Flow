// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestAdapter_ListBranchChanges(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); r.URL.Path != "/api/v1/repos/org/app/compare" || q.Get("base") != "master" || q.Get("head") != "feat/a&b" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"ref_not_found","error":"head not found"}`))
			return
		}
		_, _ = w.Write([]byte(`{"base_ref":"master","head_ref":"feat/a&b","mode":"three_dot","base_sha":"00ee","head_sha":"00ff","merge_base_sha":"00dd",
			"total_commits":1,"commits":[{"sha":"00ff","message":"x"}],"diff":{"truncated":true,"total_files":3,"files":[
			{"path":"a.txt","old_path":"b.txt","status":"renamed","additions":1,"deletions":1,"hunks":[{"header":"@@","lines":[
				{"type":"context","content":"one"},{"type":"del","content":"two"},{"type":"add","new_line":2,"content":"three"}]}]},
			{"path":"big.txt","status":"added","is_truncated":true,"additions":90000}]}}`))
	}))
	defer srv.Close()
	ad, err := New(Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	got, err := ad.ListBranchChanges(context.Background(), "org/app", "master", "feat/a&b")
	if err != nil {
		t.Fatal(err)
	}
	want := &domain.BranchChanges{Commit: "00ff", TotalFiles: 3, Files: []domain.ChangedFile{
		{Path: "a.txt", OldPath: "b.txt", Status: "renamed", AddedLines: []string{"three"}},
		{Path: "big.txt", Status: "added", LinesMissing: true},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("changes = %+v, want %+v", got, want)
	}
	if _, err := ad.ListBranchChanges(context.Background(), "org/app", "master", "nope"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing head: err = %v, want ErrNotFound", err)
	}
}
