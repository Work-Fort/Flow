// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	// BuiltinAccessRequestTemplateID is the seeded template ID for zero-trust access ticketing.
	BuiltinAccessRequestTemplateID = "tpl_builtin_access_request"
	// BuiltinDualForgeSDLCTemplateID is the seeded template ID for Combine <-> GitHub SDLC pipelines.
	BuiltinDualForgeSDLCTemplateID = "tpl_builtin_dual_forge_sdlc"
	// BuiltinHumanActionTemplateID is the seeded template ID for tasks a
	// person (or agent) is asked to do and complete or decline.
	BuiltinHumanActionTemplateID = "tpl_builtin_human_action"
	// BuiltinMemoryReviewTemplateID holds the items of memory reviews.
	BuiltinMemoryReviewTemplateID = "tpl_builtin_memory_review"
)

// SeedBuiltinTemplates idempotently inserts Flow's built-in process templates
// (access-request, dual-forge-sdlc, human-action and memory-review). Existing templates with matching IDs are
// left intact so operator customizations are preserved.
func SeedBuiltinTemplates(ctx context.Context, store domain.TemplateStore) error {
	for _, tpl := range []*domain.WorkflowTemplate{
		builtinAccessRequestTemplate(),
		builtinDualForgeSDLCTemplate(),
		builtinHumanActionTemplate(),
		builtinMemoryReviewTemplate(),
	} {
		if _, err := store.GetTemplate(ctx, tpl.ID); err == nil {
			continue
		} else if !errors.Is(err, domain.ErrNotFound) {
			return fmt.Errorf("check template %q: %w", tpl.ID, err)
		}
		if err := store.CreateTemplate(ctx, tpl); err != nil && !errors.Is(err, domain.ErrAlreadyExists) {
			return fmt.Errorf("seed template %q: %w", tpl.ID, err)
		}
	}
	return nil
}

func builtinAccessRequestTemplate() *domain.WorkflowTemplate {
	const id = BuiltinAccessRequestTemplateID
	return &domain.WorkflowTemplate{
		ID:          id,
		Key:         domain.BuiltinTemplateKeys[id],
		Name:        "access-request",
		Description: "Zero-trust cross-repo/resource access ticket with mandatory non-self gate approval and audit logging.",
		Version:     1,
		Steps: []domain.Step{
			{ID: "stp_ar_requested", TemplateID: id, Key: "requested", Name: "Requested", Type: domain.StepTypeTask, Position: 0},
			{
				ID: "stp_ar_approval", TemplateID: id, Key: "approval", Name: "Owner/Infra Approval", Type: domain.StepTypeGate, Position: 1,
				Approval: &domain.ApprovalConfig{
					Mode:              domain.ApprovalModeAny,
					RequiredApprovers: 1,
					RejectionStepID:   "stp_ar_denied",
					NoSelfApproval:    true,
				},
			},
			{ID: "stp_ar_approved", TemplateID: id, Key: "approved", Name: "Approved", Type: domain.StepTypeTask, Position: 2},
			{ID: "stp_ar_denied", TemplateID: id, Key: "denied", Name: "Denied", Type: domain.StepTypeTask, Position: 3},
			{ID: "stp_ar_revoked", TemplateID: id, Key: "revoked", Name: "Revoked", Type: domain.StepTypeTask, Position: 4},
		},
		Transitions: []domain.Transition{
			{ID: "trn_ar_submit", TemplateID: id, Key: "submit", Name: "Submit for Approval", FromStepID: "stp_ar_requested", ToStepID: "stp_ar_approval"},
			{ID: "trn_ar_approve", TemplateID: id, Key: "approve", Name: "Grant Access", FromStepID: "stp_ar_approval", ToStepID: "stp_ar_approved"},
			{ID: "trn_ar_deny", TemplateID: id, Key: "deny", Name: "Deny Access", FromStepID: "stp_ar_approval", ToStepID: "stp_ar_denied"},
			{ID: "trn_ar_revoke", TemplateID: id, Key: "revoke", Name: "Revoke Access", FromStepID: "stp_ar_approved", ToStepID: "stp_ar_revoked"},
		},
		IntegrationHooks: []domain.IntegrationHook{
			{
				ID: "ih_ar_notify_submit", TemplateID: id, TransitionID: "trn_ar_submit",
				Event: "on_transition", AdapterType: "chat", Action: "post_message",
				Config: json.RawMessage(`{"template":"Access request submitted: {{item.title}}"}`),
			},
			{
				ID: "ih_ar_notify_approve", TemplateID: id, TransitionID: "trn_ar_approve",
				Event: "on_transition", AdapterType: "chat", Action: "post_message",
				Config: json.RawMessage(`{"template":"Access request approved: {{item.title}}"}`),
			},
			{
				ID: "ih_ar_notify_deny", TemplateID: id, TransitionID: "trn_ar_deny",
				Event: "on_transition", AdapterType: "chat", Action: "post_message",
				Config: json.RawMessage(`{"template":"Access request denied: {{item.title}}"}`),
			},
		},
	}
}

