// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/proto"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

const (
	defaultEvalLimit = 50
	maxEvalLimit     = 200
)

// policyEval serves POST /v1/policy/shared/eval.
type policyEval struct {
	store    domain.Store
	mgr      *policy.Manager
	authz    *AuthzService
	dir      domain.PrincipalDirectory // nil without Hive
	services []string
}

// evalPageToken continues a "who may" list. It belongs to one policy and one
// query. Flow has no shared bundles, so there is no bundle version.
type evalPageToken struct {
	Policy string `json:"p"`
	Query  string `json:"q"`
	// After is the last principal of the previous page.
	After string `json:"a"`
}

func newEvalPageToken(snap policy.Snapshot, q *policyv1.EvalPolicyRequest) (evalPageToken, error) {
	query := proto.CloneOf(q)
	query.Limit, query.PageToken = nil, nil
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(query)
	if err != nil {
		return evalPageToken{}, err
	}
	sum := sha256.Sum256(data)
	// A policy file can change without a revision.
	return evalPageToken{Policy: fmt.Sprintf("%d:%s", snap.Revision, snap.SHA256), Query: hex.EncodeToString(sum[:])}, nil
}

func (t evalPageToken) encode() (string, error) {
	data, err := json.Marshal(t)
	return base64.RawURLEncoding.EncodeToString(data), err
}

func decodeEvalPageToken(s string) (t evalPageToken, err error) {
	data, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(data, &t)
	}
	return t, err
}

// checkEvalRequest returns why q cannot be answered, or "".
func checkEvalRequest(q *policyv1.EvalPolicyRequest) string {
	who := q.GetPrincipal()
	switch {
	case who == "" && q.GetPermission() == "":
		return "principal or permission is required"
	case strings.HasPrefix(who, "group:"), strings.HasPrefix(who, "team:"):
		return "principal must be the name of a person or agent, not a group or team"
	case q.GetAnywhere() && len(q.GetResource()) > 0:
		return "resource must be empty with anywhere"
	case who == "" && q.Limit != nil && q.GetLimit() == 0:
		return "limit must be a positive integer"
	}
	for key := range q.GetResource() {
		if !policy.IsScopeKey(key) {
			return "unknown resource key " + strconv.Quote(key)
		}
	}
	return ""
}

