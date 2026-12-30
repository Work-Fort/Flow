<!-- SPDX-License-Identifier: Apache-2.0 -->
# Flow E2E test harness

End-to-end tests in this directory spawn a real `flow daemon` subprocess
wired to in-process fakes, then drive it over raw HTTP. Every contract
is wire-verified — the harness imports zero WorkFort Go client
packages, so a wire-format drift between Flow and any consumer
surfaces as a test failure.

## How it fits together

```
┌──────── tests/e2e (nested go module) ────────┐
│                                              │
│  ┌──────────────┐    ┌──────────────────┐    │
│  │ harness pkg  │    │ test packages    │    │
│  │              │    │ (auth, items, …) │    │
│  │ ▸ Daemon     │    │  uses raw HTTP   │    │
│  │ ▸ JWKS stub  │    │  via harness.Client │
│  │ ▸ Pylon stub │    │                  │    │
│  │ ▸ FakeHive   │    │                  │    │
│  │ ▸ FakeShark  │    │                  │    │
│  └──────┬───────┘    └────────┬─────────┘    │
└─────────┼─────────────────────┼──────────────┘
          ▼                     ▼
   ┌────────────────────┐  ┌─────────────────┐
   │ flow daemon (real) │◀─│ raw net/http    │
   └────────┬───────────┘  └─────────────────┘
            │ outbound HTTP
            ▼
   ┌─────────────────────────────────────────┐
   │ fakes (httptest.Server) — plain JSON    │
   │ passport, pylon, hive, sharkfin         │
   └─────────────────────────────────────────┘
```

## Running

| Command | What it does |
|---|---|
| `mise run e2e` | Default: SQLite backend |
| `mise run e2e --backend=sqlite` | Same as default |
| `mise run e2e --backend=postgres` | PG backend (DSN from `FLOW_E2E_PG_DSN` or default) |
| `mise run e2e --backend=sqlite -run TestAuth_` | Filter by test name |
| `mise run ci` | lint + unit tests + e2e (sqlite) |

CI runs both backends as parallel jobs.

## Per-test backend pattern

Every test gets a fresh daemon and a fresh DB. Postgres reset uses
`DROP SCHEMA public CASCADE` before the daemon starts; SQLite uses a
new file per spawn. There is no test pooling — each `harness.NewEnv`
call costs ~200ms (subprocess fork + readiness poll), but daemon
isolation is non-negotiable to avoid cross-test state bleed.

Tests do NOT call `t.Parallel()`. Sequential is the contract.

## Adding a new endpoint test

1. Decide which test file the endpoint belongs to:
   - templates / instances → `templates_test.go` / `instances_test.go`
   - work items / transitions / approvals → `items_test.go` /
     `transitions_test.go` / `approvals_test.go`
   - new auth scenario → `auth_test.go`
   - new diag endpoint (`/v1/.../_diag/...`) → name it after the
     subsystem (`runtime_diag_test.go`, `audit_events_test.go`)
2. Stand up the env in the first lines:

   ```go
   env := harness.NewEnv(t)
   defer env.Cleanup(t)
   c := authedClient(t, env) // or harness.NewClientNoAuth, etc.
   ```

3. Use one of the seed helpers in `templates_test.go` if you need a
   fully-formed template:
   - `createBareTemplate(t, c, name) string` — empty template
   - `seedThreeStepTemplate(t, c) string` — todo→review (gate)→done
   - `seedActiveInstance(t, c, tplID, teamID) string`
   - `createAndAdvance(t, c, instID, wantStep) string` — work item
     pre-positioned at the named step
4. Drive the endpoint with `c.GetJSON / PostJSON / PatchJSON / DeleteJSON`.
5. Assert the status code AND a couple of fields on the decoded body.
   The `body []byte` return value is for failure diagnostics — log it
   in `t.Fatalf` so a regression shows the wire payload.

## The FakeHive / FakeSharkfin wire-format approach

Both fakes serve hand-rolled JSON via `net/http`. They do NOT import
the real Hive/Sharkfin server-side handlers. If a real-service handler
bug were the only thing keeping a contract test green, this harness
should catch it — that is the load-bearing reason for not reusing the
real handlers.