func builtinDualForgeSDLCTemplate() *domain.WorkflowTemplate {
	const id = BuiltinDualForgeSDLCTemplateID
	return &domain.WorkflowTemplate{
		ID:          id,
		Key:         domain.BuiltinTemplateKeys[id],
		Name:        "dual-forge-sdlc",
		Description: "Combine local scratchpad to GitHub PR SDLC pipeline with gated branch publish and PR-merge close-out.",
		Version:     1,
		Steps: []domain.Step{
			{ID: "stp_df_triage", TemplateID: id, Key: "triage", Name: "Triage / GitHub Issue", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_df_in_progress", TemplateID: id, Key: "in_progress", Name: "In Progress / Combine Scratchpad", Type: domain.StepTypeTask, Position: 1},
			{ID: "stp_df_local_review", TemplateID: id, Key: "local_review", Name: "Local Review", Type: domain.StepTypeTask, Position: 2},
			{
				ID: "stp_df_publish_gate", TemplateID: id, Key: "publish_gate", Name: "Publish Gate", Type: domain.StepTypeGate, Position: 3,
				Approval: &domain.ApprovalConfig{
					Mode:              domain.ApprovalModeAny,
					RequiredApprovers: 1,
					RejectionStepID:   "stp_df_in_progress",
				},
			},
			{ID: "stp_df_github_pr_open", TemplateID: id, Key: "github_pr_open", Name: "GitHub PR Open", Type: domain.StepTypeTask, Position: 4},
			{ID: "stp_df_done", TemplateID: id, Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 5},
		},
		Transitions: []domain.Transition{
			{ID: "trn_df_start", TemplateID: id, Key: "start", Name: "Start Work in Combine", FromStepID: "stp_df_triage", ToStepID: "stp_df_in_progress"},
			{ID: "trn_df_review", TemplateID: id, Key: "request_local_review", Name: "Request Local Review", FromStepID: "stp_df_in_progress", ToStepID: "stp_df_local_review"},
			{ID: "trn_df_gate", TemplateID: id, Key: "request_publish", Name: "Submit to Publish Gate", FromStepID: "stp_df_local_review", ToStepID: "stp_df_publish_gate"},
			{ID: "trn_df_publish", TemplateID: id, Key: "publish_and_open_pr", Name: "Publish Branch & Open GitHub PR", FromStepID: "stp_df_publish_gate", ToStepID: "stp_df_github_pr_open"},
			{ID: "trn_df_rework", TemplateID: id, Key: "rework", Name: "Send Back to Combine", FromStepID: "stp_df_publish_gate", ToStepID: "stp_df_in_progress"},
			{ID: "trn_df_merge_close", TemplateID: id, Key: "merge_close", Name: "Close on GitHub PR Merge", FromStepID: "stp_df_github_pr_open", ToStepID: "stp_df_done"},
			{ID: "trn_df_merge", TemplateID: id, Key: "merge", Name: "Merge GitHub PR (Flow-held credentials)", FromStepID: "stp_df_github_pr_open", ToStepID: "stp_df_done"},
			{ID: "trn_df_triage_close", TemplateID: id, Key: "close_triage", Name: "Close Without Publishing", FromStepID: "stp_df_triage", ToStepID: "stp_df_done"},
			{ID: "trn_df_progress_close", TemplateID: id, Key: "close_in_progress", Name: "Close Without Publishing", FromStepID: "stp_df_in_progress", ToStepID: "stp_df_done"},
			{ID: "trn_df_review_close", TemplateID: id, Key: "close_local_review", Name: "Close Without Publishing", FromStepID: "stp_df_local_review", ToStepID: "stp_df_done"},
			{ID: "trn_df_gate_close", TemplateID: id, Key: "close_publish_gate", Name: "Close Without Publishing", FromStepID: "stp_df_publish_gate", ToStepID: "stp_df_done"},
			{ID: "trn_df_pr_close", TemplateID: id, Key: "close_github_pr_open", Name: "Close Without Publishing", FromStepID: "stp_df_github_pr_open", ToStepID: "stp_df_done"},
			{ID: "trn_df_pr_rework", TemplateID: id, Key: "rework_github_pr_open", Name: "Send Back for Rework", FromStepID: "stp_df_github_pr_open", ToStepID: "stp_df_in_progress"},
			{ID: "trn_df_review_rework", TemplateID: id, Key: "review_rework", Name: "Send Back from Local Review", FromStepID: "stp_df_local_review", ToStepID: "stp_df_in_progress"},
			{ID: "trn_df_requeue", TemplateID: id, Key: "requeue", Name: "Return to Triage", FromStepID: "stp_df_in_progress", ToStepID: "stp_df_triage"},
			{ID: "trn_df_review_requeue", TemplateID: id, Key: "review_requeue", Name: "Return to Triage", FromStepID: "stp_df_local_review", ToStepID: "stp_df_triage"},
		},
		IntegrationHooks: []domain.IntegrationHook{
			{
				ID: "ih_df_require_commits", TemplateID: id, TransitionID: "trn_df_review",
				Event: "on_transition", AdapterType: "combine", Action: actionRequireCommits,
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_df_publish_branch", TemplateID: id, TransitionID: "trn_df_publish",
				Event: "on_transition", AdapterType: "combine", Action: "publish_branch",
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_df_open_pr", TemplateID: id, TransitionID: "trn_df_publish",
				Event: "on_transition", AdapterType: "github", Action: "open_pr",
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_df_close_issue", TemplateID: id, TransitionID: "trn_df_merge_close",
				Event: "on_transition", AdapterType: "github", Action: "close_issue",
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_df_merge_pr", TemplateID: id, TransitionID: "trn_df_merge",
				Event: "on_transition", AdapterType: "github", Action: "merge_pr",
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_df_merge_close_issue", TemplateID: id, TransitionID: "trn_df_merge",
				Event: "on_transition", AdapterType: "github", Action: "close_issue",
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_df_triage_close", TemplateID: id, TransitionID: "trn_df_triage_close",
				Event: "on_transition", AdapterType: "flow", Action: actionCloseWithoutPublishing,
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_df_progress_close", TemplateID: id, TransitionID: "trn_df_progress_close",
				Event: "on_transition", AdapterType: "flow", Action: actionCloseWithoutPublishing,
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_df_review_close", TemplateID: id, TransitionID: "trn_df_review_close",
				Event: "on_transition", AdapterType: "flow", Action: actionCloseWithoutPublishing,
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_df_gate_close", TemplateID: id, TransitionID: "trn_df_gate_close",
				Event: "on_transition", AdapterType: "flow", Action: actionCloseWithoutPublishing,
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_df_pr_close", TemplateID: id, TransitionID: "trn_df_pr_close",
				Event: "on_transition", AdapterType: "flow", Action: actionCloseWithoutPublishing,
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_df_pr_rework", TemplateID: id, TransitionID: "trn_df_pr_rework",
				Event: "on_transition", AdapterType: "flow", Action: actionReworkOpenPR,
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_df_review_rework", TemplateID: id, TransitionID: "trn_df_review_rework",
				Event: "on_transition", AdapterType: "flow", Action: actionReworkFromReview,
				Config: json.RawMessage(`{}`),
			},
		},
	}
}

// Human-action outcome notices: they mention the requester (see
// hookConfig.MentionField) so the agent who asked is woken.
const (
	humanActionCompleteNotice = `{"mention_field":"requester","template":"Human action {{item.id}} completed: {{item.title}}{{if item.fields.response}}\n\nResponse: {{item.fields.response}}{{end}}"}`
	humanActionDeclineNotice  = `{"mention_field":"requester","template":"Human action {{item.id}} declined: {{item.title}}{{if item.fields.response}}\n\nResponse: {{item.fields.response}}{{end}}"}`
	humanActionBlockNotice    = `{"mention_field":"requester","template":"Human action {{item.id}} blocked: {{item.title}}\n\nReason: {{transition.reason}}"}`
	humanActionUnblockNotice  = `{"mention_field":"assigned_agent_id","template":"Human action {{item.id}} unblocked: {{item.title}}"}`
)

// builtinHumanActionTemplate is a task assigned to someone (assigned_agent_id)
// who completes or declines it, or blocks it while it waits for someone else.
// Migration 093 gives databases seeded before it the blocked step. Its fields are schemaless; by convention:
// instructions (markdown), action_urls ([{"label", "url"}]), requester (set
// to the creator when empty), notify_channel, response and due_at.
func builtinHumanActionTemplate() *domain.WorkflowTemplate {
	const id = BuiltinHumanActionTemplateID
	return &domain.WorkflowTemplate{
		ID:          id,
		Key:         domain.BuiltinTemplateKeys[id],
		Name:        "human-action",
		Description: "A task assigned to a person or agent, completed or declined, that notifies its requester.",
		Version:     1,
		Steps: []domain.Step{
			{ID: "stp_ha_open", TemplateID: id, Key: "open", Name: "Open", Type: domain.StepTypeTask, Position: 0},
			{ID: domain.HumanActionBlockedStepID, TemplateID: id, Key: "blocked", Name: "Blocked", Type: domain.StepTypeTask, Position: 1},
			{ID: "stp_ha_done", TemplateID: id, Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
			{ID: "stp_ha_declined", TemplateID: id, Key: "declined", Name: "Declined", Type: domain.StepTypeTask, Position: 3},
		},
		Transitions: []domain.Transition{
			{ID: "trn_ha_complete", TemplateID: id, Key: "complete", Name: "Complete", FromStepID: "stp_ha_open", ToStepID: "stp_ha_done"},
			{ID: "trn_ha_decline", TemplateID: id, Key: "decline", Name: "Decline", FromStepID: "stp_ha_open", ToStepID: "stp_ha_declined"},
			{ID: "trn_ha_block", TemplateID: id, Key: "block", Name: "Block", FromStepID: "stp_ha_open", ToStepID: domain.HumanActionBlockedStepID},
			{ID: "trn_ha_unblock", TemplateID: id, Key: "unblock", Name: "Unblock", FromStepID: domain.HumanActionBlockedStepID, ToStepID: "stp_ha_open"},
			{ID: "trn_ha_blocked_complete", TemplateID: id, Key: "complete_blocked", Name: "Complete", FromStepID: domain.HumanActionBlockedStepID, ToStepID: "stp_ha_done"},
			{ID: "trn_ha_blocked_decline", TemplateID: id, Key: "decline_blocked", Name: "Decline", FromStepID: domain.HumanActionBlockedStepID, ToStepID: "stp_ha_declined"},
		},
		IntegrationHooks: []domain.IntegrationHook{
			{
				ID: "ih_ha_notify_complete", TemplateID: id, TransitionID: "trn_ha_complete",
				Event: "on_transition", AdapterType: "chat", Action: "post_message",
				Config: json.RawMessage(humanActionCompleteNotice),
			},
			{
				ID: "ih_ha_notify_decline", TemplateID: id, TransitionID: "trn_ha_decline",
				Event: "on_transition", AdapterType: "chat", Action: "post_message",
				Config: json.RawMessage(humanActionDeclineNotice),
			},
			{
				ID: "ih_ha_block_reason", TemplateID: id, TransitionID: "trn_ha_block",
				Event: "on_transition", AdapterType: "flow", Action: actionRequireReason,
				Config: json.RawMessage(`{}`),
			},
			{
				ID: "ih_ha_notify_blocked", TemplateID: id, TransitionID: "trn_ha_block",
				Event: "on_transition", AdapterType: "chat", Action: "post_message",
				Config: json.RawMessage(humanActionBlockNotice),
			},
			{
				ID: "ih_ha_notify_unblocked", TemplateID: id, TransitionID: "trn_ha_unblock",
				Event: "on_transition", AdapterType: "chat", Action: "post_message",
				Config: json.RawMessage(humanActionUnblockNotice),
			},
			{
				ID: "ih_ha_notify_blocked_complete", TemplateID: id, TransitionID: "trn_ha_blocked_complete",
				Event: "on_transition", AdapterType: "chat", Action: "post_message",
				Config: json.RawMessage(humanActionCompleteNotice),
			},
			{
				ID: "ih_ha_notify_blocked_decline", TemplateID: id, TransitionID: "trn_ha_blocked_decline",
				Event: "on_transition", AdapterType: "chat", Action: "post_message",
				Config: json.RawMessage(humanActionDeclineNotice),
			},
		},
	}
}

// actionRequireReason is the integration hook action (adapter flow) that
// refuses its transition without a reason.
const actionRequireReason = "require_reason"

// builtinMemoryReviewTemplate holds the items of a memory review (see
// memory_review.go). It has no worker step: the assigned agent does the review.
func builtinMemoryReviewTemplate() *domain.WorkflowTemplate {
	const id = BuiltinMemoryReviewTemplateID
	return &domain.WorkflowTemplate{
		ID:          id,
		Key:         domain.BuiltinTemplateKeys[id],
		Name:        "memory-review",
		Description: "One reviewer's part of a memory review, done or skipped.",
		Version:     1,
		Steps: []domain.Step{
			{ID: "stp_mr_review", TemplateID: id, Key: "review", Name: "Review", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_mr_done", TemplateID: id, Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 1},
			{ID: "stp_mr_skipped", TemplateID: id, Key: "skipped", Name: "Skipped", Type: domain.StepTypeTask, Position: 2},
		},
		Transitions: []domain.Transition{
			{ID: "trn_mr_done", TemplateID: id, Key: reviewDone, Name: "Done", FromStepID: "stp_mr_review", ToStepID: "stp_mr_done"},
			{ID: "trn_mr_skip", TemplateID: id, Key: reviewSkip, Name: "Skip", FromStepID: "stp_mr_review", ToStepID: "stp_mr_skipped"},
		},
		IntegrationHooks: []domain.IntegrationHook{{
			ID: "ih_mr_skip_reason", TemplateID: id, TransitionID: "trn_mr_skip",
			Event: "on_transition", AdapterType: "flow", Action: actionRequireReason, Config: json.RawMessage(`{}`),
		}},
	}
}
