---
name: flow-cli
description: Use the Bash-first flow CLI, .flow/ zero-secret discovery, mTLS/token files, and --json / stdin ergonomics.
---

# Flow Bash-First CLI (`flow`)

Flow exposes resource commands backed directly by Flow's authenticated REST API (`--url` or `--mtls-addr` listener). Secrets are never passed on CLI `argv`.

## Connection & Zero-Secret Credential Precedence

Flags and configuration resolve in strict order:
1. CLI flags: `--url`, `--host`, `--port`, `--identity`, `--token-file`, `--credentials-file`, `--client-cert`, `--client-key`, `--ca-cert`
2. Environment: `FLOW_URL`, `FLOW_IDENTITY`, `FLOW_TOKEN_FILE`, `FLOW_CREDENTIALS_FILE`, `FLOW_TOKEN`, `FLOW_CLIENT_CERT`, `FLOW_CLIENT_KEY`, `FLOW_CA_CERT`
3. Workspace `.flow/` walk-up from CWD (`.flow/config.yaml`, `.flow/identities/<identity>`, `.flow/credentials`)
4. XDG config (`$XDG_CONFIG_HOME/flow/config.yaml` and `credentials`)

Token and credentials files are re-read dynamically on each command and accept raw tokens (`flk_...` or OIDC JWT) or JSON (`{"token":"..."}` / `{"api_key":"..."}`).

## IDs and keys

Projects, vocabularies, templates and instances have a stable `key` (lowercase letters, digits, `-`, `_`; unique per kind; never starting with an ID prefix such as `prj_` or `tpl_`) next to their ID. Every command that takes one of them takes its ID or its key (an ID wins), and `--transition` takes a transition's ID or its key in the item's template. `create` derives a key from the name unless you pass `--key`.

## Common Verbs

```sh
flow health
flow templates list --json
flow templates seed
flow instances list --team default
flow items list <instance-id>
flow items create <instance-id> --title "Fix race" --description-file - < notes.md
flow items transition <item-id> --transition <transition-id>  # you are the actor; another name in --agent-id is only recorded as "on behalf of"
flow items transition <item-id> --transition trn_df_review  # hand in; refused without commits, or without new ones since the item was sent back
flow items transition <item-id> --transition trn_df_review --override-work-check --reason "<reason>"  # Lead only: hand in anyway; see flow-sdlc
flow items transition <item-id> --transition trn_df_review_close --reason "Superseded"  # close without publishing; see flow-sdlc for each step's transition
flow items transition <item-id> --transition trn_df_pr_rework --reason "CI failed: <check>"  # send back with the PR open; see flow-sdlc
flow items transition <item-id> --transition trn_df_review_rework --reason "<what to fix>"  # failed local review straight back to the worker; see flow-sdlc
flow items transition <item-id> --transition trn_df_requeue --reason "<why>"  # in_progress back to triage (trn_df_review_requeue from local_review)
flow items transition <item-id> --transition trn_df_merge --override-checks "<reason>"  # merge although a check has not passed; see flow-sdlc
flow items create <instance-id> --title "Use the new API" --depends-on <blocker-id>,<blocker-id>  # waits for these items (blocked_by links); never put depends_on in --fields
flow items update <item-id> --depends-on <blocker-id> --no-depends-on <other-id>  # add and remove dependencies; "items get" lists them
flow items create <instance-id> --title "Explain sign-in errors" --tag docs --tag security  # tags: see below
flow items create <instance-id> --title "Call back" --idempotency-key <key>  # safe to retry: the same key and request give the same item, another request is refused (409)
flow items update <item-id> --tag ga --untag beta   # add and remove; --set-tags a,b replaces all
flow items list <instance-id> --tag docs --tag ga   # items with all of these tags; also "items search --tag docs,ga"
flow instances get <instance-id>                    # lists the tags in use, with counts
flow items link <item-id> --adapter flow --type blocked_by --external-id <blocker-id>    # or --type blocks --external-id <blocked-id>; needs work_item:write on the blocked item, work_item:read on the blocker; cycles are refused
flow items unlink <item-id> --adapter flow --type blocked_by --external-id <blocker-id>  # remove a link (from both items); same permissions
flow items links <item-id>
flow items update-pr <item-id> --dry-run  # push pr_title/pr_body to the linked open GitHub PR
flow items close-pr <item-id> --comment "Superseded"  # close it without merging; the comment is public
flow items adopt-pr <instance-id> <pr-number>  # adopt an outside/Dependabot PR at github_pr_open; approve its head before merging
flow approve <item-id> --comment "Verified tests"
flow approve <item-id> --commit <full-sha>  # approve the new head of the open GitHub PR after pushes; the item keeps its step
flow reject <item-id> --comment "Needs rebase"
flow items gate-card <item-id> --for kaz --option approve:Publish --option reject:"Send back"  # ask a human on Sharkfin; the answer approves/rejects as them and mentions you (--reply-to <handle>: someone else)
flow items gate-card <item-id> --item-attachment latest_video  # show the item's newest video inside the card; or an att_... of the item. --attachment takes Sharkfin attachments
flow items gate-card <item-id> --option approve:"Layout A" --option approve:"Layout B" --option-attachment A=att_... --option-attachment B=att_...  # one file of the item per option
flow items gate-cards <item-id>        # the item's gate cards and who resolved them
flow jobs run 'go vet ./...' 'go test ./...'  # workers only: run commands as one Nexus job on the pushed HEAD and wait; see flow-sdlc
flow jobs cancel <job-id>              # workers only: cancel a job you started, e.g. after pushing a newer commit
flow items react <item-id> <comment-id> 👍  # react to a comment, in Flow and Chat at once (--list, --remove); needs your own Sharkfin sign-in
flow items attach <item-id> ./shot.png  # attach a file to the item
flow items attachments <item-id>       # the item's attachments and their IDs
flow items attachment get <item-id> <att-id>  # download one under its own filename (never over an existing file); -o <path> picks the file or directory, -o - prints it
flow policy show                       # policy:read
flow policy groups add-member <group> <principal>   # policy:operate; a group of super admins needs policy:super_admin
flow policy rules list
flow policy eval work_item:read --username <name> --project <id-or-name>  # same answer as a real request; unknown project = error
flow policy check permissions.hujson tests.hujson  # offline
flow policy import permissions.hujson  # policy:operate (policy:super_admin if it changes who is a super admin); prints "warnings" for rules with an unknown project ID
```

