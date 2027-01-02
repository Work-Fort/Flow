// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"
	"math"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

// preferencesOutput is a workfort.flow.v1 preferences response as ProtoJSON.
type preferencesOutput struct {
	ContentType string `header:"Content-Type"`
	Body        []byte
}

func newPreferencesOutput(m proto.Message) (*preferencesOutput, error) {
	body, err := wire.Marshal(m)
	if err != nil {
		return nil, err
	}
	return &preferencesOutput{ContentType: "application/json", Body: body}, nil
}

// preferencePrincipal is the caller's name in the preference store, "" without
// an authenticated caller.
func preferencePrincipal(ctx context.Context) string {
	id, _ := flowauth.IdentityFromContext(ctx)
	return domain.PreferencePrincipal(id.CanonicalName())
}

// callerPreferences returns the caller's preferences, empty without an
// authenticated caller.
func callerPreferences(ctx context.Context, store domain.UserPreferenceStore) (*domain.UserPreferences, error) {
	who := preferencePrincipal(ctx)
	if who == "" {
		return &domain.UserPreferences{}, nil
	}
	return store.GetUserPreferences(ctx, who)
}

func preferencesToProto(p *domain.UserPreferences) *flowv1.UserPreferences {
	out := &flowv1.UserPreferences{}
	if p.BadgeDueWithin != nil {
		out.BadgeDueWithin = durationpb.New(*p.BadgeDueWithin)
	}
	if m := p.NoticeMentions; m != (domain.NoticeMentions{}) {
		out.NoticeMentions = &flowv1.NoticeMentions{
			Comments: m.Comments, Reviews: m.Reviews, Status: m.Status, GateCards: m.GateCards,
		}
	}
	out.QuickViewDiscussionHidden = p.QuickViewDiscussionHidden
	out.WorkspaceViews, out.WorkspaceScopes = p.WorkspaceViews, p.WorkspaceScopes
	return out
}

// updatePreferences applies req to the preferences of who. It checks all of req
// before it stores anything.
func updatePreferences(ctx context.Context, store domain.UserPreferenceStore, who string, req *flowv1.UpdateMyPreferencesRequest) error {
	within, mentions := req.GetPreferences().GetBadgeDueWithin(), req.GetPreferences().GetNoticeMentions()
	if within != nil && req.GetClearBadgeDueWithin() {
		return fmt.Errorf("%w: give either preferences.badge_due_within or clear_badge_due_within", domain.ErrValidation)
	}
	if mentions != nil && req.GetClearNoticeMentions() {
		return fmt.Errorf("%w: give either preferences.notice_mentions or clear_notice_mentions", domain.ErrValidation)
	}
	// AsDuration caps what a time.Duration can't hold.
	d := within.AsDuration()
	if within != nil && (within.CheckValid() != nil || d < 0 || d == math.MaxInt64) {
		return fmt.Errorf("%w: badge_due_within must be zero or more, and less than 292 years", domain.ErrValidation)
	}
	views, scopes := req.GetPreferences().GetWorkspaceViews(), req.GetPreferences().GetWorkspaceScopes()
	if err := domain.ValidateWorkspacePreferences(views, scopes); err != nil {
		return err
	}

	// First, as only the store knows whether the entries fit.
	if len(views)+len(scopes) > 0 {
		if err := store.SetWorkspacePreferences(ctx, who, views, scopes); err != nil {
			return err
		}
	}
	if p := req.GetPreferences(); p != nil && p.QuickViewDiscussionHidden != nil {
		if err := store.SetQuickViewDiscussionHidden(ctx, who, *p.QuickViewDiscussionHidden); err != nil {
			return err
		}
	}
	var err error
	switch {
	case within != nil:
		err = store.SetBadgeDueWithin(ctx, who, &d)
	case req.GetClearBadgeDueWithin():
		err = store.SetBadgeDueWithin(ctx, who, nil)
	}
	if err != nil {
		return err
	}
	switch {
	case mentions != nil:
		return store.SetNoticeMentions(ctx, who, domain.NoticeMentions{
			Comments: mentions.Comments, Reviews: mentions.Reviews, Status: mentions.Status, GateCards: mentions.GateCards,
		})
	case req.GetClearNoticeMentions():
		return store.ClearNoticeMentions(ctx, who)
	}
	return nil
}

