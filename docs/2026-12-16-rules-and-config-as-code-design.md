# Rules engine and Flow config as code

Status: approved by Kaz in #flow#501 (background: #flow#471, #flow#474, #flow#478).

Flow becomes the place where cross-team processes run: an internal Zapier with a
rules engine, used for feature work, infrastructure requests and automation such
as tool updates on release. Its configuration is declared in files and applied
like any other infrastructure.

## 1. Rules

A rule belongs to an instance, and says *when this happens, if these filters pass,
do these actions*.

```yaml
rules:
  - key: queue-tool-update          # unique per instance; stable identity
    on: upstream.release.ready      # trigger
    when: tag.matches("v*") && !event.backfill   # CEL, same engine as transition guards
    do:
      - create_item:
          instance: infra-queue      # by key, not ID (see 2)
          title: "Update {{tool}} to {{tag | trimPrefix(strip_prefix)}}"
          fields: {tool: flow, repo: "{{repo}}", tag: "{{tag}}", commit: "{{commit_sha}}"}
      - post:
          channel: infrastructure
          mentions: [infrastructure]
          text: "📦 {{tool}} {{tag}} is released. Queued {{item.id}}."
```

**Triggers (first set):** upstream events from Combine (`release.ready`,
`release.failed`, `pull_request.*`, `ci.*`, `issue.opened`), Flow events
(`item.created`, `item.entered_step`, `item.left_step`, `gate.approved`,
`gate.rejected`), and `schedule` (cron, bounded to one run per slot).

**Filters:** one CEL expression over the trigger's payload and the source
item's fields. Flow already uses CEL for transition guards.

**Actions (first set):** `create_item` (in any instance, with templated
title and fields), `transition` (the source item, or an item it links to),
`update_fields`, `post` (chat message with mentions), `link` (between items).
Starting a worker stays a property of steps (runtime config), not a rule action.
More actions, such as calling an HTTP endpoint, are added one by one and only
with a design note, because each one widens what a rule can reach.

**Guarantees:**
- At most once per (rule, trigger event): the claim table from PR #45 (`release_hook_deliveries`), generalised to `rule_runs`. Created items get IDs derived from (rule, event), so a replay finds the existing item.
- Replayed history (`backfill`), and events from before Flow started watching, never fire rules.
- Each action is retried at most 3 times. A failed run posts one notice to the instance's channel and records an audit event.
- No loops: an action's own events carry the rule run's ID, and a rule never fires on events caused by the same rule. Chains are limited to a depth of 3.
- Permissions: a rule runs as the instance's service identity. `create_item` into another instance is allowed only if the target instance lists the source instance as allowed to add items to it (`accepts_items_from`, a list in the target's config). Anything else is refused when the rule is applied, so a wrong rule can't flood another team's queue (Kaz, #flow#501).

**Migration:** the `release_hook` config from PR #45 becomes a built-in rule
preset. Existing configs keep working and are converted on read, so nothing has
to be redone by hand.

## 2. Flow config as code

**What's declared:** projects, roles, vocabularies, workflow templates (steps,
transitions, guards, approvals, UI config), instances (integration configs and
rules) and policy. **Not declared:** work items, history, approvals given,
audit logs, API keys and secrets. Those are runtime data or credentials.

**Stable identity:** every declared object gets a `key` (unique per kind, or per
parent for steps, transitions and rules). Files refer to objects by key; Flow
keeps assigning IDs. Existing objects get keys from their names, backfilled by a
migration. Built-in templates are read-only and can't be declared.

**Layers, all in the Flow repo, none of them Kazatronics-specific:**

1. **`flow/pkg/client`:** a public Go client for the REST API. Today's
   `internal/cliclient` moves here, so it can be imported.
2. **`flow/pkg/config`:** the declarative model and engine: `Load(files)`,
   `Export(client)`, `Plan(desired, live) -> diff`, `Apply(plan)`. A plan lists
   creates, updates and deletes per object. Deletes and replacements are refused
   unless explicitly allowed. A template with live items can't drop a step that
   holds items. Apply goes in dependency order and stops at the first error.
3. **`flow config export | plan | apply`:** CLI commands on top of
   `pkg/config`. This works without Pulumi.
4. **Pulumi provider (optional, for other users):** resources for each kind,
   built on `pkg/config`, in its own module (`flow/pulumi`), so Flow's main
   module doesn't pull in Pulumi. Kazatronics doesn't need it.

**Kazatronics side (not in this repo), the main consumer:** Kazatronics'
templates, instances, rules, projects and roles are files in the infrastructure
repo. `devops` imports `pkg/client` and `pkg/config`: `devops flow plan` shows
the diff against live Flow, `devops flow apply` applies it, on the same
commit-pinned, reviewed path as the other deploys (#flow#478).

**Hand edits (Kaz, #flow#501):** objects deployed from files can still be changed
through the UI and API, for emergencies, and in single-user setups to try a
change before writing it down. Only admins (`policy:operate`) and super admins
may hand-edit a deployed object. The next plan shows the change as drift, and
whoever owns the file either adopts it or lets `apply` undo it. No `managed`
flag.

## 3. Order of work

1. Ship PR #45 as approved (release hook).
2. `key` on every declared object, and the public `pkg/client`.
3. `pkg/config` with export and plan only (read-only, safe to try against live).
4. Apply. `devops flow plan|apply` (infrastructure's side) can start here;
   the `flow config` commands come with it, and so does the admin-only rule for
   hand edits of deployed objects.
5. The rules engine, with `release_hook` as its first preset.
6. Pulumi provider: optional, only if another user wants it.

Each step is its own work item and release.

## Decisions

- Adding items to another instance needs that instance's permission (`accepts_items_from`).
- Hand edits stay allowed for admins and super admins, and show as drift.
