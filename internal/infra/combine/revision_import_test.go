// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestRevisionImport(t *testing.T) {
	const receipt = `{"import_id":"imp_1","source_fort_id":"fa","source_repo_id":"rs","target_fort_id":"fl","target_repo_id":"rd","offer_id":"o","peer_principal":"p",
		"base_sha":"b","head_sha":"h","head_tree_sha":"t","bundle_sha256":"d","quarantine_ref":"q","status":"REVISION_IMPORT_STATUS_PROMOTED","promoted_branch":"review/x"}`
	want := domain.RevisionImport{Status: domain.RevisionImportPromoted, PromotedBranch: "review/x", PeerRevision: domain.PeerRevision{
		ImportID: "imp_1", SourceFortID: "fa", SourceRepoID: "rs", TargetFortID: "fl", TargetRepoID: "rd", OfferID: "o", PeerPrincipal: "p",
		BaseSHA: "b", HeadSHA: "h", HeadTreeSHA: "t", BundleSHA256: "d", QuarantineRef: "q"}}
	for name, c := range map[string]struct {
		status int
		body   string
		err    error
	}{
		"receipt":          {200, receipt, nil},
		"no import":        {404, `{"code":"REVISION_TRANSFER_ERROR_CODE_IMPORT_NOT_FOUND"}`, domain.ErrRevisionImportNotFound},
		"no repository":    {404, `{"error":"not found"}`, domain.ErrCombineUnavailable},
		"no route":         {404, `404 page not found`, domain.ErrCombineUnavailable},
		"not allowed":      {403, `{}`, domain.ErrCombineUnavailable},
		"down":             {503, ``, domain.ErrCombineUnavailable},
		"not a receipt":    {200, `<html>`, domain.ErrCombineUnavailable},
		"other code, same": {409, `{"code":"REVISION_TRANSFER_ERROR_CODE_IMPORT_NOT_FOUND"}`, domain.ErrCombineUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.EscapedPath() != "/api/v1/repos/flow/revision-imports/imp_1" {
					t.Errorf("%s %s", r.Method, r.URL.EscapedPath())
				}
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			ad, err := New(Config{BaseURL: srv.URL, Token: "tok"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := ad.RevisionImport(t.Context(), "flow", "imp_1")
			if !errors.Is(err, c.err) || c.err == nil && (err != nil || *got != want) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}
