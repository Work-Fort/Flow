---
name: flow-sdlc
description: Orchestrate Combine (local scratchpad) <-> GitHub (upstream PR/issue) SDLC pipelines via Flow.
---

# Dual-Forge SDLC Pipeline (`dual-forge-sdlc`)

The built-in `dual-forge-sdlc` template (`tpl_builtin_dual_forge_sdlc`) coordinates local multi-agent development on Combine with vetted upstream pull requests on GitHub:

1. Bind an instance to both `"combine"` (`{"repo":"org/app"}`) and `"github"` (`{"repo":"org/app","default_base":"main","auto_close_on_pr_merge":true}`) integration configs.
2. Track work through `triage` -> `in_progress` -> `local_review` -> `publish_gate`.
3. Attach branch metadata on the work item (`combine_branch`, optional `upstream_branch`, `base_branch`, `github_issue_number`).
4. When a reviewer approves `publish_gate`:
   - Hook 1 calls Combine `POST /api/v1/repos/{repo}/upstream/publish` to push only the vetted feature branch to upstream.
   - Hook 2 opens the GitHub pull request (`open_pr`), links `github/pull_request` on the work item, and advances to `github_pr_open`.
5. When the upstream GitHub PR merges, either `POST /v1/webhooks/github` (HMAC-SHA256 verified, `system:github-webhook`) or outbound polling (`--github-sync-interval` / `flow items sync <item-id>`, `system:github-sync`) moves the work item to `done` and closes any linked issue. Unmerged closes stay open in `github_pr_open`.
