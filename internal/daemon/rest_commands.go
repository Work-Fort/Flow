// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/danielgtaylor/huma/v2"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const (
	commandsPath             = "/v1/commands"
	workItemCompletionsPath  = commandsPath + "/workitem/completions"
	milestoneCompletionsPath = commandsPath + "/milestone/completions"

	// Limits of SlashCommand.completions_endpoint (command.proto).
	completionQueryMaxBytes = 256
	completionMaxItems      = 15
)

// slashCommands are the commands Flow declares to the shell.
func slashCommands() *commonv1.SlashCommandManifest {
	return &commonv1.SlashCommandManifest{
		Version: 1,
		Commands: []*commonv1.SlashCommand{{
			Name:                "workitem",
			Aliases:             []string{"wi"},
			Description:         "Jump to a Flow work item",
			Usage:               "/workitem <id or query>",
			ArgPlaceholder:      "wi_… or title",
			RequiresArg:         true,
			Shareable:           proto.Bool(false),
			Action:              &commonv1.SlashCommandAction{Kind: "navigate", Route: "/work-items/{arg}"},
			CompletionsEndpoint: proto.String(workItemCompletionsPath),
		}, {
			Name:                "milestone",
			Aliases:             []string{"ms", "mst"},
			Description:         "Jump to a Flow milestone",
			Usage:               "/milestone <id or name>",
			ArgPlaceholder:      "name or id",
			RequiresArg:         true,
			Shareable:           proto.Bool(false),
			Action:              &commonv1.SlashCommandAction{Kind: "navigate", Route: "/milestones/{arg}"},
			CompletionsEndpoint: proto.String(milestoneCompletionsPath),
		}},
	}
}

// CompletionsInput is the query of a completions endpoint.
type CompletionsInput struct {
	Q     string `query:"q" doc:"What the user typed, at most 256 bytes of UTF-8. Empty lists without a filter."`
	Limit int    `query:"limit" default:"15" doc:"Maximum number of items, 1 to 15"`
}

// query checks the input and returns the trimmed query.
func (in *CompletionsInput) query() (string, error) {
	if len(in.Q) > completionQueryMaxBytes || !utf8.ValidString(in.Q) {
		return "", huma.Error400BadRequest(fmt.Sprintf("q must be at most %d bytes of UTF-8", completionQueryMaxBytes))
	}
	if in.Limit < 1 || in.Limit > completionMaxItems {
		return "", huma.Error400BadRequest(fmt.Sprintf("limit must be from 1 to %d", completionMaxItems))
	}
	return strings.TrimSpace(in.Q), nil
}

// commandOutput is a message of command.proto as ProtoJSON.
type commandOutput struct {
	ContentType  string `header:"Content-Type"`
	CacheControl string `header:"Cache-Control"`
	Body         []byte
}

func commandResponses(message string) map[string]*huma.Response {
	return map[string]*huma.Response{"200": {
		Description: "workfort.common.v1." + message + " as ProtoJSON; empty fields are left out",
		Content:     map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: huma.TypeObject}}},
	}}
}

func registerCommandRoutes(api huma.API, store domain.Store, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "list-commands",
		Method:      http.MethodGet,
		Path:        commandsPath,
		Summary:     "Slash commands the shell offers for Flow",
		Tags:        []string{"Commands"},
		Responses:   commandResponses("SlashCommandManifest"),
	}, func(context.Context, *struct{}) (*commandOutput, error) {
		body, err := wire.Marshal(slashCommands())
		if err != nil {
			return nil, err
		}
		return &commandOutput{ContentType: "application/json", CacheControl: "no-cache", Body: body}, nil
	})

	huma.Register(api, completionsOperation("complete-command-workitem", workItemCompletionsPath, "Complete the /workitem slash command",
		"Work items as GET /v1/items ranks them for q, an exact ID first. A q that starts with wi_ matches only IDs."),
		func(ctx context.Context, input *CompletionsInput) (*commandOutput, error) {
			return answerCompletions(ctx, authz, input, func(q string) ([]*commonv1.SlashCommandCompletion, error) {
				return completeWorkItems(ctx, newItemSearcher(store, svc, authz), q, input.Limit)
			})
		})

	huma.Register(api, completionsOperation("complete-command-milestone", milestoneCompletionsPath, "Complete the /milestone slash command",
		"Milestones whose ID, key or name matches q, an exact ID first. A q that starts with mst_ matches only IDs."),
		func(ctx context.Context, input *CompletionsInput) (*commandOutput, error) {
			return answerCompletions(ctx, authz, input, func(q string) ([]*commonv1.SlashCommandCompletion, error) {
				return completeMilestones(ctx, store, newMilestoneReader(store, authz), q, input.Limit)
			})
		})
}

func completionsOperation(id, path, summary, description string) huma.Operation {
	return huma.Operation{
		OperationID: id,
		Method:      http.MethodGet,
		Path:        path,
		Summary:     summary,
		Description: description + " What the caller may not read is left out. " +
			"400 when q is longer than 256 bytes or limit is outside 1 to 15.",
		Tags:      []string{"Commands"},
		Responses: commandResponses("SlashCommandCompletionsResponse"),
	}
}