Field tags on the wire types (`HiveAgent`, `PoolAgent`,
`SharkfinMessage`) match what the real services emit (capitalised
JSON names where Hive uses them, snake_case where Sharkfin uses them).
When extending a fake, copy the wire shape from the real service's
type, do not import it.

Rationale: see `feedback_e2e_harness_independence.md` in the project
memory.

## Auth model (post-Passport-scheme-split)

| Header | Routes to | Use |
|---|---|---|
| `Authorization: Bearer <jwt>` | JWT validator only | `harness.NewClient(url, jwt)` |
| `Authorization: ApiKey-v1 <key>` | API-key validator only | `harness.NewClientAPIKey(url, key)` |
| (none) | public-path skip → through to mux for `/v1/health`, `/ui/health`; 401 elsewhere | `harness.NewClientNoAuth(url)` |
| Anything else | 401 | `harness.NewClientRawAuth(url, raw)` (negative tests only) |

The JWKS stub mints the per-test JWT via `env.Daemon.SignJWT` (audience
`flow`, 1-hour expiry). For an expired token use
`env.JWKS.SignExpiredJWT(...)`. For a non-default API-key identity,
register it with `env.JWKS.MintAPIKey(...)` and pass the returned key
into `NewClientAPIKey`.

The harness service token (`harness-service-token`, baked into
`StartDaemon`) is pre-registered with the JWKS stub, so tests that
exercise the daemon's outbound path through Pylon/Hive/Sharkfin work
without per-test API-key minting.

## Environment variables the harness reads

| Variable | Used by | Default | Notes |
|---|---|---|---|
| `FLOW_BINARY` | `harness.NewEnv` (`harness/env.go:73`) | `../../build/flow` | `mise run e2e` sets this to a fresh `e2e`-tagged build |
| `FLOW_DB` | `harness.StartDaemon` (`harness/daemon.go`) | (unset; SQLite default) | Used as `--db <dsn>` arg, and reset on start, when neither `WithDB(...)` nor a `--db` extra argument (`KeptDB`) names a database |
| `FLOW_E2E_BACKEND` | `harness.NewEnv` (`harness/env.go`) | `sqlite` | `sqlite` or `postgres`; `mise run e2e` sets it from `--backend` |
| `FLOW_E2E_PG_DSN` | `harness.NewEnv` PG backend (`harness/env.go:97`) | `postgres://postgres@127.0.0.1/flow_test?sslmode=disable` | Only consulted when backend is `postgres` |
| `FLOW_E2E_RUNTIME_STUB` | `harness.WithStubRuntime` (`harness/daemon.go:130`) | (unset) | When `1`, the daemon binds the stub `RuntimeDriver` so `/v1/runtime/_diag/*` works |
| `COMBINE_BINARY` | `harness.StartCombine` (`harness/combine_daemon.go`) | `../../build/combine` | `mise run e2e` installs the pinned release there |
| `FLOW_LEASE_RENEWER_INTERVAL` | daemon, set by harness (`harness/daemon.go:126`) | `100ms` | Override only if a test needs a different cadence |
| `FLOW_LEASE_TTL` | daemon, set by harness (`harness/daemon.go:127`) | `2s` | Same |

CI sets `FLOW_E2E_PG_DSN` to its service-container address; locally,
the default points at the host's `postgres` peer-trust user.

### Running `mise run ci` locally

`mise run ci` runs `mise run test` and `mise run e2e` in parallel.
Both bind to Postgres; if they share a database they will race on
schema state. Either:

- **Recommended:** create a sibling DB and point the e2e harness at
  it:

  ```sh
  createdb flow_e2e_test
  export FLOW_DB=postgres://postgres@127.0.0.1/flow_test?sslmode=disable
  export FLOW_E2E_PG_DSN=postgres://postgres@127.0.0.1/flow_e2e_test?sslmode=disable
  mise run ci
  ```

- Or run them sequentially: `mise run test && mise run e2e`.

The Release CI workflow uses the recommended split.

## Extending the harness

If you need a new wire fixture (e.g., a Hive endpoint that doesn't
exist in `fake_hive.go` yet), add the handler to the appropriate
`fake_*.go` file:

