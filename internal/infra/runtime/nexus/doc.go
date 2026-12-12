// SPDX-License-Identifier: GPL-2.0-only

// Package nexus provides a domain.RuntimeDriver backed by one or more
// unified Nexus daemons (default port :8377, VM/Drive mode: /v1/vms,
// /v1/drives, /v1/drives/clone). The driver speaks Nexus's REST API
// directly via net/http; no Nexus client library is imported, by design.
//
// The driver implements the seven-method RuntimeDriver port verbatim:
//   - Multi-daemon placement tracks owning node affinity on VolumeRef.Node
//     and RuntimeHandle.Node plus in-memory maps so attach/clone/stop/
//     delete/status calls route directly to the node owning the resource.
//   - New unpinned placements skip unreachable nodes or nodes with
//     vm-enabled=false returning 404/503, failing over across configured
//     daemons and returning domain.ErrRuntimeUnavailable if none remain.
//   - Supports nxk_ Bearer authentication (from token file, env, or .nexus/
//     config discovery) and TLS 1.3 mutual TLS with dynamic cert and
//     multi-root CA bundle reload.
package nexus