A rule's `instances` (`--instance <id-or-key>`, repeatable) limits it to those instances: only `instance:read`, `work_item:read`, `work_item:create`, `work_item:write` (here the same as `work_item:create`), `ceremony:link`, `peer:intake` and `work_item:transition` (move, approve, assign, edit) can be given. In a rule without `instances`, `work_item:write` includes `work_item:transition`. `work_item:create` only creates items (in the first step) and comments on them, in every rule.

A policy rule's `project` is `*`, `self`, a project name (patterns such as `app-*` allowed) or a project ID (`prj_...`, exact only; patterns never match IDs). Rules by ID had no effect up to v0.41.0. In tests for `flow policy check`, give both `project` (the name) and `project_id`: it cannot look either up, and warns when one is missing that the policy has rules for.

### Titles and tags

Item and PR titles are plain sentences: no commit prefixes (`fix(acp):`), no notes in brackets, no dates. The commit form goes in commit messages, labels go in tags, and dates in the `due_at` field.

A tag is 1 to 32 lowercase letters, digits or hyphens (`ACP` is stored as `acp`), at most 10 per item. Any tag is allowed; look at the ones in use first.

## Milestones, Cutline and Icebox

Milestones belong to a scope: a `project` (ID or key), a `team` (ID) or the `org` (always `default`). Several milestones of a scope can be active at once; active and planned milestones each have a strict rank (`#1`, `#2`, ...). `flow items list` shows an instance's items in stack order: active milestones by rank, the **active cutline**, planned milestones by rank, the unassigned backlog, then (with `--include-icebox`) the icebox; within each, by item rank.

```sh
flow milestones create m1 --scope project --scope-id <project> [--active] [--target-date 2027-01-31]
flow milestones list [--scope project --scope-id <project>] [--status active]
flow milestones activate <milestone-id> [--position 1]   # default: last active; never demotes the others
flow milestones reorder <id>... --scope project --scope-id <project> [--status planned]  # every active (or planned) milestone of the scope
flow milestones complete <milestone-id> [--carry-over <id>] [--promote-next | --no-promote]
flow milestones items <milestone-id> [--direct]           # across instances, by rank; includes linked milestones' items unless --direct
flow milestones link <parent-id> <child-id>               # roll a milestone of any scope up into a parent (e.g. org GA -> project GA)
flow milestones unlink <parent-id> <child-id>
flow milestones links <milestone-id>                      # direct parents and children
flow milestones update <milestone-id> --name "..." | delete <milestone-id>
flow items create <instance> --title T --milestone <id> [--before <item> | --after <item>]
flow items update <item> --icebox | --unicebox | --milestone <id> | --clear-milestone | --before <item> | --after <item>
flow items list <instance> [--active | --horizon planned|unassigned|icebox|all] [--milestone <id>] [--include-icebox]
```

