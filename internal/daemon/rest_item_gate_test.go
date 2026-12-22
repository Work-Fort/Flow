// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"net/http"
	"strings"
	"testing"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
)

// The gate endpoint answers for the caller what approving and rejecting would.
func TestItemGate(t *testing.T) {
	noGroups := annIdentity
	noGroups.Groups = []string{"staff"}
	root := flowauth.Identity{Subject: "root", Username: "root", AuthMethod: "oidc", Groups: []string{"reviewers"}}
	stranger := flowauth.Identity{Subject: "eve", Username: "eve", AuthMethod: "oidc", Groups: []string{"reviewers"}}
	const both, none = `{"can_approve":true,"can_reject":true}`, `{}`
	for _, tc := range []struct {
		name   string
		id     *flowauth.Identity
		item   string
		status int
		body   string
		decide int // status of approving and of rejecting
	}{
		{"allowed caller", &annIdentity, "wi_rev", http.StatusOK, both, http.StatusOK},
		{"caller without the approver role", &noGroups, "wi_rev", http.StatusOK, none, http.StatusForbidden},
		{"caller who may only read", &annIdentity, "wi_rev_beta", http.StatusOK, none, http.StatusForbidden},
		{"writer of the other project", &root, "wi_rev_beta", http.StatusOK, both, http.StatusOK},
		{"item not at a gate", &annIdentity, "wi_ha_mine", http.StatusOK, none, http.StatusUnprocessableEntity},
		{"caller who may not read", &stranger, "wi_rev", http.StatusForbidden, "", http.StatusForbidden},
		{"no caller", nil, "wi_rev", http.StatusForbidden, "", http.StatusForbidden},
		{"unknown item", &root, "wi_none", http.StatusNotFound, "", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newActionEnv(t, nil)
			path := "/v1/items/" + tc.item
			status, body := e.do(tc.id, http.MethodGet, path+"/gate", "")
			if status != tc.status || (tc.body != "" && string(body) != tc.body) {
				t.Fatalf("gate = %d %s, want %d %s", status, body, tc.status, tc.body)
			}
			if strings.Contains(string(body), "reviewers") {
				t.Errorf("answer names the approver role: %s", body)
			}
			// Reading decided nothing, and each decision agrees with the answer.
			if a, err := e.store.ListApprovals(t.Context(), tc.item, ""); err != nil || len(a) != 0 {
				t.Fatalf("approvals after reading = %v, %v", a, err)
			}
			if status, body := e.do(tc.id, http.MethodPost, path+"/approve", `{}`); status != tc.decide {
				t.Errorf("approve = %d %s, want %d", status, body, tc.decide)
			}
			e = newActionEnv(t, nil)
			if status, body := e.do(tc.id, http.MethodPost, path+"/reject", `{}`); status != tc.decide {
				t.Errorf("reject = %d %s, want %d", status, body, tc.decide)
			}
		})
	}
}
