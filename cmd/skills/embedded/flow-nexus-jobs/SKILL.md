---
name: flow-nexus-jobs
description: Run Nexus jobs (builds, renders, other batch work) as Flow work items - template, instance config, auto-start rule, results, failures and retries.
---

# Nexus Jobs as Work Items

A work item can run a Nexus job: Flow submits the job when the item takes a transition, the item waits while the job runs, and Flow moves it on when the job ends. The result is posted to chat, with the artifacts you choose. The example below renders voice takes from a script with a Nexus build profile; change the names to yours. To build a web app and release it after an approval, see `flow skills show flow-web-bundles`.

## Plain job run or worker item?

- **Plain job run (this guide):** a Nexus profile already does the whole task and only its parameters change, such as a build, a render or a conversion. No agent runs.
- **Worker item:** somebody has to decide, write or review something, and the result is a commit. Use an instance with a `runtime` config, see `flow skills show flow-sdlc`. A worker that needs a job of another kind creates an item in a job instance.
- **A worker's own builds and tests:** `flow jobs run`, see `flow skills show flow-sdlc`.

## What you need

- **A Nexus build profile.** Ask whoever runs Nexus for its name, its parameters, and the `owner` to use.
- **A Flow daemon connected to Nexus.** Its operator sets `--nexus-jobs-url` to submit jobs (the first URL is the default; each further one is `<url>=<project or instance ID>` and takes only the jobs of those it names), and `--nexus-webhook-id` with `--nexus-webhook-secret-file` to hear when they end (one subscription per Nexus). The servers and subscription IDs in these flags only count at the first start; later they change with `flow settings runtime set`. Without the webhook, items only move on with `flow items sync`.
- **Capabilities in Flow:**

| To | Capability |
|---|---|
| create the template (once per Flow) | `template:write` on `*` |
| create or update the instance | `instance:write` on its project |
| create, change, move or sync items (run jobs) | `work_item:write` on the instance's project |
| read the template, instance, items | `template:read`, `instance:read`, `work_item:read` |

You need no Nexus account to run jobs: Flow submits them with its own. To read a job's error, log and artifacts you need access to the job in Nexus.

The instance's project must belong to a Hive project that Flow knows; otherwise its jobs are refused. Flow sets the job's `hive_project_id` itself, so don't put it in a config.

## 1. The template

`nexus-build` is a convention, not a built-in template. Look whether your Flow has it:

```sh
flow templates get nexus-build --json
```

If not, create it:

```sh
flow templates create --name nexus-build --key nexus-build --description "Run a Nexus job per item"
flow templates update nexus-build --body-file - <<'JSON'
{
  "steps": [
    {"id": "stp_nb_queued", "key": "queued", "name": "Queued", "type": "task", "position": 0},
    {"id": "stp_nb_building", "key": "building", "name": "Building", "type": "task", "position": 1},
    {"id": "stp_nb_done", "key": "done", "name": "Done", "type": "task", "position": 2},
    {"id": "stp_nb_failed", "key": "failed", "name": "Failed", "type": "task", "position": 3}
  ],
  "transitions": [
    {"id": "trn_nb_start", "key": "start", "name": "Start", "from_step_id": "stp_nb_queued", "to_step_id": "stp_nb_building"},
    {"id": "trn_nb_succeeded", "key": "succeeded", "name": "Succeeded", "from_step_id": "stp_nb_building", "to_step_id": "stp_nb_done"},
    {"id": "trn_nb_failed", "key": "failed", "name": "Failed", "from_step_id": "stp_nb_building", "to_step_id": "stp_nb_failed"},
    {"id": "trn_nb_retry", "key": "retry", "name": "Retry", "from_step_id": "stp_nb_failed", "to_step_id": "stp_nb_building"}
  ],
  "integration_hooks": [
    {"transition_id": "trn_nb_start", "adapter_type": "nexus", "action": "submit_job",
     "config": {"on_success": "succeeded", "on_failure": "failed"}},
    {"transition_id": "trn_nb_retry", "adapter_type": "nexus", "action": "submit_job",
     "config": {"on_success": "succeeded", "on_failure": "failed"}}
  ]
}
JSON
```

| Transition | From -> to | Taken by |
|---|---|---|
| `start` | `queued` -> `building`, submits the job | the auto-start rule, or you |
| `succeeded` | `building` -> `done` | Flow, when the job is `done` |
| `failed` | `building` -> `failed` | Flow, when the job `failed` or was `cancelled` |
| `retry` | `failed` -> `building`, submits a new job | you |

