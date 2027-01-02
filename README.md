# Flow

Configurable workflow engine for the [WorkFort](https://github.com/Work-Fort) platform.

Flow manages business processes as directed graphs of steps that work items flow through. It is process-agnostic — SDLC, incident response, onboarding, and other workflows are all configurations of the same engine.

## How it works

Flow provides three layers:

- **Templates** define a process blueprint: steps (graph nodes), transitions (graph edges), role permissions, and integration hooks
- **Instances** bind a template to a team and its integrations (Git forge, chat channels)
- **Work items** flow through an instance, moving between steps as agents trigger transitions

```
Template (blueprint)
  |
  +-- Instance (config container, bound to team + integrations)
        |
        +-- Work Item --> [Step A] --transition--> [Step B] --> ...
        +-- Work Item --> [Step C] --transition--> [Step D] --> ...
```

Transitions are always intentional acts — triggered by an agent, a human, or an explicit automation rule. The engine validates and records transitions but never auto-advances work items.

### Integration model

Flow connects to external services through port interfaces with swappable adapters:

| Port | Adapters | Purpose |
|------|----------|---------|
| **Git Forge** | Combine, GitHub | Issues, commits, status sync |
| **Chat** | Sharkfin | Bot commands, notifications, audit trail |
| **Identity** | Hive | Agent/role/team resolution |

Sharkfin is the primary interaction surface. Flow operates a bot identity that receives structured commands and posts state changes to channels.

### Worker runtimes

Flow can run one ephemeral worker per work item. `--worker-runtime` (`FLOW_WORKER_RUNTIME`) picks where:

- `nexus`: VMs on Nexus. This is also the default when a Nexus endpoint is configured.
- `local`: containers on one Docker or Podman engine, reached over its Unix socket (`--local-engine-socket`).

With `local`, each worker gets a container `workfort-adjutant-<work item>`, a workspace volume
`workfort-ws-<work item>`, and its own service keys. Flow mints the keys at spawn, copies them to
`/run/workfort/keys/<service>` before the container starts, and revokes them at teardown. The files have mode `0400`, or
`0444` if the image starts as root (see [Runner data](#runner-data)).

| Setting | Purpose |
|---------|---------|
| `--seed-file` | Seed for the first start (`FLOW_SEED_FILE`, default `/seed/seed.json`). See below. |
| `--local-flow-url` | Flow's URL for workers (`FLOW_URL`). With a seed, defaults to `http://flow:<port>`. |
| `--local-flow-key-scopes` | Policy groups for each worker's Flow key. Required without a seed; with one, defaults to `local-worker`. |
| `--local-<service>-url` | Base URL of `sharkfin`, `hive` or `combine`, also passed to workers as `<SERVICE>_URL`. |
| `--local-<service>-admin-key-file` | Admin key that mints worker keys on that service. |
| `--local-<service>-key-scopes` | Scopes for those keys. Required with an admin key. |
| `--local-native-worker-image` | Image of workers that use an agent provider or an account from Hive (`adjutant-native`). |
| `--local-openai-worker-image` | Deprecated: fallback for `--local-native-worker-image` when that is unset. |
| `--local-worker-image` | Image of all other workers (`adjutant-acp`). |
| `--local-model-credentials-file` | Model credentials copied into each worker. Switches agent providers off, see below. |
| `--local-auth-keeper-dir` | The account keeper's folder on the host (`FLOW_LOCAL_AUTH_KEEPER_DIR`). Turns on [accounts from Hive](#accounts-from-hive), except Claude, Antigravity and Copilot. |
| `--local-login-keeper-dir` | The login keeper's folder on the host (`FLOW_LOCAL_LOGIN_KEEPER_DIR`), only for Claude, Antigravity and Copilot accounts from Hive. Workers run the `--local-worker-image`. Must not be, or lie inside or around, `--local-auth-keeper-dir`. |

Both image settings may name Adjutant's unified image (`ghcr.io/work-fort/adjutant`): Flow sets `ADJUTANT_RUNTIME` to
`adjutant-native` or `adjutant-acp` on every worker, agent and provider test, unless its environment already has one.

Run `flow daemon --help` for the network, image, sizing and concurrency settings. The worker image must already
be present on the engine, because Flow does not pull it.

Worker containers run without the `NET_RAW` and `NET_ADMIN` capabilities and with `no-new-privileges`, so that a
worker cannot intercept other traffic on the container network. This cannot be turned off. Tools that need raw
sockets, such as some versions of `ping`, and setuid programs such as `sudo` do not work inside workers.

Flow sets these variables for the keys. They hold paths and addresses, never a key:

| Variable | Value |
|----------|-------|
| `FLOW_TOKEN_FILE`, `SHARKFIN_TOKEN_FILE`, `HIVE_TOKEN_FILE`, `COMBINE_TOKEN_FILE` | The service's key file. Only set for services the worker has a key for. |
| `SHARKFIN_DAEMON` | Same as `SHARKFIN_URL`. |
| `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_<n>`, `GIT_CONFIG_VALUE_<n>` | A credential helper, so that plain `git` signs in at `COMBINE_URL`, and nowhere else, with the Combine key. |

Variables in an instance's `runtime` setting `env` win. If it sets `GIT_CONFIG_COUNT`, Flow leaves out all its git
settings.

Flow tells Hive which runtime a worker's key is for: `native` with an account from Hive or an API-key provider, otherwise `acp`. This needs a
Hive version that accepts `runtime` in `POST /v1/api-keys`. Hive v0.24.0 and older refuse it, and workers then do
not start.

When `--local-max-workers` workers are running, further starts wait in a queue until one finishes.

#### Auto start

`auto_start` in an instance's `runtime` config lets Flow start items without anyone running the start transition:

| `auto_start` | Items in the first step | Items parked in a worker step |
|---|---|---|
| `false` (default) | started by people | restarted by people |
| `"unblocked"` | an item starts when its last open blocker is done | its worker starts again when its last open blocker is done |
| `true` | every ready item starts | as with `"unblocked"` |

Any other value is refused when the instance is saved.

**When the last blocker is done** (`"unblocked"` and `true`). Blockers are `blocked_by` links
(`flow items create|update ... --depends-on <blocker>`, see [Dependencies](#dependencies)), also to items of other
instances. A blocker is done when it reaches a final step; removing the link starts nothing.

- With `"unblocked"`, an item in the first step starts if it is in the backlog (never the icebox) and not waiting on a
  human. The transition is made by `service-flow` with the reason `unblocked`. `max_parallel` does not apply: the worker
  takes its turn in the queue for VM slots (`slot_priority`, item priority, age). Other ready items are left alone, so
  the `idle_backlog` post stays on.
- An item in a worker step without a running or queued worker, and not waiting on a human, gets a new worker, as with
  `flow items worker restart`. Flow writes which blockers are done to the item's `unblocked_by` field, which the
  worker's brief shows. Until then `flow items worker inspect` shows `waiting for blockers: wi_...`.
- An item in review (`local_review` or a gate) stays there, with any `auto_start`. The `unblocked` post says that it
  waits for review.

Each start is audited as `work_item_auto_started` with `"reason": "unblocked"` and the `blockers`, and posted in the
instance channel. A start that is refused, for example because of a hold, is audited and posted once and not tried
again: start the item by hand.

**Items assigned to a person.** With any `auto_start`, an item whose assignee is a person (kind `user` in Hive's
principal directory) waits for them:

- Auto start passes it over, and it takes no `max_parallel` slot while it is in the first step.
- When someone moves it into a worker step, the transition is made but no worker starts. A start that still waits in the
  queue is dropped, except one that continues in a kept workspace. A worker that is already running is left alone.
- Flow posts one notice in the item's notify channel and audits `worker_skipped_for_person`. It does so again only after
  the assignee changed or a worker ran.
- `flow items worker inspect` shows `waiting_for_person`, and `flow items worker restart` (and a `restart_worker` rule)
  is refused.

Assign an agent or clear the assignee to make the item eligible again. Auto start then checks it at once. An item that
is already in a worker step gets its worker with `flow items worker restart`, or when it enters a worker step again. If
Hive can't say what the assignee is, the worker starts and Flow logs a warning.

**Umbrella items and others without a worker.** Every `auto_start` mode, and the sweep below, passes over an item with
the tag `umbrella` or with `"no_worker": true` (the JSON value, not text) in its `fields`: it stays in its step, takes no
slot and gets no worker by itself, also when its last blocker is done. People can still move, start and close it. Taking
the mark off starts nothing at once: with `true` the item starts at the next check, with `"unblocked"` start it by hand.

**Sweep at daemon start** (`"unblocked"` only). So that no start is lost when Flow stops just as the last blocker is
done, Flow searches each active instance once when it starts. It starts items in the first step and the backlog, and
items in a worker step without a running or queued worker, that have at least one `blocked_by` link and whose blockers
are all done. The checks, posts and audit are the same, plus `"sweep": true` in the audit. Left alone are:

- items without a `blocked_by` link;
- umbrella items and items with `no_worker`;
- items that were started, refused, moved, or had their worker started or stopped after the last blocker was done:
  their start was not lost.

One sweep starts at most `unblocked_sweep_limit` items per instance (`runtime` config, default `10`, at least `1`;
refused starts count). If more are left, a post in the instance channel says how many. They wait for the next start of
Flow, or start them by hand. With `true` there is no sweep for parked items: if Flow stops just as their last blocker is
done, restart the worker by hand.

**With `true`**, `max_parallel` (default `1`, at least `1`) is how many items may be in worker steps at once. Example, next
to the other `runtime` keys:

```json
{"adapter_type": "runtime", "config": {"worker_steps": ["in_progress"], "notify_channel": "flow", "auto_start": true, "max_parallel": 3}}
```

A ready item is in the first step and the backlog (never the icebox), not blocked by an open item, and not waiting on a
human. Flow starts the top one (stack order) as `service-flow` with the reason `auto_start`, while a slot is free. It
checks after an item is created, after its bucket, milestone, rank or assignee changes, after an item is unblocked, after an
item leaves a worker step, and once per instance when the daemon starts. A start that is refused or fails is audited
once and the next item is tried. Each start is audited as `work_item_auto_started` and posted in the instance channel.
The `idle_backlog` post is off while `auto_start` is `true`. Every backlog item will start then, so ideas that are not
ready belong in the icebox. With [`max_wip`](docs/rules.md#one-item-at-a-time) on the instance, auto start (`true` or
`"unblocked"`) also waits for room there, and checks again when an active item is done.

#### Worker starts and restarts of Flow

Flow starts a worker in the background when its item enters a worker step, and stores the start before it runs it.
This applies to both runtimes. If Flow stops while a start is running, for example during a deploy, it runs the start
again as soon as it is back:

- A worker that was already running is adopted, not replaced, because it may have done work. Flow records the
  `worker_spawned` event that was missing (with `"adopted": true`).
- Anything else the start left, such as a VM that was created but not started, or drive clones, is removed and the
  worker is started afresh.
- If the item has left its worker steps meanwhile, or an operator stopped the worker, the start is dropped and its VM
  and clones are removed.

Every Nexus worker has its own clone of the secrets drive (`sec-<item>`). The audit trail tells which one, and that it was
removed:

- `worker_spawned` has `secrets_source_drive` (as configured), `secrets_source_drive_id`, `secrets_clone_drive` and
  `secrets_clone_drive_id`, next to `node`, `vm_id` and `worker_run_id`. The source's ID is missing for an adopted worker.
- `worker_torn_down`, `worker_teardown_failed` and `worker_teardown_wedged` have the clone, its `node` and
  `secrets_clone_deleted`. That is `true` only if Nexus confirmed that the clone is deleted or already gone.
- `worker_spawn_failed` and `worker_spawn_queued` have the same if the start had made a clone before it failed. A start that
  tried several nodes lists the clones of its failed tries in `rolled_back_secrets_clones`. Repeated tries of a queued start
  are not audited one by one; Flow logs what became of each clone.
- A start is refused if Nexus does not clearly identify the secrets drive on the worker's node.
- These are in the stored payload of the events. `GET /v1/audit` lists events without their payload.

`flow items worker inspect` and `flow workers list` show such a start as `start_pending`, from the moment it is
requested until Flow has stored its outcome. If a worker has not started 5 minutes after it was requested, and does not
wait for a free slot (`waiting_for_slot`), an agent provider (`waiting_for_provider`) or a sign-in (`waiting_for_sign_in`), Flow posts one notice in the
item's notify channel.

A worker waits for a free slot when every node it may run on is at its VM limit or short of memory: Nexus refuses the VM
with its VM count quota, or with 503 and `insufficient_capacity`. Flow starts it once there is room.

If Nexus cannot be reached (connection refused or reset, timeout, DNS, or any other 503), the start waits as
`waiting_for_runtime` with one notice, "Nexus unreachable, retrying". Flow tries again after 30s, 1m, 2m and then every
5m, and holds no other start back meanwhile. A rework or restart whose old worker cannot be removed because Nexus is
unreachable waits the same way; the new worker starts only once the old one is gone. If Nexus is still unreachable after about 30 minutes, the start ends as
`spawn_failed` with the last error. Starts that continue in a kept workspace, or that were already waiting for a free
slot, keep waiting instead. Refusals such as 400 or 403 fail right away. The same goes for the local container engine.

#### Nexus settings are kept in the database

`--nexus-urls`, `--nexus-jobs-url`, `--nexus-webhook-id`, `--nexus-worker-shares`, `--nexus-network` and the worker image
only set the first values. After that Flow ignores them: use `flow settings runtime set`, which needs no restart. Keys,
secrets and certificates stay in the startup flags and are never stored.

Flow contacts a Nexus only if an admin (a global `policy:operate`) has approved it for the purpose and the credential, with
`flow settings nexus-origins approve`. The first start approves the servers in the flags. Revoking works at once: workers
and jobs at that server stay there and are blocked until it is approved again. Flow then sends that server nothing, and drops
what its webhooks say about these workers and jobs. Approved again, Flow asks the server for their state. A hold that Nexus
placed on a worker's VM in the meantime isn't asked for.

The first start approves webhook replays only from the servers that take jobs. If a subscription is on a node that only
runs workers, approve that node for `webhook-replay` too; until then `flow settings nexus-origins get` shows its replays as
blocked.

A server, a scope or a subscription can't be removed (`in_use`) while an active worker or job, the config of an instance or
a template's hook refers to it. A job whose subscription Flow doesn't know, because there were several, keeps all of them.
These checks work within one Flow process, so run only one Flow on a database.

#### Choosing the Nexus nodes of a board

The runtime setting `nexus_urls` lists the Nexus nodes that Flow may use. By default an instance's workers start on any of them: Flow tries
the nodes in the order of the list, and takes the first one that has the worker's drives and shares, and room. Two
optional keys in the instance's `runtime` config limit that:

| Key | Workers start on |
| --- | --- |
| neither | any node of `nexus_urls` |
| `node_urls` | any node of this list, in its order |
| `node_url` | this node only |

```json
{"node_urls": ["http://node-1:8377", "http://node-2:8377"]}
```

Setting both keys, or a URL that is not in `nexus_urls`, is refused (422). An empty `node_urls` counts as not set.

- Each node needs its own `<repo>-state` and `<repo>-secrets` drives and the host shares. A node without the drives is
  passed over. If a drive is named by its ID, the instance must be allowed to use the drive with that ID on every one of
  its nodes.
- A worker waits for a free slot only when no node has room, and starts on the first one that gets room.
- **The config can be changed with workers running**, without draining the board. Flow records the node of each worker
  when it starts, and inspects, stops and removes it there, and reads its log there. Only workers that start afterwards
  use the new nodes, including a start that is still waiting.
- A node stays in `nexus_urls` until its workers are gone: Flow refuses to remove it before (`in_use`).

#### Sharing worker slots between teams

Two optional integers in an instance's `runtime` config decide who gets a free slot. Changing them needs the same
permission as any other change of an instance's config (`instance:write`).

- `slot_priority` (default `0`, may be negative): the instance with the higher value goes first. The queue is ordered by
  `slot_priority`, then by item priority (`critical`, `high`, the rest), then oldest first. Running workers are never
  stopped for a start with a higher priority.
- `slot_share` (default `0`: no limit): how many workers the instance may run while a worker of another instance is
  waiting that could use the slot. Further starts are passed over, not failed: they keep their place in the queue, and
  a `critical` item is no exception. If nobody else can use a slot, the instance gets it, also beyond its share, so
  no slot stays empty. Those extra workers then run to their end.

Example: one team goes first, but runs at most 4 workers while others wait. Next to the other `runtime` keys:

```json
{"adapter_type": "runtime", "config": {"worker_steps": ["in_progress"], "slot_priority": 30, "slot_share": 4}}
```

`flow items worker inspect` shows a waiting item's place in the queue and the reason it waits, for example
`2 of 34: team is using its 4 of 4 shared slots`, and `flow workers list` has the same in its `QUEUE` and `DETAIL`
columns.

#### Nexus shares and drives

A Nexus worker gets clones of two drives, `<repo>-state` and `<repo>-secrets` unless the instance's `runtime` config
says otherwise, and the host shares in the runtime setting `nexus_worker_shares`. `shares` in the `runtime` config replaces that
list:

```json
{"shares": ["workfort-auth-claude", "media-work"]}
```

- The daemon's list is not added to it, so Claude workers must repeat `workfort-auth-claude`. `[]` means no shares.
- Whether a share is read-only or writable is set on the share in Nexus, not in Flow.

Every worker VM is created with the Nexus labels `flow.item=<work item>` and `flow.instance=<instance>`. Nexus puts them on
the VM's webhook events, so a subscription filtered on `flow.item` (see Nexus jobs) also gets the holds of workers. Nexus
must support VM labels: an older one refuses the create (`422`), and no worker starts.

Nexus sees the same identity for every worker, so it cannot keep teams apart. Flow does: **a worker may only use the
shares and drives that its instance or its project owns**, and the shares in `nexus_worker_shares` and
`--nexus-routing-shares` that have no record. A routed worker may also use the credential share that Hive names for its
account, if that has no record and its agent is in the project's Hive team (see below). Who owns what is stored in Flow's
database:

```sh
flow worker-resources list
flow worker-resources set drive:pylon-secrets --owner instance:pylon-sdlc         # an instance, by ID or key
flow worker-resources set share:media-work --owner instance:ins_1 --owner instance:ins_2
flow worker-resources set 'share:workfort-auth/*' --owner project:prj_a           # all instances of a project
flow worker-resources set share:media-work --no-owner
flow worker-resources check                                                       # what workers would be refused
flow worker-resources check --dry-run -- <daemon flags>                           # what this version would refuse (see Upgrading)
```

- The same is available as `GET` and `PUT /v1/worker-resources` and `GET /v1/worker-resources/check`, and as the MCP tools
  `list_worker_resources`, `set_worker_resource` and `check_worker_resources`. Reading needs `instance:read` and shows only
  the owners in projects that you may read. Changing needs `policy:operate`, replaces all owners, and is recorded as
  `worker_resource_owners_changed`.
- **Credential shares follow the Hive profile.** A share that Hive names (`credential_share`, Hive `v0.104.0` or later) for a
  routing candidate needs no owner if the routing agent is a member of the Hive team that owns the instance's project. This
  holds for the chosen candidate's share only, never for drives or shares that a config names.
  - The owning team is the one with a Hive project that has the same ID as the Flow project (`GET /v1/directory/teams`).
    Names and the instance's `team_id` do not count. Flow asks at each start. If no team or several own the project, or Hive
    does not answer within 5 seconds, the share needs an owner.
  - A record of the account always wins, and Flow's own settings then name the share, as without this rule. If the record
    does not include the instance, or has no owner, the candidate is skipped. Hive may name an account's share with a parent
    (`workfort-auth/claude-work`) or without (`claude-work`); a record in either form, or `share:workfort-auth/*`, counts for
    both. To let a share follow the profile, remove its record with `flow worker-resources set share:<name> --no-owner`, but
    only once `check` shows no team problem for the instances that use it.
  - `check` lists these shares as `implicit (profile)` (`implicit` in JSON), and says for a refused one why the team rule does
    not allow it (`reason`). The first worker of an instance that gets such a share is recorded as
    `worker_share_implicitly_used`.
- `worker_spawned` records in `share_rules` which rule allowed each share: `explicit_owner`, `implicit_team`,
  `default_share` (the daemon's lists) or `unlimited` (`keep_resources_in_scope` is off).
- Give an owner a single instance unless all instances of its project really need the resource. Use the drive's name, not
  its ID.
- `share:<name>/*` stands for every account folder of a parent share (see below), and `share:<name>/<account>` for a
  single one. The two add up. `<name>` alone allows none of its folders.
- Flow checks each start, including queued ones and restarts. A refused start creates nothing, is recorded as
  `worker_spawn_failed` with the resource's name, and is not retried. A routing candidate whose credential share is refused
  is skipped. Saving an instance config that names something new that is not allowed fails with 403.
- **A new instance** may be created with a config that names drives nobody owns yet. Assign them afterwards; until then its
  workers do not start.
- Flow looks up each drive in Nexus before it clones it, so its Nexus identity must be allowed to read drives. A drive
  whose lookup fails is never cloned.
- `check` lists what the configs, the open items' `combine_repo` and the routing candidates' credentials would be refused
  (`refused`), resources with several owners (`shared`), imported ones without an owner (`unowned`), and what could not be
  checked. Flow also logs the refused ones as warnings when it starts.
- Images, networks and the choice of node are not limited. None of this applies to local workers.

To let an instance's workers use any share and drive, set this in its `runtime` config:

```json
{"keep_resources_in_scope": false}
```

An instance can have only one `runtime` config; saving more is refused (422). The default is `true`. Turning it off needs `policy:operate` besides `instance:write`, and both turning it off and on again
are recorded as `worker_resource_scope_changed`.

**Upgrading.** At its first start with a Nexus runtime, Flow imports owners once (`worker_resources_imported`), so that the
upgrade alone refuses nothing that an instance's config or its routed workers used before. Each of these belongs to every
instance that uses it:

- the drives that the instance's config names (`master_drive`, `secrets_drive`, or the `<repo>-state` and `<repo>-secrets`
  defaults);
- the shares that its config names;
- the credential shares of the routing candidates that Hive allows for its workers, including those of agents and models
  that only its work items name.

The shares in `nexus_worker_shares` and `--nexus-routing-shares` get no owner, because every instance may use them without
one. Drives that only items name through `combine_repo` are not imported; assign them if `check` lists them.
`--worker-resource-projects` (`FLOW_WORKER_RESOURCE_PROJECTS`) is deprecated. The import still reads it: nobody gets what it
refused, and entries that no instance uses are recorded without an owner. Afterwards it has no effect, and Flow logs a
warning until you remove it.

If Nexus or Hive cannot answer during the import, Flow starts, logs an error, imports nothing and tries again every 30
seconds. Until then, worker starts wait in the queue instead of being refused. A database that Flow v0.125.0 already
imported is not imported again: assign what `check` lists there.

**Before an upgrade,** ask the new version what it would refuse. `check --dry-run` reads instances, items and owners from the
running daemon, which may be older than worker resources, and applies the new version's import and checks to them. It
changes nothing. Run it from the new image with the daemon's `FLOW_*` environment and config file, and its flags after `--`:

```sh
flow worker-resources check --dry-run --url https://flow.example --token-file key -- --nexus-url https://nexus.example --hive-url https://hive.example
```

It needs `instance:read`, `work_item:read`, `template:read` and `project:read` on every project, since instances that the
identity may not read are left out; the last line says how many were checked. It fails if Nexus or Hive cannot answer.

#### Tool VMs

With `tool_vm` in the `runtime` config, each worker attempt can get a second VM for the agent's tools. The runner's VM keeps
all credentials; the tool VM has none. The runner has to support it. Without `tool_vm`, nothing changes.

```json
{"tool_vm":{"image":"registry.example.com/tools:v1","dependency_drive":"app-deps","cores":4,"memory_mib":8192,"root_size":"20G",
  "network_id":"strict","max_duration_sec":7200,"stopped_ttl_sec":600,"user":"1000:1000"}}
```

- Only `image` is required. `dependency_drive` is attached read-only and follows the rules for drives above. `root_size` is
  also the size of the empty scratch drive at `/workspace` (default `20G`). `user` is a numeric UID or UID:GID. Without it,
  the image's user counts, and Nexus refuses root. The image must not need a command: Flow can't give it one.
- Flow refuses to save `shares`, `secret_files`, a root `user` and unknown fields.
- `POST /v1/items/{id}/worker/tool-vm` (`workfort.flow.v1.CreateWorkerToolVmRequest`) works only for the item's worker, with
  the `FLOW_SPAWN_ATTEMPT_ID` of its current attempt. It creates the VM `tool-<item>` and a drive `tls-<item>-…` on the
  worker's node, and returns the VM with a token for Nexus's exec calls in it. A repeat returns the same VM with a new token
  and revokes the earlier ones, which closes their streams. Flow never stores or logs the token, and never passes exec calls on.
- Stopping, restarting or losing the worker and leaving the worker step revoke the tokens and then remove the VM and its
  drive, with everything the runner did not fetch. Flow removes only what it made for the item, by ID; a VM or drive that
  only has the name stays.
- A hold on the worker revokes the tokens and stops the VM, but keeps it and `/workspace`: Flow also holds the VM in Nexus,
  which then keeps it past `stopped_ttl_sec`. The release starts it again, and the same attempt gets it with a new token.
- An immediate pause in Hive does the same (see [Pauses in Hive](#pauses-in-hive)).
- `flow items worker inspect` shows it as `TOOL_VM`. Audit events: `worker_tool_vm_created` and `worker_tool_vm_removed`.
- Flow's Nexus identity needs `vm:launch` and `vm:exec` for these VMs. The workers' own identity must not get `vm:exec`.
- Workers of one project that share an identity are told apart only by the attempt ID, which is no credential.

#### Pauses in Hive

With Hive, workers follow its pauses of the Fort and of teams (`GET /v1/fleet/pause` and its long poll). An instance's team
may be a Hive team ID or slug.

- While the Fort or the instance's team is paused, no worker of the instance starts. Starts wait in the queue as `held`, and
  `auto_start` leaves items in their step. Other teams go on.
- `AGENT_PAUSE_MODE_AFTER_TURN` leaves running workers and their tool VMs alone. `AGENT_PAUSE_MODE_IMMEDIATE` also holds
  their VMs in Nexus, revokes the exec tokens of their tool VMs and stops those. Nothing is deleted.
- Once neither the Fort nor the team is paused, waiting workers start and the VMs are released. A worker with a
  hold of its own stays held until that is released, and releasing it doesn't end a pause.
- Flow stores the last known pauses. They count while Hive can't be reached, also after a restart. A Hive without the
  endpoint pauses nothing. Flow's Hive identity must be allowed to see the pauses of the whole Fort.
- Audit events: `worker_pause_held` and `worker_pause_released`.

#### Worker images that start as root

Nexus refuses a VM whose image runs as root unless the request opts in. For an image that starts as root and then drops
its privileges, opt in with `allow_root` and a reason in the instance's `runtime` config:

```json
{"allow_root": true, "allow_root_reason": "the runner drops to UID 999"}
```

- The default is `false`, and Flow never turns it on by itself. Without it, Flow sends neither field.
- Each needs the other: a config with only one of them is refused, and so is an empty reason.
- With a Nexus policy, Flow's identity there also needs `allow_root`; otherwise the start fails with Nexus's reason.
- `worker_spawned` records both, and `flow items worker inspect <item>` shows them as `ALLOW_ROOT`. The reason is not
  secret, so don't put anything confidential in it.
- A change applies to workers started afterwards. The setting has no effect on local workers.

#### Quota-aware routing

`--hive-url` addresses Hive directly for everything Flow asks of it: identity and agent APIs (`/v1/agents`, the
scheduler, agent switches), the wake controller and routing. Pylon is then not asked for Hive, as `--sharkfin-url`
does for Sharkfin; with both set, Flow does not contact Pylon at all. Hive authenticates Flow by mTLS
(`--hive-client-cert`, `--hive-client-key`; no Bearer token is sent), else by `--hive-token-file` (re-read on every
request) or `FLOW_HIVE_TOKEN`, else by the service token. `--hive-ca-cert` verifies Hive. A broken Hive TLS config
stops startup.

With `--hive-url` set, each Nexus worker start picks one account/model out of several. Flow stays blind to policy,
tiers and quota: Hive filters and orders the candidates, Allot chooses one.

1. Flow asks Hive for the candidates of the instance's routing agent (`POST /v1/profiles/resolve-candidates`, body
   `{"agent": ..., "model": ...}`). The agent is `routing_agent` in the `runtime` config, by default the instance's
   `worker_identity` when it lists exactly one name, otherwise `<repo>-dev`; `model` is the item's or instance's
   `agent_model`, if set. A Hive 404 starts the worker without routing.
2. It sends the candidates as Hive returned them, minus those the item already used up, to Allot (`POST /v1/select`
   with `project`, `priority`, `strategy` and `avoid_cold_start` when Hive set it). Without `--allot-url`, or when
   Allot fails, Flow takes Hive's first candidate (`verdict: fail_open`).
3. The worker gets the chosen candidate's `profile` verbatim in `ADJUTANT_DISPATCH_PROFILE_JSON`, its Allot account
   in `ALLOT_ACCOUNT`, and no `ADJUTANT_ACP_MODE`. Its image is the one Hive names for the
   profile's runtime (see below).
4. Of the credential shares only the chosen one is mounted. If the share is allowed only by the Hive profile (see above), it
   is exactly the `credential_share` that Hive names. Otherwise a candidate's share is
   `credential_source_shares[<credential_ref>]` from the `runtime` config, else the daemon's
   `--nexus-credential-source-shares` entry (`<credential_ref>=<share>,...`), else for `credential_source: auth_share`
   the account's folder of `--nexus-auth-parent-share` if that is set (see below) or the share named like the
   `credential_ref`, else none; an entry of `""` in the `runtime` config means none. The credential shares
   of the other candidates are dropped from the base shares: `routing_shares` from the `runtime` config, else the
   daemon's `--nexus-routing-shares` (set to `""` for none), else the usual `shares` / `nexus_worker_shares`.
   Candidates whose credential share the instance may not use (`flow worker-resources`) are skipped.

**The image** comes from Hive, which owns the map of runtimes and tool sets to images (`hive runtime-images`; Hive
`v0.91.0` or later). For each routed start Flow asks `GET /v1/runtime-images/resolve` for the chosen profile's runtime
and the instance's `tool_set` from the `runtime` config (such as `"dev"`). Without `tool_set` it sends the usual image
(`image`, else `nexus_vm_image`) as `current_image`, and Hive keeps that image's tool set.

- No image fits (404): Flow skips the candidates with that runtime and picks again among the rest, Allot's choice first.
  `worker_spawned` lists them in `excluded_candidates`, with `no_image` in `excluded_reasons`; the item's next start
  considers them again. If the rest have no quota, the item waits for quota, but at most 15 minutes at a time.
- No image fits any candidate that is left: the item waits (`waiting_for_image`) with one notice that names every
  runtime without an image, such as `no adjutant-native or claude-acp image for tool set dev`. It never starts on the usual image, which could not serve the runtime. Flow asks again every 15 minutes, or
  at once on `flow items worker restart`, which keeps a kept workspace. Every 15 minutes it also asks Allot about the
  candidates that used up their quota for the item: the start may go to those that have quota again. They still count
  towards the 8 failovers in a row below, and `worker_spawned` gives their number as `readmitted_candidates`.
- Hive does not answer this request, or with another error: the worker starts on the usual image, and `worker_spawned`
  records the reason as `image_fallback`.
- `image_by_runtime` in the `runtime` config and `--nexus-vm-image-by-runtime` no longer have any effect. Add their
  images to Hive's map and remove them.

`worker_spawned` records `candidate_id`, `provider`, `account`, `group`, `model`, `runtime`, `tier`, `strategy`,
`verdict`, `fresh`, `stale`, `reason`, `excluded_candidates` and `excluded_reasons`.

When Allot allows none (`allow: false`), the start waits (`waiting_for_budget`) until Allot's `resetsAt`, or 15 minutes
when it gives none, with one notice. A worker that exits with code 80 (its account's limit is used up) has its VM
released with the workspace kept, and starts again at once on the next candidate. After 8 such failovers in a row, or
when every candidate is used up, it waits as above; once the wait ends every candidate may be tried again.

Such an exit also puts the account (`provider` and `account`) in a cooldown of 15 minutes for all items, whatever Allot
says about it: no worker starts on any of its candidates until then. `worker_exited` records it as `exhausted_provider`,
`exhausted_account` and `cooldown_until`, so it outlasts a restart of Flow. If no other account can be used, the item
waits (`waiting_for_budget`) at most until the first cooldown ends. `flow items worker restart`
ends the cooldowns so far for that item only. Persistent agents are not held back.

With `--allot-url`, Flow also reports the used-up account to Supply Depot (`POST /v1/ingest`, one entry in `limits`, code
`worker_exit_80`), which then holds it for everything that asks there, until 15 minutes after the worker's exit. Flow's
identity needs the capability `allot:limits:push` in Supply Depot. If the report fails or is refused, Flow logs a warning
and goes on: its own cooldown and the failover do not depend on it. A failed report is not sent again.

**The kept workspace** on Nexus is the worker's work drive, `wrk-<item>`. Only the VM and the clone of the secrets drive
are removed, and the next worker gets the same drive instead of a new clone of the master drive.

- The drive is on one node, so the next worker starts there. While that node is full or does not answer, the item waits
  (`waiting_for_slot`, one notice) rather than starting elsewhere without its unpushed work.
  That also holds if the instance's `node_url` or `node_urls` no longer names the node.
- If the drive is gone, the worker starts in a fresh workspace, and a notice says that unpushed work was lost. The same
  happens when the node is no longer in `nexus_urls`. So to give up on a node that will not come back, remove it from
  `nexus_urls` in the runtime settings. Flow refuses that (`in_use`) while a worker run or an instance still refers to it.
- Flow removes the drive when the item leaves its worker steps, on `flow items worker stop`, and on
  `flow items worker restart`. One restart keeps it: that of an item that waits for quota, an image or a sign-in (see below). To
  discard the workspace then, use `stop` before `restart`.

```json
{"routing_agent": "flow-dev", "tool_set": "dev",
 "credential_source_shares": {"openrouter": "openrouter-key"}}
```

##### Accounts without setup: one parent share

By default each `auth_share` account needs a Nexus share of its own. With `--nexus-auth-parent-share <share>`
(`FLOW_NEXUS_AUTH_PARENT_SHARE`, off by default) Flow asks Nexus for `<share>/<credential_ref>` instead: only the chosen
account's folder of one share that is set up once. An account added in Hive then works without any change here.

The share needs subfolder mounts (`allow_subpaths`), so every Nexus node must run `v0.57.0` or later. On each Nexus host:

```yaml
host_shares:
  - name: workfort-auth
    host_path: /srv/workfort/auth            # the keeper writes <credential_ref>/access-token
    container_path: /run/workfort-auth       # workers read /run/workfort-auth/<credential_ref>/access-token
    read_only: true
    allow_subpaths: true
    subpaths_only: true
```

and for Flow:

```sh
--nexus-auth-parent-share workfort-auth
--nexus-credential-source-shares "claude=workfort-auth-claude"                        # accounts that keep their own share
```

Then let the instances use the accounts: `flow worker-resources set 'share:workfort-auth/*' --owner project:prj_a`, or
`share:workfort-auth/<account>` for a single one. Accounts without a record can follow the Hive profile instead (see above).
Flow then mounts the share that Hive names, so Hive's `--nexus-auth-share` must be the same share.

- **Before you switch it on, map every account that needs a writable or differently named share.** It applies to every
  `auth_share` candidate without an entry in `credential_source_shares` or `--nexus-credential-source-shares`, also to
  those that so far used the share named like their `credential_ref`. Existing entries keep working unchanged.
- A `credential_ref` must match `^[a-z0-9][a-z0-9._-]*$` and have at most 128 characters. Other candidates are skipped
  with a warning in Flow's log.
- The parent share itself is never mounted, even if a share list names it, and neither are the folders of accounts that
  were not chosen.
- **Not signed in yet.** If the folder does not exist, or the worker exits with code 77, Flow starts the worker on the
  next candidate. A worker that had already run continues in its kept workspace (see above). Without another candidate,
  the item waits (`waiting_for_sign_in`) with one notice that names the accounts. Flow cannot see a sign-in, so
  afterwards run `flow items worker restart <item>`, which keeps that workspace. Every 15
  minutes Flow asks Hive whether there is another account by now; it does not try the same one again by itself.
- **Set up wrongly.** Anything else Nexus has against the share, such as a missing `allow_subpaths`, an unknown share or
  a symlink that leads outside it, fails the start with Nexus's reason, like any other start error.

`"routing": false` turns routing off for an instance. Without `--hive-url`, workers start as before.

#### Remote devices

A worker VM or Nexus job can get a remote device, such as an ADB phone that Scope tunnels from someone's laptop.
`remote_devices` in the `runtime` config, or the work item field of the same name (the item wins; `[]` turns the
config's list off for the item), lists selectors:

```json
{"worker_identity": ["app-dev"], "remote_devices": [{"kind": "adb", "owner": "requester"}]}
```

- `owner` is the device owner's OIDC subject. `"requester"` (or no owner) stands for the item's `requester` field,
  which Flow resolves to that person's subject through Hive's principal directory; when it can't, the start fails with
  a notice. `serial` is optional: without it, Nexus picks one of the owner's devices.
- Flow sends the selectors as `remote_devices` on `POST /v1/vms` (worker VMs) and `POST /v1/jobs` (`submit_job` hooks
  whose job document has no `remote_devices` of its own), with `principal`: the Hive agent the worker runs as
  (`routing_agent`, else the single `worker_identity`, else `<repo>-dev`, resolved to its agent ID when Hive knows
  it). Nexus checks `device:use` with Hive, leases the device, and releases it when the VM stops or the job exits.
  Flow only reads the leases and keeps no device state. An item without selectors sends neither field.
- If the device is already leased (409), the worker start waits (`waiting_for_device`) and is tried again on later
  worker start passes, with a single notice. If there is no matching device (404) or Hive refuses (403), the start
  fails with a notice right away.
- A `submit_job` job works the same way: on a 409 the job is kept as `waiting_for_device`, the item gets a single
  notice and no `last_hook_error`, and Flow submits the job again by itself (after `--nexus-device-retry-delay`,
  default 15s, doubling up to 5m) for as long as the item stays in the job's step; a restart resumes the retries.
  A 404 or 403 fails the submit at once and records `last_hook_error`, like any failed submit.
- `remote_device_attached` and `remote_device_released` audit events, and system comments in the item's timeline,
  record each lease with the details Nexus lists. Flow reads them from `GET /v1/remote-devices`, for which its own Nexus
  identity needs `device:use` or `device:attach`. Without it, the attach still works, but only the selectors are recorded.
- The `adbkey` is mounted like any other host share: add it to `shares`.

#### Worker logs

`flow items worker logs <item>` prints the live log of an item's worker. This and the following apply to both
runtimes. Before Flow removes a worker, it stops it and saves the end of its log, and the command prints that once the
worker is gone. `flow items worker inspect <item>` shows whether there is a saved log and whether its worker crashed or ended
normally.

| Worker | Saved | Kept |
|---|---|---|
| Crashed | Last 200 lines, at most 16 KiB | With the audit events |
| Ended normally (hand-in, stop, restart) | Last 1000 lines, at most 64 KiB | Until 7 days after the item is closed |

- Only the log of an item's latest worker is available.
- The log of a worker that ended normally includes what the worker printed while it was stopping. A worker gets
  10 seconds to stop before the runtime kills it, or longer on an operator's stop or restart (see below).
- Flow reads that log before the stop and again afterwards, until it no longer changes. This usually delays the removal
  by about 2 seconds, plus the time the worker takes to stop. Flow waits at most 10 seconds for each of the two readings
  and 30 seconds for the stop (20 seconds more than the grace on an operator's stop or restart).
- If the stop or the second reading fails, Flow keeps the first one, without the last lines. Without any log, the command
  says why. The worker is removed in any case.
- Saved logs are stored unfiltered in Flow's database, including any secret the worker printed. Reading them needs
  `work_item:read`, as for live logs.

#### Worker runs

Flow keeps one record per worker start of an item, for as long as the item exists, so an item that was sent back for
rework shows each of its runs. `flow items worker runs <item>` lists them, oldest first, and `flow items
worker inspect <item>` shows them at the end (JSON `runs`, also in `GET /v1/items/{id}/worker`).

- `OUTCOME` is `pending` (the worker is being started, or waits to be started again), `running`, `handed_in`, `withdrawn` (the item left its worker steps without a hand-in, for example back to
  triage), `stopped` (also by a restart), `timeout`, `crashed`, `failed` (the worker could not be started) or `unknown` (Flow
  did not see the end).
- The end is the time of the hand-in, of the stop request or of the crash, not of the VM's removal.
- `timeout` is a limit of Nexus, or Adjutant's own if the saved log ends with its timeout message. Adjutant has no exit
  code for it.
- `MODEL` is only known if Flow chose it, by routing or by an agent provider.
- JSON also has each run's `id`, and the `project_id` and `team_id` of the instance when its worker was first to start. A
  later move of the instance does not change them, and runs from before this was recorded don't have them.
- The run is stored before the worker starts, and the worker gets its ID, team and project as `FLOW_WORKER_RUN_ID`,
  `FLOW_TEAM_ID` and `FLOW_PROJECT_ID`. No `env` setting or wake spec can change these. The ID stays the same while
  Flow tries to deliver the same start, also after a restart of Flow. Rework, `flow items worker restart` and a start after a
  crash each get a new one. The `worker_spawned` audit event has it as `worker_run_id`.
- A worker also gets `FLOW_ISOLATED_TRANSCRIPT_STATE=1` if no other run can see or has used its transcript folders
  (`CLAUDE_CONFIG_DIR`, `ADJUTANT_CLAUDE_CONFIG_DIR`, `ADJUTANT_GEMINI_DIR`; without these, Adjutant's defaults in
  `ADJUTANT_STATE_DIR`). A share at, above or inside one of them rules it out, and so do a shared sign-in volume, a kept
  workspace that holds them, and a share whose place Nexus does not tell (`share_mounts` in its answer). Flow sets it with
  `PATCH /v1/vms/{id}/env` before the VM starts. It does not say that the folders are empty, or are no links to elsewhere.
- Flow removes `ALLOT_SINGLE_RUN` from every worker's and agent's settings: only Adjutant may set it.
- Runs from before the upgrade are read once from the audit events that still exist. Their hand-in time is that of the
  worker's removal, a few seconds late.

#### Unpushed work on stop and restart

`flow items worker stop` and `flow items worker restart` can hit a worker that has not pushed its work yet. Such a worker
gets 90 seconds, instead of the usual 10, to commit and push it to the branch `wip/<item>` before the runtime kills it.
`--worker-stop-grace` on the daemon changes that, from `1m` to `5m`; Flow does not start with a value outside that.

- `stop` waits for the worker to end and says that the work was saved only if Flow saw `wip/<item>` appear or move in
  Combine meanwhile. `--no-wait` returns at once. `restart` never waits.
- `flow items worker inspect <item>` shows the outcome as `LAST_STOP` (JSON `work_save`), and the branch as `WIP_BRANCH`
  (JSON `wip_branch`) for as long as it exists. Flow records the outcome as a `worker_work_save` audit event.
- While the worker stays stopped, `flow items worker inspect <item>` also shows who stopped it and when, as `STOPPED_BY`
  and `STOPPED_AT` (JSON `stopped_by`, `stopped_at`). `flow workers list` has both in its `DETAIL` column.
- The push itself needs a worker image whose Adjutant saves work when it is asked to stop. Flow has no other way to
  rescue unpushed work.

#### Workers whose host is taken away

A cloud host can be reclaimed, or a node drained, while a worker runs on it. If Nexus reports such an exit (`preempted`,
`interrupted` or `cloud_interrupted`), Flow starts the worker again by itself, once per worker, on any node and in a fresh
workspace. Crashes, memory and time limits, and rejected accounts are handled as before, and a worker that someone stopped
stays stopped.

- After 5 such exits in a row Flow reports the next one like a crash and leaves the restart to you. A restart by a person,
  or the item leaving its worker steps, starts the count anew.
- The `worker_preempted` audit event has the `checkpoint`: what the worker's receipt says about its unpushed work. Its
  `status` is `pushed`, `clean`, `failed`, or `unverified` if there is no valid receipt. Only `pushed` means that work was
  saved.
- The next worker gets the latest commit known to be saved as `FLOW_RECOVERY_BRANCH` and `FLOW_RECOVERY_COMMIT`, until the
  item leaves its worker steps. `flow items worker inspect <item>` shows both as `CHECKPOINT` and `RECOVERY` (JSON
  `checkpoint`, `recovery`).
- Flow reads the receipt from `metadata.checkpoint_receipt` of the Nexus VM event, in the format of Adjutant's
  `ADJUTANT_CHECKPOINT_RECEIPT_FILE`. The event can also have `metadata.fort_id`, `worker_run_id` and `spawn_attempt_id`;
  Flow ignores an event in which one of them is not its own (`--fort-id`) or not the current worker's.

#### Agent providers

An agent provider is a model service and the API key or sign-in workers use for it. Flow stores providers in its
database and gives each local worker the one it needs.

```sh
flow providers add work --kind anthropic --model <model> --secret-file key.txt
flow providers add mac --kind openai_compatible --model <model> --base-url http://localhost:11434/v1
flow providers add gateway --kind anthropic --model <model> --base-url https://gateway.example --auth bearer --secret-file token.txt
flow providers list
flow providers test work
flow providers update work --secret-file - < new-key.txt
flow providers set-default mac
flow providers delete work
```

The same is available under `/v1/agent-providers`, with `PUT /v1/agent-providers/default` for the default. Reading
needs `provider:read` and changing needs `provider:manage`. The `*` capability includes both. The seed's `admin`
role and the workers do not get `provider:manage`. `policy:operate` in a rule for all projects includes both too.
Responses, logs and audit events never contain the key.

| Field | Rule |
|-------|------|
| `kind` | `anthropic` or `openai_compatible` with an API key, or the sign-in kinds `claude`, `antigravity` and `github_copilot` (see [Sign-in providers](#sign-in-providers)). Cannot change. Claude subscription sign-ins are refused as a `secret`. |
| `model` | Required. |
| `secret` | The API key or token, one line. Required for `anthropic`, unless `base_url` is a custom server that needs none. |
| `auth` | Only for `anthropic`. `api_key` (default) sends the key as `x-api-key`; `bearer` sends it as `Authorization: Bearer`, which many gateways expect. `openai_compatible` always uses bearer. |
| `base_url` | Required for `openai_compatible`. For `anthropic`, the address of a compatible server. `http` or `https`, without user name, password, query or fragment. |
| `ca_cert` | Optional PEM certificates to trust for `base_url`. |

- **Choice.** Flow takes the work item's field `agent_provider`, then the instance's `runtime` setting
  `agent_provider`, then the default, which is the first provider until you change it. Both name a provider by name
  or ID, and `agent_model` next to it replaces the provider's model. Flow never falls back to another provider.
- **No usable provider.** The start waits as `waiting_for_provider`, with one chat notice per item, and continues
  when a suitable provider is saved.
- **Rejected key.** When a worker exits with code 77, its provider refused the key. The provider's `status` becomes
  `key_rejected`, and all work that would start with it waits as `waiting_for_provider`, with one chat notice per item.
  Workers of other providers keep running. Saving a key, or changing `base_url`, `auth` or `ca_cert`, sets the status
  back to `ready` and starts the waiting work. A worker that had already run continues in its old workspace. If the
  provider changed while the worker was still running, the work starts again at once. `ready` only means that no worker
  or test has seen a rejection since the last change; see below for how to test a provider. Any other exit code, and 77
  without an agent provider, is a crash and is not retried.
- **Changes** apply to the next worker. Running workers keep what they started with.
- **Deleting** is refused for the default while there are others, and while an instance or open work item names the
  provider. Renaming is refused while one uses the old name.
- **Delivery.** The worker gets its own provider's key and certificates as files in `/run/workfort/provider` (mode
  `0400`, or `0444` if the image [starts as root](#runner-data)). Its environment only holds the paths.
- **Models on this machine.** Enter `localhost` as usual. The worker reaches the host as `host.docker.internal`,
  which Flow adds to the container. Podman needs version 4.7 or later for this.
- **Storage.** Keys are stored in plaintext, because workers need them. The file mode and backup advice in the next
  section applies.

##### Testing a provider

`flow providers test <name or ID> [--model <model>]`, or `POST /v1/agent-providers/{id}/test` with an optional `model`
in the body, sends one tiny request to the provider and says whether its key, URL and model work. It needs
`provider:manage`. `model` replaces the provider's model for this test only.

```json
{"result": "ok", "model": "qwen3", "tested_at": "2026-12-16T09:00:00Z", "duration_ms": 2140}
```

| `result` | Meaning |
|----------|---------|
| `ok` | The model answered. Sets the provider's `status` to `ready`, which starts work that waited for a new key. |
| `sign_in_rejected` | The key was refused, or the provider needs one and has none. Sets `status` to `key_rejected` (`sign_in_required` for sign-in providers). |
| `model_not_found` | The provider does not offer this model to this account. |
| `unreachable` | No connection: DNS, network, TLS or certificate. |
| `limit_reached` | Rate limit, used-up quota or overloaded provider. |
| `tool_missing` | The image lacks a program it needs. |
| `timeout` | No answer in time. |
| `failed` | Anything else, also when the worker image is not on the engine: a test never downloads it. |

- **The worker image must contain Adjutant `v0.35.0` or later.** With older ones, every test gives `failed`.
- **Same setup as a worker:** the test runs in a container with the provider's image, settings, key and certificates, the
  workers' network, the company network settings and the same limited rights. It gets no service keys or addresses and no
  workspace, and does not use a worker slot. Flow removes the container afterwards, also after a restart in between.
- **A finished test is a 200**, whatever its result, and an answer comes within 100 seconds. Give HTTP clients and
  proxies a longer timeout than that. Ending the request ends the test. A second test of the same provider at the same
  time gets a 409.
- **`status` stays as it is** for all other results, and if the key, `base_url`, `auth` or `ca_cert` changed during the
  test.

While `--local-model-credentials-file` is set, it wins: workers start without a provider, and adding or changing
providers is refused.

##### Sign-in providers

The kinds `claude`, `antigravity` and `github_copilot` use an account that someone signs in to with the vendor's own
CLI, instead of an API key. Their workers run `adjutant-acp` (`--local-worker-image`) with the CLI from the tools
volume, not `adjutant-native`.

```sh
flow providers add claude-team --kind claude --model <model>
# Sign in with the vendor's CLI in the volume that the command printed, then:
flow providers signed-in claude-team
```

- **Only `name`, `kind` and `model`.** `secret`, `base_url`, `auth` and `ca_cert` are refused (422). The company proxy
  and certificates come from [`/v1/agent-network`](#company-proxy-and-certificates), as for every worker.
- **One volume per provider.** Adding one creates the volume `workfort-signin-<id>`, reported as `volume_name`, with
  the label `dev.workfort.local=1`, writable by the worker image's user (`1000:1000` if the image starts as root). Every
  worker of that provider mounts it writable, so that the vendor's CLI refreshes its own sign-in there. Flow never reads,
  copies, stores or refreshes a sign-in. Workers of other providers never see it; two accounts of the same kind have two volumes.
- **`sign_in_required` until someone signs in.** A new sign-in provider has the `status` `sign_in_required`, and work
  that would start with it waits as `waiting_for_sign_in`, with one chat notice per item. It never moves to another
  provider. `flow providers signed-in <name or ID>`, or `POST /v1/agent-providers/{id}/signed-in` (needs
  `provider:manage`), sets the status to `ready` and starts the waiting work. So does a test with the result `ok`.
  Renaming the provider or changing its model leaves the status as it is.
- **Rejected sign-in.** When a worker exits with code 77, the provider's `status` becomes `sign_in_required` and the
  work waits again as `waiting_for_sign_in` in its old workspace. This happens once per work item and sign-in: if the
  same sign-in is rejected again for the same item, that is a crash and is not retried. A test with the result
  `sign_in_rejected` also sets `sign_in_required`.
- **Session records stay apart.** The vendor's session records are in folders of their own, one fresh volume per
  worker, removed with the worker. Everything else in the volume, such as the sign-in itself and the settings, is shared.

| `kind` | `ADJUTANT_ACP_MODE` | Model variable | Mounted at | Per-worker folders |
|--------|---------------------|----------------|------------|--------------------|
| `claude` | `claude` | `ANTHROPIC_MODEL` | `/state/claude` | `projects`, `sessions`, `session-env`, `shell-snapshots` |
| `antigravity` | `agy` | `AGY_CLI_MODEL` | `/state/gemini` | `antigravity-cli/{brain,conversations,annotations,implicit,log,crashes}`, `config/projects` |
| `github_copilot` | `copilot` | `COPILOT_MODEL` | `/state/copilot` | `session-state`, `logs` |

- **Testing** works as for other providers, with the image of `--local-worker-image`, the tools volume and the
  sign-in volume. Before anyone has signed in, the test mounts no per-worker folders, so that nothing is created in the
  empty volume; afterwards it gets fresh ones of its own, removed with the test.
- **Deleting** is also refused (409) while a worker or test container uses the volume. Afterwards the volume is
  removed.
- **Worker image.** Adjutant `v0.50.0` or later is needed for `github_copilot` (its `--check` and guard hook), and a
  release after `v0.60.0` for an image that has `/state/copilot` already; Flow makes the volumes writable either way.
- Workers of sign-in providers never get `ADJUTANT_CLAUDE_CREDENTIALS_FILE`, `ADJUTANT_GEMINI_TOKEN_FILE`,
  `ADJUTANT_COPILOT_GITHUB_TOKEN_FILE` or `COPILOT_GITHUB_TOKEN`, even when the daemon or instance sets them, so that
  nothing overwrites the shared sign-in.

#### Accounts from Hive

An account that is added in Hive, such as a ChatGPT subscription, also works for local workers and persistent agents.
The account's keeper signs in and renews the sign-in. Flow needs the keeper's folder:

```sh
flow daemon --worker-runtime=local --local-auth-keeper-dir /home/me/.local/state/workfort/auth-keeper
```

This is the path **on the host**, because the engine does the mount. It is not a path inside Flow's own container. Flow
asks the Hive at `--hive-url`, or else the seeded one. Without the setting, nothing changes.

Claude, Antigravity and Copilot accounts have a folder of their own, so that the programs of the login keeper cannot read the
ChatGPT sign-ins and API keys in the first one: `--local-login-keeper-dir` (`FLOW_LOCAL_LOGIN_KEEPER_DIR`). Each setting
works without the other. An account whose setting is missing is skipped with a warning that names it, and Flow never
looks in the other folder. The daemon refuses to start when both name the same folder, or one lies inside the other
(whole path elements are compared: `/a/keeper` and `/a/keeper2` are fine).

- **Choice.** Flow mints the worker's keys, asks Hive for the worker's accounts (`local-worker-<work item>`, or the
  agent's ID; an instance's `routing_agent` replaces it for workers), and then starts the container. If the start fails,
  the keys are revoked.
- **Flow's own agent providers are the fallback**, when Hive names no account that Flow can deliver or does not answer.
  With neither, the work waits as `waiting_for_provider`. An item or instance that names an `agent_provider` always gets
  that one, and `"routing": false` in the `runtime` config turns accounts off for an instance.
- **What Flow can deliver:** accounts with `credential_source: auth_share` whose `credential_ref` matches
  `^[a-z0-9][a-z0-9._-]*$` and has at most 128 characters, and whose profile is one of these kinds. Others (any
  other harness) are skipped with a warning in the log.

  | Kind | Runtime | Harness | Sign-in file in the folder | Parent folder | Worker image |
  |---|---|---|---|---|---|
  | ChatGPT and other native accounts | `adjutant-native` | any | `access-token` | `--local-auth-keeper-dir` | `--local-native-worker-image` |
  | Antigravity | `adjutant-acp` | `agy` | `antigravity-oauth-token` | `--local-login-keeper-dir` | `--local-worker-image` |
  | Claude | `adjutant-acp` | `claude-agent-acp` | `.credentials.json` | `--local-login-keeper-dir` | `--local-worker-image` |
  | Copilot | `adjutant-acp` | `copilot` | `github-token` (the GitHub token on one line) | `--local-login-keeper-dir` | `--local-worker-image` |

  An account whose worker image is not set is skipped with a warning too, unless no other account is left: then the
  start fails and names the setting.

  Claude, Antigravity and Copilot workers get Hive's dispatch profile and `ADJUTANT_LOCAL_MODE=true`, but never
  `ADJUTANT_ACP_MODE` (the profile decides) or the variables that would make the program write a sign-in of its own
  (`ADJUTANT_CLAUDE_CREDENTIALS_FILE`, `ADJUTANT_GEMINI_TOKEN_FILE`, ...), whatever an instance sets. The runner copies
  the sign-in file to a private folder, so the read-only mount is enough, and session records go to the worker's own
  storage and never to the account's folder. Their keys are minted for `adjutant-acp`. Copilot accounts need an
  Adjutant `v0.79.0` or later image, which reads `github-token` from the account's folder again at each new session.
- **Only the chosen account's folder** is mounted, read-only, from `<folder>/<credential_ref>` to
  `/run/workfort-auth/<credential_ref>`, where `<folder>` is the parent folder for its kind. The keeper must replace the
  sign-in file inside it and never the folder, or running workers keep the old sign-in. Flow never reads the file, and
  never creates a missing folder.
- **Not signed in.** Before a start, Flow asks the engine whether the account's sign-in file exists. If it does not,
  Flow tries the next account. If none is signed in, the work waits as `waiting_for_sign_in` with one chat notice, and
  starts soon after the sign-in; it does not move to one of Flow's own providers. A persistent agent is `not_wakeable`
  until then.
- **Rejected sign-in.** When a worker exits with code 77, the same happens, and its workspace is kept. The account is
  skipped for that work item, with all its models, until its token has been renewed.
- **File access.** The folders and tokens must be readable for the worker image's user, also with rootless Podman's user
  mapping. On hosts with SELinux, the folder needs a label that containers share: mount it into the keeper with `:z`, not
  `:Z`. Flow does not change owners, modes or labels.
- **Persistent agents** keep their account while they run. If its sign-in is rejected, the engine restarts the container
  according to its restart policy. After a stop, the next start [chooses again](#persistent-agents): if that gives another
  account, the container is replaced.

#### Company proxy and certificates

Behind a company proxy, tell Flow its address and the company's own certificates. Flow passes them to every worker it
starts from then on and uses them for its own GitHub requests, without a restart.

```sh
flow network set --http-proxy-file proxy.txt --https-proxy-file proxy.txt --no-proxy intranet.example --ca-bundle-file company.pem
flow network get
flow network set --clear
```

The same is available as `GET` and `PUT /v1/agent-network`. Reading needs `provider:read` and changing needs
`provider:manage`.

| Field | Rule |
|-------|------|
| `http_proxy`, `https_proxy` | `http://` or `https://` URL with a host, without path, query or fragment. May contain a user name and password, which must be URL-encoded. |
| `no_proxy` | Comma-separated hosts to reach directly. |
| `ca_bundle` | PEM certificates, trusted in addition to the normal ones. Nothing else may be in it. |

- **`PUT` replaces everything.** An empty or missing field clears that setting. `GET` leaves out user names and
  passwords and reports them as `http_proxy_has_credentials` and `https_proxy_has_credentials`, so do not send its
  result back.
- **Never through the proxy:** `localhost`, `127.0.0.1`, `::1`, `host.docker.internal`, `host.containers.internal`
  and the hosts of the worker's `FLOW_URL`, `SHARKFIN_URL`, `HIVE_URL` and `COMBINE_URL`. Flow adds them to
  `no_proxy` for each worker. `GET` shows only what you entered.
- **Delivery.** Workers get `/run/workfort/network/proxy.env` (path in `ADJUTANT_PROXY_FILE`) when a proxy is set, and
  `/run/workfort/network/extra-ca.pem` (path in `ADJUTANT_EXTRA_CA_FILE`) when there are certificates. Flow alone sets
  these two variables. They need Adjutant `v0.37.0` or later in the worker image. The agent can read the proxy password, because
  its commands use the proxy. Running workers keep what they started with.
- **Flow's GitHub requests** use these settings as soon as any of them is set, and then ignore the proxy variables of
  Flow's own container. `--github-ca-cert` keeps working. Flow's connections to Combine, Sharkfin, Hive and Pylon
  never use these settings.
- **Proxy on this machine.** In containers, `localhost` is the container itself, so enter an address that containers
  can reach.
- **Storage.** The proxy password is stored in plaintext. The file mode and backup advice in the next section applies.
  Logs and audit events never contain the values.
- **Not covered:** proxies chosen by a script (PAC), proxies that need a Windows sign-in, and the engine's own image
  downloads. Certificate checks cannot be turned off.

#### First start from a seed

With `--worker-runtime=local`, Flow sets itself up from a `workfort.local-seed/v1` file when its database has no
policy yet. One transaction stores the first policy revision, the sign-in (OIDC) settings, and the URL, admin key
and worker scopes of Sharkfin, Hive and Combine. The file can be deleted after that; later starts ignore it. Flow
never reads it in other modes.

- The file must be a regular file that group and others cannot access (for example mode `0400`). An invalid file
  stops startup and stores nothing.
- The seed's `human.sub` becomes super admin. Workers (`local-worker-*`) may read projects, templates, instances
  and vocabularies, and read and write work items.
- Each of the seed's `identities` gets its keys and the rights of its role:

  | Role | Rights |
  |---|---|
  | `admin` | Everything except changing the policy and agent providers |
  | `local-worker` | The same as workers |
  | `agent-runtime` | Only `runtime:agents:write`: start and stop [persistent agents](#persistent-agents). For Hive. |

  An identity with any other role is skipped with a warning in the log, and gets no key and no rights. Invalid or
  duplicate names and keys stop startup, whatever the role.
- A seed is only read while the database has no policy. Adding an identity to the seed of an existing install has no
  effect: create the key and the policy rule in Flow instead.
- Flags win over stored settings: `--oidc-issuer` replaces all stored sign-in settings, and any
  `--local-<service>-admin-key-file` or `--local-<service>-key-scopes` (or the admin key's environment variable)
  replaces that service's stored peer for minting worker keys.
- Flow's own connections to Combine (checking and publishing branches) and Sharkfin (notices) also use the stored
  peers. `--combine-url` or `--sharkfin-url` replaces that service's connection as a whole: Flow then takes the key
  from the flags too. Without the URL flag, the service's other connection flags are ignored.
- With the stored Sharkfin connection, notices without a configured channel go to `general`, the only channel of a
  new install.
- The peers' admin keys are stored in plaintext, because Flow sends them. SQLite database files are set to mode
  `0600`. Protect a PostgreSQL database and all backups accordingly.
- Flow still listens on `127.0.0.1` by default. In a container, set `--bind 0.0.0.0` so that workers can reach it.

In local mode, Flow refuses to start without a policy: it needs a seed, a policy in the database, `--policy-file`
or `--bootstrap-admin`.

#### Persistent agents

In local mode Flow also runs persistent agents (for example the first-run onboarding agent) as long-lived containers
named `workfort-agent-<agent ID>` and labelled `dev.workfort.agent=<agent ID>`. They are never counted against
`--local-max-workers`.

- **Wake on mention.** When the wake controller sees a mention of an offline agent, it starts the agent's container.
  If there is none, or a stopped one, it reads the agent's wake spec from Hive (`GET /v1/agents/{id}/wake-spec`, at `--hive-url` or the
  seeded Hive peer, else the Hive that Pylon finds) and creates the container from it, if there is none or
  [it is outdated](#persistent-agents). Without container and wake spec the agent is `not_wakeable` ("no wake spec").
- **Explicit start for Hive.** `POST /v1/runtime/agents/{id}/start` with `{"agent_id": "...", "wake_spec": {...} | null}`
  does the same with the spec in the body (Hive's `POST /v1/agents/{id}/wake` calls it in local mode). It answers 200
  `started` or `already_running`, 429 `capacity_exceeded` with `retry_after_seconds` and `Retry-After`, 422
  `not_wakeable` with `error`, and 400 when `agent_id` is not the path's. `POST /v1/runtime/agents/{id}/stop` with
  `{"agent_id": "..."}` stops the container and keeps it; it answers 200 `stopped`, also when the container is stopped
  or missing. `was_running` in its answer (`true` or `false`, never in a start's) says whether the container was running,
  so that the caller only starts again what it stopped. Both need `runtime:agents:write` (grant it to
  `group:service-hive`; the seed roles `agent-runtime`, which has nothing else, and `admin` include it) and answer 404
  outside local mode. Neither calls Hive's wake.
- **What the container gets.** Like a worker: the default agent provider's settings, secret files or sign-in volume,
  the company proxy and certificates, the tools volume, freshly minted service keys (for the
  agent ID), and the daemon's worker env, image and sizing.
- **Wake spec fields.** `cores` and `memory_gib` size the container; `env` is added to its environment, except the
  variables listed below; `restart_policy` is `always`, `on-failure`, `unless-stopped` (the default) or
  `no`/`never`; `state_drive` (default `workfort-agent-<agent ID>-state`) is a named volume at `/workspace`,
  `secrets_drive` one at `/mnt/secrets` (read-only with `secrets_drive_read_only`), and each of `shares` one at
  `/mnt/shares/<name>`. The runner's own data has [another volume](#runner-data). `max_idle_minutes`
  and `max_duration_minutes` are accepted but not enforced. Nexus-only fields (`node_url`, `node_id`, `vm_name`,
  `network_id`, `tags`, `root_size`, `stopped_ttl_sec`) and unknown fields are ignored.
- **What a wake spec cannot do.** Another agent may have written it, so Flow treats it as untrusted.
  - `runs_as` must be empty or the agent's own ID, else the agent is `not_wakeable`.
  - An existing volume is only used if its labels allow it: `state_drive` and `secrets_drive` need
    `dev.workfort.agent=<agent ID>`, `shares` need `dev.workfort.share=1`. Flow sets these labels on the volumes it
    creates; to share a volume you made yourself, create it with the share label. Names that start with `workfort-`
    are reserved, except `workfort-agent-<agent ID>-state` and `workfort-agent-<agent ID>-secrets` for the agent's own
    state and secrets. That also covers every agent's runner data. Otherwise the agent is `not_wakeable`, and `error`
    names the volume.
  - `env` variables that choose where secrets go, what is trusted, what is executed or who the agent is are ignored
    with a warning in the log, in upper or lower case: service URLs, `*_BASE_URL`, `*_TOKEN_FILE`, provider settings,
    `*_PROXY`, `SSL_CERT_*`, `*_CA_CERT`, `*_CA_BUNDLE`, `NODE_EXTRA_CA_CERTS`, `NODE_OPTIONS`, `LD_*`, `PATH`,
    `ADJUTANT_*_BIN`, `ADJUTANT_STATE_DIR`, `ADJUTANT_CLAUDE_CONFIG_DIR`, `ADJUTANT_GEMINI_DIR`,
    `ADJUTANT_COPILOT_CONFIG_DIR`, `ADJUTANT_AGENT_NAME`, `GIT_CONFIG_*`, `GIT_SSH*`, `GIT_SSL_*` and
    similar. The daemon's own worker env can still set them.
- **Stopping and restarting.** A stopped container keeps its keys and volumes, and the next start uses it again if it is
  up to date.
- **Outdated containers are replaced.** The label `dev.workfort.agent-fingerprint` is a hash of what a container was
  created from: the image and its ID, the account or the provider with its generation, the wake spec and Flow's own
  worker settings, and the company proxy and certificates. It covers no secrets, so a new proxy password alone does not
  count as a change. If a start finds the container stopped and the fingerprint different or missing, Flow removes the container and
  creates it again with new keys. The volumes stay, so the agent keeps its workspace and its runner data.
  - A running container is never replaced. The answer is `already_running`; stop the agent and start it again.
  - Before it removes anything, Flow checks the wake spec, the volumes, that the new image is on the host, and that the
    account is signed in. If a check fails, the old container stays, stopped, and the answer says why. If the new container
    fails after that, the next start with a wake spec creates it.
  - Without a wake spec, or while Hive cannot be asked for it or for the accounts, the container starts as it is.
  - Used-up quota does not stop a start. If Allot allows none of the agent's accounts, Flow takes Hive's order, and the
    agent waits for quota itself.
  - Containers without Flow's labels are never removed.

##### Runner data

The runner in the container (`adjutant-acp` or `adjutant-native`) keeps its own data: sessions, its place in the Sharkfin
messages, messages waiting for a retry, schedules, and an unsaved handoff note. Flow mounts two volumes for it, so that
the data outlives the container, for example when the agent moves to a new image:

| Volume | Mounted at | Owner and mode | Holds |
|---|---|---|---|
| `workfort-agent-<agent ID>-runner` | `/state` | the agent's user, `0711` | the sign-in folders, and the runner's data while the runner runs as the agent's user |
| `workfort-agent-<agent ID>-runner-private` | `/var/lib/adjutant/state` | `999:999`, `0700` | the runner's data once the runner has a user of its own (`999`), out of reach of the agent's tools |

Until an Adjutant release switches to its own user, the second volume stays empty. On the first start after the switch,
the runner copies what it needs from `/state` once; files that are already in the new folder win. If an older Flow created
the agent's container without these volumes, Flow copies `/state` to the first one before it replaces the container, except
for copies of an account's sign-in. If you remove such a container yourself, the volumes start empty.

- **Treat both volumes as secrets.** On an Antigravity or Claude account from Hive, the one at `/state` holds a copy of
  the account's sign-in: the complete one for Antigravity, one without the refresh token for Claude. An agent that signed
  in by itself has its only sign-in there. Do not mount the volumes elsewhere, share them, or put them in an unencrypted
  backup.
- **Each agent has its own.** They are never shares, and no wake spec can name them.
- **Labels:** `dev.workfort.local=1`, `dev.workfort.agent=<agent ID>` and `dev.workfort.runner-data=1`. Flow does not
  remove the volumes. To find them all: `docker volume ls --filter label=dev.workfort.runner-data=1`.
- **The agent's user** is the image's user. If the image starts as root, as Adjutant's `v0.110.0` does, it is
  `1000:1000`, the user that such an image runs its tools as. Flow then also gives the sign-in volumes to `1000:1000`, for
  workers and provider tests as well. If the image's user is a name and not a number, Flow leaves the owner of `/state` as
  the image has it.
- **Secrets below `/run/workfort`** (service keys, provider, network and model files) belong to the image's user, with
  mode `0400` in `0700` folders. If the image starts as root, they belong to `0:0` instead, with mode `0444` in `0755`
  folders, for workers and provider tests as well: the runner (`999`) and the tools (`1000`) can both read them, and
  neither can change them. Every process in such a container can read them. Containers that exist keep the owners and modes
  they were created with.
- **Sign-in providers** mount their volume and the agent's session volumes inside `/state`, as for workers.
- **Changing accounts.** `adjutant-acp` cleans up its copies itself. `adjutant-native` does not, so when an agent moves to
  a ChatGPT account or an API key, Flow removes `/state/claude/.credentials.json` and
  `/state/gemini/antigravity-cli/antigravity-oauth-token` before the new container starts, with `rm` in a short-lived
  container of the agent's image. It only does so for a copy that came from a keeper's folder, which it records in the
  volume as `/state/.workfort-keeper-copy-claude` or `-antigravity`. If that is not known, for example because the agent
  signed in by itself, Flow removes nothing. If the removal fails, the agent does not start, and the next wake tries again.

### GitHub events

Flow can wake a project's Lead in Sharkfin on GitHub events (failed CI, new
issues, requested changes, releases), read from Combine's upstream event feed.
It is off by default and enabled per instance with `"events": true` in the
`github` config. See [the design](docs/2026-12-15-github-events-design.md).

### Release hook

An instance with GitHub events on can also queue an update in another
instance (for example the infrastructure queue) when a release of its
repository is ready (`release`/`ready`), so that the new version of a tool gets
installed. It is off by default and enabled with a `release_hook` integration
config on the tool's instance:

```json
{"adapter_type": "release_hook", "config": {"tool": "sharkfin", "tag_pattern": "v*", "strip_prefix": "", "target_instance": "ins_7c57e0b5", "notify_channel": "infrastructure", "notify_mentions": ["infrastructure"]}}
```

- `tool` and `target_instance` are required; if either is missing, or the
  config is not valid, Flow does nothing.
- `tag_pattern` (default `v*`) filters tags with Go's `path.Match`, so `*`
  never matches `/`: with `v*`, `client/go/v1.2.0` and `client/v1.0.0` are
  skipped. `strip_prefix` (default empty) is removed from the tag before it is
  used: `tag_pattern: "cli-v*"` with `strip_prefix: "cli-"` turns `cli-v1.2.0`
  into `v1.2.0`.
- Flow creates a work item in the first step of `target_instance`, titled
  `Update <tool> to <tag>`, with these fields:

  | Field | Value |
  |---|---|
  | `tool` | the configured tool |
  | `repo` | the GitHub repository |
  | `tag` | the tag without `strip_prefix` |
  | `source_tag` | the tag as released |
  | `commit` | the released commit |
  | `release_url` | the GitHub release page |
  | `event_id` | the ID of Combine's event |
  | `source_instance` | the tool's instance |

- Then it posts one message to `notify_channel`, mentioning `notify_mentions`,
  with the tool, the tag and the new item's ID. Without `notify_channel` it uses
  the target instance's channel, and without `notify_mentions` the target
  instance's `notify_mentions`. If only this message fails, the item still
  counts as queued. The usual release notice in the project channel is posted
  as before.
- Only new ready releases queue an item: never failed releases, backfilled
  events, or history read before the instance caught up with the feed the
  first time.
- Queueing runs in the background after the event is recorded. Flow records
  each run per instance and event ID first, and derives the item's ID from
  them, so a replay, a restart or a second reader never queues a second item
  for the same release. A run cut off by a restart is not retried.
- Creating the item is tried at most 3 times. When it still fails, Flow posts
  one notice to the tool instance's channel:
  "⚠️ Couldn't queue the `<tool>` `<tag>` update: <reason>." Outcomes are
  audited as `release_hook_queued` and `release_hook_failed` (and, like every
  rule run, as `rule_run_succeeded` and `rule_run_failed`).
- The release hook is a built-in preset of the [rules engine](docs/rules.md):
  Flow converts the config on read into a rule with the key `release_hook`, so
  existing configs keep working unchanged, and its runs are listed with the
  instance's other rule runs. A declared rule with the key `release_hook`
  replaces the preset.

### Rules

Instances can declare rules: *when this happens, if these filters pass, do
these actions*. Triggers are upstream events (`upstream.release.ready`,
`upstream.pull_request.*`, `upstream.ci.*`, ...), Flow events
(`item.created`, `item.entered_step`, `gate.approved`, ...) and cron
schedules; filters are CEL; actions are `create_item`, `transition`,
`update_fields`, `post`, `link`, `gate_card`, `restart_worker`, `wake` and `memory_review`. A rule runs at most once per event, and
creates items in another instance only if that instance lists it in
`accepts_items_from`. See [docs/rules.md](docs/rules.md).

Wake triggers wake a project without anyone polling: `instance.idle` (no
active work left, with the top ready triage items), `item.unblocked` (the
last open `blocks`/`blocked_by` blocker is done) and `item.stale` (an item
waits at a step, or its worker exited, for longer than the rule's `after`).
Rules can set a `cooldown`. Dual-forge SDLC instances get presets for all
three (`idle_backlog`, `unblocked`, `stale_gate`, `worker_exited`), which they
can replace or turn off (`disabled: true`). See
[docs/rules.md](docs/rules.md#wake-triggers).

`max_wip` on an instance (`flow instances update <instance> --max-wip 1`)
limits how many of its items may be past the first step and not yet done.
Starting one more is refused with 409, also when two start at the same moment.
With `wip` in the scope of `item.created` and `instance.idle`, two rules make a
queue that starts its next item by itself. See
[docs/rules.md](docs/rules.md#one-item-at-a-time).

### Memory reviews

A memory review ("nap time") lets agents clean up their Hive memory together, bottom level up, for example when an
account's quota resets. Flow only orchestrates it: the agents review with Hive's memory commands and a skill document.

A rule on [`allot.pool_reset`](docs/rules.md#triggers) (or any other trigger, such as `schedule`) starts a run with the
action `memory_review`, in an instance of the built-in `memory-review` template:

```yaml
instances:
  - key: memory-reviews
    template: memory-review
    # ...
    integration_configs:
      - adapter_type: runtime
        config:
          memory_review:
            channel: team-naps              # where the run is posted and discussed
            skill_doc: doc_0123456789abcdef # the Hive document with the procedure
            summary_owner: main-lead        # agent that reviews the organization's memory
            team_owners: {core: core-lead}  # optional; team slug or ID -> agent that reviews the team's memory
            scope: {org: Example, teams: [core], projects: [app]}  # optional; default: everything
            timeouts: {agent: 2h, team: 2h, project: 2h, org: 2h}  # optional; default: 2h each
    rules:
      - key: nap
        on: allot.pool_reset
        when: account in ["claude-work"]
        do:
          - memory_review: {}
```

The run creates one item per reviewer, from Hive's directory of teams (`GET /v1/directory/teams`) and principals at that
moment. Flow needs `team:read` in Hive for it, and `memory:read` to see which agents have memory. Each level is
`blocked_by` the one below:

| Level | Items | Assignee | Blocked by |
|---|---|---|---|
| `agent` | one per agent in the scope that has memory | the agent; for a one-shot worker its Lead, else `summary_owner` | – |
| `team` | one per team | its agent in `team_owners`, else `summary_owner` if it is a member of the team, else the team's only Lead, else `summary_owner` | all agents of the team |
| `project` | one per project | the team's only Lead, or the one with the project's name (`app-lead` for `app`), else `summary_owner` | the `team` item of the team that owns it |
| `org` | one | `summary_owner` | all projects, and the `team` items of teams without projects |

- An agent without a memory document (`GET /v1/memory/review`) gets no item, nor does a team member that Hive's principal
  directory lacks. If Hive refuses to show an agent's memory, the agent gets its item and the run a warning.
- One-shot workers are the names in `worker_identity` and `routing_agent` of any instance's `runtime` config.
- When an item is ready, Flow posts it once in the channel and mentions its assignee, which wakes a sleeping agent. No
  worker is started.
- The assignee finishes with the transition `done` and a `--report` that has the counts, such as
  `merged=3 promoted=1 corrected=0 deleted=4 flagged=0`.
- An item that is not done within its level's timeout is posted once, mentioning the Lead above (`summary_owner` above
  teams and projects), who may take the transition `skip`. It needs a `--reason` and unblocks the level above.
- When the `org` item is done or skipped, Flow posts the summary: the added counts, and which reviews were skipped, are
  not finished or reported no counts.

A ready post that fails doesn't stop the run: the others are still posted, the item keeps the reason in its field
`memory_review_ready_error`, and the run succeeds with a warning per item, which Flow posts as one notice.
`flow instances rule-runs retry <instance> <run-id>` posts the missing ones ([Retry a run](docs/rules.md#retry-a-run)).

Timeouts, and ready items whose post failed, are checked by the stale sweep (`--stale-sweep-interval`). A name in `scope`,
`summary_owner` or `team_owners` that Hive doesn't know fails the run, which posts its failure notice.

A team with several Leads, no entry in `team_owners` and no `summary_owner` among its members gives the run a warning: its
review goes to `summary_owner`. Name an owner before the next run; a retry doesn't reassign items that exist.

### Hand-in check

A transition with the `require_commits` hook (`trn_df_review` in `dual-forge-sdlc`)
only moves an item whose Combine branch has commits beyond its base branch. When an
item is sent back for rework, by `flow reject` or by a transition, Flow records the
branch's tip and refuses the next hand-in while the tip is still that commit:

- Any other tip passes, also after a rebase or force-push. Flow does not judge
  whether the new commits do the rework.
- Item updates cannot change the record. A successful hand-in clears it.
- If Combine cannot be reached while the item is sent back, the item still goes back.
  Flow logs a warning, and the next hand-in is only checked for commits beyond the
  base branch.
- If no new commit is needed, a Lead hands the item in with
  `--override-work-check --reason "..."`. Flow refuses this for the item's own worker.

### Review flags

After the hand-in check passes, Flow asks Combine what the branch changes since it
left its base branch, and flags changes to tests and CI config for the reviewer. A
flag never blocks the hand-in. It is a line in the hand-in notice:

```
⚠ changes tests/CI: 3 files, 1 test file deleted, 2 added lines skipping tests
```

The item keeps it in the field `review_flags`: the summary, the commit that was
checked, and up to 100 files, each with its `status`, its `kind` (`test`, `ci`, or
`other` for a file that only a pattern of your own matches), `deleted_test` and
`skip_lines`. `flow items get` shows the summary, and all of it with `--json`. Each
hand-in replaces the field, or removes it when there is nothing to flag.

`review_flags` in the instance's `runtime` config is the list of path patterns:

```json
{"review_flags": ["*_test.*", "tests/**", ".github/workflows/**", "Jenkinsfile"]}
```

- Your list replaces the defaults: `*_test.*`, `*.test.*`, `*.spec.*`, `test/**`,
  `tests/**`, `**/testdata/**`, `.github/workflows/**`, `.gitlab-ci.yml`, `mise.toml`,
  `.mise/**`, `Makefile` and `.golangci.*`. `[]` turns the flags off.
- A pattern without a slash matches the file name in any directory. Others match from
  the repository's root; `**` stands for any number of directories.
- Added lines that skip tests are flagged in every file: `t.Skip(`, `xit(`,
  `@pytest.mark.skip` and `#[ignore]`. `.skip(` only counts in test files.
- A test file renamed to something that is not a test counts as deleted.
- In a large diff Combine can leave out lines or files. The flag then says how many
  were only checked by path, or not at all.
- If Combine does not answer within 10 seconds, the flag says `not checked`.

### Hand-in notices

When an item is handed in for review (any transition with the `require_commits`
hook, whoever makes it), Flow posts one notice to the project's Sharkfin channel
and pings the Lead:

```
@flow-lead 📥 wi_1a2b3c4d (Add retry to uploads) is ready for review. Branch: feat/x.
```

Set `notify_channel` and `notify_mentions` (a handle or a list) in the instance's
`runtime` config, or as fields on a work item to override them there; `[]` pings
nobody. Without `notify_channel`, Flow uses the `chat` config's channel, then the
repository name, then the project name. In local mode set up from a seed, `general`
replaces the last two. Without `notify_mentions`, the notice is
posted without a ping. GitHub events and workers do not have to be enabled.

Posting never delays or fails the hand-in. Flow tries three times, then logs a
warning and records `hand_in_notice_failed` in the audit log.

#### Hand-in reports

Workers send their final report with the hand-in transition, so it is one
message and cannot be lost when the worker stops:

```
flow items transition <item-id> --transition trn_df_review --report-file report.md
```

`--report <text>` and `--report-file <path|->` (stdin) set `report` (Markdown, at
most 16 KiB; longer is refused with 422) on `POST /v1/items/{id}/transition` and
the MCP `transition_work_item` tool. Without either flag, `flow items transition`
reads the file named by `FLOW_REPORT_FILE` (for worker runners): a missing or
empty file is skipped with one warning on stderr and the transition still goes
through, and a file over 16 KiB is refused like the flag. MCP has no such
fallback. Any transition may carry one. Flow redacts
known secret shapes (the same ones as worker traces: `sfk_`, `flk_`, `ghp_`,
`github_pat_`, `sk-ant-`, `sk-`, `AKIA`, PEM private keys, JWTs, bearer values)
before storing it with the transition, never logs it, and returns it in the
item's history (REST, MCP, `flow items history`, the web UI timeline). Only a
hand-in's notice shows it, under the usual text and cut at about 3,000 characters
with a pointer to the full report on the item. `/ui/health` lists `report` in
`metadata.capabilities`, so clients can check once whether to send it.

### Nexus jobs

A transition can run a Nexus job (a build, say) and move the item on when it ends. Nexus pushes the job's events
to Flow as [Standard Webhooks](https://www.standardwebhooks.com); Flow never polls.

`flow skills show flow-nexus-jobs` is a guide with a complete example: template, instance, rule, retries.
`flow skills show flow-web-bundles` is one for building a web app bundle and releasing it after an approval.

```json
{"adapter_type": "nexus", "action": "submit_job", "transition_id": "trn_build",
 "config": {"job": {"build": {"profile": "go-release", "repo": "app", "ref": "{{field.combine_branch}}"}},
            "on_success": "build_passed", "on_failure": "build_failed"}}
```

- `job` is the Nexus job document. Flow sets its `id` to `flow-<item>-<n>` (`n` counts the item's jobs) and the
  labels `flow.item` and `flow.instance`. String values may use `{{item.id}}`, `{{item.instance_id}}` and
  `{{field.NAME}}`. The named field must be a string: an empty or blank one is passed on as it is, but with a missing,
  null or non-string one the job is not submitted. An instance's `nexus` integration config may give `owner` (used
  when the document has none) and `job` defaults that the hook's document overrides key by key.
- **Owner of a job with an `output_sink`:** Nexus trusts the owner Flow names, and the service that takes the upload
  checks that owner's rights. So Flow always sets `owner` itself and ignores what the job document, the instance config
  and the item's fields say. It is `user:<OIDC subject>` or `agent:<principal ID>` of whoever caused the build: the
  authenticated caller of the transition, the approver whose approval took it, or, when the item only follows its pull
  request's merge event, who merged that commit through Flow (`merge_pr`). Flow records that principal with the
  transition (`principal_kind`, `principal` in the history); no client can change it. Without a person or agent the job
  is not submitted, with the reason in `last_hook_error` and the audit log: rules, schedules, chained jobs, pull
  requests merged outside Flow, answered gate cards, services, and people of an additional OIDC issuer. The owner is in
  the audit events as `owner` and `owner_kind`, not on the item.
- **The job's Hive project** decides who may read the job in Nexus. Flow sets `hive_project_id` itself, from its record of
  the Hive project that the instance's project was provisioned for, else from `--nexus-hive-projects`. A job document or
  config that names it is refused, and so is an `output_sink.project_id` of another project. If the project has no known
  Hive project, or it can't be looked up, the job is not submitted. The project stays with the job when the instance
  moves; a retry with `flow items sync` checks it again. Instances without a project submit jobs without one, and nobody
  can read the details of those jobs through Flow.
- The job is submitted after the transition commits; the item waits in the transition's target step.
  `on_success` (job `done`) and `on_failure` (`failed` or `cancelled`) name transitions by key; one is taken only
  while the item still waits there. A refused submit or transition is recorded in `last_hook_error` and the audit
  log (`nexus_job_submit_failed`, `nexus_transition_skipped`). A job that could not be submitted also gets one notice
  in the item's notify channel, pinging `notify_mentions`; the item stays where it waits (not `on_failure`), so that
  `flow items sync` can submit the same job again.
- The item's fields show `nexus_job_id` and `nexus_job_state`, and the job is linked (`nexus_job`, without a URL). Whoever
  may read the item sees no more than that: see "Reading a job" below for errors, logs and artifacts.
- With an `artifacts` policy (below), Flow copies the artifacts to the item's notify channel (see Hand-in notices; never the
  worker), streaming each one and checking its sha256: files within Sharkfin's upload limit
  (`GET /api/v1/media/config`) that are text, images, JSON or PDF are attached; of the others the message
  gives only the number. Without a policy nothing is copied or posted. Everybody in the channel can read what is attached,
  so a policy publishes those files. When the job ends, Flow posts the outcome with the item ID and the job ID, pinging
  `notify_mentions`.
- `artifacts` (in the hook's config, or as a default for every hook in the instance's `nexus` config; the hook's
  replaces the instance's) says which artifacts are attached, also binaries such as an APK:

  ```json
  "artifacts": {"attach": ["*.apk", "dist/*.aab"], "allow_types": ["application/pdf", "image/*"],
                "max_bytes": 52428800, "include_defaults": true}
  ```

  `attach` are globs (`path.Match`; one with a `/` matches the full name, others the base name) whose artifacts are
  attached whatever their type. `allow_types` are media types (exact or `type/*`) attached by their sniffed type,
  where a zip or unknown binary takes the type of its extension (`.apk` is
  `application/vnd.android.package-archive`, which Flow also gives Sharkfin). `max_bytes` lowers Sharkfin's upload
  limit. `include_defaults` keeps the default types (text, images, JSON, PDF) too; it defaults to true only when
  neither `attach` nor `allow_types` is given. With only `attach` globs, other artifacts are not even downloaded.
  The policy is kept with the job when it is submitted; an invalid one fails the submit (`last_hook_error`).
  `"attach_to_work_item": true` also stores the artifacts the policy takes as attachments of the work item
  (`source: nexus`, see Attachments and comments), from the same download as the Sharkfin upload, so they play
  from Flow's `/media` URLs; the notice marks them `(on the work item)`. A settle that runs again does not attach
  them twice.
- `flow items sync <item>` reads the item's jobs from Nexus once, submits a job that failed to submit again under
  the same ID, and handles any ended job as its events would have.

A hook's config may name another Nexus for its job with `"nexus_url": "https://broker.example"`, next to `job`; an
instance's `nexus` config may do so for its hooks that name none. The runtime settings must list the URL for the
item's project or instance (`scoped_nexus_jobs_urls`); otherwise the job is not submitted (`submit_failed`), also when it is a shared template's hook.
Saving an instance (or moving it to a project) whose own config names a URL listed only for others is refused with 403,
and a URL that is not listed at all with 422, in instances and hooks.

Flow records the URL with the job and reads its state, logs and artifacts from
there, also after the config or the instance's project has changed. If the daemon no longer lists the URL, these reads fail;
they never go to another Nexus.

##### Reading a job

`work_item:read` shows a job's ID, state, outcome and times, nothing else. Its error, build, log and artifacts need access
to the job itself:

| REST, below `/v1/items/{id}/jobs/{job_id}` | CLI | MCP |
|---|---|---|
| `/details` | `flow jobs details <job-id>` | `get_worker_job_details` |
| `/log?step=&tail=` | `flow jobs logs <job-id>` | `get_worker_job_log` |
| `/artifact?name=` | `flow jobs artifacts <job-id> -o DIR` | `get_worker_job_artifact_link` |

- Flow checks that the job belongs to the item, then asks Nexus on behalf of the caller (`POST /v1/delegated/jobs/...`), with
  the Hive project and the attempt it recorded for the job. Nexus decides, for every call. Flow's own access never counts,
  and Flow doesn't try another way when Nexus refuses, fails or lacks these routes.
- The caller must be a person who signed in directly, or an agent with its certificate or a key made for it. Outside
  accounts and restricted or project-bound credentials are refused.
- `/artifact` answers with a short-lived link (`name`, `sha256`, `bytes`, `url`, `expires_at`), not the file. The URL works
  like a password until it expires: don't log or store it. Ask again for a new one.
- A job that Nexus requeued, and jobs from before Flow recorded their project, can't be read this way.

##### Before you upgrade to this version

1. Upgrade every Nexus that takes jobs first: it must take and return `hive_project_id` and have the
   `/v1/delegated/jobs/` routes. Otherwise submits fail and nobody can read details.
2. Find the projects whose jobs would be refused, and list each in `--nexus-hive-projects` once you have checked which Hive
   project it is:

   ```sql
   SELECT i.id, i.project_id FROM workflow_instances i
   WHERE i.project_id <> '' AND NOT EXISTS
     (SELECT 1 FROM provisioned_resources r WHERE r.kind = 'project' AND r.id = i.project_id);
   ```

   Flow also logs these instances when it starts.
3. The upgrade removes `nexus_job_error`, `nexus_job_url`, `nexus_job_owner`, `nexus_artifacts` and `nexus_sink_receipt`
   from all items. Change rules and scripts that read them. Audit events from before keep their text.

##### Configuration

Configure Flow with:

| Flag | |
|---|---|
| `--nexus-hive-projects` | `<Flow project ID>=<Hive project ID>`, both `prj_...`; repeat the flag or separate entries with commas. The Hive projects of projects that were not provisioned from Hive. It decides who can read their jobs. A recorded Hive project always counts first. |
| `--nexus-jobs-url` | The Nexus scheduler API. Enables the hook. The first URL is the default Nexus, open to every project. To add another, repeat the flag or add a comma and write `<url>=<scope>`, where the scope is the ID of a project (`prj_...`) or an instance (`ins_...`); repeat `<url>=<scope>` for more of them. Only their job profiles and hooks can send jobs there, with `nexus_url`; no instance config widens this. The flag only sets the first value of the runtime settings. That first start fails when a further URL has no scope, or the first one has one. |
| `--nexus-jobs-token-file` | Flow's Nexus API key for every server that takes jobs (or `FLOW_NEXUS_JOBS_TOKEN`; default the `--nexus-token-file` key). It needs `build:submit`; reading jobs and artifacts needs `builds.serve_artifacts` on in Nexus. `--nexus-client-cert`, `--nexus-client-key` and `--nexus-ca-cert` apply. |
| `--nexus-webhook-id` | Flow's subscription (`wh_...`). With several Nexus nodes, one per node: repeat the flag or separate the IDs with commas. It only sets the first value of the runtime settings. |
| `--nexus-webhook-secret-file` | File with the `whsec_` secret of all subscriptions (or `FLOW_NEXUS_WEBHOOK_SECRET`). `wh_<id>=<path>` gives one subscription its own secret; repeat the flag or separate the entries with commas. Never logged. |
| `--nexus-webhook-tolerance` | How far `webhook-timestamp` may be off (default `5m`). |

An admin subscribes Flow in Nexus, on every node whose events Flow needs, owned by Flow's Nexus identity so that
Flow may ask for replays:

```sh
nexus admin webhooks add --url https://flow.example/v1/webhooks/nexus --label flow.item --owner <flow's subject> --secret-out flow-nexus.secret
```

`POST /v1/webhooks/nexus` needs no Flow credentials: it verifies the signature and timestamp, drops a `webhook-id`
it already has, and answers 2xx only once the event is stored. Without a subscription and secret it answers 503; a
`webhook-id` of a subscription not listed in `nexus_webhook_subscriptions` gets 422. When Flow starts, it logs its
subscriptions and asks Nexus once, for each of them, to replay the events after the last one it stored of it
(`POST /v1/admin/webhooks/{id}/replay?after=...`). It asks the servers that take jobs first, then the nodes in `nexus_urls`
that are approved for replays, until one has the subscription, always with the key of the job API, so that key
must be valid on each of them. If neither the replay nor Nexus's retries bring an event, `flow items sync` does.

#### Jobs of workers

A worker runs its builds and tests as Nexus build jobs through Flow (`flow jobs run`), so its VM can stay small. Flow
submits them with its own Nexus key; the worker needs no Nexus account.

```sh
flow jobs run 'go vet ./...' 'go test ./...'   # one job; waits, prints the end of the log, fails when the job does
flow jobs run --large --env GOFLAGS=-race 'go test ./...'
flow jobs run --profile web --detach 'pnpm install' 'pnpm test'; flow jobs wait <job-id>
flow jobs cancel <job-id>                       # one it started, e.g. after pushing a newer commit
flow jobs list | get <job-id> | details <job-id> | logs <job-id> | artifacts <job-id> -o DIR
```

- **Whose jobs:** only the item's current worker can run them: it signs in as one of the instance's `worker_identity`
  names, and its `FLOW_SPAWN_ATTEMPT_ID` must be the item's latest. It also needs `work_item:write`. Whoever may read
  the item sees the outcome of its jobs. Logs and artifacts need access to the job in Nexus, also for the worker that
  started it (see "Reading a job"); without it `flow jobs run` prints only the outcome.
- **What is built:** one pushed commit. HEAD must be the tip of the branch in Combine, or the call is refused.
  Uncommitted changes are never in a job; the command warns about them.
- **Commands** run in order in one shell, from the root of the checkout, and the job stops at the first that fails.
  Commands whose outputs are compared belong in one job.
- **Environment:** the job gets nothing of the worker's, only what the profile sets and `--env` gives. Nexus stores
  commands and variables with the job and shows them, so **they must not hold secrets**.
- These jobs never move the item, change its fields or post to chat. They share the item's job numbers
  (`flow-<item>-<n>`) and are audited like other jobs, with `worker_run: true`.
- **Repeating a request:** a request may carry an `idempotency_key` (at most 200 bytes). The same key with the same
  request on the same item returns the first one's job instead of starting another, and asks Nexus again for a job that
  it did not confirm. The same key with a different request is refused (409). `flow jobs run` makes a key for each run and
  tries up to 3 times when it gets no answer or a server error.
- **Cancelling:** the current worker can cancel a job that the same attempt started, so that it frees its place in Nexus.
  Nobody else can through Flow, also not a later attempt, and not for jobs from before Flow recorded the attempt. A
  pending job is cancelled at once. A running one may still show as running in the answer, and ends as `cancelled` once
  Nexus has stopped it. A job that has ended is returned as it is. Flow audits it as `nexus_job_cancel_requested`. If
  Flow's Nexus key has a `job_scope`, that must cover the job.
- REST: `POST` and `GET /v1/items/{id}/jobs`, `GET /v1/items/{id}/jobs/{job_id}` (`?wait_seconds=`, at most 50),
  `POST /v1/items/{id}/jobs/{job_id}/cancel?spawn_attempt_id=` without a body, and `/details`, `/log` and
  `/artifact?name=` below the job. MCP: `run_worker_job`, `cancel_worker_job`, `list_worker_jobs`, `get_worker_job`,
  `get_worker_job_details`, `get_worker_job_log`, `get_worker_job_artifact_link`.
  Bodies are `workfort.flow.v1` messages as ProtoJSON (`RunWorkerJobRequest`, `WorkerJob`, `ListWorkerJobsResponse`), so
  empty and `false` fields are left out; details are a `workfort.nexus.v1` `Job` and the log is text.

The instance's `runtime` config lists the Nexus build profiles its workers may use. The first is the default. An entry
is a name, or an object that also names the profile that is its larger size (`--large`). Without `job_profiles`, workers
can run no jobs.

```json
{"worker_identity": ["app-dev"], "job_profiles": [{"name": "app-test", "large": "app-test-xl"}, "app-web"]}
```

An object may also have a `nexus_url`: the Nexus that has the profile and its larger size, if it is not the default one.
The runtime settings must list it for the instance or its project (`scoped_nexus_jobs_urls`). Saving an instance with a URL listed only for others is refused with 403, and with one
that is not listed with 422. Running a job checks this again. A new instance has no ID to list yet: list its project, or
create it first and add the `nexus_url` once the settings list it.

```json
{"job_profiles": [{"name": "app-test", "large": "app-test-xl", "nexus_url": "https://broker.example"}, "app-web"]}
```

The profile, in Nexus, names the build image and its size, and must take the call's script. Flow sends the script as
standard base64 in the parameters `script1` to `script16`, 200 characters each (about 2400 bytes in all; put longer
ones in a script in the repository). So the profile declares all sixteen, each with the pattern
`^[A-Za-z0-9+/=]{0,200}$` and the default `""`, and one of its steps joins, decodes and runs them:

```json
["sh", "-c", "printf %s \"$1\" | base64 -d > /tmp/flow-job.sh && exec sh /tmp/flow-job.sh", "flow-job",
 "{script1}{script2}{script3}{script4}{script5}{script6}{script7}{script8}{script9}{script10}{script11}{script12}{script13}{script14}{script15}{script16}"]
```

Commands run with `sh`, unless that step runs the script with another shell. The log of a job that has printed nothing
yet is 404; it then follows a pool job by a few seconds.

### Schedules and agent wakes

Flow runs the heartbeats of all agents centrally. A schedule wakes one agent (canonical Hive agent ID) on a 5-field
UTC cron expression, an interval (at least `1s`) or once at `run_at`: exactly one of them. Each firing queues an
`AgentWake` (`workfort.flow.v1`, reason `schedule`, the schedule's prompt as the turn text). The same queue takes
wakes of other sources, such as waiting work (reason `work`), mentions (reason `mention`, without a prompt) or
`POST /v1/wakes` (reason `manual`).

**Waiting work.** Flow wakes an agent when an item is assigned to it, and an instance's lead when an item enters a gate
or the step a hand-in leads to (Local Review). The wake's `context` has `event` (`assigned` or `review`),
`work_item_id`, `instance_id` and `step_id`. Set the lead, a Hive agent ID, with
`flow instances update <instance> --lead <agent>`, `lead` in REST and MCP `create_instance`, or `lead:` in a config
file; changing it takes `instance:write`. An instance with such steps and no lead has a warning in
`flow instances get`, and Flow logs it once. Nobody is woken for their own actions, by outside accounts, or while
switched off in Hive; people and an instance's `worker_identity` are not woken for assignments. A `review` wake that
still waits in Flow is dropped once its item has left the step. A runner that took the wake may hold it behind the
agent's current turn, so the prompt also names the step and says to skip the review if the item is no longer there.

**Sleeping agents.** When a wake is queued and the agent has no open wake stream, Flow asks Hive (the container engine
in local mode) to start it, once for the wakes waiting; the agent's runner then replays them. A held agent, missing
capacity and errors are tried again with backoff while a wake waits; `not_wakeable` and `disabled` are not.
The `wake_controller` [runtime setting](#runtime-settings) turns this on and off, and a negative `--schedule-tick-interval` turns off the retries.

**Messages in Sharkfin.** While an agent is offline, Flow starts it when someone mentions it, and also when a person
posts, without a mention, in a channel that it opted into in Sharkfin (`sharkfin wake-channel`, or `Wake agents` in the
channel's header). Flow has no setting of its own for this. One message starts an agent at most once. Posts of agents
don't start it, and such a post never starts a worker, that is an identity in any instance's `worker_identity` or
`routing_agent`. Flow passes no text on: the agent reads the message from Sharkfin.

For a post without a mention, Flow makes sure right before the start that it wakes the right agent. If one of these
checks says no or gets no answer, nobody is started, and the log says why. Mentions don't need them.

- **In Hive:** the username belongs to exactly one entry of the principal directory, which is an active agent with a wake
  spec or an existing VM (`nexus_vm_id` in `GET /v1/agents/{id}`). In local mode an existing container will do too, and
  without Hive it is all that counts. Flow asks Hive each time and never uses an older copy.
- **In Sharkfin:** the post may still wake this agent (`POST /api/v1/wake/check-target`). A Sharkfin without this call
  wakes agents only on mentions.

**Refused wakes.** Flow stores a wake (from a mention or for waiting work) that found no capacity or failed, and tries
it again by itself, also after a restart, until the agent starts, is held or cannot be woken, or `--wake-max-age`
(default `2h`) has passed since it was last asked for. The wake of a post without a mention is not stored: Flow says so in
the channel, and the next message tries again.

- **No capacity:** agents go before workers. While such a wake waits, no queued or new worker starts on any node (Hive
  does not say where an agent runs), and Flow tries the wake whenever a worker ends and before each pass of the worker
  queue. This lasts at most `--wake-max-hold` (default `15m`) in all, however many agents wait; then workers start
  again and Flow keeps trying the wakes. Agents refused after that hold no workers back until those wakes are settled.
  `flow items worker inspect` says `waiting for agent wake of <agent>`.
- **Other failures** are tried again with backoff and hold nobody back.
- **No longer needed:** a wake that no message asked for is dropped once the agent has no unacknowledged wake left or is
  switched off in Hive.
- **In chat:** the message gets ⏳, and its channel one notice when the wake is first refused and one when the wait
  ends; also one when workers start again. Notices about a wake that no message asked for go to the default notify
  channel, if there is one, and only when workers start again or Flow gives up. A notice that cannot be posted is
  logged as a warning.
- **Monitoring:** `flow_pending_agent_wakes` in `/metrics` and `metadata.pending_agent_wakes` in `/ui/health`.

| Endpoint | |
| --- | --- |
| `POST /v1/schedules` | Create (201). `agent_id` defaults to the caller. |
| `GET /v1/schedules` | List; filters `agent_id`, `project_id`, `instance_id`, `name`, `enabled`. |
| `GET`, `PATCH`, `DELETE /v1/schedules/{id}` | `PATCH` works out `next_run_at` again; giving any of `cron_expr`, `interval` and `run_at` replaces the timing. `DELETE` answers 204. |
| `GET /v1/instances/{id}/events` | Hints about an instance's items as server-sent events; see [Instance events](#instance-events). |
| `GET /v1/agents/me/wakes/stream` | The caller's wakes as server-sent events (also `/v1/agents/{agent_id}/wakes/stream` and `/v1/wakes/stream?agent_id=`). |
| `POST /v1/wakes/{wake_id}/ack` | Acknowledge a wake (204, idempotent). |
| `POST /v1/wakes` | Wake an agent now. Another agent than the caller takes `agent:wake`. |
| `POST /v1/resource-share-events` | Tell an agent that a resource was shared with it or taken back; see [Resource shares](#resource-shares). |

A stream first replays the agent's unacknowledged wakes after `Last-Event-ID` (or `?last_event_id=`; all of them
without one), then sends new ones as they are queued, and a `: keepalive` comment while idle. Each frame is
`id: <wake_id>`, `event: agent.wake` and a `data:` line holding the Standard Webhooks body
(`wire.MarshalStandardWebhook("agent.wake", ...)`), so one decoder reads frames and webhooks.

While a wake of a schedule waits, a new firing replaces it, so an agent that was away finds one wake. Wakes expire
after `--wake-ttl` (default 24h) and are then deleted. A one-shot disables itself once it fired. When Hive is
configured, Flow reads the agent's switch first: an agent switched off is not woken (the run is skipped), and one in
the middle of a switch (draining, stopping, updating, ...) is woken once the switch settled.

A schedule whose `target` is an http(s) URL also sends a signed `schedule.fired` Standard Webhook there on every
firing, with the secret of `--schedule-webhook-secret-file` (or `FLOW_SCHEDULE_WEBHOOK_SECRET`); without a secret
such targets are refused. Other flags: `--schedule-tick-interval` (default 2s, negative disables firing) and
`--wake-keepalive` (default 25s).

Callers manage their own schedules and wakes without a capability, as long as the schedule names no project or
instance and has no webhook target. Anything else takes `schedule:read` or `schedule:write` (or `agent:schedule`) on
the schedule's project, `*` for wakes and streams of other agents. Schedules that create work items or are bound to one
also take `work_item:write` on the project of the target instance or item.

`agent:wake` allows waking any other agent with `POST /v1/wakes`, and nothing else: no access to other agents' schedules,
and no reading or acknowledging of their wakes. `schedule:write` and `agent:schedule` on `*` still allow it too. Only a
rule for all projects gives `agent:wake`. It is [privileged](#what--gives-and-privileged-capabilities), because the text
of a wake tells an agent what to do.

```json
{"project": "*", "principals": ["group:machine-admins"], "capabilities": ["agent:wake"]}
```

Without `schedule:write`, callers can also create, change and delete their own schedules that create work items
(`work_item`), with `work_item:write` on the target instance's project and `instance:write` on it and on the projects of
the schedule's `instance_id` and `project_id`. The schedule must run on `cron_expr`, `run_at` or an `interval` of at
least 1 minute, and have no webhook target and no `work_item_id`; no instance it names may be protected, unless the
caller has `policy:operate`. A change is checked against the schedule before and after it. The items get the same
`requester` as items that the caller creates directly.

Outside accounts (see [Sign-in issuers and names](#sign-in-issuers-and-names)) cannot create or change schedules or
create wakes.

### Resource shares

The service that owns a live resource (a browser, a device, a printer) reports with `POST /v1/resource-share-events` that
it shared the resource with an agent, or took it back. Flow turns that into a private wake for this one agent (reason
`resource_share`). It uses no chat. Body and answer are Proto's `workfort.flow.v1.CreateResourceShareEventRequest` and
`CreateResourceShareEventResponse`.

```json
{"action": "shared", "resource_kind": "browser", "resource_id": "rdev_0a1b2c3d", "recipient_agent_id": "agt_1",
 "sharer": "sam", "scope": "session", "version": "grant-7", "expires_at": "2027-01-02T12:00:00Z"}
```

- **Who may call:** a service that signs in with a client certificate or an API key under its own name, and that has
  `wake:resource_share` in a rule for all projects. Each service only reports the kinds that it owns: `service-nexus`
  `browser`, `adb` and `serial`, `service-replicator` `printer`. Anything else is a 403, whatever the policy says.
- **Fields:** Flow writes the text of the notice itself. All values are short tokens without spaces; `resource_id` takes
  only letters, digits, `-` and `_`, so it can't be an address or a URL. `sharer` may only be left out of a revocation, and
  `scope` always. Unknown fields, such as a `prompt`, and a `recipient_agent_id` that isn't the canonical ID of an agent in
  Hive are refused with 400. While Hive can't be read, a share gets a 503 and can be sent again.
- **Once per grant:** a second event with the same source, `resource_id`, `recipient_agent_id` and `version` answers
  `coalesced`. Flow remembers a grant for 90 days after its last event. Sharing again after a revocation needs a new
  `version`.
- **Revocation:** `revoked` cancels the `shared` notice of the same `version` that the agent hasn't acknowledged, and a
  `shared` event that comes later is `suppressed`. Only an agent with an open wake stream is told.
- **`online_only`:** nothing is queued for an agent without an open wake stream (`ignored_offline`), and the agent is never
  started. Every revocation counts as `online_only`.
- **Workers:** an identity that ephemeral workers run as is never told or started (`suppressed`). Neither is an agent
  that is switched off in Hive, nor one whose access has already ended.

| `status` | |
| --- | --- |
| `delivered` | The agent has an open wake stream and gets the notice. `wake_id` is set. |
| `queued` | The notice waits, and the agent is being started. `wake_id` is set. |
| `coalesced`, `suppressed`, `ignored_offline` | No new notice; see above. |

With several Flow processes behind one address, each only knows the wake streams that are open on itself.

```json
{"project": "*", "principals": ["service-nexus"], "capabilities": ["wake:resource_share"]}
```

### Instance events

`GET /v1/instances/{id}/events` (`work_item:read` on the instance) streams server-sent events about the instance's
items, so that a service that waits for a decision, or a page that shows a discussion, needs no polling:

```
: connected

event: gate.approved
data: {"item_id":"wi_1a2b3c4d","event":"gate.approved"}
```

- `event` is `gate.approved` or `gate.rejected` for each recorded decision, and `item.entered_step` for each step
  change, also when the item was closed. `comment.created`, `comment.updated`, `comment.deleted`,
  `attachment.created` and `attachment.deleted` tell of an item's discussion and files; a comment is also updated when
  its Chat notice was posted. Ignore events you don't know. The body is Proto's `workfort.flow.v1.InstanceItemEvent`.
- Events are hints: they carry no state, are not stored and are not replayed. Act on what `GET /v1/items/{id}` and
  `GET /v1/items/{id}/approvals` answer. After every connect, once `: connected` arrived, read the open items again.
- Flow ends the stream when the client falls behind, loses `work_item:read` or Flow stops. Connect again.
- Each Flow process streams the changes made through itself. With several behind one address, also read the items now
  and then.

### Guard expressions

Transition conditions are expressed in [CEL (Common Expression Language)](https://cel.dev/), a non-Turing-complete expression language used by Kubernetes and Google Cloud IAM:

```
assignee.role_id == "reviewer" && item.fields.tests_passing == true
```

### Titles and tags

Item and PR titles are plain sentences: no commit prefixes (`fix(acp):`), no notes in brackets, no dates. The
commit form goes in commit messages, labels go in tags, and dates in the `due_at` field.

```sh
flow items create <instance> --title "Explain sign-in errors" --tag docs --tag security
flow items update <item> --tag ga --untag security   # --set-tags a,b replaces all tags
flow items list <instance> --tag docs --tag ga       # items that have all of these tags
flow instances get <instance>                        # the tags in use, with counts
```

A tag is 1 to 32 letters, digits or hyphens and doesn't start with a hyphen. Flow trims and lowercases tags, drops
duplicates, and refuses anything else, or more than 10 per item, with 422.

- **REST:** items have `tags` (left out when empty). `POST /v1/instances/{id}/items` takes `tags`; `PATCH /v1/items/{id}`
  takes `add_tags` and `remove_tags`, or `tags` to replace them all. `GET /v1/instances/{id}/items` and `GET /v1/items`
  filter with `tag`; several (`tag=docs&tag=ga` or `tag=docs,ga`) mean all of them. The rows of `GET /v1/items` don't
  show the tags. `GET /v1/instances/{id}` has `tag_counts`, over all of the instance's items, also closed ones.
- **MCP:** `tags`, `add_tags` and `remove_tags` on `create_work_item` and `update_work_item`, a `tags` filter on
  `list_work_items` and `search_work_items`, and `tag_counts` in `get_instance_status`.
- **Audit log:** each edit of an item through REST, the CLI or MCP adds one `work_item_updated` event with the actor and
  `changed`, the names of what changed. `fields` names the changed field keys. When tags changed, `tags` has the new
  ones, and `tags_added` and `tags_removed` the difference. Other values are not logged. As for every event, `GET
  /v1/audit` shows the actor and time but not these details; they are only stored.
- **Squash merges:** with `merge_method` `squash`, the merge commit title is `<type>: <PR title> (#<number>)`. The type is
  the item's one tag among `feat`, `fix`, `test`, `docs`, `chore`, `refactor`, `perf`, `ci` and `build`. Without exactly
  one, a PR title already in commit form (not a breaking one, `feat!:`) is kept; otherwise the hand-in and the merge are
  refused with 422. The PR title itself never changes.

### Dependencies

An item that waits for other items has a `blocked_by` link to each of them:

```sh
flow items create <instance> --title "Use the new API" --depends-on wi_1,wi_2
flow items update <item> --depends-on wi_3 --no-depends-on wi_1
flow items get <item>   # Depends on: wi_2 (title, step)
```

REST (`POST /v1/instances/{id}/items`, `PATCH /v1/items/{id}`) and MCP take the arrays `depends_on` and, for an update,
`remove_depends_on`. An update adds to the dependencies the item has. The links are saved with the item or not at all, so
auto-start never sees a new item without them. Unknown items, the item itself and cycles are refused (422). It needs
`work_item:read` on the items named.

`depends_on` is not a field: inside `fields` or `fields_patch` Flow turns it into the same links, does not store the key
and answers with a warning. To convert keys stored by older versions, run this once on the database; it only prints what
it would do until you add `--apply`:

```sh
flow admin convert-depends-on --db <dsn>
```

IDs that don't exist are skipped and listed. An item keeps its key when the key names no item or a link is refused. Look
at the steps it prints: with `"auto_start": "unblocked"`, an item whose blockers are all done may start at the next
daemon start.

#### Required approvals

Some dependencies need an approval, not just a finished blocker:

- the blocker's template has a gate that says who approves: `human_only`, `allowed_approvers`, `approver_role_id` or
  `required_approvers` above 1. Every `blocked_by` link to such an item is a required approval;
- the link was made as one. Flow saves it as `blocked_by` with `required_approval: true`. The blocker's template needs a
  gate (422 otherwise):

```sh
flow items link <item> --adapter flow --type required_approval --external-id <blocker>
```

Such a blocker counts only when it ended through its gate's approval, by enough approvers the gate still accepts, and is
still what they approved. Closed without publishing, rejected, missing or edited since, it still blocks. Until it counts,
the waiting item gets no worker (auto-start, restart, resume and queued starts), takes no transition forward, and
publishes and merges nothing. It can still be sent back or closed. Flow audits a withheld worker as
`worker_skipped_for_approval`.

Removing the link of an open required approval, from either item, takes someone who may decide at the blocker's gate
(403 otherwise). It takes a person who signed in themselves if the gate needs several approvers, or if no such gate or
blocker is left. Flow audits it as `required_approval_removed`; the blocker is not approved by it.

## MCP tools

| Tool | Description |
|------|-------------|
| `list_templates` | List available workflow templates |
| `get_template` | Get template details |
| `create_instance` | Start a workflow from a template |
| `update_instance` | Move an instance to another team or project |
| `list_instances` | List active workflow instances |
| `create_work_item` | Add a work item to an instance; `depends_on` lists the items it waits for |
| `update_work_item` | Change a work item's title, description, priority or fields, and add or remove dependencies (`depends_on`, `remove_depends_on`) |
| `list_work_items` | List work items with filters |
| `get_work_item` | Get work item details and history |
| `transition_work_item` | Move a work item to the next step |
| `approve_work_item` | Approve at a gate step, or with `commit` a new commit on the open GitHub PR |
| `reject_work_item` | Reject at a gate step |
| `update_work_item_pr` | Push the item's public title and body to its linked open GitHub PR |
| `close_work_item_pr` | Comment on the linked GitHub PR and close it without merging |
| `assign_work_item` | Assign an agent to a work item |
| `get_instance_status` | Dashboard view of an instance |
| `list_my_work_items` | The caller's assigned items; with `agent_id`, another agent's, limited to projects where the caller has `work_item:read` |
| `get_my_project` | The project the caller is claimed for, and its vocabulary; with `agent_id`, another agent's, if the caller has `project:read` on that project |
| `search_work_items` | Search work items across projects with the `GET /v1/items` filters (`needs_my_action` is the caller's inbox) |
| `get_runtime_settings`, `update_runtime_settings` | Read or change the [runtime settings](#runtime-settings) |
| `get_my_preferences` | The caller's preferences (`GET /v1/me/preferences`), such as the action badge's due window and which notices tag them |
| `comment_work_item` | Comment on a work item; by default a compact notice wakes an assigned agent and the `@handles` in the body in Sharkfin |
| `list_work_item_comments` | List a work item's discussion, oldest first |
| `get_work_item_attachment` | An attachment's metadata with its signed `download_url` and `url`, relative to Flow's base URL |
| `create_hold`, `get_hold`, `active_hold`, `release_hold` | The hold API below (`POST /v1/holds` and friends), with the same permissions |

## Approved commits

Flow only merges the commit a Lead approved. Approving the publish gate approves
the published commit. If commits are pushed to the PR after that, the merge
transition is refused and the error lists them with the command to run. Review
the new head, then approve it and retry the merge:

```sh
flow approve <item-id> --commit <full-sha>
```

The command fails if `<full-sha>` is not the PR's current head, and is refused
for the item's own worker. The item keeps its step and nothing is pushed. The
item's `approved_commit` shows what is approved; item updates cannot change it.
REST: `POST /v1/items/{id}/approve` with `{"commit":"<full-sha>"}`.

A PR merged outside Flow still closes its item. If its head was not the approved
commit, Flow records `forge_unapproved_merge` in the audit log and, for instances
with GitHub events on, warns the Lead once in the project channel.

## Gate cards

A gate card is a Sharkfin question card whose answer approves or rejects a work
item at a gate step, so a human can decide from chat:

```sh
flow items gate-card <item-id> --for kaz \
  --option approve@publish:"Publish now" --option reject:"Send back" --attachment att_...
flow items gate-cards <item-id>   # the item's cards, newest first
```

The card names the item (title, instance, ID and a link to it) and shows three steps: the one before the gate, the gate,
and the one an approval leads to. Without options it has Approve and Send back. The person may add a note to an
approval and must add one to a rejection; it becomes the comment of the decision. While such a card is open, a
rejection in Flow without a comment is refused too (`400`).

`allow_other` (`--other reject`) adds a free-text answer, which is not a note. Free text never approves: on its own it
rejects or does nothing (`other_action: approve` is refused), and with an approval it rejects if `other_action` is
`reject`, else changes nothing.

REST: `POST /v1/items/{id}/gate-card` and `GET /v1/items/{id}/gate-cards`; the
`gate_card` rule action posts one automatically (say on `item.entered_step`).
With `allow_other` and no options the card has a single Approve option and a free-text answer
that rejects, the text becoming the comment. A new card supersedes the item's
open cards at that step; Flow also withdraws those in Sharkfin, with a summary that
links to the new card. If Sharkfin fails, the new card stays posted and its
`gate_card_posted` audit event has the `chat_error`.

The answer mentions whoever posted the card. `reply_to` (`--reply-to`, repeatable, at most 10) names other handles
instead. If the poster has no chat handle, as for a `gate_card` rule action, the answer mentions the instance's Lead.

A card shows up to 10 attachments, those of its options included, from:

- `attachment_ids` (`--attachment`): Sharkfin attachments that the caller may read
  (see [Copying Sharkfin attachments](#copying-sharkfin-attachments)). Flow uploads a
  copy, so it posts only attachments it owns. Not in a `gate_card` rule action.
- `item_attachment_ids` (`--item-attachment`): attachments of the same work item
  (see [Attachments and comments](#attachments-and-comments)), or `latest_video`
  for its newest video. Flow streams them from its media store to Sharkfin. An
  attachment of another item, a missing file or an item without a video is
  refused (`400`), one above Sharkfin's upload limit too (`413`); no card is
  posted then.
- an option's `attachment_id` (`--option-attachment A=att_...`): a picture or video
  shown with that option. It is an attachment of the same work item, or
  `latest_video`, which needs no Sharkfin sign-in, so agents can use it; any other
  ID is a Sharkfin attachment, copied like `attachment_ids`, with the same check.

The first video, `attachment_ids` before `item_attachment_ids`, is shown inside the
card, above the options. Without a video it is the first picture (not SVG). The other
pictures are shown small below it. If Sharkfin
refuses a file inside the card, Flow posts the card with all its files below it.

```sh
flow items attach <item-id> ./cut.mp4
flow items gate-card <item-id> --for kaz --item-attachment latest_video
# One picture of the item per option:
flow items gate-card <item-id> --option approve:"Layout A" --option approve:"Layout B" \
  --option-attachment A=att_... --option-attachment B=att_...
```

If Sharkfin refuses Flow itself, say because its identity may not post in the channel, or fails, the call answers `502`
with the channel and Sharkfin's reason; no card is posted then.

Sharkfin delivers the answer (`a2ui.responded`) to `POST /v1/webhooks/sharkfin`
(needs [`webhook:receive:sharkfin`](#webhook-permissions)). Flow applies it as the responder's approval or rejection:
the gate's guards, approver role and self-approval checks apply to the
responder, so a card does not let an agent past a gate whose transitions keep it
out. While a policy is active, a card counts only answers from people and
agents whose handle holds `work_item:write` on the item's project; others are refused with
reason `no_grant`. `for` only narrows who may answer; it grants nothing. The handle is compared exactly as Sharkfin sends it (without `@`), and with a
person's subject from Hive's directory. Groups of their sign-in token are unknown there: only groups of
the policy count. So name the people in the policy. A gate with an `approver_role_id` therefore refuses a person's
answer: they decide in Flow. Answers from handles outside the card's `for`, answers to superseded or
resolved cards, and answers after the item left the step change nothing; refused
answers are audited as `gate_card_denied`, applied ones as `gate_card_resolved`.
Flow registers its Sharkfin webhook once: it reuses an active one with the same
URL after a restart. When Flow starts, it then deletes the other webhooks of its own Sharkfin
identity whose path is `/v1/webhooks/sharkfin`, on any host, and logs each one, so an old address
doesn't keep failing after `webhook-base-url` changes. Webhooks with other paths are left alone.
Flow daemons that share a Sharkfin server therefore each need their own Sharkfin identity.
It registers it with `format: "proto"` (Sharkfin v0.134.0 and
later), so `a2ui.responded` and `message.posted` arrive as Standard Webhooks with
`workfort.sharkfin.v1` data; events without a Proto type keep Sharkfin's own JSON.
A kept webhook in the `legacy` format is switched to `proto` when Flow starts, with
the same ID and secret. If Sharkfin refuses, or is older, the webhook stays `legacy`:
Flow reads both formats.

A gate decided in Flow itself (approved, rejected or transitioned out, by REST,
MCP, the CLI or a rule) closes the item's open cards at that step: Flow calls
Sharkfin's `POST /api/v1/channels/{channel}/messages/{seq}/a2ui-resolve` with a
summary, the decider as `resolved_by`, the matching option as `choices`,
`silent: true`, `source: "flow"` and the outcome: what was done ("approved", "sent back" or "moved"), where the work
went and the new steps (a card Sharkfin already resolved, 409, is
fine), marks the card resolved and audits `gate_card_resolved` with
`source: flow`; the item's notification stream dismisses as for any step change.
After an answer given in Sharkfin moved the item, Flow sends the same outcome to
`POST /api/v1/messages/{id}/a2ui-outcome` for that answer. It sends none when the item did not move: the answer was
stale or refused, more approvals are needed, or the move failed.
Flow ignores `a2ui.responded` webhooks with `source: "flow"`, the echo of its own
resolutions. `GET /v1/items/{id}` shows the item's linked Sharkfin message as
`sharkfin` (`channel`, `seq`, `url` `/chat?channel=<channel>&seq=<seq>`, `source`):
the `sharkfin_channel`/`sharkfin_seq` fields, else its newest open gate card,
else its newest gate card.

Approvals and rejections show the approver to guards as `actor.agent_id` (the
authenticated caller, else `agent_id`). An approval or rejection a transition
guard denies is refused (422) and not recorded. `flow approve --transition <key>`
picks the gate's approval transition to take.

`GET /v1/items/{id}/gate` (`work_item:read`) tells the caller whether they may
approve (`can_approve`) or reject (`can_reject`) the item at its current gate,
with the same checks as the two POSTs. A false field is left out, so an item that
is not at a gate answers `{}`. It names no other approver and reserves nothing:
every approval is still checked on its own. The body is Proto's
`workfort.flow.v1.ItemGate`. `flow items gate <item>` prints it.

#### Approving one exact action

A gate step's `approval.subject` ties its approvals to one exact action. Flow
works the action out when an item enters the gate and saves it in the same
transaction as the move; editing the item later does not change it. If it cannot
be worked out, the item does not enter the gate and the error (422) says why.

`GET /v1/items/{id}/gate` returns it as `subject`: `kind`, an immutable `ref`,
the `details` to show an approver, and `digest`, a SHA-256 over the whole action
(so the same bytes for another destination have another digest). An approval must
send that `digest` as `subject_digest` (`flow approve <item> --subject-digest`,
MCP `approve_work_item`); a missing or different one is refused with 409. Every
entry into the gate saves a new subject, and earlier approvals do not count for
it. Approvals keep the digest and who approved (`approver_kind`,
`approver_principal`). Rejecting needs no digest.

A gate card there shows the subject and its digest (for `work_item_content` only the
question), and its answer approves only that subject. At a `work_item_content` gate, an edit of the description or
attachments withdraws the item's open card, in Flow (`superseded`) and in Sharkfin, audited as `gate_card_withdrawn`.
Flow then says in the card's channel that a new card is needed, and mentions the item's `requester` (else the
instance's Lead) and the instance's `notify_mentions`. If someone's answer arrives for a card whose subject no longer
holds, it changes nothing, is audited as `gate_card_denied`, and Flow tells them so in the channel.
Gates of kind `ceremony` and gates with `require_signature` take no cards.

`"subject": {"kind": "work_item_content"}` approves the item's description and
attachments as they are. It takes no other setting. An edit at the gate saves the
new content as the subject, and earlier approvals stop counting. An edit after the
approval sends the item back to the gate's rejection step (to the gate itself if it
has none), audited as `gate_approval_invalidated`; items that need its approval wait
again. Other subjects stay as saved while the item waits at the gate; an edit after the
approval of the fields they are made from sends the item back in the same way.

#### Who may approve

Two settings in a gate step's `approval` say who decides there. They need
`required_approvers` of at least 1:

```json
{"mode": "any", "required_approvers": 2, "human_only": true, "allowed_approvers": ["ann", "bea"], "rejection_step_id": "..."}
```

- `human_only`: only people who signed in themselves. API keys, service tokens, client certificates and agents are
  refused (403), whatever they are granted: `policy:operate`, `super_admin` and the bootstrap key don't help. From a gate
  card, the answer must come from a person in Hive's directory.
- `allowed_approvers`: only these principals or usernames, ignoring case. A name that Flow can't verify, or that two
  principals share, is refused.

`required_approvers` counts different people or agents: the same one twice, or by ID and by name, is one. Only decisions
of the current visit to the gate count. Without Hive, only people whose sign-in token has the group named in
`approver_role_id` pass a gate with that setting; Flow can't check the role of anyone else. A merged PR doesn't close an item at a gate with one of these settings or with several approvers.

Weakening such a gate in its template takes a person who signed in themselves (403 otherwise): for example dropping a
setting, adding an approver, needing fewer, or adding a way around the gate.

The web UI shows the subject on the item page and in the quick view, and sends
its digest with the approval. If the subject changed since it was shown, the UI
loads the new one and asks again; it never approves the new one by itself.

#### Signed decisions

`POST /v1/items/{id}/approve` and `/reject` take an optional `signature`, Proto's `workfort.flow.v1.ApprovalSignature`:

```json
{"signature": {"key_id": "key-1", "algorithm": "...", "statement": "<base64>", "signature": "<base64>"}}
```

`statement` holds the exact bytes that were signed. All four parts are needed (400 otherwise). Flow stores them with the
decision, and `GET /v1/items/{id}/approvals` returns them unchanged. **Flow never verifies a signature and never says
that one is valid.** Whoever acts on the decision must verify it, and that its statement is about this item and subject.

With `require_signature: true` in a gate step's `approval`, the gate refuses approvals and rejections without a
signature (422), whoever sends them and from wherever: also `flow approve` and `flow reject`, MCP and gate cards, which
cannot carry one. Posting a gate card there is refused, and so is approving a commit (`--commit`) of an item whose
publish gate has the setting. `GET /v1/items/{id}/gate` has `require_signature: true`; it says nothing about
`can_approve`. Unsigned decisions given before the setting was turned on no longer count.

If a signature proves invalid after the item left the gate, move the item back into the gate with a transition from the
later step. Like every entry it saves a new subject, and no earlier decision counts for it.

#### Approving an uploaded file

Create the item, upload the file, then move the item into the gate, with the file's SHA-256 as the subject's `ref` (for
example `"subject": {"kind": "document", "ref": "{{field.sha256}}"}`). From then on the attachment with that digest
cannot be deleted (409), also after the decision. Attachments are never replaced: a new upload is another attachment.
Flow does not check that an attachment with the digest exists; the approver's client compares the file it shows. An
attachment stored before Flow recorded digests, or [uploaded directly](#direct-uploads-and-downloads), which Flow has no
digest of, stays as soon as the item has a subject with a SHA-256.

#### Releasing a web app bundle

A web app bundle release, checked with Combine (`--combine-url`). `flow skills show flow-web-bundles` has the whole
workflow to copy: template, instance, rules, approving and rollback.

```json
"subject": {"kind": "web-bundle-release",
            "params": {"project_id": "{{field.project_id}}", "app_id": "{{field.app_id}}", "channel": "live"}}
```

- The build is the item's newest Nexus job with an `output_sink`. It must be
  `done`, for the target and commit the item releases, with a receipt of the sink
  type Flow submitted, and Combine must have a build with that job ID, commit and
  digest. A build Combine does not list (never stored, or cleaned up) is refused.
  The receipt's `ref` is opaque and not checked.
- Submit the build by commit: job ID, target and commit come from the job Flow
  submitted, so its `build.ref` must be a full lowercase commit SHA, and Nexus must
  report that same commit. A build of a branch, tag or short SHA is refused. The
  hook's `job` can pass the item's head with `"ref": "{{field.published_commit}}"`
  (what Flow last published, also on the publishing transition itself),
  `{{field.github_pr_head_sha}}` (the pull request's head) or
  `{{field.github_pr_merge_sha}}` (after the merge). A rule that creates a build
  item can copy one: `"fields": {"ref": "{{item.fields.github_pr_merge_sha}}"}`, with
  `"ref": "{{field.ref}}"` in the job.
- The subject also holds the revision that is live now, 0 if nothing was ever
  promoted. Without access to it the item cannot enter the gate.
- To release an already stored build (a rollback), give `source_sha` and `digest`
  in `params` too. No job is needed then.
- Flow needs `bundle:promote` on `bundle:<project>/<app>` in Combine.

To put the approved build live, add a hook to the gate's approval transition:

```json
{"adapter_type": "combine", "action": "promote_release", "transition_id": "trn_pass"}
```

- It runs once the gate has its approvals, before the item moves, and sends Combine
  exactly the saved subject. The item's fields are not read. A rollback is the same
  hook with an older build.
- If another release went live since the subject was saved (Combine's 409
  `stale_revision`), nothing goes live and Flow does not retry. The item enters the
  gate again with a new subject, worked out as on any entry, and needs new approvals;
  the approve call answers 409.
- After any other failure the item stays at the gate with `last_hook_error` set, and
  the approve call answers 502. Approving again sends the same target. That is safe
  also when the first answer was lost or Flow restarted: Combine makes one target
  live once.
- The audit log has `release_promoted`, or `forge_hook_failed`, with the whole
  `subject` and who approved it (`approved_by`).
- The hook is refused (422) on any transition that is not an approval out of a gate
  with a subject.

Any other kind is written out in the template: `{"kind": "container-image-deploy",
"ref": "{{field.image_digest}}", "details": [{"key": "destination", "label":
"Destination", "value": "{{field.cluster}}"}]}`. `ref` must be a full commit SHA or
a SHA-256 digest.

### Who is the actor

For transitions, approvals and rejections the actor is the authenticated caller.
Guards see the caller as `actor.agent_id`, role checks look up the caller's
roles, and the history, approvals, audit log and rule events (`actor`) name the
caller. A different name in `actor_agent_id` or `agent_id` (CLI `--agent-id`)
decides nothing in the caller's favour; it is kept next to the actor as
`on_behalf_of`. Only requests without an authenticated caller, such as those of
rules (`system:instance:<key>`) and Nexus jobs (`system:nexus`) inside Flow, act
under the name they give.

`actor.role_id` is the role named in `actor_role_id` (CLI `--role-id`), if the
caller holds it: it is one of their identity groups, or Hive lists it among their
roles. Otherwise guards see an empty role. Without Hive only groups count. A
guard on `actor.agent_id` or `actor.groups` needs no role from the client.

Items of a template with a `no_self_approval` gate, such as access requests, get
the caller as `requester`; another name given at creation is kept in the field
`on_behalf_of`. Clients cannot change the `requester` of such an item later (403).
A comment's `author_display_name` is shown next to its author, never instead.

An item's own worker cannot override its hand-in check, approve a commit for it or
close it without publishing. Flow knows the worker by the names in the instance's
`worker_identity` and by the sign-in names of local workers, and also refuses
whoever the item is assigned to at that moment. Earlier assignees are not refused:
an assignment says who should act next, not who did the work, and anyone with
`work_item:write` could otherwise lock a Lead out by assigning them the item once.
Reassigning an item therefore never frees a worker listed in `worker_identity`,
which takes `instance:write` to change. If the instance has a runtime config but
no `worker_identity`, Flow refuses everyone, because it cannot tell who the worker
is; with `--worker-runtime=local` the local worker names are enough and nobody
else is refused for it. In an instance without a runtime config,
only the current assignee is refused, so give reviewers and authors different
roles there.

## Attachments and comments

Work items carry files (renders, screenshots, logs) and a discussion. Flow keeps
the bytes in its media store: by default files under `<state-dir>/media`, so no
new flag is needed, or its database, or an S3-compatible bucket, which clients can
[use directly](#direct-uploads-and-downloads).

```sh
flow items attach <item-id> ./render.mp4          # or --sharkfin att_... to copy a Sharkfin attachment
flow items attachments <item-id>
flow items attachment get <item-id> <att-id> [-o <path>]   # download it
flow items attachment delete <item-id> <att-id>            # delete it and its file for good
flow items comment <item-id> "Audio pops at 0:42 @showrunner-lead" [--kind review] [--attachment att_...] [--no-notify]
flow items comments <item-id>
flow items react <item-id> <comment-id> [emoji] [--custom-emoji <id>] [--remove | --list]   # 👍 by default
```

`attachment get` saves the file under its own name in the current directory and
refuses to replace a file there. `-o` names the file (replacing it) or an
existing directory; `-o -` writes to standard output.

| Endpoint | Capability | |
|---|---|---|
| `POST /v1/items/{id}/attachments` | `work_item:create` | `multipart/form-data` (the first file part), a raw body with `?filename=`, or JSON `{"sharkfin_attachment_id": "att_..."}` to [copy a Sharkfin attachment](#copying-sharkfin-attachments). Streams; `413` above `--media-max-upload-bytes`. With `--media-s3-direct` only the JSON form works; a file gets `409`. |
| `POST .../attachments/uploads`, `POST .../attachments/uploads/{upload_id}/commit` | `work_item:create` | A [direct upload](#direct-uploads-and-downloads); `501` when files go through Flow. |
| `GET /v1/items/{id}/attachments` | `work_item:read` | `workfort.flow.v1.ListWorkItemAttachmentsResponse` as ProtoJSON: `{"attachments": [...]}`, oldest first (`{}` when there are none), of metadata with signed `url` (inline), `download_url` and `url_expires_at`. `size_bytes` is a string, left out for an empty file. Earlier releases answered with a bare array and a number; `flow` CLIs before v0.138.0 read only that. |
| `GET .../attachments/{att_id}` | `work_item:read` | One attachment, with signed URLs; `size_bytes` is a number. |
| `GET .../attachments/{att_id}/url`, `POST .../attachments/urls` | `work_item:read` | Fresh signed URLs (`disposition`, `ttl_seconds` up to 86400), for `void-expire` refreshes. |
| `DELETE .../attachments/{att_id}` | `work_item:transition` | Deletes the attachment and its bytes. 409 once a gate subject of the item names its SHA-256 (see [Approving an uploaded file](#approving-an-uploaded-file)). |
| `GET`/`POST /v1/items/{id}/comments` | `work_item:read`/`:create` | List (oldest first) or add (`body`, `attachment_ids`, `kind` `comment` or `review`, `notify_sharkfin` default true). |
| `PATCH`/`DELETE /v1/items/{id}/comments/{cmt_id}` | `work_item:create` | Edit (the author only) or delete (the author, or `project:write` on the item's project). A deleted comment keeps its place, without body. |

Playback goes through `GET` and `HEAD /media/{att_id}?exp=<unix>&sig=<hex>[&disposition=attachment]`,
relative to Flow's base URL like Sharkfin's signed media, so Scope's loopback
proxy passes it as a signed media path. It needs no `Authorization`: the
HMAC-SHA256 signature over the attachment, expiry and disposition is the
capability, checked in constant time; an expired or altered URL gets `403`. It
answers with `Accept-Ranges: bytes`, `Range`/`If-Range` (`206`), a strong `ETag`
and `If-None-Match` (`304`), `X-Content-Type-Options: nosniff` and a sandboxing
`Content-Security-Policy`, from disk or streamed from the bucket, so
`<video src>` and `<img src>` can seek. The signing secret survives restarts.

A comment with `notify_sharkfin` posts a notice to the item's linked
Sharkfin channel (see Gate cards; else its notify channel): the `wi_*` ID, the
comment quoted with its line breaks (cut after 8,000 bytes, then marked
"(truncated)") and the attachment count, pinging an assigned agent and the
`@handles` in the body (not the author), so that agents wake. `@handles` in
quoted lines (`> ...`) or code ping nobody, and neither does being the item's
`requester`, or a person assigned to it, unless that person's
[preferences](#preferences) ask for it. The answer's `sharkfin_notice` says where it went or why not.

Flow keeps the message that a notice became, and lists the comment with it as `sharkfin_notice` (`channel` and
`message_id`) to everyone who may read the work item. A comment without a notice, one whose notice failed, a deleted one
and comments from before this was recorded have no `sharkfin_notice`.

The reactions to a comment are those of that message: one set, which Sharkfin keeps and both show. The web UI and
`flow items react` call Sharkfin themselves (`/api/v1/messages/{message_id}/reactions`), signed in as the person or agent
who uses them. Flow has no endpoint for reactions and never reads or changes them with its own Sharkfin identity, so
whoever may not read the channel sees none. The web UI reads them for all comments of an item together
(`POST /api/v1/messages/reactions/batch`, up to 100 messages each), and again when its window gets the focus; from a
Sharkfin without that endpoint it reads them one by one, for the comments in view. It finds Sharkfin next to Flow behind
the same gateway (`.../api/flow` and `.../api/sharkfin`) and shows no reactions without one. The CLI takes:

| Variable | |
|---|---|
| `SHARKFIN_URL` (or `SHARKFIN_DAEMON`) | Sharkfin's address. Without it, and with a Flow URL that ends in `/api/flow`, the Sharkfin next to it. |
| `SHARKFIN_TOKEN_FILE`, `SHARKFIN_CREDENTIALS_FILE` or `SHARKFIN_TOKEN` | The caller's Sharkfin sign-in. Behind a gateway the default is their Flow sign-in, but never a Flow API key. |
| `SHARKFIN_CLIENT_CERT`, `SHARKFIN_CLIENT_KEY`, `SHARKFIN_CA_CERT` | For mTLS or a private CA. |

| Flag | |
|---|---|
| `--media-dir` | Where files are kept without a bucket (default `<state-dir>/media`). |
| `--media-signing-secret-file` | The secret signing `/media` URLs (or `FLOW_MEDIA_SIGNING_SECRET`). Default `<state-dir>/media-signing.key`, created (`0600`) on the first start. Never logged. |
| `--media-url-ttl` | Lifetime of signed URLs (default `15m`). |
| `--media-max-upload-bytes` | Size limit of one attachment (default 2 GiB). |
| `--media-s3-endpoint`, `--media-s3-bucket`, `--media-s3-prefix`, `--media-s3-region`, `--media-s3-ca-cert` | Keep files in an S3-compatible bucket (path-style, default prefix `flow-media/`). Playback streams through Flow's `/media`, unless the next flag is set. |
| `--media-s3-direct` | Clients upload and download [straight from the bucket](#direct-uploads-and-downloads) (default off). |
| `--media-s3-credentials-file` | YAML/JSON `access_key` and `secret_key` (or `FLOW_MEDIA_S3_ACCESS_KEY` and `FLOW_MEDIA_S3_SECRET_KEY`). |
| `--media-in-database` | Keep files in Flow's database instead, SQLite or Postgres, in parts of 1 MiB. |
| `--media-uploads-per-minute` | How many direct uploads one caller may start in a minute (default 120, negative: no limit). |
| `--media-sweep-interval` | How often stored files that no attachment refers to are deleted (default `1m`, `0` disables it). |

Changing where files are kept doesn't move those that are there.

Flow deletes the file of an attachment through a queue in its database. The queue also gets the files of attachments that
go with their work item, and of uploads that were never finished, and a file stays in it until the storage confirms that
it is gone. A failed deletion is tried again, after at most an hour.

### Direct uploads and downloads

With `--media-s3-direct`, files go between the client and the bucket, by presigned URLs, and not through Flow or its disk.
`flow items attach`, the web UI and the Go client (`pkg/client`) do this by themselves, and upload through Flow where it
is off. The messages are those of `workfort.flow.v1`, as ProtoJSON:

1. `POST /v1/items/{id}/attachments/uploads` with `filename`, `content_type`, `size_bytes` and, if known, `sha256`. The
   answer (`201`) has the `upload_id` and the `upload_url`, `method` and `headers` of the next request. Errors: `413`
   above the size limit (at most 5 GiB, whatever `--media-max-upload-bytes` says), `429` after too many uploads, `507`
   when the storage quota is full.
2. Send the file to `upload_url` with exactly these headers, and no credentials, within 15 minutes. Size, type and key are
   signed, and that the object is new. Browsers set `Content-Length` themselves.
3. `POST .../uploads/{upload_id}/commit`, as the same caller. It answers with the attachment, and can be sent again:
   the answer is then the same attachment. `409`: the file is not there, or not as announced. `503`: the bucket didn't
   answer; nothing is lost, try again. `404`: there is no such upload of this caller, or it expired.

Flow checks that the object has the announced size and copies it, inside the bucket, to a key that no upload URL is ever
made for. The copy is of the very object that was checked, so sending another file to the same URL later changes nothing.
Of PNG, JPEG, WebP and GIF pictures Flow reads the first 4 KiB, and only what is such a picture can show inline. All
other files are downloads. Flow reads nothing else, so it has no SHA-256 of these files: a `sha256` is passed to the
bucket to check, and not recorded.

`/media` URLs work as before, but answer with a redirect (`302`) to a presigned URL of the bucket, valid no longer than
the `/media` URL and at most 15 minutes.

The bucket needs:

- an endpoint that clients can reach, with a certificate that they trust
- `If-None-Match: *` for `PUT`, and `x-amz-copy-source-if-match` for copies
- for the web UI, CORS rules that allow Flow's origin `GET`, `HEAD` and `PUT` with the headers `Content-Type`,
  `If-None-Match`, `Range` and `x-amz-checksum-sha256`. A `Content-Security-Policy` in front of Flow must allow the
  endpoint in `connect-src`, `img-src` and `media-src`.

Flow's keys are `<prefix>/flow/pending/...` and `<prefix>/flow/blobs/...`. Flows that share a bucket need different
prefixes. Copies of Sharkfin attachments and Nexus artifacts still go through Flow, which then stores them in the bucket.

### Copying Sharkfin attachments

Flow downloads a Sharkfin attachment with its own Sharkfin identity, which may read more than the caller. So before
each copy, onto a work item or a gate card, it asks Sharkfin whether the caller may read the attachment
(`POST /api/v1/attachments/{id}/check-access`), naming them by the issuer and subject of their verified sign-in token.
The capability for the work item is checked as well, on its own.

- `403`, always with the same text: the caller may not read it, it doesn't exist or it was removed.
- `403` for callers without a sign-in token of the main issuer: API keys, client certificates (so most agents) and
  [outside accounts](#sign-in-issuers-and-names). They upload the file instead.
- `503`: Sharkfin gave no clear answer. Nothing was copied; try again.
- Rules act for no person, so they [can't copy Sharkfin attachments](docs/rules.md#sharkfin-attachments).

This needs a Sharkfin with that route, and the capability `sharkfin:attachments:check_access` granted by name to Flow's
Sharkfin identity, which must be a service. Without them every copy is refused with `503`.

## Closing without publishing

In `dual-forge-sdlc`, an item with nothing left to publish can be closed from
triage (`trn_df_triage_close`), in progress (`trn_df_progress_close`, key
`close_in_progress`), local review (`trn_df_review_close`), the publish gate
(`trn_df_gate_close`) and GitHub PR Open (`trn_df_pr_close`):

```sh
flow items transition <item-id> --transition trn_df_review_close --reason "Superseded by <item-id>"
```

This publishes nothing and leaves PRs and GitHub issues alone. From in progress
it needs no commits, and removes the item's worker and workspace: work that was
not pushed is lost. A reason is required, and the item's own worker and assigned
agent are refused. An instance with a runtime config needs `worker_identity` for
this, so that Flow can tell you from the item's worker; without it nobody can
close its items this way (403). With `--worker-runtime=local` it is not needed:
local workers always sign in under `local-worker-...` names, which Flow refuses
by themselves. At the gate and at GitHub PR Open, the caller needs the role that
approving the gate needs.
With `allow_non_approver_close: true` in a gate step's `approval` (off by default),
callers without that role may close items from that gate too, with
`work_item:transition` and a reason, but only into a terminal step: for example
the service that created an item withdraws it. It lets nobody approve or reject.
Other templates mark such a transition with a hook: adapter `flow`, action
`close_without_publishing`.
An open PR must be closed first with `flow items close-pr`. Existing databases
get the transitions from a migration.

## Upstream pull requests through Combine

When an instance (or item, via `combine_repo`) has a Combine repository and
Combine offers its upstream PR API (Combine `v0.20.0`), Flow reads, merges and
closes the item's GitHub pull request through Combine
(`/api/v1/repos/{repo}/upstream/prs`), so Flow itself needs no GitHub
credentials for them. Otherwise the `github` adapter is used, as before. Merges
stay pinned to the approved commit, and checks are read through Combine's CI
API, falling back to GitHub's. The acting caller is sent as `on_behalf_of` and
`X-WorkFort-Actor` for Combine's audit only; it is never written into the merge
commit, comment or review text. Audit events of these calls carry
`"via": "combine"`.

## Project setup and publishing

A signed-in person can have Flow set up a project: `POST /v1/project-plans` previews it, and
`POST /v1/project-provisionings` starts the plan once. The run creates the Hive project, its agents, the Combine
repository (new or imported), the Sharkfin channel, and Flow's project and board, in that order. It goes on after a
restart, repeats a lost request with the same key, and waits when a person has to confirm something. Cancelling removes
what is unused, last first, and reports what stays. The progress is in the run and on the
[notification stream](#notification-stream). The routes and messages are `workfort.flow.v1/project_provisioning.proto`.

An agent of the plan becomes a Lead of the project only if the person chose it (`is_project_lead`), never because of its
name, role or place in the list. The plan can't start when Hive doesn't assign project Leads yet, or when the person may
not assign them. Flow asks Hive for that support again before it creates the agent, and the step fails if Hive made an
ordinary agent instead.

Only the policy itself gives the capabilities for this. The person needs `project:provision`. A service that calls
Flow's own `/v1/provisioning/...` routes for a person needs a rule for the operation and the team:

- `provisioning:delegate_create`: `POST /v1/provisioning/projects` and `POST /v1/provisioning/instances`.
- `provisioning:delegate_cleanup`: `POST /v1/provisioning/projects/{id}/conditional-delete` and
  `POST /v1/provisioning/instances/{id}/conditional-delete`. Neither capability includes the other.

```hujson
{"project": "team:tm_1a2b3c4d", "principals": ["example-service"],
 "capabilities": ["provisioning:delegate_create", "provisioning:delegate_cleanup"]},
```

`"project": "team:<Hive team ID>"` is the `team_id` that the request names, by its exact ID and not its slug or name. A
rule for one team can only give these two capabilities, and no project may be named `team:...`. The service must be
listed in `--service-principals`, prove its exact name with a client certificate or an API key, and be no agent or
worker. `*`, groups, teams as principals, prefixes, `"project": "*"` and `--bootstrap-admin` never give these
capabilities, and Flow refuses to save a rule that tries. Flow checks the service's rule and the person's own right on
every request, also on one that is sent again, and audits a refusal.

### Setup grants for new teams

A rule like the one above is needed for each team. Instead, an administrator with `policy:operate` can opt in once per
service and operation, and Flow then issues the permission itself at the first call for a team that Hive created after the
opt-in. This is off by default. The routes and messages are `workfort.common.v1/delegation_opt_in.proto`, under
`/v1/policy/setup-grants`:

| Route | |
|---|---|
| `GET .../rules` | the opt-ins, their state and the current revision |
| `POST .../rules/enable`, `.../rules/disable` | turn operations of one service on or off |
| `GET .../grants` | issued grants, by page; `include_revoked=true` also shows revoked ones |
| `POST .../grants/revoke`, `.../grants/bulk-revoke` | revoke one grant, or those of some or all teams |

- Turning an operation off stops new grants only. Issued ones stay visible and keep working until they are revoked. To end
  them all, turn the operation off first and then revoke in bulk.
- A revoked grant is never issued again. To give the permission back, add a policy rule.
- Policy rules are separate: turning off, suspending and revoking never change them.
- Turning on needs a Hive that reports the order in which teams were created; otherwise the answer is `503`.
- When Hive's team history no longer matches the opt-in, for example after a restore from a backup, Flow suspends the
  opt-in and issues nothing until an administrator turns it on again.

From the command line, as the same administrator:

```sh
flow policy setup-grants rules
flow policy setup-grants enable <service> --operation provisioning:delegate_create --note "<reason>"
flow policy setup-grants disable <service> --operation provisioning:delegate_create
flow policy setup-grants list --include-revoked
flow policy setup-grants revoke <service> --operation provisioning:delegate_create --team <hive-team-id>
flow policy setup-grants bulk-revoke <service> --operation provisioning:delegate_create --all-teams
```

`enable` uses the current revision of the opt-ins unless you give the one you saw with `--base-revision`.

A service without any rule, grant or opt-in for the operation gets `403` before Flow asks Hive. For any other service, a
team or project that Hive doesn't show yet is `503`: try again.

**Upgrading:** `provisioning:delegate` gives nothing any more, and is not turned into the two new capabilities. List the
rules that name it before you upgrade; then add rules as above for the services that still need them:

```sh
flow policy rules list | jq '.[] | select(.capabilities | index("provisioning:delegate"))'
```

Flow calls the other services as itself, with the person named in each request. It needs `--combine-url` and the
Hive and Sharkfin URLs; services found only through Pylon are not used.

Two policies of an instance decide what leaves the fort:

- `GET`/`PUT /v1/instances/{id}/publication-policy`: where changes go, with which of Combine's grants, and whether a
  person approves each change or the Lead may. `POST .../revoke` ends it, and Flow repeats that until Combine confirms.
- `GET`/`PUT /v1/instances/{id}/merge-policy`: who may merge at most. It gives nobody the right to merge.

As soon as an instance has one of them, `publish_branch` and `open_pr` hooks publish through the publication policy:
only the commit that was handed in, with the item's `pr_title` (required) and `pr_body`. With only a merge policy,
publishing is off. An agent may publish if it is the instance's `lead` or has the role of the gate, and the policy lets
Leads approve. Instances without either policy work as before.

An agent that publishes, changes the text of a pull request, or merges under these policies must also be a Lead of the
instance's project in Hive (`lead_agent_ids` of the team directory). The instance's project is the Hive project that it
was set up with, or the one with the same ID. Flow asks Hive right before it acts, also for a request that it repeats
later. An agent that isn't a Lead of this project gets 403 `not_project_lead`; while Hive can't say, it gets 503
`project_lead_unknown` and can try again. Being a Lead gives no other right, and people don't need it.

With a policy, everything on GitHub goes through Combine as whoever acts, the Lead included:

- `trn_df_merge` merges as the caller, if the merge policy lets them. Combine only learns about people who sign in
  directly, and about agents with their own credential: a client certificate with the Hive agent ID as its name, or an
  API key made for the agent. Rules, jobs, services, other API keys and an agent's sign-in token can't publish or merge
  (`403`, code `missing_right`).
- An API key for a project acts only in instances of that project. Elsewhere Flow answers `403` with the code
  `credential_restricted` and doesn't call Combine.
- Combine must know the issuer for agents, `urn:workfort:hive:agents` (Proto v0.105.0). An older one refuses agents, and
  Flow doesn't try again as somebody else.
- `update-pr` sends only `pr_title` and `pr_body`.
- A new, empty repository on GitHub gets its default branch from one approved commit:
  `flow approve <item-id> --first-commit <sha>` at the publish gate (REST: `first_commit`). It must be the commit that
  was handed in, and is never forced. There is no pull request for it, so close the item from GitHub PR Open with
  `trn_df_pr_close`.

A connection with a client certificate, notification streams included, ends when the certificate expires.

## Hardware-key ceremonies

A person confirms one exact action with a hardware key, on an origin of its own, and a delivery service then carries it
out at one recipient. Flow keeps the request, its state and the audit trail; it never sees the ceremony, and refuses any
body with a key that it doesn't know. The routes under `/v1/ceremonies`, the states and the error codes are described in
`workfort.flow.v1/ceremony.proto`.

Flow needs `--fort-id`, `--pylon-url` (read live for every create, claim and `READY` receipt, over mTLS with
`--pylon-client-cert`, `--pylon-client-key` and `--pylon-ca-cert`), Hive's directory of people and `--oidc-issuer`.
Without them, or while one can't be reached, it answers 503 and nothing changes.

**What is allowed** is in a registry in the database. No API changes it, only the command below on Flow's host, and a
running daemon uses the new one at once. An action that isn't in it is refused.

```sh
flow admin ceremonies import --db <path or DSN> registry.hujson
flow admin ceremonies show --db <path or DSN>
```

```json
{
  "recipients": [{"target_node_id": "node-1", "recipient_id": "rcp-1", "key_fingerprint": "sha256:…", "delivery_service_id": "service-delivery"}],
  "actions": [{"action": "install-credentials", "target_node_id": "node-1", "recipient_id": "rcp-1",
               "ceremony_origin_ids": ["keys"], "operators": [{"issuer": "https://id.example.com", "subject": "248289761001"}]}]
}
```

**Who may call** is in the policy. Without an active policy nobody may, and `--bootstrap-admin` gives none of these:

| Capability | Allows |
|---|---|
| `ceremony:request` | Asking for a ceremony. |
| `ceremony:link` | Linking one to a gate of the project or workflow. |
| `ceremony:read` | Reading all of them. The requester, the operator and the bound delivery service read theirs without it. |
| `ceremony:deliver` | Claiming the ceremonies that are bound to the caller, and reporting on them. For a service with its certificate or key. Neither `*` nor `policy:operate` includes it. |

**A gate that waits for a ceremony** has the subject kind `hardware_key_ceremony`. All params are required:

```json
"subject": {"kind": "hardware_key_ceremony", "params": {
  "action": "install-credentials", "target_node_id": "node-1", "recipient_id": "rcp-1",
  "source_revision_digest": "{{field.source_digest}}", "ceremony_origin_id": "keys", "delivery_service_id": "service-delivery",
  "operator_issuer": "https://id.example.com", "operator_subject": "248289761001"}}
```

Entering the gate saves these values with a new `gate_revision`, which `GET /v1/items/{id}/gate` shows in the details:
it is the `linked_gate_revision` of the request. The item leaves the gate when it has its approvals and a ceremony for
that revision is `READY`, in either order; neither is enough alone. With `required_approvers: 0` the ceremony is enough.
If the gate has several ways out, an approver has to approve again after the ceremony. After `UNKNOWN_OUTCOME` the gate
stays closed: compare the recipient with the request, then start a new ceremony if one is needed.

A request lives for 10 minutes unless `ttl` says otherwise, and at most 30.

## Adopting external pull requests

A pull request Flow did not open, such as one from Dependabot or an outside
contributor, can be adopted into a `dual-forge-sdlc` instance:

```sh
flow items adopt-pr <instance-id> <pr-number> [--title ...] [--description ...] [--priority ...]
```

Flow creates a work item linked to the PR at GitHub PR Open
(`stp_df_github_pr_open`); no branch is published and no PR is opened. The
item's description summarizes the PR (URL, author, branches, head) and never
copies its body. Nothing is approved on adoption: review the PR, then
`flow approve <item-id> --commit <sha>` before `trn_df_merge`. Adopting the
same PR again returns the existing item. REST:
`POST /v1/instances/{id}/adopt-pr` (`{"pr_number":42}`, `201`, or `200` with
`already_adopted: true`); MCP: `adopt_pull_request`. Both need
`work_item:write` on the instance's project, and are audited as
`forge_pr_adopted`. The notice Flow posts for a new outside PR names the
command.

## Keys and the Go client

Projects, vocabularies, workflow templates and instances have a stable `key`
next to their ID, as the identity that config files use
([design](docs/2026-12-16-rules-and-config-as-code-design.md)). A key is 1-63
lowercase letters, digits, `-` and `_`, starting with a letter or digit, and is
unique per kind. A key may not start with a prefix Flow uses for IDs (`prj_`,
`tpl_`, `ins_`, `voc_`, `wi_`, `stp_`, `trn_`, ...), since an ID always wins.
The built-in templates have the fixed keys `access-request`,
`dual-forge-sdlc`, `human-action` and `memory-review` on every install. Steps and transitions already have keys, unique within their
template. Creating an object without a key derives one from its name, adding
`-2`, `-3` and so on if that key is taken (a name that gives no valid key gets
`project`, `template` and so on); `PATCH` with a `key` changes it.
Objects from before keys existed got theirs the same way, oldest first.

Every REST route, MCP tool and CLI command that names one of these objects takes
its ID or its key; an ID wins over an equal key. That includes references in
request bodies such as `template_id` and `project_id` when creating an
instance. A transition can be named by its key in the item's template wherever
a transition ID is taken:

```sh
flow instances create --template flow-sdlc --project flow --team core --name "Flow queue" --key flow-queue
flow items create flow-queue --title "Fix race"
flow items transition <item-id> --transition review
```

### Moving an instance

`flow instances update <instance> --team <team-id> --project <project>` (`team_id` and `project_id` in
`PATCH /v1/instances/{id}` and MCP `update_instance`) moves an instance with its items to another team, project or
both; an empty project takes it out of its project. IDs, integration configs, rules and links stay. It needs
`instance:write` on the old and the new project. While open items are in milestones of the old team or project, Flow
refuses the move with 409 and lists them; finished items stay in their milestones. The audit log records it as
`instance_moved`. Shares and drives that the old project owns are no longer available to the instance's workers:
`flow worker-resources check` lists what they would be refused. `flow config apply` doesn't move instances: move the
instance first, then change the files.

`github.com/Work-Fort/Flow/pkg/client` is the Go client for the REST API, for
other programs to import; the `flow` CLI and MCP bridge use it:

```go
opts := &client.Options{BaseURL: flowURL, TokenFile: tokenPath}
c, err := opts.NewAPIClient(30 * time.Second)
// ...
var tmpl map[string]any
_, err = c.DoJSON(ctx, http.MethodGet, "/v1/templates/flow-sdlc", nil, &tmpl)
```

### Importing published workflows

`POST /v1/templates/import` makes a template from a workflow in a catalog that
the fort approves. It takes `template:write`, also for a dry run. The messages
are `ImportTemplateRequest` and `ImportTemplateResponse` in Proto's
`flow/v1/template_import.proto`, which also lists the reasons for a refusal;
`workflow_bundle.proto` has the format of a workflow and its limits.

```json
{
  "source_id": "cat_7f3a",
  "entry_id": "release-approval",
  "expected_digest": "sha256:…",
  "dry_run": true
}
```

- The caller names a catalog, an entry and the digest that they looked at,
  never a workflow or an address. Flow asks Pylon (`GET /api/catalog-sources`)
  for the approved catalogs and reads the entry and the workflow on every call,
  without credentials and without following redirects. Without Pylon nothing
  can be imported.
- While the catalog pauses new installs of the workflow (`installs_paused` in its
  `security_scan`), the import and the dry run are refused with 409
  `installs_paused`, whatever the caller saw before. It works again once the
  catalog has a fixed version or a waiver. Templates that were imported before
  stay as they are and keep working.
- A dry run checks everything, answers with what the workflow can do and every
  text that it would send, and adds no template. Import with the `entry_digest`
  and `bundle_digest` of the dry run, and what is added is what was reviewed.
- An import adds one template with new IDs and where it came from. It changes
  no template that exists (`key_taken`; choose another key with
  `key_override`), and the same import again gives the template it made. It
  makes no instance, item, rule or grant.
- Roles, agents, channels and jobs are empty slots, `slot:<key>` in the
  template. Nobody passes a gate or takes a transition whose role is one, and a
  hook with one doesn't run. Fill them with `PATCH /v1/templates/{id}`. For a
  gate that only takes people, that takes a person who signed in.
- Suggested rules are kept with the template and Flow runs none of them.
- `GET /v1/templates/{id}` of an imported template also has `slots` (what the
  workflow lets the fort choose: `key`, `kind`, `label`, `description`,
  `optional`) and `starter_rules` (the suggested rules, with `slot:<key>` for
  what has to be chosen). Lists of templates leave both out.
- The web UI fills the slots at `/forts/<fort>/flow/boards?setup=<template>`
  (ID or key), which is where "Set up" in the App Store leads. "Start" saves the
  choices in the template, then adds an instance with the suggested rules and,
  for a workflow with `git-forge` hooks, its repository. An optional slot may
  stay empty: what needs it stays off. The template is shared by its boards, so
  a later board only asks for what is still empty and for what its rules need.
  This takes `template:write` and `instance:write`.
- Texts of the hooks of an imported template take the placeholders of rules,
  such as `{{item.title}}`, and no `text/template` syntax.

### Sharing a workflow

`POST /v1/templates/{id}/export` answers with a template as a portable
workflow, and with the names of people, agents, channels and repositories that
it found in the texts. It takes `template:write`, never reads a work item and
sends nothing anywhere. The messages are `ExportTemplateRequest` and
`ExportTemplateResponse` in Proto's `flow/v1/template_export.proto`.

The page for it is `/flow/templates/<id>/share`. The browser hands the workflow
to the catalog itself, without credentials; Flow has none for it. What the
person entered is kept in Flow, for them alone: `GET` and `PUT
/v1/templates/{id}/share/{part}`, where the part is `listing` (a
`CatalogWorkflow`), `texts` or `names` (each an `ExportTemplateRequest`).
`GET /v1/catalog-sources` lists the catalogs that the fort approves.

### Security advisories of imported workflows

Flow reads `advisories.json` of every catalog that Pylon approves: at its start,
after the computer slept and every `--advisory-interval` (env
`FLOW_ADVISORY_INTERVAL`, default `1h`, `0` turns it off). After a failure it tries
again after a minute, and then less and less often. It compares the whole feed
with the templates itself. The request has no credentials and no query, and is the
same whatever is imported, so a catalog never learns what a fort has.

`GET /v1/templates/{id}/advisories` takes `template:read` and answers with the
advisories that affect the template, as an `AdvisoryFeed` of Proto's
`armory/v1/advisory.proto`. They are matched by the digests of the entry and the
workflow, so older versions and workflows that the catalog no longer has count
too. A fixed version (`RESOLVED`) or a waiver (`WAIVED`) doesn't end an advisory for
what is installed; only `WITHDRAWN` does. An empty list means no known problem.
If Flow can't tell, the answer is a problem, never an empty list:

| Status | `code` | Meaning |
|---|---|---|
| 409 | `provenance_unknown` | Flow doesn't know which published workflow the template is from, such as for one that was made here, or has no digests of it |
| 503 | `advisories_unavailable` | the catalog's feed was never read, or the last time was more than 7 days ago |

The first time that an advisory affects a template, Flow also writes a warning to
its log and an audit event `template_advisory`; once for each advisory and
template, also after a restart. An advisory changes and stops nothing.

## Config as code

`github.com/Work-Fort/Flow/pkg/config` is the declarative model of Flow's
configuration: projects, vocabularies, workflow templates (steps, transitions,
guards, approvals, integration hooks, UI config), instances (with integration
configs) and the policy (groups and Flow rules). Objects are identified by key;
steps and transitions by their key within the template, and every reference
(an instance's template and project, a transition's steps, a hook's transition,
a rule's `project_key`) is a key, never an ID. Work items, history, approvals
given, audit logs, API keys, secrets and milestones are runtime data and are not
declared. The built-in templates (`access-request`, `dual-forge-sdlc`, `human-action`, `memory-review`) are
read-only: they can't be declared and never appear in exports or plans, but
projects and instances may refer to them.

```yaml
templates:
  - key: feature
    name: Feature
    steps:
      - {key: todo, name: To Do, type: task, position: 0}
      - {key: review, name: Review, type: gate, position: 1,
         approval: {mode: any, required_approvers: 1, approver_role_id: reviewer, rejection_step: todo}}
    transitions:
      - {key: submit, name: Submit, from: todo, to: review}
instances:
  - {key: features, name: Features, template: feature, project: flow, team_id: core}
policy:
  rules:
    - {project_key: flow, principals: ["group:devs"], capabilities: ["item:write"]}
```

- `config.Load(paths...)` reads YAML (several documents per file allowed) and
  JSON files and directories (recursively, in lexical order), and validates
  keys, duplicates, built-ins and references, with file:line errors.
- `config.Export(ctx, apiClient, opts)` reads the live configuration with IDs
  resolved to keys and server IDs and timestamps dropped, in a deterministic
  order. Without `policy:read` the policy is left out with a warning
  (`PolicyAuto`), or the export fails (`PolicyInclude`).
- `config.Plan(desired, live)` is a pure diff by key: creates, updates with
  field-level changes, and deletes, ordered vocabularies, templates, projects,
  instances, policy (deletes in reverse). Deletes and removals of steps,
  transitions, hooks, events, groups or rules are marked destructive. Every kind
  is managed in full; the policy only when declared. A fresh export plans to
  nothing.
- `config.Apply(ctx, apiClient, plan, opts)` carries the plan out in that
  order and stops at the first error, returning what it applied and the
  failed action. Before any write it refuses deletes (unless
  `AllowDeletes`), removals of sub-objects (unless `AllowDestructive`),
  removing a step that holds work items, deleting an instance with items, and
  changing an instance's template, project or team. Steps and transitions keep
  their IDs, so work items stay put. Applying and planning again shows no
  changes.

`flow config export`, `flow config plan -f <file-or-dir>` and
`flow config apply -f <file-or-dir> [--yes] [--allow-deletes]
[--allow-destructive] [--skip-policy]` are the CLI on top (see
`flow config --help`).

**A bad reference** does not stop the export. A reference that can't be resolved
to a key (an instance or policy rule of a project that is gone or that the
caller may not read, a template that refers to another template's step) is
written as its raw ID and listed under `unresolved` in the output. An object
that can't be read at all is left out and listed under `skipped`. `export` warns
on stderr about both and exits 0, or 1 with `--strict`.

Keep both lists in the files. A raw ID loads only while it is listed; `plan`
then takes the reference from the live configuration instead of changing it, and
never deletes what it refers to, nor a `skipped` object. To correct a reference,
replace the ID with a key. `apply` refuses creates and updates that would write
an unresolved ID. A declared object whose live state can't be read in full is
reported as not compared: `plan` exits 1 and `apply` refuses before writing
anything.

`PATCH /v1/templates/{id}` refuses (422) rejection steps, transition ends and
hook transitions that are not the template's own. A template stored with such
a reference stays readable; a patch that corrects it is accepted. Rejecting an
item at a gate whose rejection step is not in its template returns 409 and
records nothing.

**Deployed objects and hand edits.** Apply's writes carry
`X-Flow-Config-Apply: true`, which needs `policy:operate`; Flow then marks the
object as deployed from config files (declared objects that already match are
marked through `POST /v1/config/deployed`). Updating or deleting a marked
project, vocabulary, template or instance by hand (REST, UI, CLI, MCP) needs
`policy:operate`, or returns 403. Such edits persist
and show as drift in the next plan. With no policy active, everyone may edit.
The policy is applied as one `PUT /v1/policy` revision (`policy:operate`, or
`policy:super_admin` if it changes who is a super admin).

Endpoints added for apply: `POST/PATCH/DELETE /v1/vocabularies[/{id}]`
(`vocabulary:write`), `DELETE /v1/instances/{id}` (409 while it has work
items), `clear_description` on template and project patches and
`clear_template_id` on project patches. Template patches now update steps and
transitions in place by ID: dropping a step that holds work items, or a step
or transition that history refers to, returns 409.

## Reference lookup

`POST /v1/refs` resolves up to 100 work item (`wi_`), step (`stp_`),
transition (`trn_`), and instance (`ins_`) IDs to titles, status, deep links,
and Mermaid diagrams, so that chat clients can render inline references. IDs
that do not exist or that the caller may not read are left out of the response.
Audiences listed in `--oidc-refs-audiences` can call this route and nothing
else.

An instance (`kind` `instance`, requires `instance:read` on its project) has
its name as `title`, its template's name as `subtitle`, its `status` (`active`,
`paused`, `completed` or `archived`) and no diagram. Its `url` opens its board:
`/flow/work-items?view=board&instance_id=<id>`, plus `&project_id=<pid>` when
the instance has a project.

```sh
curl -sS -X POST "$FLOW_URL/v1/refs" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"ids":["wi_1a2b3c4d","stp_df_triage","ins_5e6f7a8b"]}'
```

`GET /v1/items` searches work items across every instance whose project the
caller may read (`work_item:read`), for autocomplete, navigation and inboxes.
`q` matches case-insensitively, best first: an exact ID, an ID prefix (`1a2b`
also matches `wi_1a2b...`), a title substring, then a description substring.
Filters (lists are comma-separated; projects, instances, templates and steps
by ID or key; an unknown or unreadable one returns no items):

| Parameter | Meaning |
|-----------|---------|
| `project_id`, `instance_id`, `template_id` | Only items of these |
| `assignee` | `me` (the caller), `unassigned`, or a principal or username (resolved through the Hive directory when available) |
| `needs_my_action` | Open items assigned to the caller, or at a gate that explicitly targets them (an `approver_role_id` in their groups or Hive roles, or assigned to them) that they may still decide: they hold `work_item:write`, have not approved or rejected it yet, are not refused as the requester (`no_self_approval`) and the gate's guards allow them. Gates with no approver role and no assignee (the `dual-forge-sdlc` publish gate) never match; find them with `step_type=gate`. |
| `action_kind` | `assigned` or `approval` (implies `needs_my_action`) |
| `due_within` | With `needs_my_action` (otherwise 422): only items due within this time from now, such as `24h` or `86400s`. Overdue items and items whose `due_at` is missing or can't be read always match, as for [`badge_due_within`](#preferences). `total` is then the count for that window under the other filters |
| `priority` | `critical`, `high`, `normal`, `low` |
| `tag` | Only items with all of these [tags](#titles-and-tags) (comma-separated or repeated) |
| `state` | `open` (the step has outgoing transitions), `closed` or `all`; default `open` with `needs_my_action`, else `all` |
| `step_type`, `step_id` | Only items at steps of this type (`task`, `gate`) or these steps |
| `sort` | `updated_desc` (default), `priority_desc`, `created_desc`, `due_asc` (`fields.due_at`, items without one last; with `needs_my_action` and no `q`, ordered as times) |
| `has_pr` | `true`: only items with a `pr` link (below) |
| `pr_repo` | Only items whose `pr` link is in one of these repos (case-insensitive): its forge `repo` (`owner/name`) or its `combine_repo` |
| `pr_number` | Only items whose `pr` link has one of these pull request numbers |
| `subject_kind` | Only items at a gate whose saved [approval subject](#approving-one-exact-action) has exactly this `kind` |
| `subject_action` | `<key>:<value>`, split at the first `:`; only items at a gate whose saved approval subject has exactly this action input. Repeat it to require several (at most 8; key 1 to 63 bytes, value up to 256; otherwise 400) |
| `include` | `subject` adds the approval subject to each item (repeatable; unknown values are ignored) |
| `limit`, `offset` | Page: `limit` defaults to 15 (1 to 200) |

The answer is a `workfort.flow.v1.SearchWorkItemsResponse` of
[Proto](https://github.com/Work-Fort/Proto) as ProtoJSON:
`{"items": [...], "total": n}`, `total` counting every match. Empty fields are
left out, also `items` when the page has none; `total` and `is_terminal` are
always sent.
Each item has `id`, `title`, `instance_id`, `instance_name`, `project_id`,
`project_name`, `template_id`, `template_key`, `current_step_id`, `status` and
`tone` (as in `POST /v1/refs`), `step_type`, `is_terminal`,
`assigned_agent_id`, `action_kind` (what it waits for from the caller:
`assigned`, `approval`, `both` or empty), `priority`, `requester`, `due_at`,
`action_urls_count`, `url` (the same deep link), `created_at`, `updated_at` and
`tags` (sorted),
and `pr` when it is linked to a pull request or a Combine branch:
`{"forge": "github", "repo", "number", "url", "state", "combine_repo",
"combine_branch"}`, from the item's `github_pr_number`, `github_pr_url`,
`github_pr_state`, `combine_repo` and `combine_branch` fields, with `repo` from
`github_repo` or the instance's `github` integration (and `combine_repo` from
its `combine` integration when the field is empty). Before publish only the
Combine fields are set. `?needs_my_action=true&has_pr=true` lists the caller's
inbox to join with a PR list on (`repo`, `number`).

The subject filters look only at what was saved when the item entered the gate it
is at now; an item that left the gate never matches. The keys are the action
inputs of the subject's kind, not the `details` shown to an approver. For
`web-bundle-release` they are `project_id`, `app_id`, `channel`, `digest`,
`source_sha` and `expected_prior_revision`. A subject written out with `ref` and
`details` has none, so only `subject_kind` finds it. The releases of one app
that wait for the caller, each with its `subject` (`kind`, `ref`, `digest`,
`details`, as in `GET /v1/items/{id}/gate`):

```sh
curl -sS "$FLOW_URL/v1/items?needs_my_action=true&subject_kind=web-bundle-release&subject_action=project_id:prj_1&subject_action=app_id:app_1&include=subject" \
  -H "Authorization: Bearer $TOKEN"
flow items inbox --subject-kind web-bundle-release --subject-action project_id:prj_1 --subject-action app_id:app_1 --include subject --json
```

`GET /v1/me/action-summary` counts the caller's inbox with the same predicate:
`{"assigned_count", "approval_count", "total_count"}` (a
`workfort.flow.v1.ActionSummary`), and `due_soon_count` while the caller has a
due window (see below). The CLI is `flow items search` (`flow items inbox` for
`--needs-my-action`), the MCP tool `search_work_items`.

### Preferences

`GET` and `PATCH /v1/me/preferences` hold the caller's own preferences, the same
for every client they sign in with. They need a sign-in and no capability. The
bodies are the `workfort.flow.v1` types `GetMyPreferencesResponse`,
`UpdateMyPreferencesRequest` and `UpdateMyPreferencesResponse`; the CLI is
`flow me preferences`, and the MCP tool `get_my_preferences` reads them.

```sh
flow me preferences                            # show them
flow me preferences --badge-due-within 24h     # PATCH {"preferences":{"badge_due_within":"86400s"}}
flow me preferences --clear-badge-due-within   # PATCH {"clear_badge_due_within":true}
flow me preferences --notice-mentions comments=on,status=off   # PATCH {"preferences":{"notice_mentions":{"comments":true,"status":false}}}
flow me preferences --clear-notice-mentions                    # PATCH {"clear_notice_mentions":true}
```

`badge_due_within` is one setting for the action badge and the web UI's Action
Queue: the badge counts, and the page opens with, the items due within that time
from now. The buttons on the page look further ahead without changing it. Overdue items always count, and so do items whose `fields.due_at` is missing
or not an RFC 3339 time or a date (a date means its start in UTC). `0s` counts
only those. `GET /v1/me/action-summary` then adds `due_soon_count`, also when it
is 0, and the badge is `due_soon_count` instead of `total_count`.
`GET /v1/items?needs_my_action=true` returns every item unless the request has
its own `due_within`. The window is off by default. A
preference left out of a `PATCH` is not changed; setting and clearing the window
in one request returns 422.

`notice_mentions` says which of Flow's Sharkfin notices tag (`@mention`) the
caller, for each kind:

| Kind | Notices |
|---|---|
| `comments` | Comments on an item |
| `reviews` | Review comments, and items handed in for review |
| `status` | Every other notice: step changes, workers, CI, releases, rules |
| `gate_cards` | Cards that ask for a gate's decision |

- **Not set** (the default): a notice tags the person only where an operator
  configured it to, such as in `notify_mentions`. Being an item's requester or
  assignee tags nobody.
- **On** (`true`): notices about items the person requested or is assigned to tag
  them too.
- **Off** (`false`): notices never tag them, also not through `notify_mentions`, a
  hook's `mention_field` or a rule's `mentions`.

A comment that names a person (`@kaz`) always tags them, and a gate card always
tags the people it names as responders, because it waits for them. The
preferences count only for people in Hive's principal directory: agents are
mentioned, and so woken, as before.

`GET /v1/boards` lists the active workflow instances whose work items the
caller may read (`work_item:read`), sorted by project and name, with their
progress: `done`, `total`, `in_progress`, `excluded`, `steps` (each with
`phase` and `count`) and `updated_at`. Items at an end step named like
declined, superseded, dropped, cancelled or failed are `excluded`: they are
not part of `done` or `total`. `in_progress` counts the items at the
template's `in_progress` step, or, if it has none, at any step between the
first and the end steps. `?instance_id=` (ID or key) returns one board,
whatever its status, with an `overview`: `blocked` lists the unfinished items
with an open blocker (`blockers`, or only `hidden_blocker: true` for one the
caller may not read), `active` the items in progress with their
`assigned_agent_id`. The web UI shows the boards at `/flow/boards` and the
overview above each board.

```sh
curl -sS "$FLOW_URL/v1/items?q=login&limit=10" -H "Authorization: Bearer $TOKEN"
flow items search --needs-my-action --sort due_asc
```

Approver roles of gates (`approver_role_id`) are checked by caller: a person
(OIDC) holds the role when it is one of their identity groups (Hive is not
asked); an agent when it is one of their groups or Hive lists it among their
roles. Guards see the caller's groups as `actor.groups`.

`GET /v1/principals` (`?kind=user|agent&q=`) lists the people and agents of
Hive's principal directory (`GET /v1/directory/principals`, cached for 30s and
revalidated with its ETag). While a policy is active, the caller needs `agent:read`
on at least one project, or `policy:operate`; others get 403, and the assignee picker of Flow's UI then
offers no directory. Callers with `agent:read` on every project (`"*"`), and
admins (`policy:operate`), get the whole directory. Everyone else gets only themselves and the people
and agents who share a team with them now; `teams` then lists only the shared
teams, and `team_id` is empty unless it is one of them. Hive's team directory
(`GET /v1/directory/teams`) is asked on every such request; if it can't be read, the
caller sees only themselves. `kind` and `q` search only what the caller may see.
The answer has an `ETag` for `If-None-Match`, which is never the same for two
callers. The answer is
`{"principals": [{"kind", "principal", "username", "display_name", "teams",
"team_id", "is_lead", "enabled"}], "available": true}`. An agent is `enabled`
only while Hive gives its `agent_access_state` as `AGENT_ACCESS_STATE_ACTIVE`;
a disabled agent, or one without a state (an older Hive), is not, and its worker
gets no lease. People are always `enabled`. Without Hive, or while
it is unreachable, the list is empty and `available` is false. Creating or
updating a work item with an `assigned_agent_id` that is the username of
exactly one directory entry (case-insensitively) stores that entry's
`principal` (the OIDC `sub` of a person, the agent ID of an agent) instead.

### Human actions

The built-in `human-action` template asks someone, a person or an agent, to do
something: create an item in an instance of it with `assigned_agent_id` set.
Steps: `open` (waiting, tone warning), `done` and `declined`; transitions
`complete` and `decline`. Its `fields` are free-form JSON; by convention
`instructions` (markdown), `action_urls` (`[{"label", "url"}]`), `requester`
(set to the creator when empty), `notify_channel`, `response` and `due_at`.
Completing or declining posts the outcome (with `response`, when set) to the
item's `notify_channel`, else `reply_channel`, else the instance's chat
channel, and `@mentions` the requester (or `requested_by`) so the agent that
asked is woken; a person Hive knows is mentioned for being the requester only if
their [preferences](#preferences) say so.
Any chat `post_message` hook may do the same with
`"mention_field": "<field>"`; hook templates may use `{{item.id}}`,
`{{item.title}}`, `{{item.priority}}` and `{{item.fields.<key>}}` (empty when
missing), and `{{if item.fields.<key>}}...{{end}}`.

### Notification stream

`GET /v1/notifications/subscribe` is a WebSocket stream of the caller's
notifications in the `workfort.common.v1` shapes Scope reads (bell entries,
desktop toasts, deep links, auto-dismiss and the launcher badge). It takes the
usual credentials (`Authorization: Bearer` OIDC token or API key, or a client
certificate; `401` without an identity) and the query
`since=<id>&ping_interval=60s&pong_timeout=150s&dismiss=true` (`since` falls
back to the `Last-Event-ID` header, then `0`).

Frames are JSON text messages, ProtoJSON of the Proto types named below (IDs
are strings, `count` is a number):

| Frame | When |
|-------|------|
| `{"id":"42","channel":"wi_…","title","body","urgency":"active","route":"/flow/work-items/wi_…?project_id=…","sent_at","metadata":{"work_item_id","project_id","instance_id","action","step_id"}}` | A `Notification`: an item was created, moved or (re)assigned at a step that is not terminal, and is assigned to the caller (`action` `assigned`), or waits at a gate for the approver role the caller holds and they may still decide (`approval`: `work_item:write`, not decided yet, not refused by `no_self_approval`). A gate with neither (like the dual-forge publish gate) notifies nobody. |
| `{"type":"dismiss","channel":"wi_…","up_to_id":"42"}` | A `NotificationDismissed` (only with `dismiss=true`): the item's notifications up to `up_to_id` are done, because it moved to another step (terminal or not), was reassigned away from the caller, or the caller approved or rejected it. |
| `{"type":"badge","count":N}` | A `workfort.flow.v1.NotificationBadge`: after the replay, and whenever it changed: the caller's `due_soon_count` of `GET /v1/me/action-summary` when it is set, else `total_count`. With a due window (`badge_due_within`) it also changes when the window or an item's `due_at` does, and as time passes and an item enters the window. |
| `{"type":"ceremony_status","request_id":"cer_…","state":"CEREMONY_STATE_READY"}` | A `workfort.flow.v1.CeremonyStatusChanged`: a [hardware-key ceremony](#hardware-key-ceremonies) that the caller may read is new or changed its state. It proves nothing and is not replayed: read the ceremony. |
| `{"type":"ping"}` | A `workfort.flow.v1.NotificationKeepalive`: every `ping_interval`; answer `{"type":"pong"}` (any message counts). Silence for `pong_timeout` closes the stream. |

`channel` is the work item ID, `id` a monotonic number. On connect Flow
replays, with `since=0`, the notifications not yet dismissed, else every frame
after `since` (so a reconnecting client receives the dismisses it missed),
then the badge. Every frame is checked against the caller's
`work_item:read` on the item's project. A client that falls far behind is
closed with status 1013; it reconnects with the last `id` it saw.

The stream is always served. The `advertise_notification_path`
[runtime setting](#runtime-settings) (default off) adds
`"notification_path": "/v1/notifications/subscribe"` to `/ui/health`, which
makes Scope subscribe (never to `ws_paths`).

### Runtime settings

These settings change while Flow runs, without a restart. They are stored in the database:

| Setting | Flag that seeds it | |
| --- | --- | --- |
| `auto_switch` | `--auto-switch` (`FLOW_AUTO_SWITCH`, default `off`) | `off`, `dry-run` or `on`: move agents to a model account that has quota left. Needs `--allot-url` and `--hive-url`. |
| `wake_controller` | `--wake-controller` (`FLOW_WAKE_CONTROLLER`, default `true`) | Start sleeping agents that have a wake waiting. Needs Hive or the local runtime. |
| `advertise_notification_path` | `--advertise-notification-path` (`FLOW_ADVERTISE_NOTIFICATION_PATH`, default `false`) | Name the [notification stream](#notification-stream) in `/ui/health`. |
| `worker_timeout_seconds` | `--nexus-vm-max-duration-sec` (`FLOW_NEXUS_VM_MAX_DURATION_SEC`, default `7200`) | How long a run of a worker may take; `0` is unlimited. See [below](#worker-run-limit). |
| `nexus_vm_image`, `nexus_network`, `nexus_worker_shares` | The flags for the worker image, network and shares | Defaults of new workers on Nexus. |
| `nexus_urls` | `--nexus-urls`, `--nexus-url`, else the servers in `--nexus-config-dir` | Nexus nodes for workers. |
| `default_nexus_jobs_url`, `scoped_nexus_jobs_urls` | `--nexus-jobs-url` | Where Nexus jobs may go. |
| `nexus_webhook_subscriptions` | `--nexus-webhook-id` | IDs only; the secrets stay in the startup flags. |

The flags are read only at the first start on a database, also the first one after an upgrade. After that Flow ignores
them, even if every setting is off. A flag with a bad value stops that first start and stores nothing.

```sh
flow settings runtime get
flow settings runtime set --auto-switch=dry-run --wake-controller=false
flow settings runtime set --worker-timeout=90m          # or 2h, or unlimited
flow settings runtime set --nexus-urls=https://a.example:8377,https://b.example:8377
flow settings runtime set --nexus-worker-shares=        # an empty value clears a Nexus setting
flow settings nexus-origins get
flow settings nexus-origins approve https://b.example:8377 --purpose workers --credential worker-key
flow settings nexus-origins revoke https://b.example:8377 --purpose workers --credential worker-key
```

The server is an argument, because `--url` is the address of Flow in every command. The purposes are `workers`, `jobs` and
`webhook-replay` (or `replays`).

| Endpoint | |
| --- | --- |
| `GET /v1/settings/runtime` | The settings, `saved_revision`, `applied_revision` and `apply_error`. |
| `PATCH /v1/settings/runtime` | Change the settings in the body; the others stay. `expected_revision` must be the saved revision, else the answer is 409 (`stale_revision`). |
| `GET /v1/settings/nexus-origins` | The approved Nexus servers, the credentials in use, and what is blocked now. Takes `settings:read` or `policy:operate`. |
| `PATCH /v1/settings/nexus-origins` | Approve (`add`) or revoke (`remove`) servers. It has a revision of its own. Takes `policy:operate`. |

MCP has `get_runtime_settings` and `update_runtime_settings`. The bodies are the types of
`workfort/flow/v1/runtime_settings.proto`. Every change is recorded as a `runtime_settings_updated` audit event with the
old and new values.

- **Saved but not in effect:** if a part is missing, such as Allot for the auto switch, the change is still saved.
  `applied_revision` then stays below `saved_revision`, `apply_error` says what is missing, and `/v1/health` is degraded,
  without the reason. Flow tries again every 30 seconds, and starts in any case. `flow settings runtime set` fails then.
- **`dry-run` is not free of effects:** it only reports the switches it would make, but instance rules with
  `on: allot.pool_reset` still fire.
- **Wake controller off:** Flow starts no agents by itself, for mentions, schedules, waiting work or retries. Wakes are
  still queued, delivered to connected agents, acknowledged and expired. Switched on again, Flow starts each agent that
  still has a valid wake waiting, once. Mentions and posts in Sharkfin made while it was off are
  not replayed.

#### Worker run limit

A worker that reaches `worker_timeout_seconds` wraps up and is stopped. The default is 2 hours. There is no upper bound, and
`0` means no limit. A change applies to workers that start after it. An instance can have its own limit, which wins over
the setting, also when it is unlimited:

```sh
flow instances update <instance> --worker-timeout=unlimited   # or 4h, 90m
flow instances update <instance> --worker-timeout=inherit     # back to the setting
```

This is `max_duration_sec` in the instance's `runtime` config: left out, the setting counts; `0` is unlimited. The rest of
the config stays. An instance without a `runtime` config has no workers, so the flag is refused there.

- Flow passes the limit to the worker as `ADJUTANT_WORKER_TIMEOUT` (`7200s`, or `0` for unlimited), unless the instance's
  `runtime.env` sets that variable. The variable changes only what the worker does, not the limit of its VM.
- The VM on Nexus lives 7 minutes longer, so that the worker can wrap up. Without a limit, the VM has none either.
- The [tool VM](#tool-vms) gets the same limit as the worker's VM, unless `tool_vm.max_duration_sec` is set.

**Rights.** Reading takes `settings:read`, changing takes `settings:read` and `settings:write`. Only a rule for all
projects (`"project": "*"`, without `instances`) can give them: by name, with `*`, or with `policy:operate` or
`policy:super_admin`, which include both. Bootstrap admins and services don't have them without such a rule.
`policy:operate` may add, change and remove these grants.

### Mobile push

A phone whose app is closed is woken through a push relay (`--push-relay-url`,
`FLOW_PUSH_RELAY_URL`, an `https` origin; off by default) or its own
[UnifiedPush](https://unifiedpush.org) distributor. The bodies are the types of
`workfort/flow/v1/push_api.proto`. A wake says only that there may be something
new: no title, item, person or count. It approves nothing. The device then reads
`GET /v1/me/notifications` with the user's own session.

All routes are for people who signed in directly (`401` without an identity,
`403` for agents, services, API keys, people of an additional issuer,
`refs`-only tokens and accounts that Hive disabled), and answer with
`Cache-Control: no-store`.

| Route | What it does |
|-------|--------------|
| `GET /v1/push/sender-info` | Flow's public key, for which the device creates a grant at the relay, and the relay's origin (absent when it is off). |
| `POST /v1/me/push-registrations` | Registers a grant (`{"relay":{"registration_id","generation","wake_token","expires_at","device_label"}}`) or an endpoint (`{"unifiedpush":{"endpoint_url","device_label"}}`). `409` when that transport is off, a newer generation is stored, or the person has 32 devices. |
| `GET /v1/me/push-registrations` | The caller's registrations, never with the wake token or the endpoint. |
| `DELETE /v1/me/push-registrations/{registration_id}` | Removes one of the caller's; `204`, also when there is none. |
| `GET /v1/me/notifications?surface=mobile&since=<cursor>&limit=<n>` | One page (50, at most 200) of what still waits for the caller, with the IDs and cursor of the notification stream. |

- **Wakes** come from the stored notifications of the stream, whether or not
  anyone is connected, and survive a restart. Several notifications share one
  wake, so the device reads pages until `has_more` is false. A notification that
  comes after a wake was begun gets another one. A dismissal alone wakes nobody.
- **Rights** are checked before every attempt, with the groups of the person's
  latest sign-in that Flow saw on these routes, and again on every read. While
  Hive has a directory of people, nobody is woken who is disabled in it or
  missing from it.
- **The page** has only what is pending at that moment. `dismissals` names what
  isn't any more (decided, moved on, reassigned, or no longer theirs), up to an
  ID that is never at or above a pending notification of the same item. Someone
  who lost an approver role gets the dismissal of a gate's notification only
  when the item leaves the gate.
- **Relay answers:** `410` removes the registration if its generation is still
  the stored one. `401` with `invalid_token` stops wakes with that token and
  keeps the registration. Another `401`, `429`, `5xx` and network errors are
  tried again after 1 s to 5 min (or `Retry-After`), with the same
  `Idempotency-Key` and a new proof, for as long as something is pending.
- **UnifiedPush endpoints** must be `https` and resolve to public addresses only,
  which is checked again on every connection; redirects are not followed.
- **The key** signs a proof for each request to the relay (DPoP, RFC 9449). Flow
  makes it on first use, keeps it in its database and shares it with no other
  service. The database therefore holds secrets: this key, wake tokens and
  UnifiedPush endpoints.

Failed attempts count in `flow_notifications_failed_total{adapter="push"}`.

## Scope UI

`web/` is the Flow remote for Scope (`@workfort/flow-ui`, SolidJS on
`@voidable/ui`). Build it into the daemon with `go build -tags ui`; it is
served at `/ui/remoteEntry.js` with health at `/ui/health`.

The **Work Items** workspace picks a workflow instance (filtered by the
selected project), shows its items in a pluggable view (`kanban` step
swimlanes or a `list` table), and offers a **New Item** quick-create.
Clicking an item opens the editable detail view at
`/flow/work-items/<id>?project_id=<pid>` (the URL `POST /v1/refs` returns):
title, description, priority, assignee and `fields` are saved through
`PATCH /v1/items/{id}` with `expected_updated_at` (a `409` prompts a reload),
next to transitions, gate approve/reject, links and history.

While a reload would lose work (unsaved work item edits, an open create or
edit dialog, a one-time key being issued or shown), the UI sets
`data-wf-busy="true"` on its mount element. Scope waits for the attribute to
go away before it reloads.

The UI reads these optional keys from `ui_config` (instance first, then
template; the backend never inspects them):

| Key | Meaning |
|-----|---------|
| `default_view` | `kanban` or `list`. Unknown views fall back to `list`. |
| `views` | View IDs offered in the switcher, in order. |
| `card_fields` | Keys shown on board cards (`priority`, `assigned_agent_id`, `id`, `updated_at`, or a `fields` key). Without it, cards show the assignee and a priority other than `normal`. |
| `table_columns` | Columns of the list view (`title`, `step`, `priority`, `assigned_agent_id`, `created_at`, `updated_at`, or a `fields` key). |
| `collapsed_steps` | Step IDs or keys whose board lanes start collapsed. |
| `field_hints` | Typed editors for `fields` keys: a map `{"requirements": {"type": "string_list"}}` or a list of `{key, type, label?, description?, options?}`; `type` is `string`, `string_list`, `enum`, `boolean`, `number` or `markdown`. Other keys remain editable as inferred types or raw JSON. |
| `quick_view` | What the middle of the quick view shows: `{person?, facts?, blocks?}`, see below. |

`quick_view` chooses the content of the window that opens from the action
queue. Its header, status, moves and discussion are the same for every
workflow, and so is the box that says what a gate approves.

```json
{
  "quick_view": {
    "person": {"name": "full_name", "role": "job"},
    "facts": [{"key": "starts_on", "label": "Starts"}, "team", "assignee", "link"],
    "blocks": [
      {"type": "text", "key": "description", "label": "What is wrong"},
      {"type": "pictures"},
      {"type": "progress", "key": "tasks"},
      {"type": "checklist", "key": "tasks", "label": "Before the first day"},
      {"type": "files"},
      {"type": "links"},
      {"type": "response"}
    ]
  }
}
```

- `person`: whom the item is about, above the facts: `{name, role?}`, both keys
  as in `facts`. Without a value for `name` it is left out.
- `facts`: up to 4, each a key or `{key, label?}`. A key is `assignee`, `link`
  (the item's first link), another key that `table_columns` takes, or a
  `fields` key. Without `facts`: `assignee`, `requester`, `due_at`, `link`.
- `blocks`: in the order shown, each `{type, key?, label?}` or only the type. A
  block with nothing to show is left out. Without `blocks`: the instructions,
  description, other fields, files, links and response.
- `text`, `checklist` and `progress` need a `key`: `description` or a `fields`
  key. They can be used more than once, the other types once.
- `checklist` reads the `- [x]` lines of a text, or a list of strings (`[x] `
  in front means done) and `{text, done?, note?}` objects. It is read-only.
- `progress` reads a checklist, `{done, total}`, or a number: a percentage, or
  a count when the block has a `max`.
- `pictures` shows the attached pictures, and `files` then only the other files.
- Entries that are not valid are ignored. Like every key, the `quick_view` of an
  instance replaces the one of its template as a whole.
- A `fields` key that no fact or block names shows only on the item's full page.

The view in use is, in order: the user's last choice (kept in the
browser per instance), then `instance.ui_config.default_view`, then
`template.ui_config.default_view`, then `kanban` when the template has two or
more steps (`list` otherwise).

```sh
cd web && pnpm install && pnpm test && pnpm typecheck && pnpm build
```

### Discovery and slash commands

`GET /ui/health` tells the shell which service owns what: `entity_prefixes` (the
ID prefixes that `POST /v1/refs` resolves: `wi_`, `stp_`, `trn_`, `ins_`), a
symbolic `icon` key (`workflow`) and `commands_path` (`/v1/commands`).

`GET /v1/commands` answers a `workfort.common.v1.SlashCommandManifest`:

| Command | Aliases | Completions |
|---------|---------|-------------|
| `/workitem <id or query>` | `/wi` | `GET /v1/commands/workitem/completions` |
| `/milestone <id or name>` | `/ms`, `/mst` | `GET /v1/commands/milestone/completions` |

The completions take `q` (at most 256 bytes of UTF-8) and `limit` (1 to 15,
default 15; otherwise `400`), and answer a `SlashCommandCompletionsResponse`
with only what the caller may read, as in `GET /v1/items` and
`GET /v1/milestones`. An exact ID comes first, because the shell opens the first
item when the user presses Enter without selecting one. For the same reason a
`q` that starts with `wi_` or `mst_` matches only IDs, never an item that
mentions one. Each `route` is relative to `/flow`.

## Quick start

### Prerequisites

- [Go 1.27+](https://go.dev/)
- [mise](https://mise.jdx.dev/) (`mise install` to set up tooling)

### Build and run

```bash
mise run build
./build/flow daemon
```

#### Logs

Flow writes structured JSON logs at `--log-level` (default `debug`). `--log-output` (env `FLOW_LOG_OUTPUT`, config key
`log-output`) picks where they go:

- `auto` (default): stderr for `flow daemon`, so container runtimes collect them; `$XDG_STATE_HOME/flow/debug.log` for
  every other command, which keeps CLI output clean.
- `stderr`: stderr only; `debug.log` is not created.
- `file`: `$XDG_STATE_HOME/flow/debug.log` only.
- `both`: stderr and `debug.log`.

The daemon's listener lines (`listening on ...`) stay on stdout.

### Health checks

`GET /healthz` and `GET /readyz` are probes for a supervisor, without sign-in: the first answers 200 while Flow serves
requests, the second only while the database answers too (else 503). The status code is the whole answer; the body is empty.

`GET /v1/health` needs no sign-in and answers from cached results, so it is cheap to probe and a slow dependency never
slows it down. It lists each check with its state and the age of the result. It never shows addresses or error text;
the log has the cause whenever a check changes state.

| Status | Meaning |
|---|---|
| `200` | every check passes |
| `218` | degraded: Flow works, but a dependency or a background loop does not |
| `503` | the database does not answer |

| Check | Shown | Fails when |
|---|---|---|
| `db` | always | the database does not answer (`503`) |
| `sharkfin` | Sharkfin is configured or looked up in Pylon | Sharkfin's `/v1/health` cannot be reached or answers 5xx, or Pylon failed when Flow looked Sharkfin up at its start |
| `nexus` | Nexus runs the workers | at least one node cannot be reached or answers 5xx |
| `worker-engine` | `--worker-runtime=local` | the container engine does not answer |
| `loop:<name>` | for each background loop this Flow runs or has switched off | the loop has not ticked for 3 intervals plus the time one pass may take (1 to 10 minutes, by loop) |

The checks of dependencies run in the background every `--health-check-interval` (env `FLOW_HEALTH_CHECK_INTERVAL`,
default `30s`), each with a 5 second limit. The loops are `schedules`, `rule-schedules`, `stale-sweep`, `advisories`, `github-events`,
`github-sync`, `worker-reconciler`, `worker-liveness`, `lease-renewer`, `audit-retention`, `push-wakes` and `oidc-refresh`. A loop
that is switched off (interval 0) counts as healthy. Event streams (the Wake Controller, Nexus worker events) have no
ticks and are not covered.

### Metrics

`--metrics-listen` (env `FLOW_METRICS_LISTEN`, such as `0.0.0.0:17209`) serves Prometheus metrics at `GET /metrics` on a
listener of its own. It is off by default. The listener is plain HTTP without sign-in: bind it to an internal network
only.

| Metric | Meaning |
|---|---|
| `flow_up`, `flow_build_info{version,goversion}` | always 1 |
| `flow_database_up` | 1 if the database answered a ping during the scrape |
| `flow_items{instance,step}` | work items of each active instance at each step |
| `flow_workers_running{instance}` | workers that were started and are not known to have stopped |
| `flow_pending_agent_wakes{waiting_for}` | refused wakes of sleeping agents that are tried again: `room` (no capacity) or `retry` (another failure) |
| `flow_worker_exits_total{instance,reason}` | workers that stopped while their item still needed them |
| `flow_schedule_runs_total{result}`, `flow_rule_runs_total{result}` | runs by result: `succeeded`, `failed`, `skipped` |
| `flow_loop_last_tick_timestamp_seconds{loop}`, `flow_loop_interval_seconds{loop}` | last tick (0 before the first) and interval of each background loop that is on |
| `flow_notifications_failed_total{adapter}` | failed attempts to post to `sharkfin` (messages, notices, question cards) to deliver a schedule's `webhook` or to wake a device (`push`); each retry counts |

There are also the standard `go_*` and `process_*` metrics. `instance` and `step` are keys (the ID where an object has
no key), never titles, people or channels. `reason` is one of `exit_0`, `exit_255`, `exit_other`, `sign_in_rejected`,
`limit_reached`, `reaped` (removed by the runtime), `preempted` (its host was taken away) and `unknown` (gone without an exit code). Counters start at 0 when
Flow starts. While the database is down, the metrics per instance are missing and the rest is still served.

### Usage ranges

`GET /v1/usage/activity?window_start=&window_end=` tells roughly how much the whole of Flow was used in a window, for
Pylon's opt-in usage report. It answers with ranges only, never exact counts, IDs, titles or names:

```json
{
  "flow_items_created": "FLOW_ACTIVITY_BUCKET_ONE_TO_FIVE",
  "flow_items_worked_on": "FLOW_ACTIVITY_BUCKET_SIX_TO_TWENTY",
  "flow_step_changes": "FLOW_ACTIVITY_BUCKET_TWENTY_ONE_TO_HUNDRED"
}
```

- The ranges are 0, 1–5, 6–20, 21–100, and 101 or more. The types are in `workfort.flow.v1` and `workfort.common.v1`.
- Both times are RFC 3339 and required. What happened at `window_start` counts, what happened at `window_end` doesn't.
  A window that is empty or reversed gets 400.
- An item was worked on if it had a step change, a gate decision, a comment or a review. Creating or editing an item, and
  Flow's own system comments, don't count.
- What automation did counts too.
- It needs `usage:read` in a rule for all projects (`"project": "*"`), which gives no access to work items. Bootstrap
  admins may read it too. A Flow that runs without a policy refuses everyone. Flow records nothing extra for it.

### Storage usage

`GET /v1/storage/usage` tells how much Flow stores, for Scope's Fort Storage page. It is the same read-only route on every
service that stores objects, and answers with a `workfort.common.v1.StorageUsage` as ProtoJSON (byte counts are strings):

```json
{
  "service": "flow",
  "as_of": "2026-12-29T10:00:00Z",
  "fort_totals": {"live_bytes": "630", "estimated_reclaimable_bytes": "530"},
  "visible_live_bytes": "630",
  "buckets": [{"kind": "project", "id": "prj_1a2b3c4d", "name": "website", "live_bytes": "500", "estimated_reclaimable_bytes": "400"}]
}
```

- It counts the work item attachments in Flow's media store: uploads, and copies of Sharkfin attachments and Nexus artifacts.
  A copy is Flow's own file, which stays when the original is deleted. Artifacts that weren't copied to an item are only in
  Nexus, which reports them.
- `buckets` are projects and instances (`kind` `project` or `instance`, chosen with `?bucket_kind=`), the largest first.
  They overlap, so don't add them up. Both they and `visible_live_bytes` have only what the caller may read with
  `work_item:read`. Someone who may read only some instances of a project gets those, not the project.
- `fort_totals` needs `policy:operate` in a rule for all projects; others get `fort_totals_withheld`.
- `estimated_reclaimable_bytes` is what deleting every attachment that no gate subject names would free. In a bucket it
  needs `work_item:transition` there and `policy:operate`; without both it is always left out.
- An absent count is unknown, never 0. If Flow doesn't know the size of an attachment, the answer is `incomplete` and has the
  sum of the known ones. A sum too large for a signed 64-bit number is left out, also as `incomplete`.
- Audit archives (`--audit-sink-file`, `--audit-s3-bucket`) aren't measured. While one is configured, an answer with
  `fort_totals` is always `incomplete`, and its totals have only the attachments.
- `pending_gc_bytes` and `locked_backup_bytes` are always absent: Flow doesn't record them.
- `page_size` is 50 by default and at most 200. A `page_token` works for an hour, and only for the same caller and
  `bucket_kind`; otherwise it gets 400.

`flow projects storage [<project>]` shows the projects of this answer.

### Projects' retention and bots

```sh
flow projects update <project> --retention-days 90          # or permanent; older audit events are deleted for good
flow bots list
flow bots get <project>
flow bots create <project> --roles developer,reviewer       # shows the new API key once
flow bots create <project> --api-key-file ./bot.key         # use a key that you already have
flow bots rotate-key <project>                              # the old key stops working
flow bots delete <project>
```

Reading takes `project:read`, changing the retention `project:write`, and changing a bot `bot:manage`. A project has at most
one bot.

### Worker leases

`GET /v1/worker-attempts/{attempt_id}/lease` tells whether a worker attempt (`FLOW_SPAWN_ATTEMPT_ID`) still runs. Hive asks
it before it issues a certificate for the attempt, so that it never has to trust an attempt or an expiry that a caller
names. The answer is a `workfort.flow.v1.WorkerAttemptLease`:

```json
{
  "attempt_id": "spa_4f1c",
  "agent_id": "app-dev",
  "lease_generation": "1",
  "node_id": "node-1",
  "drive_id": "drv_81",
  "active": true,
  "lease_expires_at": "2026-12-28T19:00:00Z"
}
```

- Flow stores the lease right before it starts the worker's VM. It lasts as long as the worker may run
  (the [worker run limit](#worker-run-limit)), or 24 hours if that has no limit. While the worker runs, Flow extends a lease
  that ends within 12 hours by 24 hours.
- `active` and `lease_expires_at` are left out once the lease is over: from the moment a stop, hand-in or restart is
  recorded, before anything is cleaned up, and once Flow learns that the worker died or failed to start.
- An attempt has no lease, and gets 404, if Hive's directory doesn't list its agent as enabled, or if its runtime has no
  node and drive IDs (the local runtime). The same goes for workers that were started before Flow had leases.
- It needs `worker_lease:read`, named in a rule for all projects. `*` and being a bootstrap admin don't give it, and a Flow
  that runs without a policy refuses everyone. It gives no access to work items:

```json
{"project": "*", "principals": ["service-hive"], "capabilities": ["worker_lease:read"]}
```

### Peer intakes

Another fort (a peer) can hand an issue, or the offer of a fix, to one instance (`workfort.flow.v1/peer_intake.proto`).
Flow only records it. There is no work item, and nothing runs, until someone of this fort accepts it.

| Endpoint | Who | |
|---|---|---|
| `POST /v1/instances/{id}/peer-intake` | a peer | Submits. 201, or 200 with the same receipt for a repeated `handoff_id`; 409 if its content differs. |
| `GET /v1/instances/{id}/peer-intake/{handoff_id}` | the peer that submitted it | The receipt: coarse state and `public_note`, no local IDs. |
| `GET /v1/instances/{id}/peer-intakes` | `work_item:read` | Lists intakes, newest first (`state`, `page_size`, `page_token`). |
| `POST .../peer-intakes/{intake_id}/accept` | `work_item:read` and `work_item:write`; a fix also needs `work_item:transition` | Creates the one work item. |
| `POST .../peer-intakes/{intake_id}/decline` | `work_item:read` and `work_item:write` | Declines, with an optional `public_note` for the peer. |

A peer needs both of these, checked on every request:

- `peer:intake`, named in a rule. `*` and being a bootstrap admin don't give it, and without a policy nobody has it.
- An entry in the instance's `peer_intake` config. `principal` is the exact subject that the peer signs in with, and
  `combine_fetch_peer_principal` is the principal that this fort fetches offers with at the peer's Combine:

```json
{"adapter_type": "peer_intake", "config": {"peers": [
  {"principal": "peer-a", "source_fort_id": "fort_a", "combine_fetch_peer_principal": "fort-local-at-a"}
]}}
```

Flow also needs `--fort-id`; without it every submission is refused. Whoever is in the list of any instance can't list,
accept or decline intakes, whatever else the policy gives them.

**An issue** becomes an item at the first step. Its text is another fort's, so automatic start (`auto_start`) skips it:
someone moves it on.

**A fix offer** is accepted with the `import_id` of its import in the local Combine, which must still be in quarantine and
match the offer. The item starts at the step with the key `local_review` and is bound to exactly that revision. It never
gets a worker, also not after rework. The template needs:

- `local_review` as a task step without a worker and without a timed wake
- a gate after it with `approver_role_id`, `required_approvers` of at least 1 and `"subject": {"kind": "peer-revision"}`
- no way to publish that goes around this gate

Give fix offers an instance of their own: only their items can enter such a gate. Before an item enters the gate, someone
promotes the import in Combine to a review branch. Flow reads the import and the tip of that branch again on entry and
right before publishing. If anything differs from what was accepted, or the approval is for something else, it stops with
409 `revision_mismatch`, or with 503 `combine_unavailable` if Combine can't be read. `publish_branch` pushes such an item
only to the upstream branch with the name of its review branch: an `upstream_branch` field with another name, such as the
trunk, is a `revision_mismatch` too.

### Connect via MCP

```bash
./build/flow mcp-bridge
```

### Add to Claude Code

```bash
claude mcp add flow -- flow mcp-bridge
```

## Holds

A hold pauses a worker or a persistent agent. A target is
`worker:wkr_<work item ID>` (for example `worker:wkr_wi_073f0387`) or
`agent:<Hive agent ID>`. Flow sets `FLOW_HOLD_TARGET` to that string in the env
of every worker and of every persistent agent it starts in local mode; the
runner copies it into Sharkfin messages (`sender_metadata.hold_target`) as a
hint, which Flow never trusts.

A new hold starts in state `accepted`, and from then on Flow starts nothing for
the target until the hold is released. The hold is delivered to the runner and,
for a worker, to its Nexus VM at the same time (see Delivery below). Holds are never deleted. Each new hold of a target
gets the next `generation`, which is never reused. Every create and release is
audited (`hold_created`, `hold_released`) with the actor and delegate. A hold
stores no prompts and no secrets. `origin` says who created it (`flow` for
Flow's own API, `nexus` for a Nexus VM hold Flow had not seen).

### Nothing starts while held

While a target has an open hold:

- **Workers.** A start on entering a worker step (also by reject, rework or
  requeue), a start that waits in the spawn queue, its retries and a requeued
  start after a rejected key or sign-in all wait. The item stays in its step;
  `flow items worker inspect` and `flow workers list` show the worker as `held`
  (not `waiting_for_slot`), and a held start holds no other start back. Flow
  posts no waiting notice for it. `flow items worker restart` (and a
  `restart_worker` rule) is refused with "release the hold first" and leaves the
  running worker alone. `auto_start` passes the item over and leaves it in its
  first step.
- **Agents.** Wake controller wakes, local agent starts (`POST /v1/runtime/agents/{id}/start`)
  and wakes through Hive answer `held` instead of starting the agent; the wake
  controller stays quiet about it. The auto switch neither switches nor wakes a
  held agent.

After a switch, the auto switch wakes the agent only if it needs it: when its old
account was exhausted or refused (it may have been cut off), or when it has work
under way or an item waiting for its review. It adds no wake when an
unacknowledged one already waits, because that one reaches the agent by itself.
Other agents are switched silently.

Releasing the hold lets the next start through: a held worker start is tried
at once, and the next wake or auto-switch pass starts a held agent again. When
Flow can't read the holds, it treats the target as held and starts nothing.

Bodies are `workfort.flow.v1` messages as ProtoJSON (`Hold`,
`CreateHoldRequest`, `ReleaseHoldRequest`, `ActiveHoldResponse`,
`HoldConflict`):

| Route | Answer |
|-------|--------|
| `POST /v1/holds` | `201` with the new hold, or `200` with the target's open hold (one open hold per target) |
| `GET /v1/holds/{id}` | The hold, or `404` |
| `GET /v1/holds?target=<kind>:<id>&active=true` | `{"active":true,"hold":{...}}`, or `{"active":false}` (never `404`) |
| `POST /v1/holds/{id}/release` | `200` with the released hold; `409` `HoldConflict` with `stale_generation` or `already_released` |
| `POST /v1/delegated/holds` | For services that act for a person: as `POST /v1/holds` (see [Holding for a person](#holding-for-a-person)) |
| `POST /v1/delegated/holds/{id}/release` | For services that act for a person: as `POST /v1/holds/{id}/release` |

Permissions:

- `agent_control:hold`, `agent_control:release`: people only. Agents and
  services are always refused, whatever the policy grants them, and so is the
  target's own key. Every instance's runtime `worker_identity` and
  `routing_agent` names count as agents whatever Hive says, so workers never hold
  or release. A person holding an API key under their own name counts as a person
  only once Hive's agent list has loaded at least once; until then Flow answers
  `503` ("Flow can't check yet whether this caller is a person; try again"). OIDC
  people are not affected.
- `agent_control:delegate_hold`, `agent_control:delegate_release`: a service may
  hold, or release, for a person (next section). Neither includes the other.
- `agent_control:read`: `GET` the holds. It gives no right to hold or release.

A worker's hold belongs to its work item's project. An agent's belongs to no
project: only rules with `"project": "*"`, or with `"project": "agent:<Hive agent
ID>"` for exactly that agent, apply. A rule for one agent can only give
`agent_control:` permissions, and no project may be named `agent:...`.

```sh
flow holds create worker:wkr_wi_073f0387 --reason "check the deploy"
flow holds active worker:wkr_wi_073f0387
flow holds get hld_1a2b3c4d
flow holds release hld_1a2b3c4d --generation 1
```

### Holding for a person

A service such as Sharkfin holds and releases for a person only through
`POST /v1/delegated/holds` (`CreateDelegatedHoldRequest`) and
`POST /v1/delegated/holds/{id}/release` (`ReleaseDelegatedHoldRequest`, whose
`hold_id` must be the one in the path). `POST /v1/holds`, its release and the MCP
tools refuse every service, whatever `actor` they send. Flow checks all of this on
every request, also on one that is sent again:

- **The service** has a client certificate or an API key for its own name, is
  listed in `--service-principals`, and is no agent or worker. OIDC tokens don't
  count. A rule must name the capability, the service by its exact name, and one
  project by ID or one agent. `*`, groups, teams, prefixes, project names,
  `"project": "*"` and `--bootstrap-admin` never give it, and Flow refuses to save
  a rule that tries:

  ```hujson
  {"project": "prj_75d5508a", "principals": ["sharkfin"],
   "capabilities": ["agent_control:delegate_hold", "agent_control:delegate_release"]},
  {"project": "agent:agt_1a2b3c4d", "principals": ["sharkfin"],
   "capabilities": ["agent_control:delegate_hold"]},
  ```

- **The target** is a worker whose work item has a project now, or the exact ID of
  one agent in Hive's directory.
- **The person** is `actor_issuer` and `actor_subject`: the exact `iss` and raw
  `sub` of their verified token. The issuer is `--oidc-issuer` or one of
  `--oidc-extra-issuers`. A person of the main issuer must be in Hive's directory,
  once, under a name that nobody else has. A person of an additional issuer has the
  subject `<subject_prefix><sub>` in the policy, and a rule or group must list
  exactly that subject unless Hive's directory has it. The person needs
  `agent_control:hold` or `agent_control:release` themselves. Groups that only
  their sign-in token gives don't count.

The hold records the person with issuer and subject, and the service, for the hold
and for the release; so does the audit trail. Holds from before this have no issuer.
Refusals are `400` for a missing field or another `hold_id`, `403`, `409` as above,
and `503` while Flow can't read Hive's directory. Releasing a hold of origin `nexus`
records the person in the audit trail only: the hold itself names who Nexus reports.

**Upgrading:** `agent_control:delegate` gives nothing any more, and is not turned
into the two new permissions. List the rules that name it, and who uses them, before
you upgrade; then add rules as above for the services that still need them:

```sh
flow policy rules list | jq '.[] | select(.capabilities | index("agent_control:delegate"))'
```

### Delivery

The runner pulls its holds; Flow never pushes to it:

| Route | Answer |
|-------|--------|
| `GET /v1/holds?target=<kind>:<id>&active=true&wait=30s` | Long-poll: answers as soon as a hold opens, or `{"active":false}` after `wait` (at most `30s`) |
| `GET /v1/holds/{id}?wait=30s` | Long-poll: answers when the hold's state changes (the runner waits for `released`, then checks `hold_id` and `generation`) |
| `POST /v1/holds/{id}/runner-status` | Body `workfort.adjutant.v1.RunnerControlStatus`; `200` with the hold, `409` `HoldConflict` with `stale_generation`, `attempt_mismatch` or `already_released` (nothing changes) |

The target's runner may call these without `agent_control:read`: one of the
instance's `worker_identity` names for a worker, the agent itself for a
persistent agent. Only the runner may send `runner-status`, and only for the
hold's generation and the target's current attempt. Runner acks move a hold
forward only (`holding`, then `quiesced`, or `partial`; `refused` is recorded
and the hold stays). They never release or shorten it. A runner that doesn't
confirm `quiesced` within the confirm window (`--hold-confirm-window`, default
30 seconds) leaves the hold `partial`.

Attempts: Flow mints a new `FLOW_SPAWN_ATTEMPT_ID` before every worker VM create
(start, restart and rework) and records it with the VM ID Nexus answered. A
worker's attempt is that pair. Flow never sets `NEXUS_VM_ID`. A persistent
runner sends its incarnation in `X-Flow-Runner-Attempt` on every long-poll, and
Flow keeps the newest one.

At the same time as the runner, Flow holds the worker's VM in Nexus (`POST
/v1/vms/{id}/hold` with `HoldVmRequest`). It never waits for the runner first.
Nexus VM hold webhooks (`vm.held`, `vm.paused`, `vm.released`) update the hold. A
pause that wins before the runner confirmed leaves it `paused_unconfirmed`. A
Nexus hold Flow hasn't seen opens a hold of origin `nexus` (actor: the Nexus
principal). Releasing a hold releases the VM hold for that generation with no
thaw: a paused VM is stopped, and its next start is a fresh launch. A hold
released while Nexus still answers its hold request is released in Nexus as soon
as the answer arrives. Releasing a
`nexus` hold releases it in Nexus, and the hold stays open until Nexus reports it
released.

After a release of a `paused_unconfirmed` hold, Flow starts nothing for the
worker (queued starts and restarts wait, shown as `held`) until Nexus reports
its VM stopped: a `vm.stopped` or `vm.deleted` webhook, or an `exited` or
`reaped` VM event for that VM. When no such event arrives, Flow reads the VM
from Nexus itself (first after `--hold-stop-poll`, default 15s, then backing
off to 2 minutes): a stopped, deleted or missing VM ends the wait the same way.
While Nexus can't be read, the worker keeps waiting. The next start is a fresh
launch with a new spawn attempt.

### Hold events (outgoing webhooks)

Flow sends every hold state change to the services subscribed to it, such as
Sharkfin (to update a hold card) and Hive. A new hold is `hold.accepted`, and
each change of `state` after it is `hold.<state>` (`hold.holding`,
`hold.quiesced`, `hold.partial`, `hold.paused_unconfirmed`, `hold.released`). A
delivery update that changes no state sends nothing. The body is a Standard
Webhooks envelope (`{"type", "timestamp", "data"}`) whose `data` is a
`workfort.flow.v1.HoldEvent` in ProtoJSON: the hold after the change and
`previous_state` (empty for `hold.accepted`). Like the hold, it carries no
prompts and no secrets. To fill a card when it opens, read
`GET /v1/holds?target=<kind>:<id>&active=true`.

Subscribers are runtime-wide (there is nothing to configure per item), in
Flow's config file:

```yaml
webhook-subscribers:
  - id: sharkfin
    url: https://sharkfin.example/api/v1/webhooks/flow
    secret_file: /run/secrets/flow-sharkfin-webhook   # whsec_<base64>
    events: ["hold.*"]          # exact type, prefix.* or *
    principal: sharkfin
```

or in a YAML or JSON file with the same list given with
`--webhook-subscribers-file` (it replaces the config file's list). Every field
is required. When a policy is active, a subscriber only gets the events of
targets its `principal` may read (`agent_control:read`). Flow refuses to start
with an invalid subscriber or secret.

Each request carries `webhook-id`, `webhook-timestamp` and `webhook-signature`
(`v1,<base64 HMAC-SHA256 of "<id>.<timestamp>.<body>">` with the subscriber's
secret). Events wait in a durable outbox (SQLite or Postgres) and survive a
restart. A 2xx answer delivers the event; anything else is tried again with the
same `webhook-id` (receivers drop repeats), after `--webhook-retry-base` (5s),
doubling up to `--webhook-retry-max` (10m). A hold's events reach each
subscriber in order: the next one waits until the one before is delivered or
given up. After `--webhook-max-age` (24h) Flow gives up on an event and audits
it as `webhook_delivery_failed` (subscriber, `webhook-id`, type, attempts,
last error; never the body).

Delivered and given-up events stay in the outbox for `--webhook-retention`
(default `168h`, 7 days, counted from the event) and are then deleted; Flow
checks once an hour and at start. Pending events are never deleted.

## Authorization policy

Policy (`groups` and `flow` capability rules) lives in Flow's database as
immutable revisions. `--policy-file` only seeds it: if the database holds no policy
at startup, Flow imports the file once as revision 1 (source `policy_file_seed`),
with its comments and unknown keys, and refuses to start if the file is missing or
not valid. The checks are those of `flow policy import`. From then on Flow never
reads the file again, not even on SIGHUP, and the flag can be removed. A local-mode
seed comes first.

- `--bootstrap-admin` / `FLOW_BOOTSTRAP_ADMIN`: comma-separated principals that
  always hold every capability, whatever the policy in the database says. Set it
  so that no import can lock you out. Flow logs them at every start and never
  writes them to the policy.
- `--require-policy` / `FLOW_REQUIRE_POLICY`: while no policy is active, deny
  everything except to bootstrap admins, instead of allowing everything. Set it on
  servers that people outside the team can reach. `/v1/health` then has a `policy`
  check, and the `metadata` of `/ui/health` has `policy_required` and
  `policy_active`, with `status` `degraded` while none is active.
- `policy:read`: read the policy, its history, and dry-run checks.
- `policy:operate`: makes an admin. Any change, including import, replace and
  rollback, except to who is a super admin (see below). In a rule for all projects it also includes every other
  capability, [with few exceptions](#what--gives-and-privileged-capabilities), and those that later versions add.
- `policy:super_admin`: also decides who is a super admin. It adds nothing else to
  `policy:operate`, which it includes. `*` in a rule for all projects includes it.

```sh
flow policy import permissions.hujson      # replaces the whole policy
flow policy groups add-member <group> <principal>
flow policy eval work_item:write --username <name> --project <project>
flow admin policy import --db <dsn> permissions.hujson --tests flow-tests.hujson
```

**What only a super admin may change.** Super admins are the bootstrap admins and everyone a rule gives
`policy:super_admin`, or `*` on all projects. `policy:operate` without `policy:super_admin` may change everything else in
the policy, for everyone and with every other capability, `policy:operate` and
[privileged](#what--gives-and-privileged-capabilities) ones included. On every route, in MCP and in the CLI, Flow refuses
with `403`:

- adding, changing or removing a rule that gives `policy:super_admin`, or `*` on all projects;
- changing a group that such a rule names.

The policy API lists these rules and groups as `protected`. The group `admin` is one only if such a rule names it.
Rule IDs don't count, so a document without them can be imported.

**API keys.** Creating a key (`POST /v1/keys`) needs `bot:manage`. With `policy:operate` as well, it may be for anyone but
a super admin, by subject or username, or a group of super admins: those need `policy:super_admin`. Other
callers may only create the first key of a new identity without rights: no key (revoked ones count), no audit event, not
in Hive's directory, not a configured service, and neither it nor the key's groups named in the policy. Rules for `*` do
not count. While Hive cannot be reached, only super admins can create keys.

A new key is an agent's if its principal is exactly the ID of an agent in Hive, and no person has that name. Only such a
key can publish and merge as the agent. Keys from before this version, and keys made while Hive did not answer, are not
marked: create a new one. `flow admin key create --agent` marks a key without asking Hive.

**Protected templates and instances.** `protected: true` on a template or instance lets only `policy:operate` change
or delete it: its gates, transitions, configs and rules, moves, and `flow config apply` too. Setting and clearing the
mark needs `policy:operate` as well. Use it for gates that release code or grant access. Work items move as before.
An instance follows its template, so protect both. A project with a protected instance can only be deleted by an
admin.

```sh
flow templates update <template> --protected
flow instances update <instance> --protected          # --protected=false clears it
```

A rule's `project` is one of:

- `*`: every project, and operations that belong to none.
- `self`: the caller's own project.
- a project name, or a pattern for names such as `app-*`. The rule stops matching when the project is renamed.
- a project ID (`prj_...`), which must be exact: patterns never match an ID. The rule survives a rename.

**Rules by ID had no effect before this was fixed** (Flow v0.41.0 and older): real requests compared rules with the
project's name only, while `flow policy eval` and `flow policy check` said "allow". Such rules now grant what they say,
so review them before upgrading. A policy that has every rule in both forms grants the same as before.

**Rules for some instances:** `instances` limits a rule to workflow instances of its projects, each by ID (`ins_...`)
or key, both exact. Without it the rule covers every instance, as before.

```hujson
{"id": "testers", "project": "software", "instances": ["feedback"], "principals": ["group:testers"],
 "capabilities": ["instance:read", "work_item:read", "work_item:write"]}
```

- Such a rule can give `instance:read`, `work_item:read`, `work_item:create`, `work_item:write`, `work_item:transition`,
  `ceremony:link` and `peer:intake` only, and not `*`.
- Items of other instances stay hidden everywhere: lists, search, boards, refs, comments, files, workers, MCP and the
  notification stream. A milestone is readable if one of the readable items is in it, and shows only those.
  It opens no other team or org milestone (see **Milestones** below).
- `work_item:write` in it allows what `work_item:create` does, nothing else. Moving, approving,
  rejecting, assigning, editing and linking items, deleting files, adopting pull requests and gate cards need
  `work_item:transition`. In a rule without `instances`, `work_item:write` includes `work_item:transition`.
- Saving or importing a policy replaces each key by the instance's ID, so the rule stays with the instance when its key
  changes. A key that names no instance stays as written, with a warning. Policies
  saved by older versions keep their keys until the next save; there, a key can be given to another instance later, by
  whoever has `instance:write` there. `GET /v1/policy/shared` always lists the grants of existing instances by ID.
- `flow policy rules add --instance <id-or-key>` and `flow policy eval <capability> --instance <id-or-key>` take
  instances too; in `flow policy check` tests, give both `instance` (the key) and `instance_id`. Flow warns about rules
  that name an unknown instance.

**Only creating items:** `work_item:create` allows creating items, always in the first step, and commenting on items (with
files). It never allows moving, approving, rejecting, assigning, editing or linking existing items, in a rule with or
without `instances`. `work_item:write` includes it. Give it with `work_item:read` to an agent that only proposes work:

```hujson
{"id": "proposals", "project": "software", "instances": ["backlog"], "principals": ["architect"],
 "capabilities": ["instance:read", "work_item:read", "work_item:create"]}
```

The creator sets the new item's fields, assignee and place in the backlog. In an instance with `"auto_start": true`,
Flow itself starts ready items, new ones included, so there a new item can start a worker unless it is created in the
icebox.

**Milestones:** a project milestone needs `work_item:read` or `work_item:write` on its project. Creating and changing a
team or org milestone needs `work_item:write` on `*`. Reading one needs less:

- A team milestone: membership of the team in Hive's team directory, or `work_item:read` on one of the projects that
  the directory lists for the team. A Hive project is the Flow project with the same ID or, if there is none, the one
  whose key or name is the Hive project's name. While Hive does not answer, only `work_item:read` on `*` counts.
- An org milestone: `work_item:read` on any project.

The items of a milestone are always checked one by one, so each caller sees only those they may read.

`GET /v1/items/{id}` answers `can_write` (the caller may change the item) and `can_comment`.

No project can be created with, or renamed to, a name that starts with `prj_`. A project that already has such a name
is matched by its real ID, never by a rule that happens to equal its name. Flow warns about rules with an ID that no
project has: in its log at startup and on every policy change, and in the `warnings` of the response to the change.

`flow policy eval` looks up `--project` and `--caller-project` (ID or name) like a real request does; an unknown project
is an error. `flow policy check` runs without a server and cannot look anything up, so give tests both forms:

```hujson
{"tests": [
  {"name": "bob reads flow", "username": "bob", "capability": "work_item:read",
   "project": "flow", "project_id": "prj_75d5508a", "expect": "allow"},
]}
```

`project` is always the name there. `check` warns about a test that has only one of the two while the policy has rules
of the other form.

#### What `*` gives, and privileged capabilities

In a rule for all projects (`"project": "*"`) the capability `*` gives everything, privileged
capabilities included, except those marked below as never given by `*`, which a rule must name. `policy:super_admin` in
such a rule gives the same, and `policy:operate` the same without `policy:super_admin`. This also holds for capabilities
that later versions add, so admins need no policy change after an upgrade. In a rule for anything else (a name, a pattern, an ID or `self`) it gives every ordinary
capability on those projects and never a privileged one. To give a privileged capability on one project, name it in the
rule. Privileged are `policy:read`, `policy:operate`, `policy:super_admin`, `provider:manage`, `audit:read`,
`worker_trace:read`, [`usage:read`](#usage-ranges), [`worker_lease:read`](#worker-leases) (never given by `*`), [`peer:intake`](#peer-intakes) (never given by `*`), [`settings:read` and `settings:write`](#runtime-settings) (only in rules for all projects), `agent_control:delegate_hold`, `agent_control:delegate_release`
(these two are never given by `*`, see [Holding for a person](#holding-for-a-person)), `provisioning:delegate_create`, `provisioning:delegate_cleanup` (never given by `*`, see [Project setup and publishing](#project-setup-and-publishing)), `bot:manage`, `forge:merge`, `schedule:write`, `agent:schedule`, `agent:wake`,
[`wake:resource_share`](#resource-shares), `runtime:agents:write`, `webhook:receive:sharkfin`, `webhook:receive:combine` and the
[`ceremony:` capabilities](#hardware-key-ceremonies) (`ceremony:deliver` is never given by `*`). Earlier versions also gave
`audit:read`, `worker_trace:read`, `agent_control:delegate`, `bot:manage`, `forge:merge`, `schedule:write` and
`agent:schedule` with `*` on one project, so before upgrading, check the rules that this lists, and name what their
principals still need:

```sh
flow policy rules list | jq '.[] | select(.project != "*" and (.capabilities | index("*")))'
```

A rule's principal is a subject or username, `group:<name>`, `team:<slug>`, `*` (everyone), or a prefix such as
`local-worker-*`. `team:<slug>` is a Hive team: Flow reads its members from Hive's directory (`team:read`) and keeps them
for 15 seconds. A person never counts as an agent of the team with the same name, nor an agent as a person. While Hive
does not answer, or if two teams have the slug, the rule matches nobody. A group of a sign-in token, and a person of an
additional issuer, never counts as a team or member. Changing the policy itself still needs `policy:operate` from another kind of principal.
A prefix matches the caller's subject only, never the username, which people may be able to choose. Any other use
of `*`, including in group members, is rejected when a policy is written. Policies stored by older versions still
load; such entries match nobody and are logged as a warning. Minting a key whose name matches a prefix rule needs
`policy:operate`, or `policy:super_admin` if the rule makes super admins.

Grant `*` and privileged capabilities to policy groups or named principals, not to `team:<slug>`: team leads choose the
members of a team in Hive. `flow policy check`, the `warnings` of a policy change and the shared policy API (code
`privileged_team_grant`) name every rule that does. It is only a warning, so the policy can still be saved.

A rule for `*` also reaches outside testers. `flow policy check`, the log and the `warnings` of a policy change
name every such rule. [docs/examples/tester-policy.hujson](docs/examples/tester-policy.hujson) is a starting point for
testers, with [tests](docs/examples/tester-policy-tests.hujson) that they get nothing outside the feedback project.

Callers signed in by an additional OIDC issuer cannot make Flow [copy a Sharkfin attachment](#copying-sharkfin-attachments)
(403), whatever they may read in Sharkfin. They can upload files.
They cannot create or change schedules or create wakes either (403), whatever the policy grants. They can still list and
delete schedules they already have. A step's `timed_wake` works for their items as for any other, since the template
decides it.

The offline `flow admin policy import` writes to the database directly; send the
running daemon SIGHUP (or restart it) afterwards. A single daemon per database is
assumed.

With no revision, no policy file to seed one and no bootstrap admin, policy is inactive:
authenticated callers have full access, as before, unless `--require-policy` is set.

### Webhook permissions

While a policy is active, each source needs its own capability to deliver webhooks, in a rule for all projects
(`"project": "*"`). A source with only its own capability cannot send events to another source's route.

| Route | Capability |
| --- | --- |
| `POST /v1/webhooks/sharkfin` | `webhook:receive:sharkfin` |
| `POST /v1/webhooks/combine` | `webhook:receive:combine` |

Plain `webhook:receive` is deprecated and gives nothing: no route accepts it. Before you upgrade, give Sharkfin
`webhook:receive:sharkfin`, or its events, including answers to gate cards, get 403. Policies that still name
`webhook:receive` load, and each such rule is logged as a warning. A policy created from an older seed file lists the capabilities of `admin`
identities one by one, so add the new ones there if such an identity delivers webhooks.

### Shared policy API

Flow serves `workfort.policy.v1`, the policy API that all WorkFort services share, under `/v1/policy/shared`. `GET /ui/health` lists it in `capabilities` and `capability_base_paths`. The routes under
`/v1/policy` are unchanged. Reading, `validate` and `eval` need `policy:read`; saving and rolling back need `policy:operate`.
Without `policy:super_admin`, a change of who is a super admin is refused with `403`, as in `/v1/policy`.

| Route | Returns |
| --- | --- |
| `GET /v1/policy/shared` | The current policy, structured and as its source, and whether you may save (`can_replace`) |
| `GET /v1/policy/shared/capabilities` | Every permission with a label, a description, whether it is privileged, and whether a project can narrow it. `bundles_supported` is `false`: Flow does not accept shared bundles |
| `GET /v1/policy/shared/revisions?before=&limit=` | Saved revisions, newest first (50, at most 200). Pass `next_before` as `before` for the next page |
| `GET /v1/policy/shared/revisions/{revision}` | One revision. If it is not valid any more, only its source |
| `PUT /v1/policy/shared` | Saves a draft, structured or HuJSON: `200`, `422` with a report if it is invalid or a test fails, `409` if `base_revision` is not current, `403` if you may not make this change |
| `POST /v1/policy/shared/validate` | The same report, without saving. An admin who is not a super admin also sees what they may not change, as `policy_admin_required` |
| `POST /v1/policy/shared/rollback` | Saves an earlier revision as a new one, with the same checks and status codes |
| `POST /v1/policy/shared/eval` | Who may do what, and why (see below) |

Permissions have three-part names there, such as `flow:work_item:write` for `work_item:write`,
`flow:runtime_agents:write` for `runtime:agents:write` and `flow:webhook_receive:combine` for
`webhook:receive:combine`. Rules still use today's names, which are listed as `aliases`.

- `*` stays `*` in a rule for all projects. In any other rule it becomes one grant per ordinary permission with the
  rule's `project` as scope, never a privileged one. Permissions that no project can narrow, such as `template:read`,
  are left out, because a rule for some projects never gives them.
- `hujson` is the stored document, with its comments and the keys Flow does not use, and `sha256` is its hash (not the
  one in `GET /v1/policy`). Revisions saved before this was stored get a document written from their groups and rules.

How a policy is saved:

- A HuJSON draft is stored as it is. Flow only adds missing rule IDs and replaces workflow keys by IDs.
- A structured draft changes groups, rules and tests. Other top-level keys stay, and so do the comments of groups and of
  rules with an `id`. The report counts the others, which are lost, in `comments_dropped`. Changes through `/v1/policy`
  edit the document in the same way, but leave its tests alone.
- `*` stays `*`, also in a rule for one project whose grants did not change. A new `*` must have no scope.
- A Flow rule has one scope. A structured rule with grants for several is saved as several rules (`<id>-2`, ...), with
  the warning `rule_split`.
- A structured draft with bundle assignments, or with a permission pattern other than `*`, is refused: Flow does not
  apply those yet. In a HuJSON document, `bundle_assignments` is kept like any key that Flow does not use.
- A rollback restores the whole document of that revision. If it was saved without one, only its groups and rules.

The document can have tests. They run before every save and rollback here, and nothing is saved if one fails.
`/v1/policy` and `flow admin policy import` keep them in the document but do not run them:

```jsonc
"tests": [
  {"name": "outsiders", "principal": "eve", "resource": {"project": "flow"}, "deny": ["flow:project:read"]}
]
```

`principal` is one name, taken as both subject and username. Rules for `self`, and groups that only a sign-in gives, do
not apply to it. A test that Flow cannot read, such as another service's in a shared file, is an error here. The separate files of `flow policy check` work as before.

`eval` uses the matching of the real checks. What is set in the body picks the question:

| Body | Answer |
| --- | --- |
| `principal` and `permission` | One decision with all its `sources`, or a `denied_reason` |
| `permission` | Everyone who may, by name, with `total`. Pages of `limit` (50, at most 200), narrowed by `principal_query` |
| `principal` | One decision for each permission |

- `resource` is what they act on: `{"project": "flow", "instance": "ins_d9bc4ccc"}`: a project by name or ID, a workflow by
  key or ID. A rule for some projects or workflows does not match when that key is missing. With `"anywhere": true` instead, any will do.
- A `page_token` is for one query and one policy: `409` means that the policy changed, so start again.
- `draft` evaluates an unsaved policy, structured or HuJSON. One that is not valid is a `400`.
- A source's `kind` is `rule`, `super_admin` (a member of the group `admin`, through a rule that gives it everything or
  `policy:super_admin`), `bootstrap` (`FLOW_BOOTSTRAP_ADMIN`) or `no_policy` (no policy is active, so checks are off).
- Flow knows the people and agents in Hive's directory, holders of API keys (with the groups and project of their keys),
  configured services, and every name in the policy. It does not know groups that only a sign-in gives, so a rule for
  such a group shows nobody.
- A grant to everyone is listed as `*`, and one to a prefix also as written (`ci-*`). Flow cannot resolve `team:<slug>`
  yet: the list shows it as it is, and it gives nobody anything (`team_membership_unknown`).
- `eval` is about the policy only. Holds, for example, can also refuse agents that the policy allows.

### Sign-in issuers and names

`--oidc-issuer` and the other `--oidc-*` flags configure the main issuer, for internal people. More issuers, for
outside people such as testers, go into `oidc-extra-issuers`: a list in the config file, or the same list as JSON in
`FLOW_OIDC_EXTRA_ISSUERS` or `--oidc-extra-issuers`.

```yaml
oidc-extra-issuers:
  - issuer: https://testers.example.com   # must equal the token's iss exactly
    client_id: flow                       # this or audiences is required
    # Optional, with their defaults:
    # audiences: []
    # jwks_url: ""                        # default: OIDC discovery
    # jwks_cache_file: ""                 # a file of its own
    # ca_cert: ""
    # groups_claim: groups
    # subject_prefix: "tester:"
    # username_prefix: ""                 # none: usernames stay as they are
    # groups_prefix: "tester:"
```

A token goes to the issuer that its `iss` claim names; any other issuer is refused. For an additional issuer:

- The subject becomes `tester:<sub>` and every group `tester:<group>`. The username stays as it is, so that `@bob` works
  in chat. Policy rules match `tester:<sub>`, `tester:*` (all its people) or `group:tester:<group>`.
- A rule or policy group with a plain username (`bob`) never matches its people, whatever they are called. Only with a
  `username_prefix`, such as `t-`, do rules also match their usernames (`t-bob`).
- Its people are never agents, services or bootstrap admins, whatever the token claims.
- Only `policy:operate` may mint an API key for such a name or group. A key whose principal starts with the subject
  or username prefix, in any case, has the same limits as the person. Nobody can mint one for a username without a
  prefix that Hive lists for such a person: use `tester:<sub>`.
- Two additional issuers need different subject and group prefixes, and different username prefixes if both have one.
- Without a `username_prefix`, someone who answers a gate card in chat counts as external unless Hive's directory shows
  that the handle is internal. A handle that several enabled people or agents have is refused.
- Flow does not start without an active policy, since everyone has full access then.
- Nobody from the main issuer can sign in with a username or subject that starts with one of these prefixes, in any
  case: they get `403`, as below, even if the token marks an agent.

Before adding an issuer:

1. **Review the rules for `*` (everyone).** They apply to its people too.
2. **Do not rely on `team:<slug>` rules.** They never match its people. Use `tester:<sub>`, `tester:*` or
   `group:tester:<group>`, or list `tester:<sub>` in a policy group. If you relied on the earlier default prefix `t-`, set
   `username_prefix: "t-"` or change rules for `t-<name>` first: they match nobody otherwise.
3. **Set `--service-principals`**, for example `combine,sharkfin,hive`. Until then nothing keeps people from signing in
   under a service's name; only agents are read from Hive.
4. **Check agents and services that sign in through the main issuer under their own name.** Without the `type` claim
   described below they get `403`. API keys and mTLS are not affected.

With a `username_prefix`, also rename main-issuer accounts whose username starts with it.

Nobody can sign in through OIDC under the name of an agent, a service or another person in Hive's directory, because
rules, gates and assignments match names. This also holds between issuers: the account that Hive lists keeps the name. Such a sign-in gets `403` with the reason, and a `sign-in refused` log entry. Names are compared without regard
to case against the people and agents in Hive's principal directory (reread about every minute), `--service-principals`
(comma-separated; Hive does not list services) and Flow's own `bot_` and `system:` names. An API key under a person's
own name is not a conflict. A main-issuer token may carry such a name if its `type` claim (`--oidc-agent-claim`) is
`agent`, `service` or `bot`, so only administrators may be able to set that claim.

If Hive's directory cannot be reached, Flow uses the last list it read. If it has none since it started, people can
still sign in, unchecked against these names, and Flow logs a warning. Until then, people of an additional issuer
without a `username_prefix` go by their subject (`tester:<sub>`) instead of their username. Sign-ins wait two seconds for Hive at most.

## Embedding in another Go program

`github.com/Work-Fort/Flow/pkg/embed` runs Flow inside another program, for example next to the other services of a fort
in one binary. It serves the same HTTP handler on the same database schema as `flow daemon`, so a database can move
between the two. It binds no port, reads no flags, environment or config files, handles no signals, and never ends the
process.

```go
m, err := embed.Start(ctx, embed.Config{
	FortID: "fort-1", DatabaseDSN: dsn, RequireAuth: true, RequirePolicy: true,
	OIDCIssuer: issuer, OIDCAudience: "flow", PolicyFile: "policy.hujson",
})
if err != nil {
	return err
}
srv := &http.Server{Addr: addr, Handler: http.StripPrefix(m.Prefix(), m.Handler())} // below /flow
srv.RegisterOnShutdown(m.CloseStreams) // else Shutdown waits for open event streams
// ...
err = errors.Join(srv.Shutdown(ctx), m.Close(ctx))
```

- Several modules can run in one process. Each needs a database of its own or, on Postgres, a schema
  (`?search_path=<schema>` in the DSN).
- `DataDir` is the parent of the default directories for bot keys (`bot-keys`) and attachments (`media`). `PublicURL` is
  the address other services reach the handler at, including its prefix.
- With Postgres and `MediaS3` or `MediaInDatabase`, Flow writes nothing to the local disk, not even temporary files, and
  ignores `DataDir` and `MediaDir`. Only `BotKeysDir` and `AuditSinkFile` still name files to write, if you set them.
- Without `BotKeysDir` (or a `DataDir` that it follows from), a bot's key is only in the answer that creates or rotates it.
- `EnableMTLS` or `MTLSSANSuffix` turns on `MTLSHandler()`, for callers that sign in with a client certificate. Serve it
  only on a TLS listener that verifies those (`tls.RequireAndVerifyClientCert`). Otherwise it is nil.
- `MetricsHandler()` serves the module's own Prometheus metrics, without sign-in. `ReloadPolicy` does what `SIGHUP` does
  for the daemon.
- `HTTPTransport` takes the requests to Pylon, Hive, Sharkfin and Combine, so that they can be answered in the process.
- Without `Nexus`, Flow starts no workers or jobs.
- `MediaS3` keeps attachments in a bucket, below `Prefix`, which defaults to the `FortID`; with its `Direct`, files go
  [straight to and from the bucket](#direct-uploads-and-downloads). `MediaInDatabase` keeps them in the database. Both need
  a `MediaSigningSecret`.
- A file whose size isn't known beforehand goes to the bucket as a multipart upload. Flow aborts one that fails, but not
  after a crash, so give the bucket a lifecycle rule that aborts incomplete multipart uploads.
- `MediaQuota` accounts for the bytes of all attachments in a quota that other services of the fort can share. Flow
  reserves the size before an upload starts, commits it with the attachment, and releases it once the file is deleted. It
  repeats calls after errors, so each must be idempotent for its ID.
- `Logger` gets the start and stop of the module. Flow's other messages still go to the default logger of
  `github.com/charmbracelet/log`, which the whole process shares.
- Build with `-tags ui`, after `mise run build:web`, to include the web UI.

## Architecture

See [docs/2026-04-03-flow-architecture-design.md](docs/2026-04-03-flow-architecture-design.md) for the full design document.

### Project layout

```
cmd/
  daemon/        -- HTTP server, systemd service
  mcp-bridge/    -- stdio-to-HTTP MCP bridge
  admin/         -- CLI admin commands
domain/          -- Core types, port interfaces, business rules
media/           -- Work item attachment store (disk, database or S3) and signed /media URLs
infra/
  combine/       -- Combine Git forge adapter
  github/        -- GitHub Git forge adapter (future)
  sharkfin/      -- Sharkfin chat/bot adapter
  hive/          -- Hive identity adapter
  sqlite/        -- SQLite store
  postgres/      -- PostgreSQL store
  httpapi/       -- REST API handlers
  mcp/           -- MCP tool handlers
```

## License

Apache-2.0 (see [LICENSE.md](LICENSE.md))
