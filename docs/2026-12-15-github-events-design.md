# GitHub events: Combine feed to Flow to Sharkfin

Status: implemented, off by default.

Combine polls GitHub and records events in an ordered feed per repository.
Flow reads that feed, decides what matters, and posts to the project's Sharkfin
channel, pinging the project's Lead when action is needed.

## Enabling

Requirements, in this order:

1. A Sharkfin release that supports `idempotency_key` and `mentions` on
   `POST /api/v1/channels/{channel}/messages`. Worker notices use `mentions`
   too, so upgrade Sharkfin before Flow. An older Sharkfin would parse mentions
   from untrusted text.
2. A Combine release with `GET /api/v1/repos/{repo}/upstream/events`, and
   `upstream_events` turned on for the repository.
3. Flow's `--combine-url` and Combine credentials, with `repo:read`.

Then opt in per instance, in its integration configs:

| Config | Field | Meaning |
|---|---|---|
| `combine` | `repo` | Repository whose feed is read |
| `github` | `events: true` | Turns the feature on |
| `github` | `default_base` | Trunk branch; without it `main` and `master` both count |
| `github` | `non_blocking_checks` | Exact names of checks (jobs) that never block; default none |
| `runtime` | `notify_channel` | Channel; see the fallback order in `workerNotifyChannel` |
| `runtime` | `notify_mentions` | Handles to ping, e.g. `["flow-lead"]` |

Item fields `notify_channel` and `notify_mentions` override the last two.
`notify_mentions` takes a list or a single handle; `[]` pings nobody, and `all`
is ignored. Enable only one instance per repository and channel: two would
share idempotency keys, and only the first notice would be delivered.

`--github-events-interval` (default `30s`, `0` disables) sets how often feeds
are read.

### Replacing `--github-sync-interval`

Pilot on one repository, then set `--github-sync-interval` to `0`. Feed events
reconcile linked PRs through the same `HandleGitHubPRState`. PRs that changed
before the first sync are not replayed: run `flow items sync <item-id>` for
those. Instances that have not opted in lose periodic sync, so move them first.

## Routing

| Event | Result |
|---|---|
| `ci`: a check did not pass, on the trunk or on tracked work | Ping |
| `ci`: every blocking check passed, on a commit a work item waits for (open PR head, or merge commit) | Ping |
| `workflow_run/completed` on a commit that already had a `ci` event | As `ci`, if the outcome changed |
| `issue/opened` | Ping; team issues also get a linked triage item |
| `pull_request/opened` from outside the team | Ping |
| `review` requesting changes, by a team member | Ping |
| `release/failed`, `release/ready` | Ping |
| `pull_request/merged`, `pull_request/closed` | One line, no ping |
| Everything else, and all backfill | Audit record only |

"Team" means author association `OWNER`, `MEMBER` or `COLLABORATOR`. A missing
association counts as outside.

`ci`, `workflow_run` and `release` events whose `occurred_at` is before the
instance's baseline, or more than 30 days before their `recorded_at`, are treated
like backfill: Combine can record old runs late without marking them.

CI on a fork's branch never counts as the trunk or a tracked branch, even if it
has the same name (`head_repo`); it only matches the head commit of a linked PR.

### CI results

A `ci` event only triggers the notice. The result comes from the commit's checks
on GitHub, read through `domain.CheckReader`, because neither the combined result
nor a workflow's result says which job failed or was cancelled. The merge
transition uses the same evaluation (`internal/workflow/checks.go`).

- `success`, `skipped` and `neutral` pass. Every other state blocks, unless the
  check is in `non_blocking_checks`. Those are named when they did not pass.
- A listed name that no check on the commit has is mentioned only when a blocking
  check did not pass, as it may explain why a renamed job blocks. "CI passed"
  leaves it out: the job may simply not have run, for example because of a path
  filter. A refused merge lists such names too.
- The adapter reads every page of the check runs (latest attempt), the commit
  statuses (older API) and the workflow runs. It leaves out runs that a newer run
  of the same workflow for the same event replaced; push and pull request runs
  of one commit both count. It adds the workflow itself when none of its
  jobs explains its state: between two jobs, or cancelled before a job existed.
