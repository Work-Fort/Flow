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
flow approve <item-id> --comment "Verified tests"
flow reject <item-id> --comment "Needs rebase"
flow policy show                       # policy:read
flow policy groups add-member <group> <principal>   # policy:operate
flow policy rules list
flow policy import permissions.hujson  # policy:super_admin
```
