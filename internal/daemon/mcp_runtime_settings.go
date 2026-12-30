// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// registerRuntimeSettingsTools registers the MCP form of /v1/settings/runtime.
func registerRuntimeSettingsTools(s *server.MCPServer, deps MCPDeps) {
	answer := func(out *flowv1.GetRuntimeSettingsResponse, err error) (*mcp.CallToolResult, error) {
		if err != nil {
			p := runtimeSettingsProblem(err)
			return mcp.NewToolResultError(p.GetCode() + ": " + p.GetDetail()), nil
		}
		body, err := wire.Marshal(out)
		if err != nil {
			return nil, err
		}
		return mcp.NewToolResultText(string(body)), nil
	}
	const unavailable = "runtime settings are not available"

	s.AddTool(
		mcp.NewTool("get_runtime_settings",
			mcp.WithDescription("Read the settings of Flow that can be changed while it runs. They are in effect only if applied_revision equals saved_revision; apply_error says why not. Needs settings:read."),
		),
		func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if deps.RuntimeSettings == nil {
				return mcp.NewToolResultError(unavailable), nil
			}
			return answer(deps.RuntimeSettings.get(ctx))
		},
	)

	s.AddTool(
		mcp.NewTool("update_runtime_settings",
			mcp.WithDescription("Change settings of Flow while it runs; settings that are left out stay as they are. A saved change is in effect only if applied_revision equals saved_revision in the answer. Needs settings:read and settings:write."),
			mcp.WithString("expected_revision", mcp.Required(), mcp.Description("saved_revision from get_runtime_settings")),
			mcp.WithString("auto_switch", mcp.Enum("AUTO_SWITCH_MODE_OFF", "AUTO_SWITCH_MODE_DRY_RUN", "AUTO_SWITCH_MODE_ON"),
				mcp.Description("Switching agents between model accounts. DRY_RUN only reports the switches, but pool_reset rules still fire")),
			mcp.WithBoolean("wake_controller", mcp.Description("Start sleeping agents that have a wake waiting")),
			mcp.WithBoolean("advertise_notification_path", mcp.Description("Name the notification stream in the service manifest, so that clients subscribe to it")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if deps.RuntimeSettings == nil {
				return mcp.NewToolResultError(unavailable), nil
			}
			return answer(deps.RuntimeSettings.patch(ctx, func() ([]byte, error) { return json.Marshal(req.GetArguments()) }))
		},
	)
}
