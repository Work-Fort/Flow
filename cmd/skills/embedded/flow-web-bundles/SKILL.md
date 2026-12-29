---
name: flow-web-bundles
description: Build a hosted web app as a bundle with a Nexus job and release it in Combine after an approval - template, instance config, rules, approving, rollback and failures.
---

# Build and Release a Web App Bundle

One work item is one release of a web app. A Nexus job builds the app at an exact commit and Nexus uploads the files to Combine, a person approves that exact build, and Combine makes it live. It works for any app that builds to static files. The example releases a documentation site; change the names to yours.

| Step | The item is there while |
|---|---|
| `queued` | nothing has started |
| `building` | the Nexus job builds and uploads the bundle |
| `approval` | the build waits for approval; nothing has changed for visitors |
| `promoting` | Combine has made the build live and Flow finishes the item, normally for a moment |
| `live` | done |
| `failed` | the build failed, or the release was rejected |

Combine is asked to make the build live as part of the approval, before the item leaves `approval`. If Combine refuses, the item stays at `approval`, never at `promoting`.

For Nexus jobs in general (placeholders, chat messages, job failures) see `flow skills show flow-nexus-jobs`.

## What you need

- **A Nexus build profile** that builds your app into static files and the name of the job output that holds them. Ask whoever runs Nexus. Any profile will do: a static site generator, a bundler, or any tool that exports to static files.
- **The app in Combine:** the project ID and the app ID.
- **A Flow daemon connected to both:** `--nexus-jobs-url`, `--nexus-webhook-id` and `--nexus-webhook-secret-file` for Nexus, `--combine-url` for Combine. In Combine, Flow needs to read the app's builds and `bundle:promote` on `bundle:<project-id>/<app-id>`.
- **The right to upload:** whoever starts a build is the owner of its job, and Combine checks that they have `bundle:upload` on `bundle:<project-id>/<app-id>`. Flow itself does not need it.
- **An approver role:** a Hive role, or a group of the approvers' sign-in. It keeps everybody else who may edit items from releasing.
- **Capabilities in Flow:** `template:write` on `*` (once), `instance:write` on the project, and `work_item:write` to create, change and approve items.

## 1. The template

One template serves all apps with the same approvers. Look whether your Flow has it:

```sh
flow templates get web-bundle-release --json
```

If not, create it. Replace `<approver-role>`:

```sh
flow templates create --name web-bundle-release --key web-bundle-release --description "Build a web app bundle and release it after approval"
cat > template.json <<'JSON'
{
  "steps": [
    {"id": "stp_wb_queued", "key": "queued", "name": "Queued", "type": "task", "position": 0},
    {"id": "stp_wb_building", "key": "building", "name": "Building", "type": "task", "position": 1},
    {"id": "stp_wb_approval", "key": "approval", "name": "Waiting for approval", "type": "gate", "position": 2,
     "approval": {
       "mode": "any", "required_approvers": 1, "approver_role_id": "<approver-role>",
       "rejection_step_id": "stp_wb_failed",
       "subject": {"kind": "web-bundle-release", "params": {
         "project_id": "{{field.project_id}}", "app_id": "{{field.app_id}}", "channel": "live",
         "source_sha": "{{field.source_sha}}", "digest": "{{field.digest}}"}}}},
    {"id": "stp_wb_promoting", "key": "promoting", "name": "Promoting", "type": "task", "position": 3},
    {"id": "stp_wb_live", "key": "live", "name": "Live", "type": "task", "position": 4},
    {"id": "stp_wb_failed", "key": "failed", "name": "Failed", "type": "task", "position": 5}
  ],
  "transitions": [
    {"id": "trn_wb_start", "key": "start", "name": "Build", "from_step_id": "stp_wb_queued", "to_step_id": "stp_wb_building",
     "guard": "item.fields.source_sha.matches('^([0-9a-f]{40}|[0-9a-f]{64})$') && !(has(item.fields.digest) && item.fields.digest != '')"},
    {"id": "trn_wb_stored", "key": "stored", "name": "Use a stored build", "from_step_id": "stp_wb_queued", "to_step_id": "stp_wb_approval",
     "guard": "has(item.fields.digest) && item.fields.digest != ''"},
    {"id": "trn_wb_built", "key": "built", "name": "Built", "from_step_id": "stp_wb_building", "to_step_id": "stp_wb_approval"},
    {"id": "trn_wb_failed", "key": "failed", "name": "Failed", "from_step_id": "stp_wb_building", "to_step_id": "stp_wb_failed"},
    {"id": "trn_wb_approve", "key": "approve", "name": "Approve", "from_step_id": "stp_wb_approval", "to_step_id": "stp_wb_promoting"},
    {"id": "trn_wb_reject", "key": "reject", "name": "Reject", "from_step_id": "stp_wb_approval", "to_step_id": "stp_wb_failed"},
    {"id": "trn_wb_live", "key": "live", "name": "Live", "from_step_id": "stp_wb_promoting", "to_step_id": "stp_wb_live"},
    {"id": "trn_wb_retry", "key": "retry", "name": "Build again", "from_step_id": "stp_wb_failed", "to_step_id": "stp_wb_building",
     "guard": "item.fields.source_sha.matches('^([0-9a-f]{40}|[0-9a-f]{64})$') && !(has(item.fields.digest) && item.fields.digest != '')"}
  ],
  "integration_hooks": [
    {"transition_id": "trn_wb_start", "adapter_type": "nexus", "action": "submit_job",
     "config": {"on_success": "built", "on_failure": "failed"}},
    {"transition_id": "trn_wb_retry", "adapter_type": "nexus", "action": "submit_job",
     "config": {"on_success": "built", "on_failure": "failed"}},
    {"transition_id": "trn_wb_approve", "adapter_type": "combine", "action": "promote_release"}
  ]
}
JSON
flow templates update web-bundle-release --body-file template.json
```

