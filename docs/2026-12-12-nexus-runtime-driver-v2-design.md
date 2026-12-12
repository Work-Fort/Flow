# Nexus `:8377` RuntimeDriver v2 Design (Slice B)

**Goal:** Align Flow's `domain.RuntimeDriver` adapter (`internal/infra/runtime/nexus`) with unified Nexus `:8377` VM/Drive mode (`/v1/vms`, `/v1/drives`, `/v1/drives/clone`), adding multi-daemon failover + node affinity, `nxk_` Bearer auth (file/env/`.nexus/` discovery), and dynamic TLS 1.3 mTLS with multi-root CA reload.

---

## 1. Runtime Mode Selection
- Flow retains `RuntimeDriver` on Nexus VM/Drive endpoints (`/v1/vms`, `/v1/drives`, `/v1/drives/clone`) rather than stateless batch `/v1/jobs`, preserving persistent `creds` + cloned `work` drive semantics, project master snapshot cloning, and WebSocket VM console attachment.

---

## 2. Multi-Daemon Endpoints, Affinity & Failover
- **Endpoints:** Configured via `--nexus-urls` / `FLOW_NEXUS_URLS` (comma-separated list, e.g. `http://node-2:8377,http://node-1:8377`), `--nexus-url` / `FLOW_NEXUS_URL` (single endpoint, backward-compatible), or explicit `--nexus-config-dir` (`.nexus/config.yaml` `daemons:` list). Empty configuration keeps `RuntimeDriver` nil (`503` on `/v1/runtime/_diag/*`).
- **Node Affinity (`VolumeRef.Node` / `RuntimeHandle.Node`):**
  - `domain.VolumeRef` and `domain.RuntimeHandle` carry an optional `Node string` (`json:"node,omitempty"`) identifying the owning Nexus node, backed by `Driver`'s in-memory drive/VM placement maps.
  - `CloneWorkItemVolume(master)` routes to `master`'s node; `StartAgentRuntime(..., creds, work)` places the VM on the node owning `creds` and `work` (rejecting cross-node drive mismatches); `StopAgentRuntime` and `IsRuntimeAlive` route directly to `h`'s node; `DeleteVolume` routes to `v`'s node.
  - When an unpinned ref/handle ID is passed, read/teardown methods probe configured nodes cleanly in order.
- **Placement Failover (`domain.ErrRuntimeUnavailable`):**
  - New unpinned placements (`RefreshProjectMaster`, unpinned `StartAgentRuntime`) skip unreachable nodes and nodes with VM/Drive support disabled returning `404` or `503`, failing over to the next daemon. If every node fails or lacks VM/Drive support, the driver wraps `domain.ErrRuntimeUnavailable`.

---

## 3. Authentication & TLS 1.3 mTLS
- **Bearer (`nxk_`):** Resolved without exposing secrets in CLI `argv` (no `--nexus-token` flag):
  1. `--nexus-token-file` (`FLOW_NEXUS_TOKEN_FILE`, reloaded on disk changes).
  2. `FLOW_NEXUS_TOKEN` env var or config YAML `nexus-token`.
  3. `.nexus/` discovery (from `--nexus-config-dir`, upward CWD `.nexus/`, or `$XDG_CONFIG_HOME/nexus`): reads `config.yaml` (`identity`) and `.nexus/identities/<identity>`.
  4. Outbound `ServiceToken` fallback for legacy deployments.
- **TLS 1.3 mTLS Client Transport:** Configured via `--nexus-client-cert`, `--nexus-client-key`, and `--nexus-ca-cert` (`FLOW_NEXUS_*`), enforcing `MinVersion: tls.VersionTLS13` (retaining Go's default `X25519MLKEM768` post-quantum hybrid key exchange) and dynamically reloading client certificates and concatenated multi-root CA bundles on mtime changes.
