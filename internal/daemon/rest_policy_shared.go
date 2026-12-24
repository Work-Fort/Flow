// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"net/http"

	"github.com/charmbracelet/log"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

const (
	// sharedPolicyContract names the shared policy API in the service manifest,
	// and sharedPolicyBasePath is where it is served.
	sharedPolicyContract = "workfort.policy.v1"
	sharedPolicyBasePath = "/v1/policy/shared"
)

// servesPolicy reports whether the policy routes are registered: only the
// Manager serves them.
func (a *AuthzService) servesPolicy() bool {
	if a == nil {
		return false
	}
	mgr, ok := a.policy.(*policy.Manager)
	return ok && mgr != nil
}

// registerSharedPolicyRoutes registers workfort.policy.v1, the policy API that
// every WorkFort service serves. Its bodies are Proto messages, so these are
// plain handlers rather than Huma operations.
func registerSharedPolicyRoutes(mux *http.ServeMux, store domain.PolicyStore, mgr *policy.Manager, authz *AuthzService, eval *policyEval) {
	reader := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if authz.AuthorizeHTTP(w, r, policy.CapPolicyRead, policy.ProjectRef{}) {
				next(w, r)
			}
		}
	}

	mux.HandleFunc("GET "+sharedPolicyBasePath+"/capabilities", reader(func(w http.ResponseWriter, _ *http.Request) {
		writeProto(w, http.StatusOK, policy.SharedCapabilities())
	}))

	mux.HandleFunc("GET "+sharedPolicyBasePath, reader(func(w http.ResponseWriter, r *http.Request) {
		snap := mgr.Snapshot()
		source, err := snap.Policy.Source()
		if err != nil {
			log.Error("shared policy: encode source", "err", err)
			writeProblem(w, http.StatusInternalServerError, "policy could not be encoded")
			return
		}
		// Clients compare scope values as text, and policies from the file or
		// from older versions can name instances by key.
		resolved, err := mgr.ResolveInstances(r.Context(), snap.Policy)
		if err != nil {
			log.Error("shared policy: resolve instances", "err", err)
			writeProblem(w, http.StatusInternalServerError, "policy instances could not be read")
			return
		}
		rev := &policyv1.PolicyRevision{Sha256: sha256Hex(source)}
		// A policy from the file or without rules is not a saved revision.
		if snap.Revision > 0 {
			saved, err := store.GetPolicyRevision(r.Context(), snap.Revision)
			if err == nil {
				rev, err = sharedRevision(saved)
			}
			if err != nil {
				log.Error("shared policy: load revision", "revision", snap.Revision, "err", err)
				writeProblem(w, http.StatusInternalServerError, "policy revision could not be read")
				return
			}
		}
		// Delegated admins may save too, but not in place of the policy file.
		canSave := policy.CapPolicyOperate
		if snap.Source == policy.SourceFile {
			canSave = policy.CapPolicySuperAdmin
		}
		writeProto(w, http.StatusOK, &policyv1.GetPolicyResponse{
			Snapshot: &policyv1.PolicySnapshot{Revision: rev, Policy: resolved.Shared(), Hujson: source},
			// Without an active policy every check passes, but writes are refused.
			CanReplace: snap.Policy != nil && authz.Authorize(r.Context(), canSave, policy.ProjectRef{}) == nil,
		})
	}))

	registerSharedPolicyRevisions(mux, store, mgr, reader)
	registerSharedPolicyWrites(mux, mgr, authz, reader)
	mux.HandleFunc("POST "+sharedPolicyBasePath+"/eval", reader(eval.serve))
}
