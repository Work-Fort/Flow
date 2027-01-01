---
name: flow-sdlc
description: Orchestrate Combine (local scratchpad) <-> GitHub (upstream PR/issue) SDLC pipelines via Flow.
---

# Dual-Forge SDLC Pipeline (`dual-forge-sdlc`)

The built-in `dual-forge-sdlc` template (`tpl_builtin_dual_forge_sdlc`) coordinates local multi-agent development on Combine with vetted upstream pull requests on GitHub:

1. Bind an instance to both `"combine"` (`{"repo":"org/app"}`) and `"github"` (`{"repo":"org/app","default_base":"main","auto_close_on_pr_merge":true}`) integration configs.
2. Track work through `triage` -> `in_progress` -> `local_review` -> `publish_gate`.
3. Attach branch metadata on the work item (`combine_branch`, optional `upstream_branch`, `base_branch`, `github_issue_number`, and the public PR text `pr_title` and `pr_body`).
4. When a reviewer approves `publish_gate`:
   - Hook 1 calls Combine `POST /api/v1/repos/{repo}/upstream/publish` to push only the vetted feature branch to upstream.
   - Hook 2 opens the GitHub pull request (`open_pr`), links `github/pull_request` on the work item, and advances to `github_pr_open`.
5. When the upstream GitHub PR merges, either `POST /v1/webhooks/github` (HMAC-SHA256 verified, `system:github-webhook`) or outbound polling (`--github-sync-interval` / `flow items sync <item-id>`, `system:github-sync`) moves the work item to `done` and closes any linked issue. Unmerged closes stay open in `github_pr_open`.

## Hand-in check (`request_local_review`)

An item only moves from `in_progress` to `local_review` if its branch holds work. Flow asks Combine first, and refuses, leaving the item and its worker as they are, when:

