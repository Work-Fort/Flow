// SPDX-License-Identifier: Apache-2.0

// Package docker provides a domain.WorkerLauncher for single-host ("Local
// WorkFort") deployments. It runs each ephemeral worker as a container on a
// local Docker or Podman engine.
//
// The driver speaks the Docker Engine HTTP API over a Unix socket using only
// net/http, so any engine that serves the compatible API works. Request paths
// carry no API version, which makes the engine use its own current one.
//
// Every name is derived from the work item ID, so teardown needs no persisted
// state and works after a Flow restart. Secrets are copied into the created,
// not-yet-started container as files; they never appear in its environment,
// labels or inspect output.
package docker
