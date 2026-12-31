// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"net/http"
	"net/url"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
)

func botPath(projectIDOrKey string) string {
	return "/v1/projects/" + url.PathEscape(projectIDOrKey) + "/bot"
}

// GetProjectBot returns the bot of a project (needs project:read). A project
// without one gives an [APIError] with status 404.
func (c *APIClient) GetProjectBot(ctx context.Context, projectIDOrKey string) (*flowv1.ProjectBot, error) {
	var res flowv1.ProjectBot
	if err := c.protoCall(ctx, http.MethodGet, botPath(projectIDOrKey), nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// CreateProjectBot gives a project its bot (needs bot:manage). Unless the caller
// brings a key, the answer has the new one, which no other answer has.
func (c *APIClient) CreateProjectBot(ctx context.Context, projectIDOrKey string, req *flowv1.CreateProjectBotRequest) (*flowv1.ProjectBotKeyResponse, error) {
	var res flowv1.ProjectBotKeyResponse
	if err := c.protoCall(ctx, http.MethodPost, botPath(projectIDOrKey), req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// RotateProjectBotKey replaces the key of a project's bot (needs bot:manage). The
// old key stops working.
func (c *APIClient) RotateProjectBotKey(ctx context.Context, projectIDOrKey string) (*flowv1.ProjectBotKeyResponse, error) {
	var res flowv1.ProjectBotKeyResponse
	if err := c.protoCall(ctx, http.MethodPost, botPath(projectIDOrKey)+"/rotate-key", nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// DeleteProjectBot deletes the bot of a project and its key (needs bot:manage).
func (c *APIClient) DeleteProjectBot(ctx context.Context, projectIDOrKey string) error {
	_, err := c.DoJSON(ctx, http.MethodDelete, botPath(projectIDOrKey), nil, nil)
	return err
}