func answerCompletions(ctx context.Context, authz *AuthzService, input *CompletionsInput,
	complete func(q string) ([]*commonv1.SlashCommandCompletion, error)) (*commandOutput, error) {
	if err := requireIdentity(ctx, authz); err != nil {
		return nil, err
	}
	q, err := input.query()
	if err != nil {
		return nil, err
	}
	items, err := complete(q)
	if err != nil {
		return nil, mapDomainErr(err)
	}
	body, err := wire.Marshal(&commonv1.SlashCommandCompletionsResponse{Items: items})
	if err != nil {
		return nil, err
	}
	// The items depend on what the caller may read.
	return &commandOutput{ContentType: "application/json", CacheControl: "no-store", Body: body}, nil
}

func completeWorkItems(ctx context.Context, x *itemSearcher, q string, limit int) ([]*commonv1.SlashCommandCompletion, error) {
	res, err := x.search(ctx, itemSearchParams{Q: q, Limit: limit})
	if err != nil {
		return nil, err
	}
	var items []*commonv1.SlashCommandCompletion
	for _, row := range res.GetItems() {
		// The shell opens the first item when the user selects none. For an ID
		// that is missing or not readable, that must not be an item whose text
		// mentions it. ID matches rank first, so none is cut off by limit.
		if hasPrefixFold(q, "wi_") && !hasPrefixFold(row.GetId(), q) {
			continue
		}
		route, ok := completionRoute(row.GetUrl())
		if !ok {
			continue
		}
		items = append(items, &commonv1.SlashCommandCompletion{
			Id:       row.GetId(),
			Label:    cmp.Or(plainLine(row.GetTitle()), row.GetId()),
			Subtitle: completionSubtitle(row.GetId(), row.GetInstanceName()),
			Badge:    plainLine(row.GetStatus()),
			Tone:     row.GetTone(),
			Route:    route,
		})
	}
	return items, nil
}

func completeMilestones(ctx context.Context, store domain.Store, reader *milestoneReader, q string, limit int) ([]*commonv1.SlashCommandCompletion, error) {
	list, err := store.ListMilestones(ctx, domain.MilestoneFilter{})
	if err != nil {
		return nil, err
	}
	type match struct {
		m    *domain.Milestone
		rank int
	}
	var matches []match
	for _, m := range list {
		if rank, ok := milestoneRank(m, q); ok {
			matches = append(matches, match{m, rank})
		}
	}
	// Stable: within a rank active, then planned, then completed, by position.
	slices.SortStableFunc(matches, func(a, b match) int { return cmp.Compare(a.rank, b.rank) })

	var items []*commonv1.SlashCommandCompletion
	for _, c := range matches {
		if len(items) == limit {
			break
		}
		if err := reader.check(ctx, c.m); errors.Is(err, domain.ErrPermissionDenied) {
			continue
		} else if err != nil {
			return nil, err
		}
		route, ok := completionRoute(milestoneURL(c.m.ID))
		if !ok {
			continue
		}
		badge, tone := milestoneBadge(c.m.Status)
		items = append(items, &commonv1.SlashCommandCompletion{
			Id:       c.m.ID,
			Label:    cmp.Or(plainLine(c.m.Name), c.m.ID),
			Subtitle: completionSubtitle(c.m.ID, c.m.Key),
			Badge:    badge,
			Tone:     tone,
			Route:    route,
		})
	}
	return items, nil
}

// milestoneRank ranks m for the query q, best (lowest) first, ignoring case. It
// is false when q doesn't match. An empty q matches every milestone equally.
func milestoneRank(m *domain.Milestone, q string) (int, bool) {
	q = strings.ToLower(q)
	id, key, name := strings.ToLower(m.ID), strings.ToLower(m.Key), strings.ToLower(m.Name)
	byID := strings.HasPrefix(q, "mst_")
	for rank, ok := range []bool{
		q == "" || id == q || id == "mst_"+q,
		!byID && key == q,
		!byID && name == q,
		strings.HasPrefix(id, q) || strings.HasPrefix(id, "mst_"+q),
		!byID && (strings.HasPrefix(key, q) || strings.HasPrefix(name, q)),
		!byID && (strings.Contains(id, q) || strings.Contains(key, q) || strings.Contains(name, q)),
	} {
		if ok {
			return rank, true
		}
	}
	return 0, false
}

func milestoneBadge(status domain.MilestoneStatus) (badge, tone string) {
	switch status {
	case domain.MilestoneStatusActive:
		return "Active", toneInfo
	case domain.MilestoneStatusPlanned:
		return "Planned", toneNeutral
	case domain.MilestoneStatusCompleted:
		return "Completed", toneSuccess
	}
	return string(status), toneNeutral
}

// milestoneURL is the canonical Flow UI link of a milestone.
func milestoneURL(id string) string { return uiRoute + "/milestones/" + url.PathEscape(id) }

// completionRoute makes a Flow UI link relative to Flow's UI route. It is false
// for a link with an ID that readers would refuse in a route.
func completionRoute(link string) (string, bool) {
	route, ok := strings.CutPrefix(link, uiRoute)
	if !ok || !strings.HasPrefix(route, "/") {
		return "", false
	}
	lower := strings.ToLower(route)
	for _, bad := range []string{"//", `\`, "%2e", "%2f", "%5c", "{", "}"} {
		if strings.Contains(lower, bad) {
			return "", false
		}
	}
	path, _, _ := strings.Cut(route, "?")
	for _, seg := range strings.Split(path, "/")[1:] {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	return route, true
}

func completionSubtitle(id, detail string) string {
	if detail = plainLine(detail); detail != "" {
		return id + " · " + detail
	}
	return id
}

// plainLine makes s a single line of text.
func plainLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}