`complete` moves the milestone's open items (not at a final step) to the top of `--carry-over`, by default the next active milestone of the scope, else the first planned one, else the unassigned backlog. It promotes the first planned milestone only when no active one remains, unless `--promote-next` or `--no-promote` says otherwise. Icebox items never have a milestone and are never moved; an icebox item cannot enter an `in_progress` step until it is taken out (`--unicebox`). Templates can guard on `item.milestone_status`, `item.milestone_position`, `item.milestone_key`, `item.bucket` and `item.rank`. Project milestones need `work_item:read`/`work_item:write` on their project; team and org milestones need them on `*`. Linked milestones keep their own scope, cutline and items: a parent's `items` list adds the items of every milestone linked below it (transitively, each once), showing only items you may read; completing a parent carries over only its own items. Linking needs `work_item:write` on the parent and `work_item:read` on the child; cycles are refused.

## Instance Rules

A rule runs actions when something happens in an instance. Give rules as a JSON array; they need `instance:write` on the instance's project.

```sh
flow instances create ... --rules-file rules.json
flow instances update <instance> --rules-file rules.json   # replaces all rules; --rules '[]' removes them
flow instances get <instance> --json                       # shows the current rules
flow instances update <instance> --lead <hive-agent-id>    # agent to wake for its gates and reviews
flow instances update <instance> --max-wip 1               # at most 1 item past the first step and not done; 0 removes the limit
flow instances update <instance> --protected               # only policy:operate may change it from then on, and set or clear this; also on templates
flow instances update <instance> --team <team-id> --project <project>   # moves the board with its items; --project '' clears the project
```

A move needs `instance:write` on the old and the new project. Flow refuses it, listing the items, while open items are in milestones of the old team or project: take them out first (`flow items update <item> --clear-milestone`).

```json
[
  {"key": "auto-start", "on": "item.created",
   "do": [{"transition": {"item": "source", "transition": "start"}}]},
  {"key": "tell-ops", "on": "item.entered_step",
   "when": "step == 'failed' && item.priority == 'high'",
   "do": [{"post": {"channel": "ops", "mentions": ["ops"], "text": "{{item.id}} failed: {{item.title | truncate(80)}}"}}]}
]
```

