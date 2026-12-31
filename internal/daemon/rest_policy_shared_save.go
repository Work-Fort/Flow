// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"

	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

const (
	defaultSharedRevisions = 50
	maxSharedRevisions     = 200
	maxSharedPolicyBody    = 4 << 20
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// sharedRevision describes rev. Its hash is that of the HuJSON source, unlike
// the one in /v1/policy.
func sharedRevision(rev *domain.PolicyRevision) (*policyv1.PolicyRevision, error) {
	source, err := policy.StoredSource(rev)
	if err != nil {
		return nil, err
	}
	return &policyv1.PolicyRevision{
		Revision: rev.Revision, Sha256: sha256Hex(source), CreatedBy: rev.Actor, Note: rev.Comment,
		CreatedAt: timestamppb.New(rev.CreatedAt), RolledBackFrom: rev.RolledBackFrom,
	}, nil
}

func registerSharedPolicyRevisions(mux *http.ServeMux, store domain.PolicyStore, mgr *policy.Manager, reader func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET "+sharedPolicyBasePath+"/revisions", reader(func(w http.ResponseWriter, r *http.Request) {
		before, limit := int64(math.MaxInt64), defaultSharedRevisions
		q := r.URL.Query()
		if v := q.Get("before"); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 1 {
				writeProblem(w, http.StatusBadRequest, "before must be a positive integer")
				return
			}
			before = n
		}
		if v := q.Get("limit"); v != "" {
			n, err := strconv.ParseUint(v, 10, 32)
			if err != nil || n == 0 {
				writeProblem(w, http.StatusBadRequest, "limit must be a positive integer")
				return
			}
			limit = int(min(n, maxSharedRevisions))
		}
		// One more than asked for tells whether there is another page.
		revs, err := store.ListPolicyRevisionsBefore(r.Context(), before, limit+1)
		resp := &policyv1.ListPolicyRevisionsResponse{}
		for i, rev := range revs {
			if i == limit {
				resp.NextBefore = &revs[i-1].Revision
				break
			}
			var out *policyv1.PolicyRevision
			if out, err = sharedRevision(rev); err != nil {
				break
			}
			resp.Revisions = append(resp.Revisions, out)
		}
		if err != nil {
			log.Error("shared policy: list revisions", "err", err)
			writeProblem(w, http.StatusInternalServerError, "policy revisions could not be read")
			return
		}
		writeProto(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("GET "+sharedPolicyBasePath+"/revisions/{revision}", reader(func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.ParseInt(r.PathValue("revision"), 10, 64)
		if err != nil || n < 1 {
			writeProblem(w, http.StatusBadRequest, "revision must be a positive integer")
			return
		}
		rev, err := store.GetPolicyRevision(r.Context(), n)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		snap := &policyv1.PolicySnapshot{}
		if snap.Revision, err = sharedRevision(rev); err == nil {
			snap.Hujson, err = policy.StoredSource(rev)
		}
		if err != nil {
			log.Error("shared policy: read revision", "revision", n, "err", err)
			writeProblem(w, http.StatusInternalServerError, "policy revision could not be read")
			return
		}
		p, err := policy.FromRevision(rev)
		if err != nil {
			// Saved under older rules. Its source is still worth showing.
			log.Warn("shared policy: revision is not valid any more; answering only its source", "revision", n, "err", err)
		} else if p, err = mgr.ResolveInstances(r.Context(), p); err != nil {
			log.Error("shared policy: resolve instances", "err", err)
			writeProblem(w, http.StatusInternalServerError, "policy instances could not be read")
			return
		} else {
			snap.Policy = p.Shared()
		}
		writeProto(w, http.StatusOK, &policyv1.GetPolicyRevisionResponse{Snapshot: snap})
	}))
}

