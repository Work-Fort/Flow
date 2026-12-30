// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"errors"
	"fmt"
)

var (
	ErrNotFound             = errors.New("not found")
	ErrAlreadyExists        = errors.New("already exists")
	ErrHasDependencies      = errors.New("has dependencies")
	ErrInvalidGuard         = errors.New("invalid guard expression")
	ErrGuardDenied          = errors.New("transition guard denied")
	ErrInvalidTransition    = errors.New("invalid transition")
	ErrNotAtGateStep        = errors.New("work item is not at a gate step")
	ErrGateRequiresApproval = errors.New("gate step requires approval")
	ErrPermissionDenied     = errors.New("permission denied")

	// ErrPoolExhausted is returned from Scheduler.AcquireAgent when Hive has
	// no free agent after all retries. The caller should surface this to
	// the workflow engine, which will retry later or mark the step blocked.
	ErrPoolExhausted = errors.New("agent pool exhausted")

	// ErrWorkflowMismatch is returned when Flow tries to release or renew
	// a lease with a workflow ID that does not match the one currently
	// held in Hive. This is almost always a bug in the caller.
	ErrWorkflowMismatch = errors.New("workflow id does not match current claim")

	// ErrRuntimeUnavailable is returned from RuntimeDriver operations when
	// the underlying runtime (Nexus, k8s, …) is unreachable or rejected
	// the call. Distinct from ErrNotFound so callers can retry transient
	// infrastructure outages without muddying not-found semantics.
	ErrRuntimeUnavailable = errors.New("runtime driver unavailable")

	// ErrWorkspaceLost means that the workspace a worker should continue in no
	// longer exists, or is on a node that the worker may not use any more.
	ErrWorkspaceLost = errors.New("kept workspace lost")

	// ErrValidation is returned when an infra adapter receives an
	// HTTP 400 (or equivalent) from a downstream service — the request
	// was syntactically/semantically rejected. Used by the Nexus
	// runtime driver and any future HTTP-backed adapter.
	ErrValidation = errors.New("validation failed")

	// ErrInvalidState is returned when an infra adapter receives an
	// HTTP 409 (or equivalent) from a downstream service — the
	// requested operation is incompatible with the resource's current
	// state (e.g., trying to clone a drive whose source is attached).
	ErrInvalidState = errors.New("invalid state")

	// ErrMaxWIP means that an instance already has as many active items as its
	// max_wip allows, so the item was not started. It is an ErrInvalidState.
	ErrMaxWIP = fmt.Errorf("%w: max_wip reached", ErrInvalidState)

	// ErrHookFailed means a blocking integration hook (publish_branch,
	// open_pr, merge_pr) failed, so the transition was NOT committed and
	// the work item stays at its from-step for a retry.
	ErrHookFailed = errors.New("integration hook failed")

	// ErrHandInRefused means the work item has nothing to hand in (no branch
	// set, branch missing, or no commits beyond its base), so the transition
	// was NOT committed. The message tells the worker how to fix it.
	ErrHandInRefused = errors.New("hand-in refused")

	// ErrNeedsTypeTag means a squash merge has no commit type for its title, so
	// nothing was handed in or merged.
	ErrNeedsTypeTag = errors.New("squash merge needs one type tag on the item")

	// ErrCommitNotApproved means a pull request's head is not the commit a
	// Lead approved, so Flow did not ask the forge to merge it.
	ErrCommitNotApproved = errors.New("commit not approved")

	// ErrChecksNotPassed means a check on the approved commit is unfinished, did
	// not pass or has yet to be created, so Flow did not ask the forge to merge it.
	ErrChecksNotPassed = errors.New("checks have not passed")

	// ErrMergePolicyDenied means that the instance's merge policy doesn't allow
	// this merge, whatever the caller's rights.
	ErrMergePolicyDenied = errors.New("the merge policy doesn't allow this")

	// ErrMissingRight means that the caller may not merge or publish. They lack
	// the right, or Flow can't say who they are to the service that acts.
	ErrMissingRight = errors.New("you may not do this here")

	// ErrCredentialRestricted means that the caller's credential is limited in
	// a way that forbids the action, or that would be lost in another service.
	ErrCredentialRestricted = errors.New("this credential is restricted")

	// ErrNotProjectLead means that an agent acts as a Lead of a project that Hive
	// doesn't list it for now.
	ErrNotProjectLead = errors.New("the agent is not a Lead of this project")

	// ErrAttachmentAccessUnknown means that the chat service couldn't say now
	// whether someone may read an attachment, so it wasn't copied.
	ErrAttachmentAccessUnknown = errors.New("access to the Sharkfin attachment can't be checked now")

	// ErrLeadUnknown means that Hive couldn't say now who leads a project, so
	// nothing was done. It can be tried again.
	ErrLeadUnknown = errors.New("the project Leads can't be checked now")

	// ErrPullRequestChanged means the forge refused a merge because the pull
	// request got new commits while it was being merged.
	ErrPullRequestChanged = errors.New("pull request changed during the merge")

	// ErrReleaseStale means another release went live on the target after an
	// approver saw what theirs replaces, so nothing was released and the item
	// needs a new approval.
	ErrReleaseStale = errors.New("another release went live since the approval")

	// ErrStaleWrite is returned when an optimistic-concurrency check
	// fails: the caller's expected updated_at no longer matches the
	// stored row, so the write was refused without mutating anything.
	ErrStaleWrite = errors.New("stale write: resource was modified concurrently")

	ErrEventNotInVocabulary = errors.New("event not in vocabulary")
	ErrProjectHasBot        = errors.New("project still has a bound bot")
	ErrBotKeyMissing        = errors.New("bot key file missing")
	// ErrProviderTestTimeout means that a provider test took too long.
	ErrProviderTestTimeout = errors.New("provider test took too long")

	// ErrUpstreamPermission means the forge could not answer because its
	// upstream token lacks a permission (Combine's 424 Failed Dependency).
	ErrUpstreamPermission = errors.New("upstream token lacks a permission")
)