- `key`: unique within the instance.
- `on`, the trigger: `item.created`, `item.entered_step`, `item.left_step`, `gate.approved`, `gate.rejected`, `schedule` (with `schedule`, a 5-field cron expression in UTC), `upstream.release.ready`, `upstream.release.failed`, `upstream.issue.opened`, `upstream.pull_request.<action>` and `upstream.ci.<action>` (`*` for any action).
- `wip` (the number of items past the first step and not at a final one) is in the scope of `item.created` and `instance.idle`. For a queue that runs one item at a time, set `--max-wip 1` and start items with two rules: `item.created` with `"when": "wip == 0"`, and `instance.idle` with `"when": "size(ready) > 0"`. Starting an item at the limit is refused (409).
- Wake triggers, which need nobody to poll: `instance.idle` (fewer active items than the rule's `floor`, default 1; the source item is the top ready triage item, and `ready` lists the top 3), `item.unblocked` (the last open `blocks`/`blocked_by` blocker reached a final step) and `item.stale` (an item without activity, or whose worker exited and wasn't started again, for the rule's `after`, such as `24h`; `reason` is `step` or `worker_exited`).
- `cooldown`, optional on any rule (`1m` to `2160h`): the least time between two runs for the same source item.
- `when`, optional: a CEL condition over the event's fields (such as `step`, `from_step`, `transition`, `tag`, `repo`), `item`, `instance` and the rule's `vars`. A field the item doesn't have makes the rule not run; test it with `has(item.fields.x)`.
- `do`: 1 to 10 actions, run in order. Each is one of `transition`, `create_item`, `update_fields`, `post`, `link`, `gate_card`, `restart_worker` (`{}`: restarts the source item's worker, at most once per stay at its step), `memory_review` (`{}`: starts a memory review in the rule's own instance, set up by `memory_review` in its `runtime` config), `wake` (`agent_id`, a template such as `{{item.fields.notify_agent_id}}`, and `prompt`, fixed text without placeholders). `item` is `source` (the event's item, default), `created` (by an earlier `create_item`) or `linked`. A failed action ends the run, unless it has `"optional": true`.
- Texts may use `{{item.id}}`, `{{item.fields.x}}`, `{{created.id}}`, `{{tag}}` and filters such as `default("x")`, `truncate(80)` and `code`.
- `create_item` with another `instance` needs this instance's key in that instance's `accepts_items_from` (set it with `flow config apply`).

Dual-forge SDLC instances have the preset rules `idle_backlog`, `unblocked`, `stale_gate` and `worker_exited`, which post to the instance's channel. A rule with the same key replaces one; `{"key": "stale_gate", "disabled": true}` turns it off. See `docs/rules.md` (Wake triggers).

A rule runs at most once per event, in the background, as `system:instance:<key>`. It does not run for items created before it was added, nor for events it caused itself. A failed run posts a notice to the instance's channel (`failure_notice` sets the text).

```sh
flow instances rule-runs list <instance>             # latest runs: status, error, warnings
flow instances rule-runs retry <instance> <run-id>   # start a failed run, or one with warnings, again (instance:write)
```

A retry uses the rule as it is now, creates no item twice and leaves out the actions that already ran.

`gate_card` shows files with `attachment_ids` (Sharkfin attachments) and `item_attachment_ids` (attachments of the item; `["latest_video"]` is its newest video). The first video, or else the first picture, is shown inside the card. A missing or too large one fails the run, without a card.

To start Nexus jobs with a rule, see `flow skills show flow-nexus-jobs`.

## Ephemeral Workers

Instances with a `runtime` integration config run one worker VM per work item while it is in a worker step. Flow checks workers every 30s (and on runtime exit/reap events), saves the end of a dead worker's log, removes its VM and private drive clones, and posts one notice per failure to the project's Sharkfin channel.

```sh
flow workers list [--instance <instance-id>] [--json]   # state (waiting_for_slot = queued for a VM slot, waiting_for_provider = no usable agent provider, or it rejected its key, waiting_for_runtime = Nexus unreachable, retrying, waiting_for_person = assigned to a person, so no worker starts, start_pending = being started, also across a Flow restart), last exit, spawn errors; QUEUE is the place among the starts waiting for a slot
flow items worker inspect <item-id> [--json]
flow items worker runs <item-id> [--json]                # every worker of the item: start, end, model, outcome (also at the end of inspect); --json adds the run ID, project and team
flow items worker logs <item-id> [--tail 200] [--follow] # falls back to the saved log, or says why there is none
flow items worker restart <item-id>                      # fresh VM + clones; item must be in a worker step
flow items worker stop <item-id>                         # save unpushed work to wip/<item-id>, then remove the worker; no failure notice (--no-wait returns at once)
```

A start survives a restart of Flow: Flow runs it again when it is back, adopts a worker that was already running, and replaces anything else the start left. Meanwhile the state is `start_pending`; wait for it rather than using `restart`. A start that has not ended after 5 minutes, and waits for no slot or provider, gets one chat notice.

Once a worker is gone, `logs` prints the end of its log as Flow saved it, with the time on stderr. `inspect` shows as `SAVED_LOG` whether there is one, and as `SAVED_LOG_WORKER` whether that worker crashed or ended normally. Only the latest worker's log is available:

- **Crashed:** the last 200 lines, at most 16 KiB.
- **Ended normally** (hand-in, item moved out of the worker step, `stop`, `restart`): the last 1000 lines, at most 64 KiB; pass `--tail 1000` to see all of them. It includes what the worker printed while it was being stopped (it gets 10 seconds, or 90 on `stop` and `restart`), unless the runtime failed to stop it or to return the log afterwards. Flow deletes it 7 days after the item is closed.

On `stop` and `restart` the worker gets 90 seconds (daemon flag `--worker-stop-grace`) to push unpushed work to `wip/<item-id>`. `stop` waits for that and says the work was saved only if Flow saw the push in Combine; treat any other answer as not saved. `inspect` shows the outcome as `LAST_STOP` and the branch, while it exists, as `WIP_BRANCH`. `restart` does not wait, and the new worker starts in a fresh clone: fetch the branch there to continue.

Logs contain whatever the worker printed, unfiltered.

Reading needs `work_item:read` on the item's project; `restart` and `stop` need `instance:write`.

## Worker Shares and Drives

Workers may only use the Nexus shares and drives that their instance or its project owns (details in the `flow-sdlc` skill). Changing owners needs `policy:operate`.

```bash
flow worker-resources list [--kind share|drive]
flow worker-resources check                      # what workers would be refused, and what is shared or unowned
flow worker-resources check --dry-run -- <daemon flags>   # before an upgrade: what this version of flow would refuse
flow worker-resources set drive:<name> --owner instance:<id-or-key>
flow worker-resources set share:<name>/<account> --owner project:<id-or-key>   # all instances of the project
flow worker-resources set drive:<name> --no-owner
```

`set` replaces all owners: repeat `--owner` for those that stay.

## Agent Providers (local mode)

Model services and API keys for workers when Flow runs with `--worker-runtime=local`. Reading needs `provider:read`, changing needs `provider:manage`; workers have neither. Give the API key as a file or on stdin (`-`), never as an argument.

```sh
flow providers list [--json]   # STATUS: ready, or key_rejected = the provider refused the key; work that uses it waits
flow providers add <name> --kind anthropic --model <model> --secret-file <file>
flow providers add <name> --kind anthropic --model <model> --base-url <url> --auth bearer [--secret-file <file>]  # Anthropic-compatible server
flow providers add <name> --kind openai_compatible --model <model> --base-url http://localhost:11434/v1 [--secret-file -] [--ca-cert-file ca.pem]
flow providers update <name-or-id> [--name n] [--model m] [--base-url u] [--auth api_key|bearer] [--secret-file <file>]  # applies to the next worker
flow providers test <name-or-id> [--model <model>] [--json]   # one tiny request; up to 100 s; exits 0 only for ok
flow providers set-default <name-or-id>
flow providers delete <name-or-id>   # refused for the default while others exist, and while an instance or open item names it
```

After `key_rejected`, save a new key with `flow providers update <name-or-id> --secret-file <file>`. The waiting work then starts by itself, so do not restart it: `restart` discards the saved workspace. A changed base URL, auth or CA certificate also clears the status; a new name, model or default does not.

`test` prints `ok`, `sign_in_rejected`, `model_not_found`, `unreachable`, `limit_reached`, `tool_missing`, `timeout` or `failed`, with a hint. It runs the worker image with the provider's key, URL and model and the company network settings, without using a worker slot. `ok` sets the status to `ready` and starts waiting work; `sign_in_rejected` sets `key_rejected`; other results change nothing. It needs `provider:manage` and a worker image with Adjutant `v0.35.0` or later. The image is never downloaded: if it is missing, the result is `failed`.

Claude subscription sign-ins are refused. To choose a provider per item or instance, see flow-sdlc.

## Seeded keys (local mode)

With `--worker-runtime=local`, the seed file (`--seed-file`) can give services a Flow key. Each entry in `identities` has one role: `admin`, `local-worker`, or `agent-runtime`, which only grants `runtime:agents:write` (start and stop persistent agents with `POST /v1/runtime/agents/{id}/start` and `/stop`; for Hive). An identity with any other role is skipped with a warning in the log and gets no key.

Flow reads a seed only while its database has no policy. On an existing install, editing the seed changes nothing: add the key and a policy rule instead.

## Schedules (heartbeats)

A schedule wakes an agent (default: you) on a UTC cron expression, an interval or once. Your runner receives the wake on its wake stream and acknowledges it.

```sh
flow schedules create --name standup --cron "0 9 * * 1-5" --prompt "Post your status" [--agent <id>] [--project <id>] [--instance <id>] [--disabled]
flow schedules create --every 15m --prompt "Check your queue"
flow schedules create --at 2026-12-18T09:00:00Z --prompt "Follow up"   # one-shot; disables itself after firing
flow schedules list [--agent <id>] [--enabled true|false] [--json]
flow schedules get <id>
flow schedules update <id> [--every 30m | --cron "..." | --at ...] [--prompt ...] [--enabled=false]
flow schedules delete <id>
```

To create a work item on every run (here: none while the last one is open):

```sh
flow schedules create --cron "0 9 * * 1-5" --work-item-title "Triage {{date}}" --work-item-instance <instance> --skip-if-open
```

For your own schedule this needs `work_item:write` and `instance:write` on the instance's project, an interval of at least 1 minute, no webhook target and no protected instance. Anything else, and schedules of other agents, needs `schedule:write`.

## Runtime Settings

Settings that change while Flow runs, without a restart. The startup flags of the same names only seed them, at the first start on a database.

```sh
flow settings runtime get [--json]
flow settings runtime set [--auto-switch off|dry-run|on] [--wake-controller=true|false] [--advertise-notification-path=true|false] [--worker-timeout <2h|90m|unlimited>] [--expected-revision <n>]
```

`get` needs `settings:read`; `set` needs `settings:read` and `settings:write`, all from a policy rule for all projects; `policy:operate` in such a rule includes both. `set` leaves settings without a flag as they are. It fails if the change was saved but is not in effect, and says what is missing; Flow keeps trying. With `--auto-switch=dry-run`, instance rules with `on: allot.pool_reset` still fire.

`--worker-timeout` is how long a run of a worker may take (default 2 hours). At the limit the worker wraps up and is stopped. A change applies only to workers that start after it. `flow instances create|update --worker-timeout <4h|unlimited|inherit>` sets a limit for one instance, which wins over the setting; `inherit` removes it.

## Company Proxy and Certificates (local mode)

For local workers started from then on and Flow's next GitHub request, without a restart. Same capabilities as agent providers. Give proxy addresses as a file or on stdin (`-`), never as an argument: they may contain a password, which must be URL-encoded.

```sh
flow network get [--json]   # without user names and passwords
flow network set [--http-proxy-file <file>] [--https-proxy-file <file>] [--no-proxy <host,host>] [--ca-bundle-file company.pem]
flow network set --clear    # remove all settings
```

`set` replaces everything: a setting whose flag is left out is cleared. Flow itself keeps this machine and the WorkFort services off the proxy. Certificates are added to the normal ones; checks cannot be turned off.

## Config as code

Projects, vocabularies, templates (steps, transitions, approvals, hooks, `ui_config`), instances and the policy as YAML/JSON, by key. Built-in templates are never exported, planned or applied, but instances may name them. `export` and `plan` only read; `apply` writes.

```sh
flow config export [--out flow.yaml] [--format yaml|json] [--include-policy | --skip-policy] [--strict]
flow config plan -f flow.yaml [-f dir/ ...] [--json] [--color auto|always|never] [--detailed-exitcode]
flow config apply -f flow.yaml [-f dir/ ...] [--yes] [--allow-deletes] [--allow-destructive] [--include-policy | --skip-policy] [--json] [--color ...]
```

- `export`: without `policy:read` the policy is left out with a warning; `--include-policy` makes that an error. A reference that can't be resolved (a project that is gone or that you may not read, another template's step) is written as its raw ID, with a warning, and listed under `unresolved` in the file; an object that can't be read is left out, with a warning, and listed under `skipped`. The exit status is still 0; `--strict` makes it 1. Keep both lists: a raw ID loads only while it is listed, and `plan` neither changes such a reference nor deletes a skipped object. To correct a reference, replace the ID with a key.
- `plan`: `+` create, `~` update (field paths such as `steps.review.name`), `-` delete; deletes and removed steps, transitions, hooks, events, groups or rules are marked `(destructive)`. Every kind is managed in full (an undeclared live object is a delete); the policy only when the files declare it.
- A declared object whose live state can't be read in full shows as `! not compared`; `plan` then exits 1 and `apply` refuses the files.
- Exit status: 0, or 1 on errors. With `--detailed-exitcode`: 0 no changes, 2 changes.
- A fresh export plans to no changes.
- `apply`: prints the plan, asks for `yes` (or `--yes`/`--auto-approve`; `--json` needs `--yes`), then applies in dependency order and stops at the first error. Refused before any write: deletes without `--allow-deletes` (or `--allow-destructive`), removals of sub-objects without `--allow-destructive`, removing a step that holds work items or deleting an instance with items (never), changing an instance's template, project or team. Exit 0 on success, 1 on errors or refusal.
- Needs `policy:operate` (changing who is a super admin in the policy needs `policy:super_admin`; `--skip-policy` leaves it alone). Applied objects, and declared ones that already match, are marked as deployed from config files: hand edits of them (REST, UI, CLI) then need `policy:operate`, and show as drift in the next `plan`; adopt the edit in the files or `apply` again to undo it. No `managed` flag in the files.
