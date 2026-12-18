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
```

Rules are set through `flow config apply` (`pkg/config`), or the REST API:
`rules` and `accepts_items_from` on `POST /v1/instances` and
`PATCH /v1/instances/{id}` (omitted: unchanged; a list, even empty, replaces
them). `GET /v1/instances/{id}/rule-runs` lists the latest runs.

## Triggers

| Trigger | Fires on | Source item |
|---|---|---|
| `upstream.release.ready`, `upstream.release.failed` | Combine feed events of instances with GitHub events on | – |
| `upstream.pull_request.<action>` or `.*` | pull request events | – |
| `upstream.ci.<action>` or `.*` | CI (and `workflow_run`) events | – |
| `upstream.issue.opened` | new issues | – |
| `item.created` | an item is created (API, MCP, schedules, GitHub issues, adopted PRs, rules) | the item |
| `item.entered_step`, `item.left_step` | a committed transition | the item |
| `gate.approved`, `gate.rejected` | an approval decision at a gate | the item |
| `schedule` | each slot of `schedule:` (5-field cron, UTC) | – |

Upstream events that are backfilled, or that were recorded before Flow caught
up with the feed for the first time, never fire rules; neither do schedule
slots from before Flow started.

## Filters and templates

`when` is a CEL expression, as in transition guards. Event fields are
available by name and under `event.`: `trigger`, `type`, `action`, `result`,
`tag`, `repo`, `upstream_repo`, `commit_sha`, `branch`, `head_repo`, `number`,
`url`, `title`, `actor`, `author_association`, `run_id`, `step`, `from_step`,
`to_step`, `transition`, `comment` and `slot` (empty when the event has none),
plus `event.id` and `event.backfill`. `item` (and `source`) is the source
item: `id`, `title`, `priority`, `step` (key), `fields.<name>`, ...;
`instance` has `id`, `key` and `name`; rule `vars` are available by name and
under `vars.`. `s.glob("v*")` matches shell patterns (`path.Match`). A
filter that fails to evaluate, such as one reading a field the item doesn't
have, doesn't run the rule: guard optional fields with
`has(item.fields.kind) && item.fields.kind == "infra"`.

Text values (titles, fields, channels, mentions, messages, transitions) are
templates: `{{name}}` or `{{a.b.c}}`, with filters `trimPrefix(x)`,
`trimSuffix(x)`, `default(x)`, `lower`, `upper`, `trim` and `code` (inline
code, safe for untrusted text). After a `create_item`, `created` (and `item`)
is the created item.

## Actions

| Action | Does |
|---|---|
| `create_item` | creates an item at the first step of `instance` (default: the rule's own) with templated `title`, `description`, `priority` and `fields` |
| `transition` | moves `item` (`source`, `created`, or `linked`: the items linked to the source, of `link_type`, that are at the transition's from-step) through `transition` (key or ID) |
| `update_fields` | merges templated `fields` into `item` |
| `post` | posts `text` to `channel` (default: `instance`'s channel), mentioning `mentions` (omitted: the instance's `notify_mentions`; `[]`: nobody) |
| `link` | links `from` (default `source`) and `to` (default `created`) both ways, with `type` (default `related`) |
| `gate_card` | posts a [gate card](../README.md#gate-cards) for the source item, which must be at a gate step: templated `question`, `channel` (default: the instance's notify channel), `options` (`label`, `action` `approve`/`reject`, approval `transition` key or ID, `attachment_id`; default a single Approve), `allow_other` and `other_action` (what a free-text answer does), `for` (only these handles' answers count) and `attachment_ids` (a value may render to several IDs separated by commas or spaces) |

Starting workers stays a property of steps; there are no HTTP actions.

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
- **No loops:** events caused by a rule's actions carry the run. A rule never
  fires on events its own chain caused, and chains stop at depth 3 (audited as
  `rule_skipped`).
- **Permissions:** rules act as the instance's service identity
  (`system:instance:<key>`), so role-guarded transitions and gates still need
  their roles and approvals. `create_item` into another instance, and
  `transition`, `update_fields` and `link` on items of another instance, need
  that instance to list this one in `accepts_items_from`. Flow refuses rules
  whose targets don't when they are applied, and checks again when they run.

## The release_hook preset

A `release_hook` integration config (see the README) is converted on read
into the built-in rule `release_hook`: same tag filter, item title, fields and
item IDs, notice and failure notice as before. Migration `031` carried the old
`release_hook_deliveries` over into `rule_runs`, so releases handled before
the upgrade never queue a second item. The preset needs no
`accepts_items_from`, as before. A declared rule with the key `release_hook`
replaces it.