- The guards let a build start only from a full commit SHA, never a branch or tag, and never for an item that names a stored build.
- `subject` is what an approval is for. Flow works it out when the item enters `approval`, checks it with Combine and saves it. Editing the item afterwards does not change it.
- `channel` is the Combine channel that is released to, here `live`.

## 2. The instance

One instance per app. `<team-id>` is a Hive team ID, `<project>` a Flow project ID or key, and `<combine-project-id>` the project ID in Combine. `docs-site` is the app ID and the Combine repository, `acme/docs-site` its GitHub repository.

```sh
cat > configs.json <<'JSON'
[
  {"adapter_type": "nexus", "config": {
    "job": {
      "notes": "Web app {{field.app_id}} at {{field.source_sha}} ({{item.id}})",
      "build": {
        "profile": "static-site",
        "repo": "docs-site",
        "ref": "{{field.source_sha}}",
        "timeout_min": 30
      },
      "output_sink": {
        "type": "web-bundle",
        "target": "{{field.project_id}}/{{field.app_id}}",
        "output_names": ["site"]
      }
    },
    "artifacts": {"include_defaults": false}
  }},
  {"adapter_type": "combine", "config": {"repo": "docs-site"}},
  {"adapter_type": "github", "config": {"repo": "acme/docs-site", "default_base": "main", "events": true}},
  {"adapter_type": "chat", "config": {"channel": "docs"}}
]
JSON
cat > rules.json <<'JSON'
[
  {"key": "release-merged", "on": "upstream.pull_request.merged",
   "when": "commit_sha != '' && target_branch == 'main'",
   "vars": {"project_id": "<combine-project-id>", "app_id": "docs-site"},
   "do": [{"create_item": {
     "title": "Release {{app_id}} from pull request {{number}}",
     "description": "Merged pull request: {{url}}",
     "fields": {"project_id": "{{project_id}}", "app_id": "{{app_id}}", "source_sha": "{{commit_sha}}"}}}]},
  {"key": "use-stored-build", "on": "item.created",
   "when": "has(item.fields.digest) && item.fields.digest != ''",
   "do": [{"transition": {"item": "source", "transition": "stored"}}]},
  {"key": "finish", "on": "item.entered_step",
   "when": "step == 'promoting'",
   "do": [{"transition": {"item": "source", "transition": "live"}}]}
]
JSON
flow instances create --template web-bundle-release --team <team-id> --project <project> \
  --name docs-site-releases --key docs-site-releases --configs-file configs.json --rules-file rules.json
```

- `output_sink` makes Nexus upload the bundle to Combine: `target` is `<combine-project-id>/<app-id>`, and `output_names` are the names of the job's outputs that hold the files.
- The job needs no `owner`: Flow sets it to the person or agent who starts the build and ignores one given here. That is why no rule starts the build: a rule is nobody who could own the upload, so Flow would refuse the job.
- `artifacts` with `"include_defaults": false` and nothing else attaches no file to chat or to the item. If the profile also collects the files as job artifacts, the chat message only lists their names, sizes and checksums. Do not add `attach`, `allow_types` or `attach_to_work_item` here.
- `release-merged` creates an item for each merged pull request, with the merge commit. `target_branch` is the branch it was merged into: put your release branch there. Merges into other branches create no item. If you release only by hand, leave out this rule and the `github` config.
- With `"events": true` the instance also gets the repository's other GitHub notices, and an item for each new issue from the team. Those items have no `source_sha`, so they stay at `queued`. To keep them apart, put `release-merged` on the instance that already follows the repository, add `"instance": "docs-site-releases"` to its `create_item`, and list that instance in `accepts_items_from` here (`flow config apply`).

