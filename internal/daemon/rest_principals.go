// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"net/http"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// ListPrincipalsInput is the query of GET /v1/principals.
type ListPrincipalsInput struct {
	Kind string `query:"kind" doc:"Only principals of this kind: user or agent"`
	Q    string `query:"q" doc:"Only principals whose principal, username or display name contains this, case-insensitively"`
}

// ListPrincipalsOutput is the response of GET /v1/principals.
type ListPrincipalsOutput struct {
	Body struct {
		Principals []domain.Principal `json:"principals"`
		Available  bool               `json:"available" doc:"False when no Hive principal directory is configured or reachable; principals is then empty"`
	}
}

func registerPrincipalRoutes(api huma.API, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "list-principals",
		Method:      http.MethodGet,
		Path:        "/v1/principals",
		Summary:     "List the people and agents of the Hive principal directory",
		Description: "Needs agent:read on at least one project. Used, for example, to pick an assignee. Without Hive the list is empty and available is false.",
		Tags:        []string{"Principals"},
	}, func(ctx context.Context, input *ListPrincipalsInput) (*ListPrincipalsOutput, error) {
		if err := authz.AuthorizeAnywhere(ctx, "agent:read"); err != nil {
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
			return out, nil
		}
		list, err := dir.ListPrincipals(ctx)
		if err != nil {
			log.Warn("hive principal directory unavailable", "err", err)
			return out, nil
		}
		out.Body.Available = true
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
		return out, nil
	})
}
