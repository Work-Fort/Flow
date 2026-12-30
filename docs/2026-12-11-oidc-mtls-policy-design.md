# OIDC, mTLS, Scoped Keys, and HuJSON Policy Design

**Goal:** Replace Passport authentication and the `--service-token` CLI `argv` flag with generic OpenID Connect (OIDC) for people, a dedicated TLS 1.3 mutual-TLS (mTLS) listener plus Flow-managed scoped keys (`flk_`) for agents, bots, and services, and a hot-reloaded HuJSON policy file for fine-grained RBAC.

All deployment-specific values (OIDC issuer, CA bundles, SAN suffix, policy file path, downstream service token) are configurable via CLI flags, `FLOW_*` environment variables, or config YAML — never hardcoded.

---

## 1. Authentication

### People — OIDC Bearer JWT (Main Listener)
- Configured via `--oidc-issuer`, `--oidc-jwks-url` (optional; fetches JWKS directly and skips discovery while still enforcing `iss`), `--oidc-client-id`, `--oidc-audiences`, `--oidc-groups-claim` (default `"groups"`), `--oidc-ca-cert`, and `--jwks-cache-file`.
- Uses `coreos/go-oidc/v3` + `go-jose/v4` with disk-cached discovery metadata and JWKS (`0600`), allowing Flow to validate tokens even when the IdP is temporarily unreachable.
- Canonical identity resolves `preferred_username` first, then `sub` (falling back to `username`/`email` only if both are empty).
- Coarse groups are read from the configured `groups` claim and merged with policy `"groups"`.

- Additional issuers (`oidc-extra-issuers`), with prefixed subjects, usernames and groups, and the refusal of sign-ins under an agent's or service's name: see "Sign-in issuers and names" in the README.

#### Refs-only audiences
- `--oidc-refs-audiences` (env `FLOW_OIDC_REFS_AUDIENCES`) lists audiences whose tokens may call only `POST /v1/refs`; every other authenticated route, `/mcp` included, returns `403`.
- The daemon refuses to start if an audience is also the client ID or listed in `--oidc-audiences`.
- A token carrying both a full-access and a refs-only audience has full access. A refs-only audience restricts its token even when no full-access audience is configured.
- Policy still applies: `work_item:read` (per project) for `wi_` IDs and `template:read` for `stp_` and `trn_` IDs.

### Agents & Services — Dedicated TLS 1.3 mTLS Listener
- Configured via `--mtls-addr`, `--mtls-cert`, `--mtls-key`, `--mtls-client-ca`, and `--mtls-san-suffix`.
- Separate listener from the OIDC endpoint so browsers are never prompted for client certificates and agent client CAs remain isolated.
- `MTLSReloader` dynamically reloads server cert/key and client CA bundle on disk changes via `GetConfigForClient`.
- `ExtractMTLSIdentity` verifies the client certificate chain and extracts the single-label DNS SAN under `--mtls-san-suffix` (falling back to `Subject.CommonName` if `--mtls-san-suffix` is empty).

### Agents & Project Bots — Flow Scoped Keys (`flk_`)
- Scoped keys use the `flk_<64-hex>` format (32 random bytes from `crypto/rand`), stored only as SHA-256 hex digests in the `api_keys` and `bots` tables, and returned in plaintext once at creation or rotation.
- Presented on the main listener as `Authorization: Bearer flk_...`. Strict scheme dispatch routes `flk_` tokens exclusively to the scoped-key validator and all other `Bearer` tokens exclusively to the OIDC JWT validator (no cross-fallthrough).
- Project bots can self-generate `flk_` keys or accept a caller-supplied key via `bring_your_own_key`. Operators and tests can manage keys via `/v1/keys` or `flow admin key create|list|revoke`.

### Public Endpoints & CLI Hygiene
- `/v1/health`, `/ui/*`, `/openapi`, and `/docs*` bypass authentication middleware on both listeners.
- The `--service-token` CLI flag is removed so outbound service tokens never appear in `/proc/<pid>/cmdline` or `ps`. Outbound tokens are read only from `FLOW_SERVICE_TOKEN`, `--service-token-file`, or config YAML (`service-token` / `service-token-file`).
- `flow mcp-bridge` authenticates via `--token`/`--token-file` (`FLOW_TOKEN`/`FLOW_TOKEN_FILE`) or `--client-cert`/`--client-key`/`--ca-cert` (unauthenticated `X-Agent-Id` is removed).

---

## 2. Authorization (HuJSON Policy File)

- **HuJSON Policy File (`--policy-file`):**
  - Unknown top-level keys (e.g. `"channels"`, `"hive"`, `"nexus"`, `"acls"`) are ignored so a shared `permissions.hujson` can configure sibling WorkFort services, while `"groups"` and `"flow"` are validated strictly.
  - `"groups"` maps coarse group names to member lists (used for mTLS principals and pre-IdP groups) and merges with OIDC token `groups`.
  - `"flow"` holds ordered capability rules:
    ```hujson
    {
      "groups": {
        "admin": ["alice"],
        "agent-operations": ["agent-alpha-claude"],
      },
      "flow": [
        {"project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
        {"project": "self", "principals": ["group:agent-operations"], "capabilities": ["project:read", "instance:read", "work_item:read", "work_item:write", "vocabulary:read", "audit:read"]},
      ],
    }
    ```
  - Capabilities: `project:read`, `project:write`, `template:read`, `template:write`, `instance:read`, `instance:write`, `work_item:read`, `work_item:write`, `bot:manage`, `agent:read`, `agent:schedule`, `vocabulary:read`, `audit:read`, `webhook:receive`, `forge:merge` (required in addition to `work_item:write` for transitions carrying a `merge_pr` hook) (plus `"*"`).
  - `project` is `"*"`, `"self"`, a project name (patterns allowed, e.g. `"app-*"`) or a project ID (`prj_...`, exact only). Rules by ID had no effect up to v0.41.0. Project names must not start with `prj_`.
  - `project: "self"` matches the caller's own project (from scoped key `project` or most recent unreleased `agent_claimed` audit event); callers with no active project receive no rights from `"self"`.
  - Default deny when `--policy-file` is set; enforced across REST (`/v1/*`), webhooks (`/v1/webhooks/*`), and MCP (`/mcp`).
  - Since decision 0047, imported once into the database while that holds no policy, then ignored: no file watcher, and `SIGHUP` re-reads the database.
  - Validated offline via `flow policy check <policy-file> [tests-file]`. Tests give the target as `project` (name) and `project_id`; a real request always has both.
- **Fallback Mode:** When `--policy-file` is not set, Flow skips policy authorization checks (preserving un-gated local dev / pre-policy operation).
