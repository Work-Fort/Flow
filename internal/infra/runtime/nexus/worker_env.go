// SPDX-License-Identifier: Apache-2.0
package nexus

// DefaultWorkerEnv returns a fresh base env for Nexus worker VMs. A
// worker's work drive is a clone of a Lead's live <project>-state drive, so
// transcripts and Allot cursors stay in per-VM /tmp dirs instead of the
// cloned /state ones: the worker never re-scans historical Lead transcripts
// or leaves dead cursor paths behind. CLAUDE_CONFIG_DIR is deliberately not
// set: Adjutant exports only the active provider's dir. Instance runtime.env
// overrides these.
func DefaultWorkerEnv() map[string]string {
	return map[string]string{
		"ADJUTANT_CLAUDE_CONFIG_DIR": "/tmp/claude",
		"ADJUTANT_GEMINI_DIR":        "/tmp/gemini",
		"ALLOT_STATE_DIR":            "/tmp/allot-state",
	}
}
