// SPDX-License-Identifier: Apache-2.0
package domain

import "context"

// Why a worker stopped while its work item still needed it. The set is closed,
// so that metrics labelled with it stay bounded.
const (
	WorkerExitReasonClean          = "exit_0"
	WorkerExitReason255            = "exit_255"
	WorkerExitReasonOther          = "exit_other"
	WorkerExitReasonSignInRejected = "sign_in_rejected"
	WorkerExitReasonLimitReached   = "limit_reached"
	WorkerExitReasonReaped         = "reaped"
	WorkerExitReasonPreempted      = "preempted"
	WorkerExitReasonUnknown        = "unknown"
)

// WorkerExitReasons lists every worker exit reason.
var WorkerExitReasons = []string{
	WorkerExitReasonClean, WorkerExitReason255, WorkerExitReasonOther, WorkerExitReasonSignInRejected,
	WorkerExitReasonLimitReached, WorkerExitReasonReaped, WorkerExitReasonPreempted, WorkerExitReasonUnknown,
}

// WorkerExitReason classifies a worker's death. code is nil when the runtime
// reported none; reaped means that the runtime said it removed the worker. It does
// not know of preemptions (WorkerExitReasonPreempted).
func WorkerExitReason(code *int, reaped bool) string {
	switch {
	case code == nil && reaped:
		return WorkerExitReasonReaped
	case code == nil:
		return WorkerExitReasonUnknown
	}
	switch *code {
	case 0:
		return WorkerExitReasonClean
	case 255:
		return WorkerExitReason255
	case WorkerExitSignInRejected:
		return WorkerExitReasonSignInRejected
	case WorkerExitLimitReached:
		return WorkerExitReasonLimitReached
	}
	return WorkerExitReasonOther
}

// Outcomes of a run of a schedule or an instance rule, as counted in metrics.
const (
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
	RunSkipped   = "skipped"
)

// Adapters that deliver notifications, as counted in metrics.
const (
	NotifySharkfin = "sharkfin"
	NotifyPush     = "push"
	NotifyWebhook  = "webhook"
)

// MetricsRecorder counts events for monitoring. Its methods are safe for
// concurrent use and never block.
type MetricsRecorder interface {
	// WorkerExited counts a worker of an instance that stopped while its
	// item still needed it, by WorkerExitReason.
	WorkerExited(instanceID, reason string)
	// RuleRun and ScheduleRun count a run by its outcome.
	RuleRun(result string)
	ScheduleRun(result string)
	// NotificationFailed counts a failed attempt to deliver a notification.
	NotificationFailed(adapter string)
}

// NopMetrics is a MetricsRecorder that counts nothing.
type NopMetrics struct{}

func (NopMetrics) WorkerExited(string, string) {}
func (NopMetrics) RuleRun(string)              {}
func (NopMetrics) ScheduleRun(string)          {}
func (NopMetrics) NotificationFailed(string)   {}

// RuntimeProber is an optional extension of WorkerLauncher for runtimes that
// are reached over the network.
type RuntimeProber interface {
	// ProbeNodes asks every runtime node whether it is up and returns how
	// many of them answered. err describes a node that did not.
	ProbeNodes(ctx context.Context) (up, total int, err error)
}
