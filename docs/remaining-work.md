# Remaining Work — Flow

Tracks known bugs and follow-ups. Items are roughly priority-ordered within each section.

---

## Test Coverage Gaps

**Convention:** Tests that require external infrastructure (a running PostgreSQL
instance, a pre-built binary) use `t.Skip` with a clear reason rather than
failing unconditionally. These skips are expected and acceptable in local
development; CI jobs that target those backends must set the required environment
variables to exercise them.

### Conditional skips (`t.Skip`)

| File | Condition | Reason |
|------|-----------|--------|
| `internal/infra/postgres/store_test.go` | `FLOW_DB` env var not set | All Postgres adapter tests skip locally; the PG CI job sets `FLOW_DB`. |
| `tests/e2e/harness/daemon_leak_test.go` | `FLOW_BINARY` env var not set and `../../build/flow` missing | Binary not built; tests skip unless launched via `mise run e2e` (which builds first). |

---

## Open
- [ ] **Read-only secrets mount for worker VMs (Nexus)** — Nexus v0.31.2 `POST /v1/drives/{id}/attach` has no `read_only` option and drives attach exclusively, so each worker gets a private writable clone of `<repo>-secrets` at `/run/secrets`. Needs a per-attach read-only flag in Nexus.
- [ ] **Clone from an attached source drive (Nexus)** — `POST /v1/drives/clone` returns 409 when the source drive is attached to a VM. Workers fail to spawn (`worker_spawn_failed`) while `<repo>-state` / `<repo>-secrets` are mounted on a long-lived VM. Needs snapshot-from-attached support in Nexus, or detached golden drives.
- [ ] **Worker e2e against a real Nexus** — `internal/infra/runtime/nexus/worker_test.go` covers the launcher against a stateful fake; add a `nexus_e2e` scenario once Nexus v0.31.3 (`--mtls-listen`) is deployed.

---

## Resolved
- [x] **Bash-first `flow` CLI, `.flow/` discovery, & embedded `flow skills` (v0.11.0)** — Removed `--token` from CLI `argv`, added `internal/cliclient` (`.flow/` walk-up, XDG/env/`--token-file`/`--credentials-file`/mTLS resolution, dynamic token reload shared with `cmd/mcpbridge`), implemented Bash-first resource commands in `cmd/cli` (`health`, `templates`, `instances`, `items`, `approve`, `reject`, `access`, `projects`) with `--json` and `-` stdin streaming, and added `cmd/skills` (`flow skills list|show` for `flow-cli`, `flow-access`, `flow-sdlc`).
- [x] **Dual Hexagonal Git Forge Port (`Combine` + `GitHub`), Webhooks, & Reconciler (v0.11.0)** — Added `domain.GitForge`/`BranchPublisher`/`ForgeRegistry`, `007_forge_and_gates.sql` (SQLite + Postgres `approval_no_self_approval`, `external_links` lookup indexes, `integration_configs`, generalized `audit_events.event_type` check), stdlib `internal/infra/combine` + `internal/infra/github` adapters, `access-request` & `dual-forge-sdlc` built-in templates, sequential `publish_branch -> open_pr` hooks with guarded PR-merge close-out, `POST /v1/webhooks/combine` (`X-Combine-Event` / `X-SoftServe-Event`), fail-closed `POST /v1/webhooks/github` (`X-Hub-Signature-256`), and outbound `GitHubReconciler` / `flow items sync`.
- [x] **Update Nexus `RuntimeDriver` to unified Nexus `:8377`** — Updated `internal/infra/runtime/nexus` to unified `:8377` VM/Drive mode (`/v1/vms`, `/v1/drives`, `/v1/drives/clone`) with `--nexus-urls` multi-daemon placement failover (`domain.ErrRuntimeUnavailable`), node affinity via `VolumeRef.Node`/`RuntimeHandle.Node`, `nxk_` auth (`--nexus-token-file` / `FLOW_NEXUS_TOKEN` / `.nexus/` discovery), and dynamic TLS 1.3 mTLS + multi-root CA reload (`--nexus-client-cert`, `--nexus-client-key`, `--nexus-ca-cert`).
- [x] **Enforce `retention_days` audit pruning** — Added `AuditEventStore.PruneAuditEvents` (SQLite + Postgres) and `audit.RetentionPruner` driven by `projects.retention_days` (`--audit-retention-interval`).
- [x] **Generic write-once tamper-evident `AuditSink`** — Added SHA-256 hash-chained `audit.ChainSink` + `audit.WrapStore`, local append-only JSONL `FileTarget`, pure-stdlib non-AWS generic `S3ObjectLockTarget` (`GOVERNANCE`/`COMPLIANCE`), and `flow audit verify <file-or-dir>`.
- [x] **Scope Voidable MF parity & `-tags ui` release builds** — Migrated `web/` to published `@voidable/ui` / `@voidable/theme` `0.13.1` + `solid-js` `^1.9.0`, added `mount(el, { fort, apiBase, connected, route })` + `workfort:deep-link` navigation, set `display: "nav"` on `/ui/health`, and enabled `-tags ui` builds in `.mise/tasks/build/release`, `Dockerfile`, and GitHub Actions workflows.
- [x] **Service token in CLI `argv`** — Removed `--service-token` CLI flag from `flow daemon`; outbound service tokens are read only via `FLOW_SERVICE_TOKEN` env var, `--service-token-file`, or config YAML.
- [x] **OIDC, dedicated TLS 1.3 mTLS, scoped `flk_` keys, and HuJSON policy** — Replaced Passport middleware/minting and unauthenticated `X-Agent-Id` in `mcp-bridge` with generic OIDC, TLS 1.3 mTLS, Flow-managed `flk_` keys, and `permissions.hujson` `"flow"` policy (`flow policy check`).
