// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// registerCommentTools adds the work item discussion and attachment tools, with the same
// authorization as their REST routes.
func registerCommentTools(s *server.MCPServer, deps MCPDeps) {
	s.AddTool(
		mcp.NewTool("comment_work_item",
			mcp.WithDescription("Comment on a work item. By default a compact notice goes to the item's Sharkfin channel, pinging an assigned agent, the @handles in the body (not those in quoted lines or code) and people whose preferences ask for it."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithString("body", mcp.Required(), mcp.Description("Markdown text")),
			mcp.WithString("kind", mcp.Description("comment (default) or review")),
			mcp.WithArray("attachment_ids", mcp.WithStringItems(), mcp.Description("Attachments of the item to show with the comment")),
			mcp.WithBoolean("notify_sharkfin", mcp.Description("Post a notice to the item's Sharkfin channel (default true)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, policy.CapWorkItemCreate, deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			kind := req.GetString("kind", "")
			if kind != "" && kind != "comment" && kind != "review" {
				return mcp.NewToolResultError("kind must be comment or review"), nil
			}
			c, notice, err := deps.Svc.CreateComment(ctx, workflow.CreateCommentRequest{
				WorkItemID: id, AuthorPrincipal: resolveActorFromContext(ctx, ""), Body: req.GetString("body", ""),
				AttachmentIDs: req.GetStringSlice("attachment_ids", nil), Kind: kind,
				NotifySharkfin: req.GetBool("notify_sharkfin", true),
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			out := commentToResponse(deps.Svc, c, attachmentsByID(ctx, deps.Svc, id))
			if notice != nil {
				out.SharkfinNotice = &commentNoticeResponse{Channel: notice.Channel, MessageID: notice.MessageID, Mentions: notice.Mentions, Error: notice.Error}
			}
			return jsonResult(out)
		},
	)

	s.AddTool(
		mcp.NewTool("list_work_item_comments",
			mcp.WithDescription("List a work item's discussion, oldest first; deleted comments keep their place without body."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, "work_item:read", deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			list, err := deps.Svc.ListComments(ctx, id)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			atts := attachmentsByID(ctx, deps.Svc, id)
			out := make([]commentResponse, len(list))
			for i, c := range list {
				out[i] = commentToResponse(deps.Svc, c, atts)
			}
			return jsonResult(out)
		},
	)

	s.AddTool(
		mcp.NewTool("get_work_item_attachment",
			mcp.WithDescription("Get a work item attachment's metadata with short-lived signed URLs: download_url (saves the file) and url (inline). Both are relative to Flow's base URL and need no Authorization until url_expires_at. The CLI downloads it with: flow items attachment get <item-id> <att-id>."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithString("attachment_id", mcp.Required(), mcp.Description("Attachment ID (att_...)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, "work_item:read", deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			a, err := deps.Svc.GetAttachment(ctx, id, req.GetString("attachment_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(attachmentToResponse(deps.Svc, a, 0))
		},
	)
}
