//go:build !ui

// SPDX-License-Identifier: Apache-2.0
package web

import "embed"

// Dist is empty when built without the "ui" tag. Use the dev proxy
// (mise run dev:web) during frontend development; serve the
// embedded build by compiling with -tags ui.
var Dist embed.FS
