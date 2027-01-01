// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"

	"github.com/Work-Fort/Proto/wire"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"google.golang.org/protobuf/proto"
)

// registerRuntimeSettingsTools registers the MCP form of /v1/settings/runtime.
func registerRuntimeSettingsTools(s *server.MCPServer, deps MCPDeps) {
	answer := func(out proto.Message, err error) (*mcp.CallToolResult, error) {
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
			mcp.WithDescription("Read the settings of Flow that can be changed while it runs. They are in effect only if applied_revision equals saved_revision; apply_error says why not. Needs settings:read, which policy:operate includes."),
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
			mcp.WithDescription("Change settings of Flow while it runs; settings that are left out stay as they are. A saved change is in effect only if applied_revision equals saved_revision in the answer. Needs settings:read and settings:write, which policy:operate includes."),
			mcp.WithString("expected_revision", mcp.Required(), mcp.Description("saved_revision from get_runtime_settings")),
			mcp.WithString("auto_switch", mcp.Enum("AUTO_SWITCH_MODE_OFF", "AUTO_SWITCH_MODE_DRY_RUN", "AUTO_SWITCH_MODE_ON"),
				mcp.Description("Switching agents between model accounts. DRY_RUN only reports the switches, but pool_reset rules still fire")),
			mcp.WithBoolean("wake_controller", mcp.Description("Start sleeping agents that have a wake waiting")),
			mcp.WithBoolean("advertise_notification_path", mcp.Description("Name the notification stream in the service manifest, so that clients subscribe to it")),
			mcp.WithNumber("worker_timeout_seconds", mcp.Min(0), mcp.Description("How long a run of a new worker may take, in whole seconds; 0 is unlimited. An instance's runtime max_duration_sec wins. Running workers keep theirs")),
			mcp.WithString("nexus_vm_image", mcp.Description("Image of new Nexus workers; \"\" clears it, and then none start without an image of their instance")),
			mcp.WithString("nexus_network", mcp.Description("Network (ID or name) of new Nexus workers; \"\" is the default one")),
			mcp.WithObject("nexus_worker_shares", mcp.Description(`Shares of workers whose instance lists none, instead of all current ones: {"shares": ["name"]}; {} clears them`)),
			mcp.WithObject("nexus_urls", mcp.Description(`Nexus servers that workers start on, instead of all current ones: {"urls": ["https://host:port"]}; {} clears them. Each must be approved, see get_nexus_origins`)),
			mcp.WithString("default_nexus_jobs_url", mcp.Description("Nexus server for the jobs of every project; \"\" clears it. It must be approved")),
			mcp.WithObject("scoped_nexus_jobs_urls", mcp.Description(`Nexus servers for the jobs of some projects and instances, instead of all current ones: {"destinations": [{"url": "https://host:port", "scopes": ["prj_...", "ins_..."]}]}; {} clears them. Each must be approved`)),
			mcp.WithObject("nexus_webhook_subscriptions", mcp.Description(`Flow's webhook subscriptions in Nexus, instead of all current ones: {"subscriptions": [{"subscription_id": "wh_..."}]}; {} clears them`)),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if deps.RuntimeSettings == nil {
				return mcp.NewToolResultError(unavailable), nil
			}
			return answer(deps.RuntimeSettings.patch(ctx, func() ([]byte, error) { return json.Marshal(req.GetArguments()) }))
		},
	)

	s.AddTool(
		mcp.NewTool("get_nexus_origins",
			mcp.WithDescription("Read which Nexus servers may get which of Flow's credentials and for what, and what is blocked because an approval is missing. Needs settings:read or policy:operate."),
		),
		func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if deps.RuntimeSettings == nil {
				return mcp.NewToolResultError(unavailable), nil
			}
			return answer(deps.RuntimeSettings.getOrigins(ctx))
		},
	)

	const approvals = `Each is {"url": "https://host:port", "credential": "NEXUS_CREDENTIAL_...", "purpose": "NEXUS_PURPOSE_..."}`
	s.AddTool(
		mcp.NewTool("update_nexus_origins",
			mcp.WithDescription("Approve Nexus servers for a credential and a purpose, or take approvals back. Without an approval Flow sends a server nothing, also for active runs and jobs, which then wait. Needs policy:operate."),
			mcp.WithString("expected_revision", mcp.Required(), mcp.Description("revision from get_nexus_origins")),
			mcp.WithArray("add", mcp.Description("Approvals to add. "+approvals), mcp.Items(map[string]any{"type": "object"})),
			mcp.WithArray("remove", mcp.Description("Approvals to take back. "+approvals), mcp.Items(map[string]any{"type": "object"})),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if deps.RuntimeSettings == nil {
				return mcp.NewToolResultError(unavailable), nil
			}
			return answer(deps.RuntimeSettings.patchOrigins(ctx, func() ([]byte, error) { return json.Marshal(req.GetArguments()) }))
		},
	)
}