- Combine sends `ci` again only when the combined result changes. A re-run can
  fix the last blocking job without changing it, so completed workflow runs after
  the first `ci` event are evaluated too. The outcome is stored in the event's
  record (`ci_outcome`), and a notice is posted only when it changes. A re-run
  that fails in the same way is not posted again.
- Nothing is posted while a blocking check is unfinished. If the last one to
  finish is not a GitHub Actions workflow, no event follows and no notice is
  posted.
- A commit whose blocking checks were only cancelled is reported if it is the
  head of an open PR, a merge commit or on the trunk, but not when a newer commit
  on the same branch already has a run.
- A failure on the trunk is not posted once a newer commit replaced the failed
  one: a newer commit on the branch already has a run, or the branch in Combine
  has commits on top of it. If Combine cannot be read, the failure is posted.
- If GitHub cannot be read, the event is retried for 10 minutes. After that, or
  at once if the token is refused, the notice says that the results could not be
  read. It never says "CI passed". If the event itself reports a failure, the
  notice says "CI failed" and names the workflows from the `workflow_run` records
  of the same commit.
- A ❌ notice carries the log excerpts of the commit's failed checks, read from
  Combine (`GET /api/v1/repos/{repo}/ci/checks?sha=` and
  `GET .../ci/jobs/{job_id}/log`, using `excerpt` only). At most 3 checks with a
  job are shown, sorted by name, with the last 40 lines of each in a fenced code
  block; the rest are counted ("And N more failed checks."). Checks listed in
  `non_blocking_checks` are left out. All Combine calls share a 5-second
  timeout. Any error, a timeout or an empty excerpt sends the notice without
  excerpts. Combine's 424 (its upstream token lacks Actions access) is logged at
  info, other errors as warnings. Flow never re-runs a job; Leads use
  `combine ci rerun`.

A merge is also refused while the approved commit has no checks at all but the
repository has CI, because GitHub creates the checks only seconds after a push.
Evidence of CI is a `ci` or `workflow_run` event that the instance recorded in
the last 30 days, or any check on the pull request's base commit (`base.sha`).
If the base commit cannot be read, the merge is refused too. A repository that
runs CI only for pull requests is recognized only through recorded events. When
path filters skip every workflow, the Lead uses the override, which is audited
with `checks_missing`.

The GitHub token needs read access to Checks, Actions and Commit statuses.

### Failed releases

A failed release run on the trunk produces both `release/failed` and a failed
`ci` event for the same commit, in either order. A channel that got a notice for
the first one gets none for the second, which is only recorded, unless `ci`
names failed workflows other than the release one: then both are posted. A `ci`
notice covers one `release/failed`, so a re-run that fails again is reported.

`release/ready` means that the release workflow finished. It says nothing about
a container image, because not every repository builds one.

## Delivery

- The cursor is stored per instance and repository (`github_event_cursors`) and
  moves past an event only after it was handled. A crash repeats at most one
  event. Idempotency keys, and work item IDs derived from the issue, make that
  harmless.
- Until an instance has caught up for the first time, every event is recorded
  silently. The time of the newest one is kept, so that history also stays
  silent if the feed is reset and read again.
- A changed `feed_id`, or a `latest_seq` behind the cursor, means the feed was
  reset: Flow reads it again from the start.
- Turning the feature off keeps the cursor. Turning it on again posts what was
  missed in between.
- Errors that can pass (network, 401, 403, 429, 5xx) stop the instance at that
  event until the next poll. Rejections that cannot (400, 404, 409, 422) are
  logged, audited and skipped, so that a wrong channel name does not block PR
  state.

Audit events: `github_event_handled` (every event, with its deliveries),
`github_events_lost` (retention passed the cursor), `github_feed_reset`, and
`chat_mention_unresolved` (delivered, but nobody was woken).

## Untrusted text

Every notice carries an explicit `mentions` list, so text can never ping
anyone. Titles, names and branches are stripped of control characters, shortened
and rendered as inline code. URLs that are not plain https are replaced by one
built from the repository and number. For authors outside the team only the link
and author name are posted, and a PR title can bind a PR to a work item only if
its author is on the team.

## Closing issues

`close_issue` closes every linked issue: GitHub issue links, the
`github_issue_number` field, and the `github_issues` field, a list such as
`[12, "#13", "owner/repo#14"]`. One failure does not stop the others; opted-in
instances get a ping for each. The GitHub token needs Issues: Read and write.