1. Copy the wire shape from the real service. Add fields exactly as
   the real service emits them (don't shorten, don't add fields the
   real service doesn't emit).
2. Add a recording field on the fake struct so tests can assert
   on what Flow sent.
3. Register the route with `mux.HandleFunc("METHOD /path", ...)`.
4. If the route requires per-call state (claim/release pairing, etc.),
   protect it with the existing mutex.

## Orphan-process hardening

The harness uses Setpgid + negative-pid SIGTERM/SIGKILL + `*os.File`
stdio + `WaitDelay` so daemon descendants cannot leak past `Cleanup`.
The leak-detection test in `harness/daemon_leak_test.go` enforces
this. If you add a new fake that spawns goroutines that outlive the
daemon, ensure your `stop` function joins them — the leak test will
not catch goroutine leaks inside the test process.

See `skills/lead/go-service-architecture/` for the canonical pattern.

## MCP wire client

The harness ships a `harness.MCPClient` that speaks JSON-RPC 2.0 over Flow's
streaming-HTTP `/mcp` endpoint. Use
`harness.NewMCPClient(env.Daemon.BaseURL()+"/mcp", "harness-service-token")`.
Call `mc.Initialize()` before any `mc.Call(...)` — the MCP streamable-HTTP
server requires the initialize handshake to establish a session. The client
handles SSE, JSON, and 202 responses and follows `Mcp-Session-Id` automatically.
**Do not import `mark3labs/mcp-go` from any test** — drift between the client and
Flow's MCP server must surface as test failure (enforced by the `e2e-wire-only`
depguard rule in `.golangci.yml`).

## Webhook receiver tests

Two webhook receivers are exercised end-to-end: `POST /v1/webhooks/sharkfin`
(production) and `POST /v1/webhooks/combine` (production). Both auto-204. The
Combine handler audits `push` and `pull_request_merged` to the existing
audit-event store; other Combine event types are accepted but not audited. Tests
build the Combine wire format inline — there is no Combine client in the harness.
The `X-SoftServe-Event` header is the event-type discriminator, matching
Combine's webhook format.

## Two forts

`two_fort_test.go` runs two forts: a real Flow and a real Combine each, with their
own logins and databases. An issue and a fix go from one to the other, up to the
push to the upstream. Only Hive, Sharkfin, Nexus and the login are fakes.

`mise run e2e` installs the Combine release that `.mise/tasks/e2e` pins into
`build/`. To test another build, set `COMBINE_BINARY` to it. On Postgres, each daemon
of these tests creates its own database next to the one of `FLOW_E2E_PG_DSN`, so
the user needs `CREATEDB`.

`quiet` is how the tests show that nothing started: it creates a local item, waits
until that one has its worker and its rule ran, and then checks that nothing else has.

## Bot lifecycle round-trip

The `TestBotLifecycle_RoundTrip` test in `tests/e2e/bot_lifecycle_test.go` is
the first end-to-end multi-system orchestration test. It simulates a project bot
via raw HTTP into Flow, claims a pool agent from FakeHive, drives a 4-step
workflow through transitions and approvals, fires a Combine merge webhook, and
releases the agent. Asserts the audit-event sequence (`agent_claimed` →
`agent_released`) on the workflow's audit log. Use this test as the template when
the bot-vocabulary plan adds real bot processes.

## Nexus driver scenarios (`mise run e2e:nexus`)

These scenarios under the `nexus_e2e` build tag exercise Flow's
production `NexusDriver` against a real spawned Nexus daemon. They
are isolated from the rest of the e2e suite because they require
a Flow binary built WITHOUT the `e2e` tag (so the production
runtime injection wins, not the env-gated stub).

### Prerequisites

| Requirement | Skip behavior |
|-------------|---------------|
| `nexus` binary on `$PATH` or `NEXUS_BINARY=/abs/path/to/nexus` | Skip with build instructions |
| Working directory on a btrfs filesystem | Skip with mount hint |

### Running

```sh
# Build Nexus first if not already on PATH:
( cd ../../../nexus/lead && mise run build && export NEXUS_BINARY=$PWD/build/nexus )

# Then from flow/lead:
mise run e2e:nexus
```

The `e2e:nexus` task builds Flow without the e2e tag (so the
production NexusDriver wins over the env-gated stub) and runs the
nexus_e2e tag's tests under `tests/e2e/`.