func registerSharedPolicyWrites(mux *http.ServeMux, mgr *policy.Manager, authz *AuthzService, reader func(http.HandlerFunc) http.HandlerFunc) {
	needs := func(capability string, next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if authz.AuthorizeHTTP(w, r, capability, policy.ProjectRef{}) {
				next(w, r)
			}
		}
	}

	// The manager refuses a change of who is a super admin to anyone else.
	mux.HandleFunc("PUT "+sharedPolicyBasePath, needs(policy.CapPolicyOperate, func(w http.ResponseWriter, r *http.Request) {
		var body policyv1.ReplacePolicyRequest
		if !readProto(w, r, &body) {
			return
		}
		if body.GetDraft().GetSource() == nil {
			writeProblem(w, http.StatusBadRequest, policy.ErrNoDraft.Error())
			return
		}
		rev, report, err := mgr.SaveDraft(r.Context(), policyChange(r.Context(), authz, policy.RevisionAPI, body.GetNote(), body.BaseRevision), body.GetDraft())
		writeSaved(w, rev, report, err, func(saved bool, out *policyv1.PolicyRevision) proto.Message {
			return &policyv1.ReplacePolicyResponse{Saved: saved, Revision: out, Report: report}
		})
	}))

	mux.HandleFunc("POST "+sharedPolicyBasePath+"/validate", reader(func(w http.ResponseWriter, r *http.Request) {
		var body policyv1.ValidatePolicyRequest
		if !readProto(w, r, &body) {
			return
		}
		report, err := mgr.CheckDraft(r.Context(), policyChange(r.Context(), authz, "", "", nil).Caller, body.GetDraft())
		if errors.Is(err, policy.ErrNoDraft) {
			writeProblem(w, http.StatusBadRequest, err.Error())
			return
		}
		if err != nil {
			log.Error("shared policy: validate", "err", err)
			writeDomainError(w, err)
			return
		}
		writeProto(w, http.StatusOK, &policyv1.ValidatePolicyResponse{Report: report})
	}))

	mux.HandleFunc("POST "+sharedPolicyBasePath+"/rollback", needs(policy.CapPolicyOperate, func(w http.ResponseWriter, r *http.Request) {
		var body policyv1.RollbackPolicyRequest
		if !readProto(w, r, &body) {
			return
		}
		if body.GetRevision() < 1 {
			writeProblem(w, http.StatusBadRequest, "revision must be a positive integer")
			return
		}
		rev, report, err := mgr.RestoreRevision(r.Context(), policyChange(r.Context(), authz, policy.RevisionRollback, body.GetNote(), body.BaseRevision), body.GetRevision())
		writeSaved(w, rev, report, err, func(saved bool, out *policyv1.PolicyRevision) proto.Message {
			return &policyv1.RollbackPolicyResponse{Saved: saved, Revision: out, Report: report}
		})
	}))
}

// writeSaved answers a write: 200 with the new revision, or 422 if the report
// is why there is none.
func writeSaved(w http.ResponseWriter, rev *domain.PolicyRevision, report *policyv1.ValidationReport, err error, body func(saved bool, rev *policyv1.PolicyRevision) proto.Message) {
	if err != nil {
		if !errors.Is(err, domain.ErrInvalidState) && !errors.Is(err, domain.ErrPermissionDenied) && !errors.Is(err, domain.ErrNotFound) {
			log.Error("shared policy: save", "err", err)
		}
		writeDomainError(w, err)
		return
	}
	if rev == nil {
		writeProto(w, http.StatusUnprocessableEntity, body(false, nil))
		return
	}
	out, err := sharedRevision(rev)
	if err != nil {
		log.Error("shared policy: describe saved revision", "revision", rev.Revision, "err", err)
		writeProblem(w, http.StatusInternalServerError, "the policy was saved, but its revision could not be read")
		return
	}
	writeProto(w, http.StatusOK, body(true, out))
}

// readProto reads the body of r into m, or answers and returns false.
func readProto(w http.ResponseWriter, r *http.Request, m proto.Message) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSharedPolicyBody))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeProblem(w, http.StatusRequestEntityTooLarge, "request body is too large")
		return false
	case err != nil || wire.Unmarshal(body, m) != nil:
		writeProblem(w, http.StatusBadRequest, "request body is not valid")
		return false
	}
	return true
}
