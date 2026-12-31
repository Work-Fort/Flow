// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// ListPrincipalsInput is the query of GET /v1/principals.
type ListPrincipalsInput struct {
	Kind string `query:"kind" doc:"Only principals of this kind: user or agent"`
	Q    string `query:"q" doc:"Only principals whose principal, username or display name contains this, case-insensitively"`

	IfNoneMatch []string `header:"If-None-Match" doc:"ETags of earlier answers to the same caller; 304 if the answer is still the same"`
}

// ListPrincipalsOutput is the response of GET /v1/principals.
type ListPrincipalsOutput struct {
	Status       int
	ETag         string `header:"ETag"`
	CacheControl string `header:"Cache-Control"`
	Vary         string `header:"Vary"`
	Body         listPrincipalsBody
}

type listPrincipalsBody struct {
	Principals []domain.Principal `json:"principals"`
	Available  bool               `json:"available" doc:"False when no Hive principal directory is configured or reachable; principals is then empty"`
}

// answer sets the caching headers, and the status: 304 if one of the caller's
// ETags is that of the body. The ETag covers the caller and what they see now,
// so it never matches for another caller or after a change of their teams.
func (o *ListPrincipalsOutput) answer(ctx context.Context, ifNoneMatch []string) (*ListPrincipalsOutput, error) {
	id, _ := flowauth.IdentityFromContext(ctx)
	raw, err := json.Marshal([]any{id.Issuer, id.Subject, id.Username, id.AuthMethod, id.External, o.Body})
	if err != nil {
		return nil, err
	}
	o.ETag = fmt.Sprintf(`"%x"`, sha256.Sum256(raw))
	o.CacheControl, o.Vary = "private, no-cache", "Authorization"
	o.Status = http.StatusOK
	for _, tag := range ifNoneMatch {
		if strings.TrimPrefix(strings.TrimSpace(tag), "W/") == o.ETag {
			o.Status = http.StatusNotModified
		}
	}
	return o, nil
}

func registerPrincipalRoutes(api huma.API, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "list-principals",
		Method:      http.MethodGet,
		Path:        "/v1/principals",
		Summary:     "List the people and agents of the Hive principal directory",
		Description: "Needs agent:read on at least one project, or policy:operate. Callers with agent:read on every project (\"*\") or policy:operate get the whole directory; others get themselves and the members of the teams they are in now, with only those teams. Used, for example, to pick an assignee. Without Hive the list is empty and available is false.",
		Tags:        []string{"Principals"},
	}, func(ctx context.Context, input *ListPrincipalsInput) (*ListPrincipalsOutput, error) {
		if err := authz.AuthorizeAnywhere(ctx, "agent:read"); err != nil && !authz.seesAllPrincipals(ctx) {
			return nil, humaAuthzErr(err)
		}
		out := &ListPrincipalsOutput{}
		out.Body.Principals = []domain.Principal{}
		kind := strings.ToLower(strings.TrimSpace(input.Kind))
		if kind != "" && kind != "user" && kind != "agent" {
			return nil, huma.Error422UnprocessableEntity("kind must be user or agent")
		}
		dir := svc.Principals()
		if dir == nil {
			return out.answer(ctx, input.IfNoneMatch)
		}
		list, err := dir.ListPrincipals(ctx)
		if err != nil {
			log.Warn("hive principal directory unavailable", "err", err)
			return out.answer(ctx, input.IfNoneMatch)
		}
		out.Body.Available = true
		// Before the search, which would otherwise tell who is hidden.
		list = authz.visiblePrincipals(ctx, list)
		q := strings.ToLower(strings.TrimSpace(input.Q))
		for _, p := range list {
			if kind != "" && !strings.EqualFold(p.Kind, kind) {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(p.Principal), q) &&
				!strings.Contains(strings.ToLower(p.Username), q) && !strings.Contains(strings.ToLower(p.DisplayName), q) {
				continue
			}
			if p.Teams == nil {
				p.Teams = []string{}
			}
			out.Body.Principals = append(out.Body.Principals, p)
		}
		return out.answer(ctx, input.IfNoneMatch)
	})
}