The two `submit_job` hooks hold no job: it comes from the instance, so one template serves many kinds of jobs. `on_success` and `on_failure` are transition keys. A hook's config may also have its own `job` and `artifacts`, and a `nexus_url`: the Nexus to send its job to instead of the default one. The runtime settings (`flow settings runtime get`) must list it for the item's project or instance, or the job is not submitted. In a template that several projects use, put the `nexus_url` in the instance instead.

## 2. The instance

One instance per kind of job. `<team-id>` is a Hive team ID, `<project>` a project ID or key.

```sh
cat > configs.json <<'JSON'
[
  {"adapter_type": "nexus", "config": {
    "owner": "audio-team",
    "job": {
      "notes": "Voice takes of {{field.script}} ({{item.id}})",
      "build": {
        "profile": "voice-takes",
        "repo": "audio",
        "ref": "{{field.ref}}",
        "params": {"script": "{{field.script}}", "takes": "{{field.takes}}"},
        "timeout_min": 60
      }
    },
    "artifacts": {"attach": ["*.wav"], "include_defaults": true}
  }},
  {"adapter_type": "chat", "config": {"channel": "audio"}}
]
JSON
cat > rules.json <<'JSON'
[
  {"key": "auto-start", "on": "item.created",
   "do": [{"transition": {"item": "source", "transition": "start"}}]}
]
JSON
flow instances create --template nexus-build --team <team-id> --project <project> \
  --name voice-takes --key voice-takes --configs-file configs.json --rules-file rules.json
```

### `nexus` config