// registerPreferenceRoutes registers the caller's own preferences. They need a
// sign-in and no capability.
func registerPreferenceRoutes(api huma.API, store domain.Store, authz *AuthzService) {
	caller := func(ctx context.Context) (string, error) {
		if err := requireIdentity(ctx, authz); err != nil {
			return "", err
		}
		who := preferencePrincipal(ctx)
		if who == "" {
			return "", huma.Error403Forbidden("missing authenticated identity")
		}
		return who, nil
	}
	responses := func(message string) map[string]*huma.Response {
		return map[string]*huma.Response{"200": {
			Description: "workfort.flow.v1." + message + ` as ProtoJSON: {"preferences":{"badge_due_within":"86400s"}}; a preference that is not set is left out`,
			Content:     map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: huma.TypeObject}}},
		}}
	}

	huma.Register(api, huma.Operation{
		OperationID: "get-my-preferences",
		Method:      http.MethodGet,
		Path:        "/v1/me/preferences",
		Summary:     "The caller's preferences",
		Tags:        []string{"Preferences"},
		Responses:   responses("GetMyPreferencesResponse"),
	}, func(ctx context.Context, _ *struct{}) (*preferencesOutput, error) {
		who, err := caller(ctx)
		if err != nil {
			return nil, err
		}
		p, err := store.GetUserPreferences(ctx, who)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return newPreferencesOutput(&flowv1.GetMyPreferencesResponse{Preferences: preferencesToProto(p)})
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-my-preferences",
		Method:      http.MethodPatch,
		Path:        "/v1/me/preferences",
		Summary:     "Change the caller's preferences",
		Description: "The body is a workfort.flow.v1.UpdateMyPreferencesRequest as ProtoJSON. A preference left out is not changed. " +
			`badge_due_within (such as "86400s") limits the action badge to items due within that time, overdue ones and items without due_at included; ` +
			"clear_badge_due_within: true turns the limit off. " +
			"notice_mentions (comments, reviews, status, gate_cards) says which of Flow's chat notices tag the caller: true also for items they requested or are assigned to, " +
			"false never, not set only where an operator configured it; clear_notice_mentions: true removes all of them. A comment that names the caller always tags them. " +
			"quick_view_discussion_hidden, workspace_views (instance ID to view) and workspace_scopes (instance ID to active or all) are how the caller set up the web UI; " +
			"the two maps are merged by key, an empty value removes the entry, and each holds at most 1000.",
		Tags:      []string{"Preferences"},
		Responses: responses("UpdateMyPreferencesResponse"),
		// The Proto decoder checks the body.
		SkipValidateBody: true,
	}, func(ctx context.Context, in *struct {
		RawBody []byte `contentType:"application/json"`
	}) (*preferencesOutput, error) {
		who, err := caller(ctx)
		if err != nil {
			return nil, err
		}
		var req flowv1.UpdateMyPreferencesRequest
		if err := wire.Unmarshal(in.RawBody, &req); err != nil {
			return nil, huma.Error400BadRequest(`request body is not an UpdateMyPreferencesRequest (durations are in seconds, such as "86400s")`)
		}
		if err := updatePreferences(ctx, store, who, &req); err != nil {
			return nil, mapSearchErr(err)
		}
		p, err := store.GetUserPreferences(ctx, who)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return newPreferencesOutput(&flowv1.UpdateMyPreferencesResponse{Preferences: preferencesToProto(p)})
	})
}

// registerPreferenceTools registers the MCP form of GET /v1/me/preferences.
func registerPreferenceTools(s *server.MCPServer, deps MCPDeps) {
	s.AddTool(
		mcp.NewTool("get_my_preferences",
			mcp.WithDescription("The caller's preferences, as GET /v1/me/preferences returns them. badge_due_within limits the action badge to items due within that time; without it the badge counts every item needing the caller's action. notice_mentions says which kinds of chat notice tag the caller. quick_view_discussion_hidden, workspace_views and workspace_scopes are how they set up the web UI."),
		),
		func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			who := preferencePrincipal(ctx)
			if who == "" {
				return mcp.NewToolResultError("missing authenticated identity"), nil
			}
			p, err := deps.Store.GetUserPreferences(ctx, who)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			raw, err := wire.Marshal(&flowv1.GetMyPreferencesResponse{Preferences: preferencesToProto(p)})
			if err != nil {
				return nil, fmt.Errorf("marshal result: %w", err)
			}
			return mcp.NewToolResultText(string(raw)), nil
		},
	)
}
