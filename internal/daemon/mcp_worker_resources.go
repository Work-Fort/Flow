// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Flow/internal/domain"
)

// registerWorkerResourceTools registers the MCP form of /v1/worker-resources.
func registerWorkerResourceTools(s *server.MCPServer, deps MCPDeps) {
	s.AddTool(
		mcp.NewTool("list_worker_resources",
			mcp.WithDescription("List which instances and projects own the Nexus shares and drives that workers use."),
			mcp.WithString("kind", mcp.Description("Only this kind: share or drive")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			list, err := readableWorkerResources(ctx, deps.Svc, deps.Authz, req.GetString("kind", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(list)
		},
	)

	s.AddTool(
		mcp.NewTool("set_worker_resource",
			mcp.WithDescription("Replace the owners of a Nexus share or drive. Needs policy:operate. An empty list removes the record."),
			mcp.WithString("kind", mcp.Required(), mcp.Description("share or drive")),
			mcp.WithString("name", mcp.Required(), mcp.Description("Name in Nexus, not an ID; <parent>/* stands for every account folder of a share")),
			mcp.WithArray("owners", mcp.Required(), mcp.Description(`Owners, each {"kind": "instance" or "project", "id": "<ID or key>"}`),
				mcp.Items(map[string]any{"type": "object", "properties": map[string]any{
					"kind": map[string]any{"type": "string", "enum": []string{"instance", "project"}},
					"id":   map[string]any{"type": "string"},
				}, "required": []string{"kind", "id"}})),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			// A missing or misspelled list must not remove the owners.
			var owners []workerResourceOwnerIO
			if err := json.Unmarshal(jsonArg(req, "owners"), &owners); err != nil || owners == nil {
				return mcp.NewToolResultError(fmt.Sprintf("%v: owners must be a list of objects with kind and id", domain.ErrValidation)), nil
			}
			r, err := setWorkerResource(ctx, deps.Store, deps.Svc, deps.Authz, req.GetString("kind", ""), req.GetString("name", ""), owners)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(r)
		},
	)

	s.AddTool(
		mcp.NewTool("check_worker_resources",
			mcp.WithDescription("List the shares and drives that workers would be refused now, the credential shares allowed only by the Hive profile and the project's team (implicit), and resources with several owners or none."),
		),
		func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			out, err := checkWorkerResources(ctx, deps.Store, deps.Svc, deps.Authz)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(out)
		},
	)
}