- `owner`: the job's owner in Nexus, used when `job` has no `owner`. A job with an `output_sink` ignores both: its owner is the person or agent who took the transition or merged the pull request through Flow. A rule or schedule cannot start such a job.
- `nexus_url`: the Nexus for the instance's hooks that name none. Saving one that the daemon lists only for other projects is refused with 403.
- `job`: the Nexus job document. A hook's own `job` replaces it key by key at the top level, so a hook with a `build` replaces the whole `build`. Flow sets `id` to `flow-<item-id>-<n>` (`n` counts the item's jobs) and the labels `flow.item` and `flow.instance`.
- `job.build`: `profile` (the Nexus build profile), `repo` and `ref` (what to check out; a build that a release gate approves needs a full commit SHA here, such as `{{field.published_commit}}`, not a branch), `params` (the profile's parameters) and `timeout_min`.
- `artifacts`: which of the job's files are attached to the chat message, where everybody in the channel can read them. Without it, none are. Of files that are not attached, the message gives only the number.
  - `attach`: globs. One with a `/` matches the full name, others the base name.
  - `allow_types`: media types, `application/pdf` or `image/*`.
  - `include_defaults`: also attach text, images, JSON and PDF. Default: true only without `attach` and `allow_types`.
  - `max_bytes`: attach nothing larger. The chat service's own limit always applies.
  - `attach_to_work_item`: also store the files on the item (`flow items attachments <item-id>`), if the daemon has attachments enabled.

### Placeholders

Any string value in `job` may contain:

| Placeholder | Value |
|---|---|
| `{{item.id}}` | the work item's ID |
| `{{item.instance_id}}` | the instance's ID |
| `{{field.NAME}}` | the item's field `NAME` (letters, digits and `_`), without surrounding spaces |

- **Fields must be strings.** For a field that is missing, null, or a number, boolean or list, the job is not submitted ("the item has no string field"). Write `"3"`, not `3`. An empty string is passed on as it is, so for an optional parameter set the field to `""` instead of leaving it out, if the profile accepts an empty value.
- The result is always a string. A number such as `timeout_min` has to be written in the config; it cannot come from a field.
- Job placeholders have no filters. Those are only for rules.

### Chat: where and who

- **Channel:** the item's field `notify_channel`, else `notify_channel` in the instance's `runtime` config, else `channel` in its `chat` config. After those come the daemon's default channel, the repository name and the project name.
- **Who is mentioned:** the item's field `notify_mentions`, a handle or a list of handles (`[]` mentions nobody), else `notify_mentions` in the `runtime` config. The `chat` config has no mentions, so set the field on the item if you want to be told. Only the result mentions people; the artifacts message does not.

### The auto-start rule

With the `auto-start` rule, creating an item starts its job. Without it, items wait at `queued` until somebody runs `flow items transition <item-id> --transition start`. The rule only runs for items created after it was added. It runs in the background, so `flow items create` still prints the `queued` step. More on rules: `flow skills show flow-cli`.

### Changing it later

`--configs` and `--rules` replace the whole list. Edit the files and send them again; if you don't have them, `flow instances get voice-takes --json` prints both lists as `integration_configs` and `rules`.

```sh
flow instances update voice-takes --configs-file configs.json --rules-file rules.json
```

A change applies to jobs created from then on.

## 3. Run a job

```sh
flow items create voice-takes --title "Takes for the intro" \
  --fields '{"ref": "main", "script": "scripts/intro.md", "takes": "3", "notify_mentions": ["sam"]}'
```

It prints the new item's ID. Read the result from the item:

```sh
flow items get <item-id> --json
```

`current_step_id` is `stp_nb_building` while the job runs, then `stp_nb_done` or `stp_nb_failed`. In `fields`:

| Field | |
|---|---|
| `nexus_job_id` | the latest job, `flow-<item-id>-<n>` |
| `nexus_job_state` | `submitting`, then Nexus's states (`pending`, `running`, `collecting`, ...), at the end `done`, `failed` or `cancelled`. `submit_failed`: see below. `waiting_for_device`: the job's remote device is in use, and Flow tries again by itself |
| `last_hook_error` | why a job was not submitted, or a transition not taken |

Don't poll: Flow posts the result to the channel, mentioning `notify_mentions`.

The item says nothing about why a job failed or what it made. With access to the job, which Nexus checks each time:

- `flow jobs details <nexus_job_id> --item <item-id>`: the job with its error, as JSON
- `flow jobs logs <nexus_job_id> --item <item-id>`
- `flow jobs artifacts <nexus_job_id> --item <item-id> -o DIR`: download its files

## When something fails

### The job failed

The item is at `failed`. `flow jobs details` and `flow jobs logs` say why, if you have access to the job. Run it again, after changing fields if needed:

```sh
flow items update <item-id> --fields-patch '{"takes": "2"}'
flow items transition <item-id> --transition retry
```

`retry` submits a new job (`flow-<item-id>-2`) from the instance's current config and the item's current fields. It also works for a cancelled job.

### The job was not submitted

Flow posts one message about it to the item's notify channel, pinging `notify_mentions`: the item, the job ID, the reason and what to do next. The item stays at `building` (the job's `on_failure` is not taken), with `nexus_job_state` `submit_failed` and the reason in `last_hook_error`. A sync that fails again does not post again; a new job (a new job ID) gets its own message. Without a notify channel nothing is posted, so check `last_hook_error`. A leased remote device is not a failure: Flow posts its own waiting message once and submits the job again by itself.

- **Nexus refused the job or could not be reached.** Once that is fixed, submit the same job again:

  ```sh
  flow items sync <item-id>
  ```

  This sends the job exactly as it was recorded. Changed fields or a changed instance config have no effect on it.

- **The fields or the config are wrong** (for example a missing field). Correct them and start a new job by way of `failed`:

  ```sh
  flow items transition <item-id> --transition failed
  flow items update <item-id> --fields-patch '{"script": "scripts/intro.md"}'
  flow items transition <item-id> --transition retry
  ```

- **`nexus_url` is not one of the Nexus servers for jobs in the runtime settings, or does not take jobs of this instance or its project.** Correct the hook or the instance's `nexus` config, or have the operator add the URL with the project's ID to the settings, then go by way of `failed` as above.

- **`last_hook_error` says the project has no verified Hive project.** Have the operator add it to `--nexus-hive-projects`, then go by way of `failed` as above.

- **No `nexus_job_id`, and `last_hook_error` says Nexus is not configured.** The runtime settings have no Nexus for jobs. Once they do, go by way of `failed` as above.

`last_hook_error` is cleared when a job is submitted.

### The item stays at `building`

- The job ended but Flow did not hear of it: `flow items sync <item-id>` reads the job once, posts what is missing and moves the item.
- The job is still running: wait. Moving the item by hand does not cancel the job in Nexus; Flow then ignores its result.

### The item stays at `queued`

The instance has no `auto-start` rule, or the rule failed (Flow then posts a notice to the instance's channel). Check `rules` in `flow instances get voice-takes --json`, then start the item by hand with `--transition start`.
