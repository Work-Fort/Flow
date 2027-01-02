// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// WorkerPreempted reports whether a worker's exit reason means that its host was
// reclaimed or drained. Nexus says "cloud_interrupted" when a cloud provider took
// the host back. Only these exact values count, so that no crash, memory kill, time
// limit or error text is taken for one.
func WorkerPreempted(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "preempted", "interrupted", "cloud_interrupted":
		return true
	}
	return false
}

// CheckpointStatus says what became of a worker's unpushed work when its host was
// taken away.
type CheckpointStatus string

const (
	// CheckpointPushed: the worker pushed its work, and the push succeeded.
	CheckpointPushed CheckpointStatus = "pushed"
	// CheckpointClean: there was nothing unpushed.
	CheckpointClean CheckpointStatus = "clean"
	// CheckpointFailed: the worker could not push its work.
	CheckpointFailed CheckpointStatus = "failed"
	// CheckpointUnverified is Flow's own: there is no receipt, or not a valid one.
	// A worker never reports it.
	CheckpointUnverified CheckpointStatus = "unverified"
)

// CheckpointReceipt is what a worker that was told to stop wrote about its
// unpushed work, in the format of Adjutant's ADJUTANT_CHECKPOINT_RECEIPT_FILE. It is
// not checked yet: see VerifyCheckpoint.
type CheckpointReceipt struct {
	Status     string
	WorkItemID string
	Branch     string
	CommitSHA  string
	Reason     string
	SavedAt    string // RFC 3339
}

// Checkpoint is what Flow concluded from a worker's receipt. Branch and CommitSHA are
// only set if Status is CheckpointPushed.
type Checkpoint struct {
	Status    CheckpointStatus `json:"status"`
	Branch    string           `json:"branch,omitempty"`
	CommitSHA string           `json:"commit_sha,omitempty"`
	// Reason says why the work is not known to be saved.
	Reason  string     `json:"reason,omitempty"`
	SavedAt *time.Time `json:"saved_at,omitempty"`
}

// RecoveryPoint is a pushed commit from which an item's next worker can go on.
type RecoveryPoint struct {
	Branch    string     `json:"branch"`
	CommitSHA string     `json:"commit_sha"`
	SavedAt   *time.Time `json:"saved_at,omitempty"`
}

// RecoveryPoint returns the commit that the checkpoint saved, or nil if it saved none.
func (c *Checkpoint) RecoveryPoint() *RecoveryPoint {
	if c == nil || c.Status != CheckpointPushed {
		return nil
	}
	return &RecoveryPoint{Branch: c.Branch, CommitSHA: c.CommitSHA, SavedAt: c.SavedAt}
}

const maxCheckpointReason = 400

var fullCommitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// VerifyCheckpoint checks the receipt of workItemID's worker, which may be nil. Work
// counts as saved only with a complete receipt of a successful push for this item.
func VerifyCheckpoint(r *CheckpointReceipt, workItemID string) *Checkpoint {
	unverified := func(format string, args ...any) *Checkpoint {
		return &Checkpoint{Status: CheckpointUnverified, Reason: fmt.Sprintf(format, args...)}
	}
	if r == nil {
		return unverified("the worker left no checkpoint receipt")
	}
	if r.WorkItemID != workItemID {
		return unverified("the checkpoint receipt is not for this work item")
	}
	var savedAt *time.Time
	if at, err := time.Parse(time.RFC3339, r.SavedAt); err == nil {
		at = at.UTC()
		savedAt = &at
	}
	switch CheckpointStatus(r.Status) {
	case CheckpointPushed:
		sha := strings.ToLower(strings.TrimSpace(r.CommitSHA))
		if !fullCommitSHA.MatchString(sha) {
			return unverified("the checkpoint receipt has no full commit SHA")
		}
		if !plainBranch(r.Branch) {
			return unverified("the checkpoint receipt has no valid branch")
		}
		return &Checkpoint{Status: CheckpointPushed, Branch: r.Branch, CommitSHA: sha, SavedAt: savedAt}
	case CheckpointClean:
		return &Checkpoint{Status: CheckpointClean, SavedAt: savedAt}
	case CheckpointFailed:
		reason := strings.ReplaceAll(strings.ToValidUTF8(strings.TrimSpace(r.Reason), ""), "\x00", "")
		if reason == "" {
			reason = "the worker gave no reason"
		}
		if runes := []rune(reason); len(runes) > maxCheckpointReason {
			reason = string(runes[:maxCheckpointReason]) + "…"
		}
		return &Checkpoint{Status: CheckpointFailed, Reason: reason, SavedAt: savedAt}
	}
	return unverified("the checkpoint receipt has an unknown status")
}

// plainBranch reports whether name can be a branch and is safe to hand to the next
// worker, which may use it in a git command.
func plainBranch(name string) bool {
	return name != "" && len(name) <= 255 && !strings.HasPrefix(name, "-") && !strings.HasPrefix(name, "/") &&
		!strings.HasSuffix(name, "/") && !strings.Contains(name, "..") && !strings.Contains(name, "@{") &&
		!strings.ContainsFunc(name, func(r rune) bool {
			return unicode.IsSpace(r) || !unicode.IsPrint(r) || strings.ContainsRune("~^:?*[\\\"'`$;&|<>(){}", r)
		})
}
