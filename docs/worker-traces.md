# Worker traces (v1)

Flow stores a sanitized record of one worker attempt outside the worker VM, for
model research. Capture is **off by default**.

Types come from Proto (`workfort.flow.v1` transport, `workfort.adjutant.v1`
events); bodies are Proto's snake_case ProtoJSON (`wire` package).

## Turning it on

A row in `worker_trace_policies` (the database, no API) per instance:

| column | meaning |
|---|---|
| `enabled` | off unless true |
| `repo`, `work_item_id` | the approved repo and pilot item; both must match the spawn |
| `images` | JSON `[{"image": "<ref>@sha256:<digest>", "kernel": "<name>", "launch_policy": "<name>"}]`: the exact combinations that passed Adjutant's isolation canary. All three are required, and an entry without one of them allows nothing. `kernel` and `launch_policy` must equal the ones the instance declares in its runtime config (the operator's statement; Flow does not detect them). |
| `max_bytes` | per-attempt budget (default and maximum 32 MiB) |
| `retention_days`, `incomplete_retention_days` | days kept after the attempt closes (default 30 and 7) |

For a spawn that matches, Flow creates an attempt with a new random
`attempt_id`, sets `ADJUTANT_WORKER_TRACE_JSON` (protojson `WorkerTraceConfig`)
in the worker env, and delivers the attempt's append capability (below).
Otherwise the variable is removed from the env, whatever the config said, there
is no secret file, and ordinary dispatch is unchanged. The attempt ID is stored
with the `worker_spawned` audit event. Every spawn, including rework and a stop
and start by Flow, is a new attempt with a new capability; the earlier attempt
is closed in the same step.

## The append capability

* 32 bytes from `crypto/rand`, base64url. Flow sends it only as an entry of
  Nexus `secret_files` in the VM create request: name `flow-trace-capability`
  (so `/run/nexus/secrets/flow-trace-capability`), mode `0400`, owner 999:999,
  Adjutant's runner user. The worker's tools run as another user.
* Flow stores only its SHA-256, with the attempt. It is in no env, field, audit
  event, log or answer. When Nexus refuses a request that had it, Flow drops the
  text of the refusal, which may quote the request.
* It ends when the attempt closes: at the worker's teardown (hand-in, a stop, a
  death or timeout), right after the worker's stop grace, or when the next spawn
  opens its attempt. Then appends get 403.
* Flow never sends it again and leaves `secret_files_on_restart` at `drop`. After
  a crash restart the worker has no capability, and the attempt stays an
  incomplete prefix.
* It needs Nexus v0.70.0 or later with secret files enabled on the node, and the
  Nexus runtime (local containers are never traced). If Nexus refuses the secret
  files, the worker starts without a trace and Flow logs a warning.

## Appending

`POST /v1/items/{id}/traces`, body `AppendWorkerTraceRequest`, response
`AppendWorkerTraceResponse{accepted_through_seq}`.

* Authorization comes before anything is read: the caller must be one of the
  instance's `worker_identity` names and send the live attempt's capability in
  `X-Flow-Trace-Capability`. Anything else is 403 and changes nothing. Flow
  keeps only the capability's hash and never logs or returns it.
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
