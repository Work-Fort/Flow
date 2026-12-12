// SPDX-License-Identifier: GPL-2.0-only
package daemon

import (
	"net/http"

	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// MCPDeps holds the dependencies injected into MCP tool handlers.
type MCPDeps struct {
	Store domain.Store
	Svc   *workflow.Service
	Authz *AuthzService
}

// NewMCPHandler creates the mcp-go StreamableHTTPServer and returns it as
// an http.Handler ready to be mounted on /mcp.
func NewMCPHandler(deps MCPDeps) http.Handler {
	mcpServer := server.NewMCPServer(
		"flow",
		"1.0",
		server.WithToolCapabilities(false),
	)

	RegisterTools(mcpServer, deps)

	httpServer := server.NewStreamableHTTPServer(mcpServer)

	return httpServer
}
