// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"net/http"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	flowauth "github.com/Work-Fort/Flow/internal/auth"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// MCPDeps holds the dependencies injected into MCP tool handlers.
type MCPDeps struct {
	Store domain.Store
	Svc   *workflow.Service
	Authz *AuthzService
	Holds *HoldControl
	// RuntimeSettings is nil without a store.
	RuntimeSettings *runtimeSettingsAPI
}

// NewMCPHandler creates the mcp-go StreamableHTTPServer and returns it as
// an http.Handler ready to be mounted on /mcp.
func NewMCPHandler(deps MCPDeps) http.Handler {
	mcpServer := server.NewMCPServer(
		"flow",
		"1.0",
		server.WithToolCapabilities(false),
		server.WithToolHandlerMiddleware(rejectRestrictedScope),
	)

	RegisterTools(mcpServer, deps)

	httpServer := server.NewStreamableHTTPServer(mcpServer)

	return httpServer
}

// rejectRestrictedScope refuses every tool call from a scope-restricted token.
// The auth middleware already blocks /mcp for them; this is defense in depth.
func rejectRestrictedScope(next server.ToolHandlerFunc) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if id, ok := flowauth.IdentityFromContext(ctx); ok && id.RestrictedScope != "" {
			return mcp.NewToolResultError("permission denied: token audience restricted to POST /v1/refs"), nil
		}
		return next(ctx, req)
	}
}
