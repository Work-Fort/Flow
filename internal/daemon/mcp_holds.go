// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"google.golang.org/protobuf/proto"
)

// protoResult returns m as ProtoJSON text.
func protoResult(m proto.Message) (*mcp.CallToolResult, error) {
	raw, err := wire.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("marshal result: %w", err)
	}
	return mcp.NewToolResultText(string(raw)), nil
}

// holdToolError answers a refused hold call; a conflict is its HoldConflict.
func holdToolError(err error) (*mcp.CallToolResult, error) {
	if c := holdConflictProto(err); c != nil {
		raw, merr := wire.Marshal(c)
		if merr != nil {
			return nil, fmt.Errorf("marshal result: %w", merr)
		}
		return mcp.NewToolResultError(string(raw)), nil
	}
	return mcp.NewToolResultError(err.Error()), nil
}

var errHoldsUnavailable = errors.New("holds are not available")

// registerHoldTools registers the hold tools, the MCP form of /v1/holds.
func registerHoldTools(s *server.MCPServer, deps MCPDeps) {
	s.AddTool(
		mcp.NewTool("create_hold",
			mcp.WithDescription("Hold a worker or persistent agent (people only). Returns the target's open hold if it has one."),
			mcp.WithString("target_kind", mcp.Required(), mcp.Description("worker or agent")),
			mcp.WithString("target_id", mcp.Required(), mcp.Description("wkr_<work item ID> or the Hive agent ID")),
			mcp.WithString("reason", mcp.Description("Why the target is held")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if deps.Holds == nil {
				return holdToolError(errHoldsUnavailable)
			}
			if _, named := req.GetArguments()["actor"]; named {
				return holdToolError(errHoldForbidden) // delegates use the delegated REST routes
			}
			h, _, err := deps.Holds.Create(ctx, &flowv1.CreateHoldRequest{
				TargetKind: req.GetString("target_kind", ""), TargetId: req.GetString("target_id", ""), Reason: req.GetString("reason", ""),
			})
			if err != nil {
				return holdToolError(err)
			}
			return protoResult(h)
		},
	)
	s.AddTool(
		mcp.NewTool("get_hold",
			mcp.WithDescription("Get a hold by ID."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Hold ID (hld_...)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if deps.Holds == nil {
				return holdToolError(errHoldsUnavailable)
			}
			h, err := deps.Holds.Get(ctx, req.GetString("id", ""))
			if err != nil {
				return holdToolError(err)
			}
			return protoResult(h)
		},
	)
	s.AddTool(
		mcp.NewTool("active_hold",
			mcp.WithDescription("Tell whether a target has an open hold."),
			mcp.WithString("target", mcp.Required(), mcp.Description("<kind>:<id>, for example worker:wkr_wi_073f0387")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if deps.Holds == nil {
				return holdToolError(errHoldsUnavailable)
			}
			resp, err := deps.Holds.Active(ctx, req.GetString("target", ""))
			if err != nil {
				return holdToolError(err)
			}
			return protoResult(resp)
		},
	)
	s.AddTool(
		mcp.NewTool("release_hold",
			mcp.WithDescription("Release a hold of the given generation (people only)."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Hold ID (hld_...)")),
			mcp.WithNumber("generation", mcp.Required(), mcp.Description("The hold's generation")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if deps.Holds == nil {
				return holdToolError(errHoldsUnavailable)
			}
			if _, named := req.GetArguments()["actor"]; named {
				return holdToolError(errHoldForbidden) // delegates use the delegated REST routes
			}
			gen := req.GetFloat("generation", -1)
			if gen < 0 || gen > float64(^uint32(0)) || gen != float64(uint32(gen)) {
				return mcp.NewToolResultError("generation must be a whole number"), nil
			}
			h, err := deps.Holds.Release(ctx, req.GetString("id", ""), &flowv1.ReleaseHoldRequest{Generation: uint32(gen)})
			if err != nil {
				return holdToolError(err)
			}
			return protoResult(h)
		},
	)
}