For a second app, create another instance with its own files. The template stays the same.

## 3. Release

Merge a pull request, or create an item by hand. All fields are strings, and `source_sha` is the full commit SHA:

```sh
flow items create docs-site-releases --title "Release docs-site" \
  --fields '{"project_id": "<combine-project-id>", "app_id": "docs-site", "source_sha": "<commit-sha>"}'
```

The item waits at `queued`. Start the build. You become the owner of its upload:

```sh
flow items transition <item-id> --transition start
```

When it is done the item is at `approval`. See what an approval would release:

```sh
flow items gate <item-id>
```

It shows the commit, the project and app, the channel, the bundle digest, the live revision it replaces, and the `SUBJECT DIGEST`. Approve with that digest:

```sh
flow approve <item-id> --subject-digest <subject-digest> --comment "Checked the build"
```

Or open the item in the web UI: it shows the same fields, and its Approve button sends the digest.

The build is live and the item goes to `live`. To turn it down instead, which sends the item to `failed`:

```sh
flow reject <item-id> --comment "Wrong branch"
```

## 4. Roll back

A rollback releases a build that Combine still has. Nothing is built, but it needs an approval like any release. Read the old release's item:

```sh
flow items get <item-id> --json
```

Take `source_sha` and `nexus_job_id` from its `fields`. The bundle digest is in the upload receipt of that job, `run.sink_receipt.digest` in what `flow jobs details <nexus-job-id> --item <item-id>` prints; you need access to the job.

Create an item with the commit and the digest:

```sh
flow items create docs-site-releases --title "Roll back docs-site" \
  --fields '{"project_id": "<combine-project-id>", "app_id": "docs-site", "source_sha": "<commit-sha>", "digest": "<bundle-digest>"}'
```

It goes straight to `approval`. Approve it as above. The digest is the bundle digest, not the subject digest.

## When something fails

### The approval is refused (409)

- **Another release went live since the item came to `approval`.** Nothing was released. The item is at `approval` again, with a new subject that replaces the release that is live now. Run `flow items gate <item-id>` again, check that you still want it, and approve with the new digest.
- **A wrong or missing `--subject-digest`.** Read it again with `flow items gate <item-id>`.

### The approval answers 502

Combine could not be reached or refused, and the reason is in the item's `last_hook_error`. The item stays at `approval`. Approve again with the same digest once that is fixed. This is safe even if the first try did reach Combine: a build goes live once.

### The item is at `failed`

After a failed build, `flow jobs details <nexus-job-id> --item <item-id>` says why, if you have access to the job. Build the same commit again:

```sh
flow items transition <item-id> --transition retry
```

A build right after a merge can fail because Combine does not have the new commit yet; `retry` helps then too. A rejected rollback has nothing to build: create a new item.

### The item stays at `building`

Look at `nexus_job_state` and `last_hook_error` in its fields.

- **The job is `done`, but the item could not enter `approval`.** `last_hook_error` says what did not fit: no upload receipt, another commit, or a build Combine does not list. If that was temporary, try again:

  ```sh
  flow items transition <item-id> --transition built
  ```

  Otherwise build again: take the transition `failed`, then `retry`.

- **`last_hook_error` says the job needs a person or agent as its owner.** A rule, a schedule or a service took the transition. Take the transition `failed`, then `retry`, yourself.
- **The job was not submitted, or Flow did not hear that it ended.** Run `flow items sync <item-id>`, see `flow skills show flow-nexus-jobs`.

### The item stays at `queued`

A build waits there until somebody takes `start`, which is refused if `source_sha` is missing or not a full SHA. For a rollback, Flow posts why to the instance's channel: Combine has no build with this commit and digest, for example because it was cleaned up. Correct the fields with `flow items update <item-id> --fields-patch`, then take the transition `start`, or `stored` for a rollback.

### The item stays at `promoting`

The build is live; only the last move is missing, for example because the `finish` rule is not there:

```sh
flow items transition <item-id> --transition live
```