func (e *policyEval) serve(w http.ResponseWriter, r *http.Request) {
	var q policyv1.EvalPolicyRequest
	if !readProto(w, r, &q) {
		return
	}
	if msg := checkEvalRequest(&q); msg != "" {
		writeProblem(w, http.StatusBadRequest, msg)
		return
	}
	capability, canonical, known := policy.SharedPermission(q.GetPermission())
	if q.GetPermission() != "" && !known {
		writeProblem(w, http.StatusBadRequest, "unknown permission "+strconv.Quote(q.GetPermission()))
		return
	}

	ctx, snap := r.Context(), e.mgr.Snapshot()
	resp := &policyv1.EvalPolicyResponse{Permission: canonical, Resource: q.GetResource()}
	if q.GetDraft() == nil {
		resp.Revision = &snap.Revision
	}
	eval, err := e.evaluator(ctx, snap, &q)
	switch {
	case errors.Is(err, policy.ErrInvalidDraft), errors.Is(err, domain.ErrValidation):
		writeProblem(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		log.Error("shared policy: eval", "err", err)
		writeProblem(w, http.StatusInternalServerError, "the policy could not be evaluated")
		return
	}
	switch who := q.GetPrincipal(); {
	case who == "":
		if !evalPage(w, snap, &q, resp, eval, capability) {
			return
		}
	case capability == "":
		resp.Decisions = eval.Everything(who)
	default:
		resp.Decisions = []*policyv1.EvalDecision{eval.May(who, capability)}
	}
	writeProto(w, http.StatusOK, resp)
}

// evalPage fills resp with one page of who may exercise capability. It returns
// false if it answered with an error.
func evalPage(w http.ResponseWriter, snap policy.Snapshot, q *policyv1.EvalPolicyRequest, resp *policyv1.EvalPolicyResponse, eval *policy.Evaluator, capability string) bool {
	token, err := newEvalPageToken(snap, q)
	if err != nil {
		log.Error("shared policy: eval page token", "err", err)
		writeProblem(w, http.StatusInternalServerError, "the policy could not be evaluated")
		return false
	}
	after := ""
	if q.GetPageToken() != "" {
		prev, err := decodeEvalPageToken(q.GetPageToken())
		switch {
		case err != nil || prev.After == "" || prev.Query != token.Query:
			writeProblem(w, http.StatusBadRequest, "page_token is not valid for this query")
			return false
		case prev.Policy != token.Policy:
			writeProblem(w, http.StatusConflict, "the policy changed; restart the list")
			return false
		}
		after = prev.After
	}
	limit := defaultEvalLimit
	if q.Limit != nil {
		limit = int(min(q.GetLimit(), maxEvalLimit))
	}

	all := eval.WhoMay(capability, q.GetPrincipalQuery())
	total := uint32(len(all)) //nolint:gosec // a number of principals
	resp.Total = &total
	page := all[sort.Search(len(all), func(i int) bool { return all[i].GetPrincipal() > after }):]
	if len(page) > limit {
		page = page[:limit]
		token.After = page[limit-1].GetPrincipal()
		next, err := token.encode()
		if err != nil {
			log.Error("shared policy: eval page token", "err", err)
			writeProblem(w, http.StatusInternalServerError, "the policy could not be evaluated")
			return false
		}
		resp.NextPageToken = &next
	}
	resp.Decisions = page
	return true
}

// evaluator returns the evaluator for the policy, resource and people of q.
func (e *policyEval) evaluator(ctx context.Context, snap policy.Snapshot, q *policyv1.EvalPolicyRequest) (*policy.Evaluator, error) {
	var pol *policy.Policy
	var err error
	if q.GetDraft() != nil {
		pol, err = e.mgr.DraftPolicy(ctx, q.GetDraft())
	} else if pol = snap.Policy; pol == nil && e.authz.required {
		pol = &policy.Policy{} // as in AuthzService.current
	} else {
		// Scopes name instances by ID, as in GET /v1/policy/shared.
		pol, err = e.mgr.ResolveInstances(ctx, pol)
	}
	if err != nil {
		return nil, err
	}
	target, err := e.mgr.EvalTarget(ctx, q.GetResource())
	if err != nil {
		return nil, err
	}
	people, err := e.people(ctx)
	if err != nil {
		return nil, err
	}
	opts := policy.EvalOptions{
		People: people, Bootstrap: e.authz.bootstrap, Target: target, Anywhere: q.GetAnywhere(),
		ProjectOf: func(c policy.Credential) policy.ProjectRef {
			return e.authz.resolveCallerProject(ctx, flowauth.Identity{Subject: c.Subject, Username: c.Username, Project: c.Project})
		},
	}
	if q.GetPrincipal() == "" {
		if opts.ProjectOf, err = e.callerProjects(ctx); err != nil {
			return nil, err
		}
	}
	return policy.NewEvaluator(e.authz.withTeams(ctx, pol), opts), nil
}

// callerProjects is AuthzService.resolveCallerProject for many callers, with
// one query for all claims.
func (e *policyEval) callerProjects(ctx context.Context) (func(policy.Credential) policy.ProjectRef, error) {
	claims, err := e.store.ClaimedProjects(ctx)
	if err != nil {
		return nil, err
	}
	refs := map[string]policy.ProjectRef{}
	resolve := func(name string) policy.ProjectRef {
		ref, done := refs[name]
		if !done {
			ref = e.authz.ResolveProjectByName(ctx, name)
			refs[name] = ref
		}
		return ref
	}
	return func(c policy.Credential) policy.ProjectRef {
		if c.Project != "" {
			return resolve(c.Project)
		}
		for _, name := range []string{c.Username, c.Subject} {
			if project, claimed := claims[name]; claimed && name != "" {
				return resolve(project)
			}
		}
		return policy.ProjectRef{}
	}, nil
}

// people returns everyone Flow knows: Hive's directory, the holders of API keys
// and the configured services. Groups that only a sign-in gives are not known.
func (e *policyEval) people(ctx context.Context) (*policy.People, error) {
	people := &policy.People{}
	credential := func(subject, username string) policy.Credential {
		id := flowauth.Identity{Subject: subject, Username: username,
			External: e.authz.isExternalName(subject) || e.authz.isExternalName(username)}
		return policy.Credential{Subject: subject, Username: e.authz.policyUsername(id), External: id.External}
	}
	if e.dir != nil {
		list, err := e.dir.ListPrincipals(ctx)
		if err != nil {
			log.Warn("shared policy: eval without hive's directory", "err", err)
		}
		for _, p := range list {
			name := p.Username
			if name == "" || people.Has(name) {
				name = p.Principal
			}
			credentials := []policy.Credential{credential(p.Principal, cmp.Or(p.Username, p.Principal))}
			if !strings.EqualFold(p.Kind, "user") && name != p.Principal {
				// Certificates and keys of agents have one name, as both.
				credentials = append(credentials, credential(name, name), credential(p.Principal, p.Principal))
			}
			people.Add(name, credentials...)
		}
	}
	keys, err := e.store.ListAPIKeys(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, k := range keys {
		if strings.TrimSpace(k.Principal) == "" || k.RevokedAt != nil || k.ExpiresAt != nil && !now.Before(*k.ExpiresAt) {
			continue
		}
		c := credential(k.Principal, k.Principal)
		c.Groups, c.Project = k.Groups, k.Project
		people.Add(k.Principal, c)
	}
	for _, name := range e.services {
		if name = strings.TrimSpace(name); name != "" {
			people.Add(name, credential(name, name))
		}
	}
	return people, nil
}
