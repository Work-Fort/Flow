# Worker traces (v1)

Flow stores a sanitized record of one worker attempt outside the worker VM, for
model research. Capture is **off by default**. v1 is built and tested against a
synthetic client; no production issuer exists yet, so capture cannot be turned
on in the cluster.

Types come from Proto (`workfort.flow.v1` transport, `workfort.adjutant.v1`
events); bodies are Proto's snake_case ProtoJSON (`wire` package).

## Turning it on

A row in `worker_trace_policies` (the database, no API) per instance:

| column | meaning |
|---|---|
| `enabled` | off unless true |
| `repo`, `work_item_id` | the approved repo and pilot item; both must match the spawn |
| `images` | JSON `[{"image": "<ref>@sha256:<digest>", "kernel": "<name>"}]`: exact worker images that passed Adjutant's isolation canary. `kernel` is optional; when set it must equal the instance runtime config's `kernel` (Flow cannot see the kernel itself, so that is the operator's statement). |
| `max_bytes` | per-attempt budget (default and maximum 32 MiB) |
| `retention_days`, `incomplete_retention_days` | days kept after the attempt closes (default 30 and 7) |

For a spawn that matches, Flow creates an attempt with a new random
`attempt_id` and sets `ADJUTANT_WORKER_TRACE_JSON` (protojson
`WorkerTraceConfig`) in the worker env. Otherwise the variable is removed from
the env, whatever the config said, and ordinary dispatch is unchanged. The
attempt ID is stored with the `worker_spawned` audit event. Every spawn,
including rework and restarts, is a new attempt; the earlier one is closed.
An attempt closes at teardown, or when the spawn fails.

## Appending

`POST /v1/items/{id}/traces`, body `AppendWorkerTraceRequest`, response
`AppendWorkerTraceResponse{accepted_through_seq}`.

* Authorization comes before anything is read: the caller must be one of the
  instance's `worker_identity` names and send the live attempt's capability in
  `X-Flow-Trace-Capability`. Anything else is 403 and changes nothing. Flow
  keeps only the capability's hash and never logs or returns it.
* v1 has no production issuer (no claim RPC): capabilities exist only in e2e
  builds (`/v1/_e2e/...`). The Flow issuer is a follow-up after Nexus
  `secret_files` (`wi_159d6af3`) and Adjutant's tool UID split (`wi_b3fc4cb1`).
* Seqs are contiguous from 1, `start` first, `end` last. An identical retry is
  accepted again; a different event at a stored seq, or a gap, is 409 with
  `WorkerTraceAppendError`. A tool result needs an earlier call with its
  `call_id`. Malformed input is 400 and never quotes content.
* Limits (encoded protojson): 256 events and 1 MiB per request, 64 KiB per
  event, 32 MiB per attempt. Over a limit is 413 with an
  `AppendWorkerTraceResponse` and marks the attempt incomplete.
* Every event is scrubbed by Flow itself before it is stored (`internal/tracescrub`):
  `sfk_`, `flk_`, `ghp_`/`github_pat_`, `sk-ant-`, `sk-`, `AKIA`, PEM private
  keys, JWTs, `Authorization` and bearer values. Matches become
  `[REDACTED:<kind>]`, the event's markers say `redacted`, and the counts are
  kept on the attempt.

## Reading

`GET /v1/items/{id}/traces?attempt_id=&page_token=&page_size=` returns
`ListWorkerTraceResponse`. It needs `worker_trace:read` (never granted by a
delegated operator's wildcard) and an active access policy, and every read
is audited as `worker_trace_read` (item, attempt and reader; no content).

```sh
flow items traces <item-id> [--attempt <id>] --export jsonl
```

`complete` is true only when every page was returned and the stored `end` event
says the capture was complete. An attempt that closes without that is
incomplete. Nothing waits for a trace: teardown and delivery are unaffected.

## Retention

Expired attempts (30 days after closing, 7 if incomplete) are deleted by the
worker reconciler, with their events.
