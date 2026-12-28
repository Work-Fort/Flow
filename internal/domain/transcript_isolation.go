// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"cmp"
	"path"
	"slices"
	"strings"
)

// Worker env variables that only Flow, or the worker's runner, may set. Flow
// removes them from everything that is configured.
const (
	// EnvIsolatedTranscripts is "1" if no other worker can write to the folders
	// that the usage scan reads transcripts from; see TranscriptsIsolated.
	EnvIsolatedTranscripts = "FLOW_ISOLATED_TRANSCRIPT_STATE"
	// EnvAllotSingleRun is for Adjutant to set, for its usage hook.
	EnvAllotSingleRun = "ALLOT_SINGLE_RUN"
)

// sharedMountParents are where shares are mounted by convention. A folder there
// never counts as the worker's own, even if no mount is known.
var sharedMountParents = []string{AuthShareDir, "/mnt/shares"}

// TranscriptsIsolated reports whether the folders that the usage scan of an ACP
// worker reads are the worker's own. mounts are the targets of everything
// mounted in the worker that another run can also see or has used. All of them
// must be known: the caller leaves the variable unset if they are not.
//
// It is about names only. Whether a folder is empty, or a link to elsewhere, is
// for the worker's runner to check.
func TranscriptsIsolated(env map[string]string, mounts []string) bool {
	// Without its variable, Adjutant uses a folder of its state folder.
	state := cmp.Or(env["ADJUTANT_STATE_DIR"], "/state")
	roots := []string{
		cmp.Or(env["ADJUTANT_CLAUDE_CONFIG_DIR"], state+"/claude"),
		cmp.Or(env["ADJUTANT_GEMINI_DIR"], state+"/gemini"),
	}
	if dir := env["CLAUDE_CONFIG_DIR"]; dir != "" {
		roots = append(roots, dir)
	}
	shared := slices.Concat(sharedMountParents, mounts)
	for _, root := range roots {
		if !path.IsAbs(root) || path.Clean(root) != root || root == "/" {
			return false
		}
		if slices.ContainsFunc(shared, func(m string) bool { return !path.IsAbs(m) || pathsOverlap(path.Clean(m), root) }) {
			return false
		}
	}
	return true
}

// pathsOverlap reports whether one of two clean absolute paths is, or is inside,
// the other.
func pathsOverlap(a, b string) bool {
	inside := func(p, dir string) bool { return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/") }
	return inside(a, b) || inside(b, a)
}