- `combine_branch` is not set, or that branch does not exist in `combine_repo` (default: the instance's `combine` repo).
- The branch has no commits beyond `base_branch` (default: `default_base` of the instance's `github` config, then `main`).
- The item was sent back for rework and the branch still points at the commit it had then. The error names that commit.
- Combine cannot be reached. Try again.

The error says what to do. For a worker that is: commit, push, set `combine_branch`, try again.

When an item comes back to `in_progress` after a hand-in (`flow reject`, or a transition such as `trn_df_rework`), Flow records the tip of its branch. Any other tip passes, also after a rebase or force-push; the same commit under a new `combine_branch` does not. Item updates cannot change the record, and a successful hand-in clears it. A new tip does not prove that the rework was done, so review it. If Flow cannot read the branch while sending the item back, the item still goes back, Flow logs a warning, and the next hand-in is only checked for commits beyond `base_branch`.

To move an item that has no work (for example to park it), or rework that needs no new commit (such as a change to the item's text only), a Lead can skip the check. It needs a reason and is recorded in the audit log as `work_check_overridden`:

```sh
flow items transition <item-id> --transition trn_df_review --override-work-check --reason "Parked: superseded by ..."
```

Flow refuses this for the item's assigned agent and its worker. If the instance has a `runtime` config, set `worker_identity` in it to the name (or list of names) its workers authenticate to Flow with; until then nobody can override.

Other templates opt in with an integration hook on the transition: adapter `combine`, action `require_commits`.

### Review flags

A hand-in that changes, deletes or skips tests, or changes CI config, gets a line in its notice, such as `⚠ changes tests/CI: 3 files, 1 test file deleted`. It never blocks. As the reviewer, look at those files first: the item field `review_flags` lists them with the commit that was checked (`flow items get <item-id> --json`). `not checked` means Combine could not compare the branches, so look at the diff yourself. Set the path patterns with `review_flags` in the instance's `runtime` config; `[]` turns it off.

### Hand-in notice

After a hand-in, including one that skipped the check, Flow posts `@<lead> 📥 <item-id> (<title>) is ready for review. Branch: <combine_branch>.` to the project channel. Workers do not need to announce it themselves. Each hand-in after rework is announced again; a refused one is not.

Send your final report with the hand-in, not as a separate comment: `flow items transition <item-id> --transition trn_df_review --report-file report.md` (or `--report "<text>"`, or `--report-file -` for stdin). The report is Markdown, at most 16 KiB; Flow redacts known secret shapes, keeps it on the item's history (`flow items history <item-id>`) and shows it under the notice, cut at about 3,000 characters.

- Who is pinged: `notify_mentions` in the instance's `runtime` config (a handle or a list). Unset: the notice is posted without a ping.
- Where: `notify_channel` in the `runtime` config, then the `chat` config's channel, the repository name, the project name. In local mode set up from a seed, `general` replaces the last two.
- The item fields `notify_channel` and `notify_mentions` override both for one item; `"notify_mentions": []` pings nobody.
- No ping arrived? Look for `hand_in_notice_failed` (not delivered after three attempts) or `chat_mention_unresolved` (unknown handle) in the audit log. The item has moved either way.

To close several GitHub issues with one work item, list them in the `github_issues` field: `[12, "#13", "owner/repo#14"]`.

## Public pull request text

The GitHub PR is public; the work item description is internal and is never published. Set the public text with two optional item fields before approving `publish_gate`:

```sh
flow items update <item-id> --fields-patch '{"pr_title":"Add retry to uploads","pr_body":"Retries failed uploads up to three times."}'
```

- `pr_title`: the PR title, also used for the merge commit (see below for `squash`). **Unset: the work item title is published**, so keep the title free of internal text or set this field.
- `pr_body`: the PR body. Unset: the body is only the published title and the work item ID.

Item and PR titles are plain sentences: no commit prefixes (`fix(acp):`), no notes in brackets, no dates. The commit form goes in commit messages, labels go in tags, and dates in the `due_at` field. Tags never change the PR title.

**Squash merges need one type tag.** With `merge_method` `merge` or `rebase` the branch's own commits stay. With `squash` the merge commit title is the only commit left, so Flow writes it as `<type>: <PR title> (#<number>)`, with the type from the item's one tag among `feat`, `fix`, `test`, `docs`, `chore`, `refactor`, `perf`, `ci` and `build`. A PR title already in commit form is kept when there is no single type tag. Otherwise Flow refuses the hand-in and the merge (422): run `flow items update <item-id> --tag fix`, then try again. Flow never adds `!` or `BREAKING CHANGE`.

Correct or close the PR linked to an item without a GitHub login:

```sh
flow items update-pr <item-id> --dry-run   # show old and new text
flow items update-pr <item-id>             # push pr_title / pr_body to the open PR
flow items close-pr <item-id> --comment "Superseded by a newer change."
```

- REST: `POST /v1/items/{id}/update-pr` (`{"dry_run":true}`) and `POST /v1/items/{id}/close-pr` (`{"comment":"..."}`). MCP: `update_work_item_pr` and `close_work_item_pr`.
- Both need what publishing needs: `work_item:write` on the item's project, plus the publish gate's approver role if the template sets one.
- Both act only on the GitHub PR linked to the item, and refuse a PR that is already merged or closed. The `close-pr` comment is required and public.
- Closing a PR does not move the work item; it stays in `github_pr_open`. To close the item too, see "Closing without publishing".
- Calls that reach an open PR, dry runs included, are audited as `forge_pr_updated` or `forge_pr_closed` with the old and new text.
- Editing a PR does not remove its old text: GitHub keeps earlier revisions in the edit history, and only a repository admin can delete them, on the GitHub web page.

## Adopting external pull requests

Bring a PR Flow did not open (Dependabot, outside contributors) under the merge gate:

```sh
flow items adopt-pr <instance-id> <pr-number>   # item at github_pr_open, linked to the PR
flow approve <item-id> --commit <head-sha>      # after reviewing the PR; adoption approves nothing
flow items transition <item-id> --transition trn_df_merge
```

- REST: `POST /v1/instances/{id}/adopt-pr` (`{"pr_number":42}`). MCP: `adopt_pull_request`. Needs `work_item:write`.
- Adopting the same PR again returns the existing item. Merged or closed PRs are refused.
- The PR body is never copied into the item: treat it as untrusted.
- With a Combine repository, Flow reads, merges and closes PRs through Combine's upstream PR API instead of calling GitHub itself.

## Merging

Merge through Flow once the PR's checks pass:

```sh
flow items transition <item-id> --transition trn_df_merge
combine repos sync <repo>   # bring the merge back into Combine
```

- This merges the GitHub PR and moves the item to `done`. It replaces merging in Combine and publishing the trunk: do not do either for the same change.
- The caller needs the `forge:merge` permission, and the PR's head must be the approved commit (see below).
- Every check on the approved commit must have passed (see below).
- If GitHub refuses (for example, because of its branch protection), the item stays in `github_pr_open` and the error says why.

### Checks

Before merging, Flow reads the results of the approved commit's single checks (jobs) and commit statuses from GitHub. `success`, `skipped` and `neutral` pass. Anything else blocks, including checks that are unfinished, cancelled or timed out; a job that reaches its time limit shows as cancelled. The refusal names them.

- Only the latest attempt of a check counts, and only the latest run of each workflow per event. A run that a newer run of the same workflow for the same event replaced is ignored; push and pull request runs of one commit both count.
- A commit without any checks can be merged only if the repository seems to have no CI. GitHub needs some seconds after a push to create the checks, so Flow refuses the merge if it recorded a CI run for the repository in the last 30 days, or if the PR's base commit has checks. Wait for the checks and retry. If path filters skip every workflow for the change, no check ever comes: use `--override-checks`.
- If GitHub cannot be read, nothing is merged. Try again.
- The GitHub token needs read access to Checks, Actions and Commit statuses. A classic token with the `repo` scope has it. GitHub documents no Checks permission for fine-grained personal access tokens, so test one on a private repository first.

Checks that should never block go into `non_blocking_checks` in the instance's `github` config, by exact check (job) name. The default is none:

```json
{"repo":"org/app","non_blocking_checks":["NVDA (Windows Server 2025, Chromium)"]}
```

A listed check does not block in any state, unfinished included. A renamed job blocks until the list is updated. To help spot that, a "CI did not pass" notice and a refused merge also name the listed checks that the commit does not have. "CI passed" does not mention them, because a job may simply not have run.

To merge although a check is known to be broken, give a reason:

```sh
flow items transition <item-id> --transition trn_df_merge --override-checks "visual is broken on master, fix in <item-id>"
```

- It needs the same `forge:merge` permission. `--reason` is only a comment and overrides nothing.
- It also works when the checks cannot be read. It never skips the approved commit or GitHub's branch protection.
- It is audited as `forge_checks_overridden` with the reason, caller, commit and checks.
- REST: `"override_checks":"<reason>"` on `POST /v1/items/{id}/transition`. MCP: `override_checks` on `transition_work_item`.

## Closing without publishing

Close an item that has nothing left to publish (superseded, or its commits reached the trunk through another item) with the transition for its step:

| Step | Transition |
|------|------------|
| `triage` | `trn_df_triage_close` |
| `in_progress` | `trn_df_progress_close` |
| `local_review` | `trn_df_review_close` |
| `publish_gate` | `trn_df_gate_close` |
| `github_pr_open` | `trn_df_pr_close` |

```sh
flow items transition <item-id> --transition trn_df_review_close --reason "Superseded by <item-id>"
```

- The item moves to `done`. Flow publishes nothing, opens or closes no PR, and closes no GitHub issue.
- The reason is required and kept in the item's history.
- The item's assigned agent and its worker are refused. If the instance has a `runtime` config, set `worker_identity` in it; until then nobody can close this way.
- At `publish_gate` and `github_pr_open` the authenticated caller also needs the role that approving `publish_gate` needs. No approval is recorded.
- At `github_pr_open` Flow reads the live PR first. If it is open, run `flow items close-pr` and try again. If it is merged, run `flow items sync` instead. If GitHub cannot be read, nothing moves.
- From `in_progress` it needs no commits. It removes the item's worker, running or waiting, and its workspace: work that was not pushed is lost.

Other templates mark such a transition with an integration hook on it: adapter `flow`, action `close_without_publishing`. Approving or rejecting a gate, and a PR merge, never take a marked transition. It is the only kind that can leave a gate without a decision. With `allow_non_approver_close: true` in the gate step's `approval`, callers without its approver role may take one that ends at a terminal step.

## Sending an item back with its PR open

When CI fails or the PR conflicts at `github_pr_open`, send the item back to its worker with `trn_df_pr_rework` (key `rework_github_pr_open`, "Send Back for Rework"):

```sh
flow items transition <item-id> --transition trn_df_pr_rework --reason "CI failed: <check name>"
```

- The reason is required; it is kept in the item's history and shown in the new worker's brief among the recent transitions. The item's worker and assigned agent are refused, and the caller needs the role that approving `publish_gate` needs.
- Flow reads the live PR first. Only an open PR can be reworked: if it is merged, run `flow items sync`; if it is closed, close the item without publishing or reopen the PR. If GitHub cannot be read, nothing moves.
- The PR stays open and linked. `combine_branch`, `combine_repo` and `base_branch` stay, and the worker starts on the same branch. Flow records the branch tip, so a hand-in without new commits is refused.
- The approved commit, the recorded PR head and the published commit are cleared. The earlier gate approval no longer counts for the gate, and a merge of the new commit needs a new approval. Checks of the old commit do not count either.
- After the new hand-in and gate, publishing pushes the branch and updates the SAME PR: no second PR. After a rebase, Flow sends `force_with_lease` with the branch head it knew when the item was sent back, so Combine replaces only that head. If Combine refuses because the upstream branch moved while GitHub still showed the old head (for example, the branch was already published by hand), Flow tries once more as a normal push, which succeeds only when the Combine branch contains what is upstream. If someone pushed other commits to the PR branch, Flow publishes only when the Combine branch contains them (a normal push); otherwise it refuses and publishes nothing: fetch those commits into the Combine branch, then hand in again.
- The rework record (`pr_rework`) is not an item field: item updates, `--fields`, `--fields-patch`, MCP and rule actions cannot set, change or remove it.
- If the PR is merged on GitHub during the rework, the item closes as usual from whatever step it is at (`in_progress`, `local_review`, `publish_gate` or `triage`), and its worker stops. If it is closed, the item stays where it is, with `github_pr_state` `closed`; publishing again is refused until the PR is open.
- A failed CI notice for an item at `github_pr_open` names this transition. Nothing moves by itself.

Other templates mark such a transition with an integration hook on it: adapter `flow`, action `rework_open_pr`.

## Returning an item to triage

| Step | Transition |
|------|------------|
| `in_progress` | `trn_df_requeue` (key `requeue`) |
| `local_review` | `trn_df_review_requeue` (key `review_requeue`) |

```sh
flow items transition <item-id> --transition trn_df_requeue --reason "Paused: waiting on <item-id>"
```

The item's worker is removed when it leaves `in_progress`; the branch stays. `trn_df_start` starts it again.

## Failed review: straight back to the worker

At `local_review`, `flow reject` does not apply (it is no gate; its error names the transition below). Send the item back with `trn_df_review_rework` (key `review_rework`, "Send Back from Local Review"):

```sh
flow items transition <item-id> --transition trn_df_review_rework --reason "<what to fix>"
```

The reason is required and is shown in the new worker's brief among the recent transitions. The item's own worker and assigned agent are refused. Flow records the branch tip, so a hand-in without new commits is refused. Other templates mark such a transition with an integration hook: adapter `flow`, action `rework_from_review`.

## Commits pushed after the publish gate

Flow only merges the commit a Lead approved. Approving `publish_gate` approves the published commit. Any later push to the PR (a CI fix, an update from `master`) needs a new approval, or the merge transition (`trn_df_merge`) is refused. The error shows the approved commit, the new head, the unapproved commits and the command to run. Review the new head, then:

```sh
flow approve <item-id> --commit <full-sha>
flow items transition <item-id> --transition trn_df_merge
```

- `<full-sha>` must be the PR's current head. If it changed again, the command fails and approves nothing.
- The item stays in `github_pr_open`. Nothing is published or pushed.
- It needs what approving `publish_gate` needs, checked against the authenticated caller. The item's assigned agent and its worker are refused. If the instance has a `runtime` config, set `worker_identity` in it; until then nobody can approve a commit.
- The approved commit is the item's read-only `approved_commit`. Setting fields such as `published_commit` or `github_pr_head_sha` approves nothing.
- Approvals are audited as `forge_commit_approved` with the old commit, new commit and actor.
- REST: `POST /v1/items/{id}/approve` with `{"commit":"<full-sha>"}`. MCP: `approve_work_item` with `commit`.
- If the merge fails because the PR changed during the merge, run `flow items sync <item-id>` and retry. A successful sync also clears the `last_hook_error` of a failed merge.
- A PR merged outside Flow still closes its item (with `auto_close_on_pr_merge`), approved or not. If its head was not the approved commit, Flow audits `forge_unapproved_merge` and, when `"events": true` is set, posts one warning that pings `notify_mentions`.

## GitHub events in Sharkfin

Set `"events": true` in the instance's `"github"` config and `"notify_mentions": ["<lead-handle>"]` in its `"runtime"` config. Flow then reads Combine's upstream event feed for the `combine` repo and posts to the project channel:

- Pings the handles for: CI failed on the trunk or tracked work, CI passed on a commit a work item waits for, a new issue, a PR from outside the team, requested changes, a failed release, and a release whose release workflow finished. A failed release run is posted once, not also as a CI failure, unless another workflow failed too.
- "CI passed" means that every check passed, except those in `non_blocking_checks`. Those are named if they did not pass. Otherwise the notice says "CI did not pass" and names the checks and their results. It uses the same rules as the merge (see "Checks"). Nothing is posted while blocking checks are unfinished, and each changed outcome is posted once. Flow reads the checks through Combine, and from GitHub if Combine cannot answer. If neither can be read, the notice says so.
- Posts one line without a ping when a PR is merged or closed. Everything else is only in the audit log (`github_event_handled`).
- Creates a linked work item in triage for issues opened by owners, members and collaborators. It never starts a worker.

Worker notices ping `notify_mentions` too. The item fields `notify_channel` and `notify_mentions` override the instance (`[]` pings nobody). The first sync posts nothing. Combine needs `upstream_events` enabled for the repo.

## Ephemeral worker VMs (`runtime` integration config)

Add a `"runtime"` integration config to an instance to give each work item its own short-lived worker VM on Nexus while it is in progress (the runtime setting `nexus_urls` must have a node):

```json
{"master_drive":"flow-state","secrets_drive":"flow-secrets","node_url":"https://node-1:8377","image":"localhost/adjutant-acp-dev:v0.9.0"}
```

- Every field is optional. `master_drive` and `secrets_drive` default to `<repo>-state` / `<repo>-secrets`, where `<repo>` comes from `repo`, then the item's `combine_repo` field, then the instance's `combine` config. `image` defaults to `--nexus-vm-image`. `node_url` must be one of the configured Nexus URLs.
- Workers join the Nexus default bridge unless a virtual network (ID or name) is set with `--nexus-network` or `network_id`; the instance value replaces the daemon one. Set it to your egress-restricted network. A worker fails to spawn if no node has that network.
- If the worker image starts as root (and drops its privileges itself), set `"allow_root":true` and a non-empty `allow_root_reason`; Nexus refuses the VM otherwise. Both are off by default, are recorded in `worker_spawned`, and show as `ALLOW_ROOT` in `flow items worker inspect`. Never set it for an image that doesn't need it.
- Size a worker with `cores`, `memory_gib` and `root_size` (e.g. `"10G"`), and bound its lifetime with `idle_timeout_sec` and `max_duration_sec`. Each overrides the matching daemon flag (`--nexus-vm-cores`, `--nexus-vm-memory-gib`, ...); unset values are left to Nexus. Nexus counts idle time from the last start, exec, heartbeat or new log output, not from other work inside the VM. Flow sends a heartbeat at most every 5 minutes to each running worker whose item is in a worker step, so a busy but quiet worker is kept; set `idle_timeout_sec` well above 300. The heartbeats stop when the item leaves the worker steps, when the worker is stopped, and while Flow is down. `max_duration_sec` always applies. It defaults to the runtime setting `worker_timeout_seconds` (2 hours); `0` is unlimited. Set it with `flow instances update <instance> --worker-timeout <4h|90m|unlimited|inherit>`, which keeps the rest of the config.
- `shares` lists the Nexus host shares to attach, e.g. `"shares":["workfort-auth-claude","media-work"]`. It replaces the runtime setting `nexus_worker_shares`, so Claude workers must repeat `workfort-auth-claude`; `[]` means none. Read-only or writable is set on the share in Nexus.
- With quota routing (`--hive-url`), a routed worker's base shares are the instance's `routing_shares`, else the daemon's `--nexus-routing-shares` (comma-separated; `""` means none), else `shares` / `nexus_worker_shares`; the other candidates' credential shares are dropped and only the chosen candidate's credential share is added. That share is the instance's `credential_source_shares[<credential_ref>]` (`""` means none), else the daemon's `--nexus-credential-source-shares` entry (`<credential_ref>=<share>,...`), else for an `auth_share` candidate its folder `<share>/<credential_ref>` of the daemon's `--nexus-auth-parent-share`, or without that setting the share named like its `credential_ref`.
- A routed worker runs on the image that Hive names for its profile's runtime and the instance's `tool_set` (e.g. `"tool_set":"dev"`; default: the tool set of `image` / `--nexus-vm-image`). See the map with `hive runtime-images`. A candidate whose runtime has no image is skipped (`no_image` in `excluded_reasons` of `worker_spawned`). If no candidate is left, the item waits as `waiting_for_image` (one chat notice): have the image added in Hive or correct `tool_set`, then `flow items worker restart <item-id>`, or wait up to 15 minutes. `image` itself is only used when Hive cannot answer (`image_fallback` in `worker_spawned`). `image_by_runtime` no longer has any effect.
- Workers may only use the shares and drives that their instance or its project owns, plus `nexus_worker_shares` and `--nexus-routing-shares` without a record. See `flow worker-resources list`; someone with `policy:operate` assigns them with `flow worker-resources set drive:<name> --owner instance:<id-or-key>` (or `--owner project:<id-or-key>` for all instances of a project). It replaces all owners, so repeat `--owner` for those that stay. A new instance may name drives nobody owns, but its workers don't start until they are assigned. If a save fails with 403, or a worker with `worker_spawn_failed`, and the message says a share or drive `is not allowed for this instance's workers`, ask an operator to assign it, then use `flow items worker restart`; Flow does not retry it. `flow worker-resources check` lists everything that would be refused. `"keep_resources_in_scope":false` in the `runtime` config turns the limit off for the instance; that needs `policy:operate` and is audited. Don't use it to get around a refusal.
- The secrets clone is attached read-only; the work clone is read-write. `allow_live_master` (default `true`) lets Flow clone a `master_drive` that a running VM holds read-write; that clone is only crash-consistent. Set it to `false` to make such a spawn fail instead. A `secrets_drive` held read-write by a running VM is never cloned. Requires Nexus v0.32.0 or later. Nexus workers default `ADJUTANT_CLAUDE_CONFIG_DIR=/tmp/claude`, `ADJUTANT_GEMINI_DIR=/tmp/gemini` and `ALLOT_STATE_DIR=/tmp/allot-state`, so a cloned `<project>-state` drive's historical Lead transcripts are not re-scanned and no dead Allot cursors accumulate; override them in `runtime.env`, and remove legacy `/state/claude` entries from `runtime.env` to inherit the defaults.
- To add this to an existing instance, use `flow instances update <id> --configs-file <file>`. The list replaces all of the instance's integration configs, so copy the current ones from `flow instances get <id> --json` and append the `runtime` entry.
- When an item enters a worker step (`worker_steps`, default `["in_progress"]`, so this covers `start` and rework), Flow clones both drives to `wrk-<item>` / `sec-<item>`, boots VM `worker-<item>` (untagged, so it can be reaped) with its host shares, and sets env `ADJUTANT_SHARKFIN_HANDLE=""`, `FLOW_WORK_ITEM_ID`, `FLOW_INSTANCE_ID`, `FLOW_TEAM_ID` and `FLOW_PROJECT_ID` (of the run; not set if there is none) and `FLOW_WORKER_RUN_ID` (the `id` of this worker in `flow items worker runs --json`; new for every requested start, the same when Flow retries one) (instance `env` is merged over these defaults, but cannot change the five IDs). When the daemon has `--allot-url`, Flow also defaults `ALLOT_HUB_URL` to it (unless the daemon worker env sets it) so Adjutant's `allot-push` hook reports worker usage to Allot; an instance `runtime.env` `ALLOT_HUB_URL` overrides it, or clears it with `""`. Flow pins no runtime or model: Adjutant hydrates them from the worker's Hive provisioning (`GET /v1/agents/me/provisioning`) unless quota routing passes `ADJUTANT_DISPATCH_PROFILE_JSON` (with `ALLOT_ACCOUNT`) or the daemon/instance `env` sets them; an explicit `ADJUTANT_ACP_MODE` is dropped whenever routing or a local agent provider picks the runtime. The empty handle means the worker claims no role handle such as @combine; it is still reachable on Sharkfin under its own identity (`ADJUTANT_AGENT_NAME`, e.g. `combine-dev`), which follows its mentions and DMs while it runs.
- **Start when unblocked** (`"auto_start": "unblocked"`): when the last open `blocked_by` item of an item is done, in any instance, Flow starts the item if it is in the first step, in the backlog and not waiting on a human (`service-flow`, reason `unblocked`; `max_parallel` does not apply, the VM slot queue does). An item parked in a worker step without a running or queued worker gets a new worker, also with `"auto_start": true`; its `unblocked_by` field names the blockers that are done. An item in review is not moved, only posted. A refused start is audited (`work_item_auto_started`, `reason: unblocked`) and posted once, never retried. When the daemon starts, Flow sweeps each `"unblocked"` instance once for items with `blocked_by` links that are all done and whose start was lost (nothing started, refused, moved or stopped them since), and starts at most `unblocked_sweep_limit` of them (default `10`; audited with `sweep: true`); a post says how many were left. So record what an item waits for with `--depends-on <blocker>` on `flow items create` or `update`; it adds the `blocked_by` link.
- **Required approvals**: if the blocker's template has a gate that says who approves (`human_only`, `allowed_approvers`, `approver_role_id` or several `required_approvers`), or the link was made with `flow items link <item> --adapter flow --type required_approval --external-id <blocker>`, the blocker must be approved, not just finished. Until then the waiting item gets no worker, moves no step forward and publishes nothing (the error names the blocker). Ask the approver; do not unlink it: that needs someone who may approve (403 otherwise). Editing an approved blocker's description or attachments can end its approval.
- **Auto start** (`"auto_start": true`, default `false`; `max_parallel`, default `1`, at least `1`): Flow starts ready items by itself, as `service-flow` with reason `auto_start`, whenever fewer than `max_parallel` of the instance's items are in worker steps. The next item is the top of the ready list (first step, backlog bucket and never the icebox, not blocked by an open item, not waiting on a human, in stack order), started with `trn_df_start` (on other templates the transition from the first step into the first worker step). Flow checks after an item is created, after its bucket, milestone, rank or assignee changes, after `item.unblocked`, after any transition that leaves a worker step, and once per instance at daemon start. A start that is refused or fails is audited once (`work_item_auto_started` with `started: false`) and the next item is tried; there are no retries. Each start is audited as `work_item_auto_started` and posted in the instance channel (`▶️ Started <id> <title> (auto start, 1/3)`). The `idle_backlog` post is off while `auto_start` is `true`. Every backlog item will start, so ideas that are not ready belong in the icebox. Example, keeping the other runtime keys:

  ```json
  {"adapter_type":"runtime","config":{"worker_steps":["in_progress"],"notify_channel":"flow","auto_start":true,"max_parallel":3}}
  ```
- **Assigned to a person**: while an item's assignee is a person in Hive, auto start passes it over, and entering a worker step moves the item but starts no worker (state `waiting_for_person`, one notice, audit `worker_skipped_for_person`); `flow items worker restart` is refused. Assign an agent or clear the assignee: auto start checks the item again at once, and an item in a worker step then needs `flow items worker restart` or a re-entry. If Hive can't say what the assignee is, the worker starts.
- **Umbrella items and others without a worker**: every `auto_start` mode passes over an item with the tag `umbrella` or with `"no_worker": true` in its `fields`, also when its last blocker is done. Tag items that only group others `umbrella`. People can still move, start and close them.
- **Builds and tests as Nexus jobs** (`job_profiles`, the Nexus build profiles the instance's workers may use, first is the default, e.g. `"job_profiles":[{"name":"app-test","large":"app-test-xl"},"app-web"]`): a worker commits, pushes, then runs `flow jobs run 'go vet ./...' 'go test ./...'`. All commands run in order in one job on the pushed HEAD, which must be the branch's tip in Combine; uncommitted changes are not included. It waits, prints the end of the log and fails when the job does; run it in the background, or use `--detach` and `flow jobs wait <job-id>`. `--profile` picks another listed profile, `--large` its larger size, `--env NAME=value` sets the only variables the job gets besides the profile's. Commands and variables are visible in Nexus: never put secrets in them. After pushing a newer commit, stop the old job with `flow jobs cancel <job-id>`, so that it does not hold its place in Nexus; a worker can only cancel jobs that it started itself. `flow jobs details <job-id>`, `flow jobs logs <job-id>` and `flow jobs artifacts <job-id> -o DIR` read the rest, if Nexus gives the worker access to the job; otherwise only the outcome is shown. Only the item's current worker can run jobs for it. An entry with a `"nexus_url"` (`{"name":"app-test","large":"app-test-xl","nexus_url":"https://broker.example"}`) runs its jobs on that Nexus instead of the default one; the runtime settings must list it for the instance or its project (`scoped_nexus_jobs_urls`), or saving the instance and running the job are refused. The README ("Jobs of workers") says what the Nexus profile must declare.
- When the item leaves the worker steps (`local_review`, `done`, ...), Flow stops the worker (it gets 10 seconds), saves the end of its log, including what it printed while stopping, then deletes the VM and both clones. Work that should survive must already be pushed to Combine. To see why a hand-in is wrong or incomplete, read that log with `flow items worker logs <item> --tail 1000`. It is there until the next worker's log replaces it, or until 7 days after the item is closed. Saving it never delays the hand-in, and usually delays the removal by about 2 seconds, at most 50 including the stop; if it failed, the command says why.
- Spawning and teardown run in the background and never block the transition. Watch the audit log for `worker_spawned`, `worker_spawn_queued`, `worker_spawn_failed`, `worker_torn_down` and `worker_teardown_failed`. Outstanding teardowns are stored in the database and retried after 5s, 30s, 2m, 10m, 30m, 1h and 2h, including across Flow restarts. After that, or on an error that cannot succeed later, Flow records `worker_teardown_wedged` and stops: remove the `worker-`, `wrk-` and `sec-` resources by hand. An item that re-enters a worker step first removes the old worker; while that fails, no worker is spawned (`worker_spawn_failed`).
- A worker start is stored before it runs, so a restart of Flow (e.g. a deploy) does not lose it: the item shows `start_pending` until Flow, once back, has run the start again. A worker that was already running is adopted (`worker_spawned` with `"adopted": true`), not replaced; anything else the start left is removed first. If the item left its worker steps or the worker was stopped meanwhile, the start is dropped and its VM and clones are removed. If a worker has not started 5 minutes after it was requested, and waits for no slot or provider, Flow posts one notice in the item's notify channel; check it with `flow items worker inspect` before using `restart`.
- When Nexus refuses a worker because the host is at its VM limit (`vm count quota exceeded`), Flow queues the start instead of failing it: state `waiting_for_slot`, one `worker_spawn_queued` event and one chat notice. Instances with a higher `slot_priority` go first, then `critical` and `high` items, then the oldest, and new starts for that host join the queue. Flow retries when a worker on the host is torn down, and otherwise after 30s, 1m, 2m and then every 5m, including across Flow restarts. Leaving the worker steps or `flow items worker stop` removes the item from the queue; `restart` puts it at the back of its priority group. While Nexus cannot be reached, a start waits as `waiting_for_runtime` ("Nexus unreachable, retrying") with the same retry times; after about 30 minutes it ends as `spawn_failed`. Any other spawn error (missing image, permission denied, ...) is not retried and needs `flow items worker restart`.
- **Sharing slots between teams**: `slot_priority` (integer, default `0`, higher goes first) in the `runtime` config orders the queue between instances, before item priority; it never stops a running worker. `slot_share` (integer, default `0` = no limit) is how many workers the instance may run while a worker of another instance waits that could use the slot; further starts, also `critical` ones, are passed over and stay queued in order. With nobody else waiting the instance may use every slot. Both need `instance:write`, like the rest of the config. `flow items worker inspect` shows the place and the reason (`QUEUE  2 of 34: team is using its 4 of 4 shared slots`). Example, one team first but limited, keeping the other runtime keys:

  ```json
  {"adapter_type":"runtime","config":{"worker_steps":["in_progress"],"slot_priority":30,"slot_share":4}}
  ```
- With quota routing, a worker that exits with code 80 (its account's quota is used up) starts again on the next account in the same workspace: Flow removes the VM and `sec-<item>`, keeps `wrk-<item>`, and starts the next worker on the node that has it. While that node is full or does not answer, the item waits as `waiting_for_slot`; do not use `restart` then, since it discards the unpushed work. With no account left it waits as `waiting_for_budget`; `restart` starts it at once and keeps the workspace. If the drive is gone, the worker starts in a fresh workspace and a chat notice says that unpushed work was lost (`worker_spawn_queued` with `"workspace_lost": true`). Leaving the worker steps, `stop` and any other `restart` remove the drive, so push after every working part.

### Tool VMs

`tool_vm` in the `runtime` config gives each worker attempt a second VM in which the agent's tools run. The runner keeps every credential in its own VM. It needs a worker runtime that uses it (Adjutant's native runner); other workers never ask for one. Without `tool_vm`, nothing changes.

```json
{"tool_vm":{"image":"registry.example.com/tools:v1","dependency_drive":"app-deps","cores":4,"memory_mib":8192,"root_size":"20G","network_id":"strict","max_duration_sec":7200,"stopped_ttl_sec":600,"user":"1000:1000"}}
```

- Only `image` is required. `dependency_drive` (toolchains and package caches) is attached read-only and must belong to the instance or its project, like the other drives. `root_size` is also the size of the empty scratch drive at `/workspace` (default `20G`). `max_duration_sec` defaults to the worker's. `user` is a numeric UID or UID:GID.
- Saving is refused with `shares`, `secret_files`, a root `user` or any other field.
- The runner calls `POST /v1/items/<id>/worker/tool-vm` with its `FLOW_SPAWN_ATTEMPT_ID`. Flow creates `tool-<item>` and a drive `tls-<item>-…` on the worker's node, and answers with the VM, its node and an exec token for that VM only. A repeat returns the same VM with a new token and ends the earlier ones. The token is in no other answer, log or audit event.
- Stopping, restarting or losing the worker and leaving the worker step revoke the token and remove the VM with its drive. What was not fetched from it is lost.
- Holding the worker revokes the token and stops the VM, which ends its processes, but keeps it with `/workspace`, also past `stopped_ttl_sec`. While held, the endpoint answers 409. The release starts the VM again; the same attempt then calls the endpoint again and gets the same VM with a new token.
- An immediate pause of the Fort or the team in Hive does the same as a hold. While the Fort or the team is paused, no worker starts; waiting ones show as `held` and start on resume. A hold on one worker and a pause end independently.
- `flow items worker inspect` shows it as `TOOL_VM`. The audit events are `worker_tool_vm_created` and `worker_tool_vm_removed`.

**If you are an agent whose tools run in a tool VM:** the `flow`, `sharkfin` and `combine` CLIs and all credentials are missing there on purpose. You have two tools for Flow, which the runner carries out: comment on your own item, and attach a file to your own item. Commit your work in `/workspace`; the runner fetches, pushes and hands it in. Don't look for keys or try to push.

### Agent providers (local workers)

With `--worker-runtime=local`, each worker uses one agent provider (`flow providers list`). Flow takes the first of these that is set, and never falls back to another provider:

1. the item's fields: `{"agent_provider":"<name or ID>","agent_model":"<model>"}`
2. the same two settings in the instance's `runtime` config
3. the default provider

- `agent_model` is optional, works on its own too, and replaces the provider's model. An instance's `agent_model` does not apply to an item that names its own provider.
- Saving an item or instance that names an unknown provider is refused.
- Without a usable provider the item waits as `waiting_for_provider` (one chat notice) and starts when a provider it can use is saved. It does not hold up other items.
- If a worker exits with code 77, its provider rejected the API key. The provider gets the status `key_rejected`, and every item that would start with it waits as `waiting_for_provider` (one chat notice each, no crash notice). Replace the key in the app or with `flow providers update <name> --secret-file <file>`: the items then start by themselves, and those that already had a worker continue in their old workspace. Do not use `flow items worker restart` or `stop` on them meanwhile, since both discard that workspace.
- With `--nexus-auth-parent-share`, a routed worker whose account is not signed in (exit code 77, or Nexus cannot mount its folder) starts again on the next account, in its kept workspace if it had already run. Without another one the item waits as `waiting_for_sign_in`, with one chat notice: sign the account in under Hive's accounts, then run `flow items worker restart <item-id>`, which keeps that workspace.
- Otherwise, exit code 77 without an agent provider is reported as a crash, with a note that the model sign-in was rejected or is missing.
- Changes to a provider apply to the next worker; use `flow items worker restart <item-id>` to apply them now.
- If the daemon has `--local-model-credentials-file`, that file is used and providers are ignored.
- If the daemon has `--local-auth-keeper-dir`, workers run on the accounts Hive allows for them (e.g. a ChatGPT subscription added in the app), and the default provider is only the fallback. Claude, Antigravity and Copilot accounts need `--local-login-keeper-dir` (a separate folder from the other one, neither inside the other); either setting works without the other, and an account whose setting is missing is skipped with a warning. An `agent_provider` named by the item or instance still wins; `"routing": false` in the `runtime` config turns accounts off.
- While none of the accounts is signed in, or after exit code 77 from all of them, the item waits as `waiting_for_sign_in` (one chat notice) and starts soon after the sign-in in the app. Do not use `restart` or `stop` meanwhile, since both discard a kept workspace.
