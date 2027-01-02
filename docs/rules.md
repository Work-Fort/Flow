# Instance rules

A rule belongs to a workflow instance and says *when this happens, if these
filters pass, do these actions*. Design: [rules and config as
code](2026-12-16-rules-and-config-as-code-design.md), step 5.

```yaml
instances:
  - key: flow-sdlc
    # ...
    rules:
      - key: queue-tool-update          # unique per instance
        on: upstream.release.ready      # trigger
        when: tag.glob("v*")            # optional CEL filter
        vars: {tool: flow}              # constants for the filter and templates
        do:
          - create_item:
              instance: infra-queue     # by key; must accept items from flow-sdlc
              title: "Update {{tool}} to {{tag | trimPrefix('v')}}"
              fields: {tool: "{{tool}}", repo: "{{repo}}", tag: "{{tag}}", commit: "{{commit_sha}}"}
          - post:
              channel: infrastructure
              mentions: [infrastructure]
              text: "📦 {{tool | code}} {{tag | code}} is released. Queued {{created.id}}."
            optional: true              # a failed post doesn't fail the run
        failure_notice: "⚠️ Couldn't queue {{tool}} {{tag}}: {{error}}."   # optional

  - key: infra-queue
    # ...
    accepts_items_from: [flow-sdlc]
    max_wip: 1                          # optional: see "One item at a time"
```

