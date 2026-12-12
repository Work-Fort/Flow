---
name: flow-access
description: Request, list, and review zero-trust cross-repo access tickets using Flow's access-request gate workflow.
---

# Zero-Trust Access Request Ticketing (`flow access`)

Use `flow access` to open auditable access requests across repositories or services. Tickets run through the built-in `access-request` template (`tpl_builtin_access_request`):

`Requested (Task)` -> `Owner/Infra Approval (Gate, no self-approval)` -> `Approved` / `Denied` / `Revoked`.

## Submit an Access Request

```sh
flow access request \
  --target-repo org/repo \
  --scope write \
  --ttl-hours 24 \
  --justification "Deploy hotfix and inspect CI logs"
```

Creating a request automatically binds `fields.requester` from your authenticated identity and advances the work item onto the approval gate.

## Review Pending Tickets

Independent approvers (owners or infrastructure operators; self-approval is rejected with HTTP `403 Forbidden`) review tickets via:

```sh
flow access list --step stp_ar_approval
flow access get <item-id> --json
flow access approve <item-id> --comment "Scoped key provisioned for 24h"
flow access reject <item-id> --comment "Overly broad scope requested"
```
