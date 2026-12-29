# Audit Retention Pruning & Tamper-Evident WORM Sink Design

**Goal:** Enforce `projects.retention_days` on Flow's SQL `audit_events` table and provide a generic, vendor-neutral write-once tamper-evident `AuditSink` with offline chain verification (`flow audit verify`).

All target locations and credentials are configured via CLI flags, `FLOW_*` environment variables, credential files, or config YAML — never hardcoded and never accepting secret keys as CLI `argv` flags.

---

## 1. Retention Pruning (Slice C2)

- **Store Contract (`domain.AuditEventStore`):**
  - `PruneAuditEvents(ctx context.Context, project string, before time.Time) (int64, error)` deletes rows in `audit_events` where `project = <project>` and `occurred_at < <before>`, returning the count removed.
  - Implemented identically for SQLite and PostgreSQL using the existing `(project, occurred_at)` index.
- **Periodic Pruner (`audit.RetentionPruner`):**
  - Driven by `--audit-retention-interval` (`FLOW_AUDIT_RETENTION_INTERVAL`, default `1h`; `0` disables).
  - Runs its first pass two minutes after daemon startup (or after the interval, if that is shorter), so that it does not compete with the startup writes, and then on each interval.
  - On each tick, lists projects from `ProjectStore`, skips projects where `RetentionDays == nil` or `<= 0` (permanent retention), computes `cutoff = now.UTC().Add(-time.Duration(*p.RetentionDays) * 24 * time.Hour)`, and prunes events older than `cutoff`.
  - Local SQL pruning manages database size for operational queries; permanent compliance history lives in the external WORM sink.

---

## 2. Tamper-Evident Hash-Chained `AuditSink` (Slice C3)

### Hash Chain Format
Each event written to the sink is wrapped in a serialized `Record`:
```json
{"seq":1,"prev_hash":"0000...0000","hash":"<sha256>","event":{...}}
```
- `prev_hash` starts at `0000000000000000000000000000000000000000000000000000000000000000` (64 hex zeros) for `seq = 1`.
- `hash` is the hex SHA-256 digest of a canonical JSON structure `{seq, prev_hash, event}` with struct-ordered fields, UTC `RFC3339Nano` timestamps, and compacted JSON payload (when non-empty).
- Under a mutex inside `audit.ChainSink`, `RecordAuditEvent` calls persisted via `audit.WrapStore(store, sink)` write to the SQL store and assign a strictly monotonic `(seq, prev_hash, hash)` dispatched to all configured targets.

### Pluggable WORM / Write-Once Targets
1. **Local Append-Only JSONL (`--audit-sink-file` / `FLOW_AUDIT_SINK_FILE`):**
   - Opens with `O_CREATE|O_WRONLY|O_APPEND` (`0600`), verifies any pre-existing records on startup to recover `(lastSeq, lastHash)` (failing closed if the existing chain is corrupt), writes one JSON line per record, and calls `Sync()`.
2. **Generic S3 Object Lock (`S3ObjectLockTarget` — pure Go stdlib, non-AWS):**
   - Works against any generic S3-compatible Object Lock endpoint (e.g., MinIO, Ceph RGW, Garage, SeaweedFS, VersityGW) using pure stdlib `net/http` + AWS SigV4 (`HMAC-SHA256`) + `Content-MD5` + `x-amz-object-lock-mode` (`GOVERNANCE` or `COMPLIANCE`) + `x-amz-object-lock-retain-until-date`. Zero `aws-sdk-go` dependencies.
   - Uploads each immutable record to `<prefix><YYYY>/<MM>/<DD>/<seq>-<event_id>-<hash[:12]>.json`.
   - Configured via `--audit-s3-endpoint`, `--audit-s3-bucket`, `--audit-s3-prefix`, `--audit-s3-region`, `--audit-s3-lock-mode`, `--audit-s3-retain-days`, `--audit-s3-ca-cert`, and credentials loaded exclusively from `--audit-s3-credentials-file`, `FLOW_AUDIT_S3_ACCESS_KEY` / `FLOW_AUDIT_S3_SECRET_KEY`, or config YAML (never CLI secret flags).

### Offline Chain Verification (`flow audit verify`)
- `flow audit verify <file-or-dir>` reads JSONL audit log files (or sorted `.jsonl` files in a directory, or `-` for stdin) and checks sequence continuity, `prev_hash` linkage, valid JSON lines, and SHA-256 hash integrity for every record.
- Exits `0` with record summary on success or non-zero pointing to the first corrupted, missing, or reordered sequence number.
