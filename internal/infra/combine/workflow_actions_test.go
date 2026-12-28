// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

func TestWorkflowActions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		is     error
		code   commonv1.ProvisioningErrorCode
	}{
		{"done", 200, `{"operation":{"operation_id":"op-1","state":"PROVISIONING_STEP_STATE_SUCCEEDED"},"commit_sha":"abc"}`, nil, 0},
		{"older service", 404, `404 page not found`, domain.ErrActionsUnsupported, 0},
		{"older service with another method", 405, ``, domain.ErrActionsUnsupported, 0},
		{"refused", 403, `{"code":"PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED","message":"no"}`, nil, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED},
		{"broken answer", 200, `{"operation":`, domain.ErrOutcomeUnknown, 0},
		{"proxy error", 502, `bad gateway`, domain.ErrOutcomeUnknown, 0},
		{"unavailable", 503, `{"code":"PROVISIONING_ERROR_CODE_UNAVAILABLE"}`, domain.ErrOutcomeUnknown, commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var paths []string
			var got combinev1.PublishForkBranchRequest
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.Method+" "+r.URL.Path)
				b, _ := io.ReadAll(r.Body)
				if err := wire.Unmarshal(b, &got); err != nil {
					t.Error(err)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			a, err := New(Config{BaseURL: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			res, err := a.WorkflowActions().PublishForkBranch(t.Context(), &domain.PublishForkBranchRequest{IdempotencyKey: "k", ExpectedGrantRevision: 2})
			if tc.is == nil && tc.code == 0 && (err != nil || res.OperationID != "op-1" || res.State != domain.ForgeOperationSucceeded) {
				t.Fatalf("res = %v, err = %v", res, err)
			}
			if tc.is != nil && !errors.Is(err, tc.is) || provisioning.CodeOf(err) != tc.code {
				t.Fatalf("err = %v", err)
			}
			// One call, never another route.
			if len(paths) != 1 || paths[0] != "POST /api/v1/workflow-actions/publish-branch" || got.IdempotencyKey != "k" || got.ExpectedGrantRevision != 2 {
				t.Errorf("calls = %v, request = %v", paths, &got)
			}
		})
	}
}
