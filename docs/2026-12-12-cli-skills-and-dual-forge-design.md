# Flow v0.11.0 Design: Bash-First CLI, Embedded Skills, and Dual Forge Orchestration

**Date:** 2026-12-12
**Status:** Implemented (v0.11.0)

## Summary

Flow v0.11.0 delivers two cohesive capabilities: (1) a Bash-first `flow` CLI with zero-secret credential resolution, `.flow/` workspace discovery, and embedded agent skills, and (2) a hexagonal dual Git forge integration connecting private/local Combine repositories with upstream GitHub repositories via fail-closed gates, sequential workflow hooks, webhooks, and an optional outbound reconciler.

## 1. Bash-First `flow` CLI, `.flow/` Discovery, and Embedded Skills

### Zero-Secret Client & Credential Resolution (`internal/cliclient`)
- `--token` is absent from CLI `argv` to prevent process-table (`ps`) leakage.
- `cliclient.Resolve` searches `--credentials-file` / `FLOW_CREDENTIALS_FILE`, `--token-file` / `FLOW_TOKEN_FILE`, `FLOW_SERVICE_TOKEN`, `${XDG_CONFIG_HOME}/flow/credentials.yaml`, and optional mTLS client certificates (`FLOW_MTLS_CERT`, `FLOW_MTLS_KEY`, `FLOW_MTLS_CA`).
- File-backed tokens are re-read dynamically on each request so rotating bearer tokens take effect without restarting `flow mcp-bridge` or long-running scripts.
- `cliclient.DiscoverWorkspace` walks upward from the current working directory looking for `.flow/config.yaml` to bind `url`, `identity`, and optional mTLS paths (`client_cert`, `client_key`, `ca_cert`).

### Resource Commands & Embedded Skills (`cmd/cli`, `cmd/skills`)
- `cmd/cli` exposes composable subcommands (`health`, `templates`, `instances`, `items`, `approve`, `reject`, `access`, `projects`) with `--json` output for `jq`, clean `tabwriter` tables by default, and `-` stdin streaming on `--*-file` flags.
- `cmd/skills` embeds Markdown operator guides directly inside the `flow` binary (`flow skills list`, `flow skills show <name>`), initially shipping `flow-cli`, `flow-access`, and `flow-sdlc`.

## 2. Dual Hexagonal Git Forge Port (`Combine` + `GitHub`)

### Domain Ports & Schema (`internal/domain/forge.go`, `007_forge_and_gates.sql`)
- `domain.GitForge` standardizes issue/PR inspection and creation (`OpenPR`, `GetPR`, `CloseIssue`, `ListIssues`, `ListPRs`, plus `IssueState` / `PRState` with distinct `Merged` tracking).
- `domain.BranchPublisher` exposes `PublishBranch` for pushing vetted branches from an internal forge to an upstream remote.
- `domain.ForgeRegistry` resolves per-workflow `integration_configs` (`combine`, `github`) onto configured adapters without hardcoding forge providers in the core workflow engine.
- Migration `007_forge_and_gates.sql` (SQLite and Postgres) adds:
  - `steps.approval_no_self_approval` (`BOOLEAN`)
  - `workflow_instances.integration_configs` (`JSON`/`TEXT`)
  - Lookup indexes on `external_links` (`external_links(provider, external_ref)` and `(provider, link_type, external_ref)`)
  - Generalization of `audit_events.event_type` check constraint (`length(event_type) > 0`) so step, gate, and transition audit records persist cleanly across all event types.

### Infrastructure Adapters (`internal/infra/combine`, `internal/infra/github`)
- **Combine (`internal/infra/combine`)**: Stdlib HTTP/TLS adapter configured via `--combine-url`, `--combine-token-file`, and optional mTLS flags. Implements `GitForge` and `BranchPublisher`, calling `POST /api/v1/repos/{repo}/upstream/publish` alongside repository issue and pull-request endpoints.
- **GitHub (`internal/infra/github`)**: Stdlib GitHub REST v3 adapter configured via `--github-api-url` (defaulting to GitHub's public API) and `--github-token-file`. Distinguishes closed-without-merge from merged PRs via the `merged` / `merged_at` fields.

### Safeguards, Built-In Templates, Webhooks, and Reconciler
- **Access Control Gate (`tpl_builtin_access_request`)**: Requires explicit human approval (`ApprovalNoSelfApproval: true`) preventing a requester from approving their own request across both `AgentID` and `CallerID`, writing persistent project and workflow audit events.
- **Dual-Forge SDLC (`tpl_builtin_dual_forge_sdlc`)**: Models `Triage -> In Progress -> Local Review -> Publish Gate -> GitHub PR Open -> Done`. Approving `Publish Gate` executes sequential `integration_hooks` (`combine:publish_branch` followed by `github:open_pr`) and records external links on the work item. The public PR text comes from the optional item fields `pr_title` and `pr_body`; the item description is never published (see the `flow-sdlc` skill).
- **Guarded Merge Close-Out**: Both `POST /v1/webhooks/github` and `SyncGitHubPullRequest` (`POST /v1/items/{id}/sync` and `GitHubReconciler`) require `auto_close_on_pr_merge: true` and `PRState.Merged == true` before triggering `merge_close` to `done` and invoking `github:close_issue`; PRs closed without merge remain open. Manual operator transitions remain allowed.
- **Inbound Webhooks & Outbound Reconciler (`internal/daemon`)**:
  - `POST /v1/webhooks/combine` accepts both `X-Combine-Event` and `X-SoftServe-Event` headers to attach PR/issue links or sync item metadata.
  - `POST /v1/webhooks/github` fails closed unless `X-Hub-Signature-256` validates with the configured `--github-webhook-secret-file`; merged `pull_request` events transition open items to `done` with `triggered_by: "system:github-webhook"`.
  - `--github-sync-interval` enables `GitHubReconciler`, and `POST /v1/items/{id}/sync` (`flow items sync <id>`) supports on-demand reconciliation, both recording `triggered_by: "system:github-sync"`.
