// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

type policyDocument struct {
	Revision        int64               `json:"revision"`
	Source          string              `json:"source" doc:"database, file, or empty"`
	SHA256          string              `json:"sha256,omitempty"`
	Groups          map[string][]string `json:"groups"`
	Flow            []policy.Rule       `json:"flow"`
	ProtectedGroups []string            `json:"protected_groups"`
}

type policyRevisionResponse struct {
	Revision  int64     `json:"revision"`
	Source    string    `json:"source"`
	Actor     string    `json:"actor"`
	Comment   string    `json:"comment,omitempty"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
	// Warnings is set on writes only.
	Warnings []string `json:"warnings,omitempty" doc:"On writes: rules that grant nothing because no project or instance they name exists, rules that grant to everyone (*), and rules that grant * or a privileged capability to a team"`
}

type policyRevisionDetail struct {
	policyRevisionResponse
	Groups map[string][]string `json:"groups"`
	Flow   []policy.Rule       `json:"flow"`
}

type policyGroupResponse struct {
	Name      string   `json:"name"`
	Members   []string `json:"members"`
	Protected bool     `json:"protected"`
}

type policyRuleResponse struct {
	policy.Rule
	Protected bool `json:"protected"`
}

type policyWriteOutput struct{ Body policyRevisionResponse }

type policyRuleWriteOutput struct {
	Body struct {
		Revision policyRevisionResponse `json:"revision"`
		RuleID   string                 `json:"rule_id"`
	}
}

// PolicyWriteParams are the optional query parameters of body-less writes.
type PolicyWriteParams struct {
	ExpectedRevision string `query:"expected_revision" doc:"Fail with 409 unless this is the latest revision"`
	Comment          string `query:"comment"`
}

func revisionResponse(r *domain.PolicyRevision) policyRevisionResponse {
	return policyRevisionResponse{
		Revision: r.Revision, Source: r.Source, Actor: r.Actor,
		Comment: r.Comment, SHA256: r.SHA256, CreatedAt: r.CreatedAt,
	}
}

func policyChange(ctx context.Context, authz *AuthzService, source, comment string, expected *int64) policy.Change {
	c := policy.Change{Source: source, Comment: comment, Expected: expected}
	if id, ok := flowauth.IdentityFromContext(ctx); ok {
		c.Caller = policy.Caller{Name: id.CanonicalName(), Subject: id.Subject, Username: authz.policyUsername(id), Groups: id.Groups, External: id.External}
	}
	return c
}

func (p PolicyWriteParams) change(ctx context.Context, authz *AuthzService, source string) (policy.Change, error) {
	var expected *int64
	if p.ExpectedRevision != "" {
		var n int64
		if _, err := fmt.Sscan(p.ExpectedRevision, &n); err != nil || n < 0 {
			return policy.Change{}, huma.NewError(http.StatusBadRequest, "expected_revision must be a non-negative integer")
		}
		expected = &n
	}
	return policyChange(ctx, authz, source, p.Comment, expected), nil
}

// trimmedNames rejects names that would silently fail to match any caller.
func trimmedNames(names ...string) error {
	for _, n := range names {
		if n == "" || n != strings.TrimSpace(n) {
			return fmt.Errorf("%w: names must be non-empty without surrounding whitespace: %q", domain.ErrValidation, n)
		}
	}
	return nil
}

func ruleNames(principals []string) error {
	for _, p := range principals {
		if err := trimmedNames(p); err != nil {
			return err
		}
		if g, ok := strings.CutPrefix(p, "group:"); ok {
			if err := trimmedNames(g); err != nil {
				return err
			}
		}
	}
	return nil
}

func ruleIndex(p *policy.Policy, id string) (int, error) {
	i := slices.IndexFunc(p.Flow, func(r policy.Rule) bool { return r.ID == id })
	if i < 0 || id == "" {
		return 0, fmt.Errorf("%w: policy rule %q", domain.ErrNotFound, id)
	}
	return i, nil
}

func registerPolicyRoutes(api huma.API, store domain.PolicyStore, mgr *policy.Manager, authz *AuthzService) {
	op := func(id, method, path, summary string) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"Policy"}}
	}
	read := func(ctx context.Context) error {
		return requireAuthz(ctx, authz, policy.CapPolicyRead, policy.ProjectRef{})
	}
	// active returns the policy for read endpoints (empty when none is set).
	active := func() (policy.Snapshot, *policy.Policy) {
		s := mgr.Snapshot()
		return s, s.Policy.Clone()
	}

	huma.Register(api, op("get-policy", http.MethodGet, "/v1/policy", "Get the active policy"),
		func(ctx context.Context, _ *struct{}) (*struct{ Body policyDocument }, error) {
			if err := read(ctx); err != nil {
				return nil, err
			}
			s, p := active()
			protected := make([]string, 0)
			for g := range policy.ProtectedGroups(p) {
				protected = append(protected, g)
			}
			sort.Strings(protected)
			return &struct{ Body policyDocument }{Body: policyDocument{
				Revision: s.Revision, Source: s.Source, SHA256: s.SHA256,
				Groups: p.Groups, Flow: p.Flow, ProtectedGroups: protected,
			}}, nil
		})

	huma.Register(api, op("list-policy-revisions", http.MethodGet, "/v1/policy/revisions", "List policy revisions, newest first"),
		func(ctx context.Context, in *struct {
			Limit  int `query:"limit" default:"50" minimum:"1" maximum:"500"`
			Offset int `query:"offset" minimum:"0"`
		}) (*struct{ Body []policyRevisionResponse }, error) {
			if err := read(ctx); err != nil {
				return nil, err
			}
			revs, err := store.ListPolicyRevisions(ctx, in.Limit, in.Offset)
			if err != nil {
				return nil, mapDomainErr(err)
			}
			out := make([]policyRevisionResponse, len(revs))
			for i, r := range revs {
				out[i] = revisionResponse(r)
			}
			return &struct{ Body []policyRevisionResponse }{Body: out}, nil
		})

	huma.Register(api, op("get-policy-revision", http.MethodGet, "/v1/policy/revisions/{revision}", "Get one policy revision"),
		func(ctx context.Context, in *struct {
			Revision int64 `path:"revision" minimum:"1"`
		}) (*struct{ Body policyRevisionDetail }, error) {
			if err := read(ctx); err != nil {
				return nil, err
			}
			r, err := store.GetPolicyRevision(ctx, in.Revision)
			if err != nil {
				return nil, mapDomainErr(err)
			}
			p, err := policy.FromRevision(r)
			if err != nil {
				return nil, mapDomainErr(err)
			}
			return &struct{ Body policyRevisionDetail }{Body: policyRevisionDetail{
				policyRevisionResponse: revisionResponse(r), Groups: p.Groups, Flow: p.Flow,
			}}, nil
		})

	type checkOutput struct {
		Body struct {
			Allowed         bool     `json:"allowed"`
			EffectiveGroups []string `json:"effective_groups"`
		}
	}
	huma.Register(api, op("check-policy", http.MethodPost, "/v1/policy/check", "Dry-run an authorization check"),
		func(ctx context.Context, in *struct {
			Body struct {
				Subject        string   `json:"subject,omitempty"`
				Username       string   `json:"username,omitempty"`
				Groups         []string `json:"groups,omitempty"`
				Capability     string   `json:"capability" minLength:"1"`
				TargetProject  string   `json:"target_project,omitempty" doc:"Project ID or name, agent:<Hive agent ID> for a persistent agent, or team:<Hive team ID> for a team; an unknown project is an error"`
				TargetInstance string   `json:"target_instance,omitempty" doc:"Instance ID or key; its project is the target. An unknown instance is an error"`
				CallerProject  string   `json:"caller_project,omitempty" doc:"ID or name of the caller's own project"`
			}
		}) (*checkOutput, error) {
			if err := read(ctx); err != nil {
				return nil, err
			}
			b := in.Body
			if _, ok := policy.KnownCapabilities[b.Capability]; !ok {
				return nil, huma.NewError(http.StatusBadRequest, "unknown capability "+b.Capability)
			}
			target, exact := policy.TargetRef(b.TargetProject)
			if !exact {
				var err error
				if target, err = authz.FindProject(ctx, b.TargetProject); err != nil {
					return nil, mapDomainErr(err)
				}
			}
			if b.TargetInstance != "" {
				var err error
				if target, err = authz.findInstance(ctx, b.TargetInstance, target); err != nil {
					return nil, mapDomainErr(err)
				}
			}
			caller, err := authz.FindProject(ctx, b.CallerProject)
			if err != nil {
				return nil, mapDomainErr(err)
			}
			_, p := active()
			out := &checkOutput{}
			id := flowauth.Identity{Subject: b.Subject, Username: b.Username, Groups: b.Groups, External: authz.isExternalName(b.Subject) || authz.isExternalName(b.Username)}
			out.Body.Allowed = authz.allows(authz.policyFor(ctx, p, id), id,
				b.Capability, target, caller)
			out.Body.EffectiveGroups = append([]string{}, p.EffectiveGroups(b.Subject, authz.policyUsername(id), b.Groups)...)
			return out, nil
		})

	// committed describes a revision that was just written.
	committed := func(ctx context.Context, rev *domain.PolicyRevision) policyRevisionResponse {
		out := revisionResponse(rev)
		// The change is in place and the manager logs lookup errors.
		if p, err := policy.FromRevision(rev); err == nil {
			out.Warnings, _ = mgr.Warnings(ctx, p)
		}
		return out
	}
	type writeResult = func(*domain.PolicyRevision, error) (*policyWriteOutput, error)
	written := func(ctx context.Context) writeResult {
		return func(rev *domain.PolicyRevision, err error) (*policyWriteOutput, error) {
			if err != nil {
				return nil, mapDomainErr(err)
			}
			return &policyWriteOutput{Body: committed(ctx, rev)}, nil
		}
	}

	huma.Register(api, op("replace-policy", http.MethodPut, "/v1/policy", "Replace the whole policy (policy:operate; only policy:super_admin may change who is a super admin)"),
		func(ctx context.Context, in *struct {
			Body struct {
				ExpectedRevision int64               `json:"expected_revision" minimum:"0"`
				Comment          string              `json:"comment,omitempty"`
				Groups           map[string][]string `json:"groups"`
				Flow             []policy.Rule       `json:"flow"`
			}
		}) (*policyWriteOutput, error) {
			b := in.Body
			c := policyChange(ctx, authz, policy.RevisionAPI, b.Comment, &b.ExpectedRevision)
			return written(ctx)(mgr.Replace(ctx, c, &policy.Policy{Groups: b.Groups, Flow: b.Flow}))
		})

	huma.Register(api, op("import-policy", http.MethodPost, "/v1/policy/import", "Import a HuJSON policy document (policy:operate; only policy:super_admin may change who is a super admin)"),
		func(ctx context.Context, in *struct {
			PolicyWriteParams
			RawBody []byte
		}) (*policyWriteOutput, error) {
			c, err := in.change(ctx, authz, policy.RevisionImport)
			if err != nil {
				return nil, err
			}
			// Authorize before parsing so errors reveal nothing to others.
			if err := requireAuthz(ctx, authz, policy.CapPolicyOperate, policy.ProjectRef{}); err != nil {
				return nil, err
			}
			p, err := policy.Parse(in.RawBody)
			if err != nil {
				return nil, huma.NewError(http.StatusBadRequest, err.Error())
			}
			return written(ctx)(mgr.Replace(ctx, c, p))
		})

	huma.Register(api, op("rollback-policy", http.MethodPost, "/v1/policy/rollback", "Re-commit an earlier revision (policy:operate; only policy:super_admin may change who is a super admin)"),
		func(ctx context.Context, in *struct {
			Body struct {
				Revision         int64  `json:"revision" minimum:"1"`
				ExpectedRevision *int64 `json:"expected_revision,omitempty"`
				Comment          string `json:"comment,omitempty"`
			}
		}) (*policyWriteOutput, error) {
			c := policyChange(ctx, authz, policy.RevisionRollback, in.Body.Comment, in.Body.ExpectedRevision)
			return written(ctx)(mgr.Rollback(ctx, c, in.Body.Revision))
		})

	huma.Register(api, op("list-policy-groups", http.MethodGet, "/v1/policy/groups", "List policy groups"),
		func(ctx context.Context, _ *struct{}) (*struct{ Body []policyGroupResponse }, error) {
			if err := read(ctx); err != nil {
				return nil, err
			}
			_, p := active()
			protected := policy.ProtectedGroups(p)
			out := make([]policyGroupResponse, 0, len(p.Groups))
			for name, members := range p.Groups {
				out = append(out, policyGroupResponse{Name: name, Members: append([]string{}, members...), Protected: protected[name]})
			}
			sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
			return &struct{ Body []policyGroupResponse }{Body: out}, nil
		})

	huma.Register(api, op("add-policy-group-members", http.MethodPost, "/v1/policy/groups/{group}/members", "Add principals to a group, creating it if needed"),
		func(ctx context.Context, in *struct {
			Group string `path:"group"`
			Body  struct {
				Principals       []string `json:"principals" minItems:"1"`
				ExpectedRevision *int64   `json:"expected_revision,omitempty"`
				Comment          string   `json:"comment,omitempty"`
			}
		}) (*policyWriteOutput, error) {
			c := policyChange(ctx, authz, policy.RevisionAPI, in.Body.Comment, in.Body.ExpectedRevision)
			return written(ctx)(mgr.Mutate(ctx, c, func(p *policy.Policy) error {
				if err := trimmedNames(append([]string{in.Group}, in.Body.Principals...)...); err != nil {
					return err
				}
				p.Groups[in.Group] = append(p.Groups[in.Group], in.Body.Principals...)
				return nil
			}))
		})

	huma.Register(api, op("remove-policy-group-member", http.MethodDelete, "/v1/policy/groups/{group}/members/{principal}", "Remove a principal from a group"),
		func(ctx context.Context, in *struct {
			Group     string `path:"group"`
			Principal string `path:"principal"`
			PolicyWriteParams
		}) (*policyWriteOutput, error) {
			c, err := in.change(ctx, authz, policy.RevisionAPI)
			if err != nil {
				return nil, err
			}
			return written(ctx)(mgr.Mutate(ctx, c, func(p *policy.Policy) error {
				members := p.Groups[in.Group]
				if !slices.Contains(members, in.Principal) {
					return fmt.Errorf("%w: %q is not a member of group %q", domain.ErrNotFound, in.Principal, in.Group)
				}
				p.Groups[in.Group] = slices.DeleteFunc(members, func(m string) bool { return m == in.Principal })
				return nil
			}))
		})

	huma.Register(api, op("list-policy-rules", http.MethodGet, "/v1/policy/rules", "List Flow rules"),
		func(ctx context.Context, _ *struct{}) (*struct{ Body []policyRuleResponse }, error) {
			if err := read(ctx); err != nil {
				return nil, err
			}
			_, p := active()
			protected := policy.ProtectedRules(p)
			out := make([]policyRuleResponse, len(p.Flow))
			for i, r := range p.Flow {
				out[i] = policyRuleResponse{Rule: r, Protected: protected[i]}
			}
			return &struct{ Body []policyRuleResponse }{Body: out}, nil
		})

	ruleWritten := func(ctx context.Context, id string, rev *domain.PolicyRevision, err error) (*policyRuleWriteOutput, error) {
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out := &policyRuleWriteOutput{}
		out.Body.Revision, out.Body.RuleID = committed(ctx, rev), id
		return out, nil
	}

	create := op("create-policy-rule", http.MethodPost, "/v1/policy/rules", "Add a Flow rule")
	create.DefaultStatus = http.StatusCreated
	huma.Register(api, create,
		func(ctx context.Context, in *struct {
			Body struct {
				ID               string   `json:"id,omitempty"`
				Description      string   `json:"description,omitempty"`
				Project          string   `json:"project" minLength:"1"`
				Instances        []string `json:"instances,omitempty" doc:"Limit the rule to these instances (IDs or keys; keys are saved as IDs) of the project; empty for all"`
				Principals       []string `json:"principals" minItems:"1"`
				Capabilities     []string `json:"capabilities" minItems:"1"`
				ExpectedRevision *int64   `json:"expected_revision,omitempty"`
				Comment          string   `json:"comment,omitempty"`
			}
		}) (*policyRuleWriteOutput, error) {
			b := in.Body
			id := b.ID
			if id == "" {
				id = policy.NewRuleID()
			}
			c := policyChange(ctx, authz, policy.RevisionAPI, b.Comment, b.ExpectedRevision)
			rev, err := mgr.Mutate(ctx, c, func(p *policy.Policy) error {
				if err := ruleNames(b.Principals); err != nil {
					return err
				}
				if _, err := ruleIndex(p, id); err == nil {
					return fmt.Errorf("%w: policy rule %q", domain.ErrAlreadyExists, id)
				}
				p.Flow = append(p.Flow, policy.Rule{
					ID: id, Description: b.Description, Project: b.Project, Instances: b.Instances,
					Principals: b.Principals, Capabilities: b.Capabilities,
				})
				return nil
			})
			return ruleWritten(ctx, id, rev, err)
		})

	huma.Register(api, op("update-policy-rule", http.MethodPatch, "/v1/policy/rules/{id}", "Update a Flow rule"),
		func(ctx context.Context, in *struct {
			ID   string `path:"id"`
			Body struct {
				Description      *string   `json:"description,omitempty"`
				Project          *string   `json:"project,omitempty"`
				Instances        *[]string `json:"instances,omitempty" doc:"Replaces the rule's instances (IDs or keys; keys are saved as IDs); [] removes the limit"`
				Principals       []string  `json:"principals,omitempty"`
				Capabilities     []string  `json:"capabilities,omitempty"`
				ExpectedRevision *int64    `json:"expected_revision,omitempty"`
				Comment          string    `json:"comment,omitempty"`
			}
		}) (*policyRuleWriteOutput, error) {
			b := in.Body
			c := policyChange(ctx, authz, policy.RevisionAPI, b.Comment, b.ExpectedRevision)
			rev, err := mgr.Mutate(ctx, c, func(p *policy.Policy) error {
				i, err := ruleIndex(p, in.ID)
				if err != nil {
					return err
				}
				r := &p.Flow[i]
				if b.Description != nil {
					r.Description = *b.Description
				}
				if b.Project != nil {
					r.Project = *b.Project
				}
				if b.Instances != nil {
					r.Instances = *b.Instances
				}
				if b.Principals != nil {
					if err := ruleNames(b.Principals); err != nil {
						return err
					}
					r.Principals = b.Principals
				}
				if b.Capabilities != nil {
					r.Capabilities = b.Capabilities
				}
				return nil
			})
			return ruleWritten(ctx, in.ID, rev, err)
		})

	huma.Register(api, op("delete-policy-rule", http.MethodDelete, "/v1/policy/rules/{id}", "Delete a Flow rule"),
		func(ctx context.Context, in *struct {
			ID string `path:"id"`
			PolicyWriteParams
		}) (*policyWriteOutput, error) {
			c, err := in.change(ctx, authz, policy.RevisionAPI)
			if err != nil {
				return nil, err
			}
			return written(ctx)(mgr.Mutate(ctx, c, func(p *policy.Policy) error {
				i, err := ruleIndex(p, in.ID)
				if err != nil {
					return err
				}
				p.Flow = slices.Delete(p.Flow, i, i+1)
				return nil
			}))
		})
}
