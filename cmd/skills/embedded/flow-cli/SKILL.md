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

## Common Verbs

```sh
flow health
flow templates list --json
flow templates seed
flow instances list --team default
flow items list <instance-id>
flow items create <instance-id> --title "Fix race" --description-file - < notes.md
flow items transition <item-id> --transition <transition-id>
flow items transition <item-id> --transition trn_df_review_close --reason "Superseded"  # close without publishing; see flow-sdlc for each step's transition
flow items transition <item-id> --transition trn_df_merge --override-checks "<reason>"  # merge although a check has not passed; see flow-sdlc
flow items update-pr <item-id> --dry-run  # push pr_title/pr_body to the linked open GitHub PR
flow items close-pr <item-id> --comment "Superseded"  # close it without merging; the comment is public
flow approve <item-id> --comment "Verified tests"
flow approve <item-id> --commit <full-sha>  # approve the new head of the open GitHub PR after pushes; the item keeps its step
flow reject <item-id> --comment "Needs rebase"
flow policy show                       # policy:read
flow policy groups add-member <group> <principal>   # policy:operate
flow policy rules list
flow policy import permissions.hujson  # policy:super_admin
```

## Ephemeral Workers

Instances with a `runtime` integration config run one worker VM per work item while it is in a worker step. Flow checks workers every 30s (and on runtime exit/reap events), saves the last 200 lines of a dead worker's log, removes its VM and private drive clones, and posts one notice per failure to the project's Sharkfin channel.

```sh
flow workers list [--instance <instance-id>] [--json]   # state (waiting_for_slot = queued for a VM slot), last exit, spawn errors
flow items worker inspect <item-id> [--json]
flow items worker logs <item-id> [--tail 200] [--follow] # falls back to the saved crash log, or says why there is none
flow items worker restart <item-id>                      # fresh VM + clones; item must be in a worker step
flow items worker stop <item-id>                         # remove the worker; no failure notice
```

Reading needs `work_item:read` on the item's project; `restart` and `stop` need `instance:write`.