Rules are set through `flow config apply` (`pkg/config`), or the REST API:
`rules` and `accepts_items_from` on `POST /v1/instances` and
`PATCH /v1/instances/{id}` (omitted: unchanged; a list, even empty, replaces
them). `GET /v1/instances/{id}/rule-runs` (`flow instances rule-runs list`)
lists the latest runs. Without `work_item:read`, their `event_id`, `error`,
`warnings` and `item_ids` are left out. See [Retry a run](#retry-a-run).

## Triggers

| Trigger | Fires on | Source item |
|---|---|---|
| `upstream.release.ready`, `upstream.release.failed` | Combine feed events of instances with GitHub events on | the item whose commit was released, if any: `github_pr_merge_sha`, else `published_commit`, else `github_pr_head_sha` matches the release commit |
| `upstream.pull_request.<action>` or `.*` | pull request events | the item linked to the pull request, if any |
| `upstream.ci.<action>` or `.*` | CI (and `workflow_run`) events | the item waiting for the commit or tracking its branch, if any |
| `upstream.issue.opened` | new issues | the triage item created for the issue, if any |
| `item.created` | an item is created (API, MCP, schedules, GitHub issues, adopted PRs, rules) | the item |
| `item.entered_step`, `item.left_step` | a committed transition | the item |
| `gate.approved`, `gate.rejected` | an approval decision at a gate | the item |
| `schedule` | each slot of `schedule:` (5-field cron, UTC) | – |
| `instance.idle` | a committed transition leaves the instance with fewer active items than the rule's `floor` (default 1: none active) | the top ready item, if any |
| `item.unblocked` | the last open item blocking an item (a `blocks`/`blocked_by` link) reaches a final step, in any instance | the unblocked item |
| `item.stale` | Flow's stale sweep (`--stale-sweep-interval`, default 5m): an active item without activity for the rule's `after`, or whose worker exited and wasn't started again for `after` | the stale item |
| `hive.model_issue` | a Hive model issue: a model that agents or teams use and an account no longer offers (Flow reads Hive's `GET /v1/model-issues` every `--model-issue-interval`, default 5m, 0 turns it off) | – |
| `allot.pool_reset` | the primary quota window of an account has reset, as the auto switch reads it from Allot (needs the runtime setting `auto_switch` to be `dry-run` or `on`; `dry-run` fires these rules too) | – |

When several items match an upstream event, the source is one of the
instance's own items, the most recently updated (then the greatest ID). An
upstream event without a matching item (such as a tag pushed by hand) has no
source: `source.<name>` renders as "" (use `default(x)`), filters guard it
with `has(source.fields)`, and actions on `source` fail; make them
`optional: true`. Correlating a release with its item doesn't change who the
release notice reaches.

Upstream events that are backfilled, or that were recorded before Flow caught
up with the feed for the first time, never fire rules; neither do schedule
slots from before Flow started.

## Wake triggers

The wake triggers wake a project when work waits, without anyone (or any
model) having to look.

- **Active** items are past their template's first step and not at a final
  step (one no transition leaves). In the dual-forge SDLC that is
  `in_progress`, `local_review`, `publish_gate` and `github_pr_open`.
- **Ready** items are at the first step (`triage`), in the backlog (never the
  icebox), have no open blocker, and are not waiting on a human: no open
  [gate card](../README.md#gate-cards) and no truthy `waiting_on_human` field.
  They are ordered by the stack (active milestones above the cutline first,
  then planned milestones, then unassigned), then by priority, then by rank.
- **`instance.idle`** fires after every committed transition while active
  work is below the rule's `floor`. Its scope has `wip` (the number of active
  items), `ready` (the top 3 ready items, each like `item`, plus
  `milestone_id`, `horizon` and `rank`), and the event fields `floor`,
  `ready_count`, `ready_text` (the top items, one Markdown line each),
  `from_step`, `to_step` and `actor`. Its source item is the top ready item,
  so an opt-in auto-dispatch rule is just a `transition: trn_df_start`. It
  does not fire while the instance is at its [`max_wip`](#one-item-at-a-time).
- **`item.created`** has `wip` too: the number of active items right after the
  item was created. The new item counts only if it was created past the first
  step (an adopted pull request). `ready` is empty.
- **Blocking links** are work item links of adapter `flow` with type
  `blocks` (the external ID is the item it blocks) or `blocked_by` (the item
  blocking it). `--depends-on <blocker>` on `flow items create` and
  `update`, `flow items link <id> --adapter flow --type blocked_by
  --external-id <blocker>` and the `link` rule action save both directions
  together; `flow items unlink` with the same flags (`DELETE
  /v1/items/{id}/links?adapter=flow&service_type=blocked_by&external_id=<blocker>`)
  removes both, from either item. Both need `work_item:write` on the
  **blocked** item and `work_item:read` on the blocker, whichever item the
  command names. A link that would close a cycle is refused (422, naming the
  items). An item whose last open blocker is unlinked is ready again, without
  an `item.unblocked` event. A deleted blocker no longer blocks, unless its
  approval was [required](../README.md#required-approvals): such a link
  (`--type required_approval`, or any blocker whose gate says who approves)
  ends only with the approval, and only someone who may give it can unlink it.
- **`item.unblocked`** fires in the unblocked item's instance with the event
  fields `blocker`, `blocker_title`, `step`, `actor` and `status` (`is now
  unblocked`, or `is unblocked and waits for review` at `local_review` or a
  gate; in templates `{{event.status}}`).
- **`item.stale`** rules need `after` (a duration such as `24h`). The event
  fields are `reason` (`step`: no activity, measured from the item's last
  update; `worker_exited`: its worker exited, was reaped, went missing or
  failed to spawn, and wasn't started again), `step`, `idle_since`,
  `idle_for` (such as `1d 2h`), `idle_seconds` and `ci` (the CI outcome last
  reported for the item's pull request head: `passed`, `failed`,
  `not_passed:...` or empty). A rule fires once per stale spell: new
  activity or a new worker exit starts another.
- **`hive.model_issue`** fires once per issue (one model on one account).
  The event ID is Hive's issue `id`, so an issue posts once: not again at the
  next read, after a Flow restart, or if it leaves Hive's list and returns
  with the same `id`. A model that comes back and is dropped again is a new
  issue, with a new `id`, and posts again. An agent that becomes affected
  later by an issue already posted causes no new message. Issues that exist
  when the rule is first turned on are posted once. Event fields: `account`,
  `model`, `title` (the model's display name), `reason` (`unavailable`: gone
  from the provider's list, `hidden`: hidden by an admin), `since` (RFC 3339),
  `agent_count` (agents affected, those inheriting the model from their team
  included), `team_count`, `affected` (one line: agents that chose the model,
  then teams, at most 10 and then "and N more") and `url` (Hive's page, empty
  if Hive doesn't give one). Names
  come from Hive and are untrusted: they are cleaned like other event fields,
  `@` in them becomes `＠` so that they can't mention anyone, and `affected`
  shows them as inline code. Flow only reads Hive while an active instance has
  an enabled rule with this trigger. If Hive can't be reached, answers with an
  error (a 403 when `service-flow` lacks a global `profile:resolve`, a 404 from
  a Hive too old to have the endpoint), nothing is posted and Flow logs it
  once per change of state and reads again at the next interval; a failed
  read is never taken for "no issues". Runs are kept per rule key and never
  pruned, so **renaming the rule posts the open issues again**. Example:

  ```yaml
  rules:
    - key: model_gone
      on: hive.model_issue
      do:
        - post:
            channel: hive
            mentions: [kaz]
            text: "⚠️ {{model | code}} is {{reason}} on {{account | code}} since {{since}}. Affected ({{agent_count}} agents): {{affected}}"
  ```
- **`allot.pool_reset`** fires once per account and reset, also after a Flow
  restart. Event fields: `account` and `reset_at` (RFC 3339, to the minute).
  Allot lists a reset until the account is used again, so a rule that is new
  also fires for the last reset of an account not used since. Choose the
  accounts with `when: account in ["claude-work"]`. For an account whose
  primary window is short (hours), add a `cooldown`.
- **`cooldown`** (any rule, a duration from `1m` to `2160h`) is the least time
  between two runs of the rule for the same subject: the source item (for
  `instance.idle`, the top ready item; without one, the instance). Only a run
  starts it: an event already handled doesn't renew it. An event that comes
  within the cooldown leaves no run; `item.stale` tries again on every sweep,
  so it fires once the cooldown is over if the item is still stale.
- **`restart_worker: {}`** restarts the source item's worker, at most once per
  stay of the item at its step, so a worker that keeps exiting is not
  restarted in a loop (a second attempt fails the run, which posts its
  failure notice).

### Wake presets

Instances of the dual-forge SDLC template have these rules unless they
declare a rule with the same key; `{key: <preset>, disabled: true}` turns one
off. They post to the instance's channel, mentioning its `notify_mentions`.

| Key | Rule |
|---|---|
| `idle_backlog` | `on: instance.idle`, `when: size(ready) > 0`, `cooldown: 6h`: lists the top ready items |
| `unblocked` | `on: item.unblocked`, `cooldown: 1h`: names the item and its blocker |
| `stale_gate` | `on: item.stale`, `after: 24h`, `cooldown: 24h`, at `local_review`, `publish_gate`, or `github_pr_open` with CI passed |
| `worker_exited` | `on: item.stale`, `after: 15m`, `cooldown: 6h`, `reason == "worker_exited"`: a reminder with the restart command |

Opt-in auto-dispatch and auto-restart, for example:

```yaml
rules:
  - key: auto_start
    on: instance.idle
    when: size(ready) > 0 && item.priority in ["critical", "high"]
    cooldown: 1h
    do:
      - transition: {transition: trn_df_start}
  - key: worker_exited            # replaces the preset
    on: item.stale
    after: 15m
    when: reason == "worker_exited"
    do:
      - post: {text: "🪦 Restarting the worker of {{item.id | code}}."}
      - restart_worker: {}
  - key: stale_gate
    disabled: true
```

Disabled rules may be just a key; every other rule field still has to be
valid.

## One item at a time

`max_wip` on an instance is how many of its items may be active at once (0, the
default: no limit). Set it with `flow instances create` or `update --max-wip
<n>`, `max_wip` in REST, MCP `create_instance` or a config file. Active is as
above: every step between the first and the final ones counts, gates included.
(`max_parallel` in the `runtime` config is different: it only counts worker
steps, and only limits auto start.)

- Moving an item from the first step to an active one is refused with 409
  while the instance is at the limit, whoever asks. Flow checks this for one
  item of the instance at a time, so simultaneous starts can't exceed it.
- Moves between active steps and to a final step are never refused. Lowering
  `max_wip` leaves items that are already active alone.
- Auto start waits for room, and goes on when an active item is done.

A queue that works through its items one by one, whatever its template:

```yaml
max_wip: 1
rules:
  - key: start_when_idle          # a new item on an idle board
    on: item.created
    when: wip == 0
    do:
      - transition: {transition: start}
  - key: start_next               # the active item is done
    on: instance.idle
    when: size(ready) > 0
    do:
      - transition: {transition: start}
```

If two items are created at the same moment, both rules may see `wip == 0`. One
item starts; the other's run fails without another attempt, with a failure
notice, and its item stays at the first step until `instance.idle` starts it.
For a higher `max_wip`, use `when: wip < <n>` and set the idle rule's `floor`
to the same number.

## Filters and templates

`when` is a CEL expression, as in transition guards. Event fields are
available by name and under `event.`: `trigger`, `type`, `action`, `result`,
`tag`, `repo`, `upstream_repo`, `commit_sha`, `branch`, `target_branch`,
`head_repo`, `number`,
`url`, `title`, `actor`, `author_association`, `run_id`, `step`, `from_step`,
`to_step`, `transition`, `comment`, `slot`, `account`, `model`, `since`, `agent_count`,
`team_count`, `affected`, `reset_at`, `deploy_changes` (templates only) and the wake trigger fields above
(empty when the event has none),
plus `event.id` and `event.backfill`. For pull request events `branch` is the
head branch and `target_branch` the branch it merges into, so
`target_branch == "main"` on `upstream.pull_request.merged` only runs for
merges into `main`; `target_branch` is empty for other events and when Combine
doesn't report it. `item` (and `source`) is the source
item: `id`, `title`, `priority`, `step` (key), `fields.<name>`, ...;
`instance` has `id`, `key` and `name`; rule `vars` are available by name and
under `vars.`. `s.glob("v*")` matches shell patterns (`path.Match`). A
filter that fails to evaluate, such as one reading a field the item doesn't
have, doesn't run the rule: guard optional fields with
`has(item.fields.kind) && item.fields.kind == "infra"`.

Text values (titles, fields, channels, mentions, messages, transitions) are
templates: `{{name}}` or `{{a.b.c}}`, with filters `trimPrefix(x)`,
`trimSuffix(x)`, `default(x)`, `truncate(n)`, `lower`, `upper`, `trim` and
`code` (inline code, safe for untrusted text). `truncate(n)` keeps at most `n`
characters (Unicode code points), such as a short commit
`{{commit_sha | truncate(8)}}`; `n` is a non-negative integer, written as `8`
or `'8'`, or a name whose value is one (any other value leaves the text as
it is). After a `create_item`, `created` (and `item`)
is the created item.

## Example: post-release deploy handoff

[`examples/deploy-handoff-rules.yaml`](examples/deploy-handoff-rules.yaml)
hands every release over to an ops instance: on `upstream.release.ready` it
queues a deploy item with the service, tag, short commit, image,
`{{deploy_changes}}` and the source item's `deploy_rollout` field, links it to the
item that shipped the release, and posts the handoff to the ops channel.
Releases whose item asks for a non-rolling rollout get a coordination notice
in the instance's channel instead.

`{{deploy_changes}}` says what a deploy of the release changes: its new
database migrations, then the source item's own `deploy_changes` field, or
`none` when there is neither. Flow compares the release tag with the last
deployed release: the `tag` field of the latest completed item, at the step with
the key `done`, in the instance where the rule's `create_item` queues deploys.
The item's `repo` and `service` fields must match those of the new deploy item
(one of the two may be missing), and its tag must be an existing lower version
with the same tag prefix. So migrations of releases that were declined or
superseded before their rollout are still listed; end such items at another step
than `done`. A rule without a `create_item` uses the targets of the instance's
other `upstream.release.ready` rules. When there is no such deploy item, Flow
compares with the previous release (the highest lower version with the same tag
prefix; pre-releases only count for pre-releases). It names the files that are new in
`internal/infra/sqlite/migrations` and `internal/infra/postgres/migrations`:

```
new database migrations since v0.116.0: `048_gate_subjects.sql` (sqlite: additive, postgres: additive)
```

A migration is additive when its Up part only has `CREATE TABLE`,
`CREATE INDEX` and `ADD COLUMN` statements; a unique index is not, since it can
fail on existing rows. When the releases can't be compared, the text says that
the migrations are unknown, never `none`. Migrations kept in other directories
are not found.

Flow reads the releases from the instance's Combine repository, which needs no
GitHub token. It waits a few seconds for a tag that Combine has not synced yet.
It reads them from GitHub only when the instance has no Combine repository or
the tag doesn't arrive; Flow's GitHub token then needs read access to the
repository's contents. In Combine the first release has nothing to be compared
with, so its migrations are unknown.

The value is worked out after `when` passed, so filters see it as empty.

## Actions

| Action | Does |
|---|---|
| `create_item` | creates an item at the first step of `instance` (default: the rule's own) with templated `title`, `description`, `priority` and `fields` |
| `transition` | moves `item` (`source`, `created`, or `linked`: the items linked to the source, of `link_type`, that are at the transition's from-step) through `transition` (key or ID) |
| `update_fields` | merges templated `fields` into `item` |
| `post` | posts `text` to `channel` (default: `instance`'s channel), mentioning `mentions` (omitted: the instance's `notify_mentions`; `[]`: nobody) |
| `link` | links `from` (default `source`) and `to` (default `created`) both ways, with `type` (default `related`; `blocks` and `blocked_by` write the inverse type back, and one that would close a cycle fails the run) |
| `restart_worker` | restarts the source item's worker (see [wake triggers](#wake-triggers)) |
| `memory_review` | `{}`: starts a [memory review](../README.md#memory-reviews) in the rule's own instance, as `memory_review` in its `runtime` config says |
| `wake` | wakes the agent `agent_id` (a template, such as `{{item.fields.notify_agent_id}}`) with the fixed text `prompt`; see [Wake an agent](#wake-an-agent) |
| `gate_card` | posts a [gate card](../README.md#gate-cards) for the source item, which must be at a gate step: templated `question`, `channel` (default: the instance's notify channel), `options` (`label`, `action` `approve`/`reject`, approval `transition` key or ID; default Approve and Send back, or a single Approve with `allow_other`; approving may come with a note, rejecting needs one), `allow_other` and `other_action` (what a free-text answer does: `reject`, or empty to ignore it; notes never approve), `for` (only these handles' answers count), and `item_attachment_ids` (attachments of the source item; a value may render to several IDs separated by commas or spaces; `latest_video` is its newest video). `attachment_ids` and an option's `attachment_id` name Sharkfin attachments, which [a rule can't copy](#sharkfin-attachments). The first video, or else the first picture, is shown inside the card. An attachment that is missing, of another item or above Sharkfin's upload limit, or `latest_video` on an item without a video, fails the action: no card is posted and the run posts its failure notice |

Starting workers stays a property of steps (`restart_worker` only replaces the worker of an item already in a worker step); there are no HTTP actions.

### Wake an agent

`wake` queues a wake of one agent about the source item, for example when an item that another service created is done:

```yaml
- key: tell_requester
  on: item.entered_step
  when: >-
    to_step in ["done", "rejected"] && transition != "withdraw" &&
    has(item.fields.notify_agent_id) && item.fields.notify_agent_id != ""
  do:
    - wake:
        agent_id: "{{item.fields.notify_agent_id}}"
        prompt: "An item you asked for was decided. Read it with: flow items get <work_item_id of this wake>."
```

- `when` picks the outcomes: `to_step` and `transition` are keys of the template. Leave out the closes that need no wake,
  such as withdrawn or cancelled items.
- `prompt` is the operator's text and takes no `{{placeholders}}`, so nobody who may write items chooses what an agent is
  told. The wake's context has `event`, `rule`, `instance_id`, `work_item_id` and `step_id`.
- Adding or changing a rule with a `wake` action takes `schedule:write` on the instance's project besides
  `instance:write`, over the API and with `flow config apply` (403 otherwise; when the same request moves the instance,
  on both projects). Any change of such a rule counts, also of its trigger or `when`, and turning it on. Turning it off,
  removing it, and changing the instance's other rules and settings take only `instance:write`.
  `agent:wake` doesn't allow adding or changing such a rule: it only allows single wakes with `POST /v1/wakes`.
- The rule acts for the instance. Whoever moves the item needs `work_item:transition`, not `agent:wake` or
  `schedule:write`. Whoever may write the item's fields chooses the agent when `agent_id` comes from a field.
- An event wakes the agent once, also when the run is retried. An agent that is switched off in Hive is not woken, and an
  event caused by an [outside account](../README.md#sign-in-issuers-and-names) wakes nobody.
- An `agent_id` that renders empty fails the run; guard it in `when` as above.

### Sharkfin attachments

Flow would copy the Sharkfin attachments of a gate card with its own Sharkfin identity, which may read more than the
person who named them. A rule acts for no person whose access Flow could check in Sharkfin, so a `gate_card` action fails,
without a card, when `attachment_ids` or an option's `attachment_id` renders to an ID. That holds wherever the ID comes
from: an item, an event, the rule itself or its `vars`.

Attach the file to the item and use `item_attachment_ids` instead.

## Guarantees

- **At most once** per (instance, rule, event): Flow claims a row in
  `rule_runs` before running. Created items get IDs derived from the rule, the
  event and the action, so a retry finds the item it already made.
- **Order:** actions run in order; the first required action that fails ends
  the run. `optional: true` actions never fail the run; optional actions after
  the last required one run once the outcome is recorded.
- **Retries:** each action is tried at most 3 times (errors such as "not
  found" or a refused transition are not retried). A failed run posts one
  notice to the instance's channel, mentioning its `notify_mentions`, and is
  audited as `rule_run_failed`; a successful one as `rule_run_succeeded`.
  When a chat post failed, the reason has Sharkfin's HTTP status and error text.
- **Warnings:** a `memory_review` whose ready posts partly fail still succeeds.
  The run lists the posts that failed in `warnings`, and Flow posts one notice.
  A team with several Leads and no owner to review its memory is a warning too.
- **No loops:** events caused by a rule's actions carry the run. A rule never
  fires on events its own chain caused, and chains stop at depth 3 (audited as
  `rule_skipped`).
- **Permissions:** rules act as the instance's service identity
  (`system:instance:<key>`), so role-guarded transitions and gates still need
  their roles and approvals. `create_item` into another instance, and
  `transition`, `update_fields` and `link` on items of another instance, need
  that instance to list this one in `accepts_items_from`. Flow refuses rules
  whose targets don't when they are applied, and checks again when they run.

## Retry a run

```sh
flow instances rule-runs list <instance>
flow instances rule-runs retry <instance> <run-id>   # POST /v1/instances/{id}/rule-runs/{run_id}/retry
```

A run that failed, or succeeded with `warnings`, can be started again by hand,
any number of times. It needs `instance:write` and is audited as
`rule_run_retried`.

- The run keeps its event, so items it already created are found again instead
  of created twice. The source item and the rule are used as they are now: fix
  the rule first, then retry.
- Actions the run is finished with are left out, optional ones that failed
  included. If one of them was changed in the rule, Flow refuses the retry.
- A `memory_review` posts only the items that have no `memory_review_ready_at`.
- Refused with 409: runs that are pending (also one cut off by a restart) or
  succeeded without warnings, rules that are gone or disabled, instances that
  are not active, and events whose source item is gone.
- Runs from before this version have no saved event. Flow can retry those of
  `schedule` and `allot.pool_reset`, from the first action, and refuses others.

## The release_hook preset

A `release_hook` integration config (see the README) is converted on read
into the built-in rule `release_hook`: same tag filter, item title, fields and
item IDs, notice and failure notice as before. Migration `031` carried the old
`release_hook_deliveries` over into `rule_runs`, so releases handled before
the upgrade never queue a second item. The preset needs no
`accepts_items_from`, as before. A declared rule with the key `release_hook`
replaces it.
