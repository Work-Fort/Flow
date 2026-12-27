// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"
)

// UpstreamEvent is one entry of Combine's ordered per-repository feed of
// upstream (GitHub) events. Every text field originates outside the team and
// must be treated as untrusted.
type UpstreamEvent struct {
	Seq               int64
	ID                string // stable across retries and restarts
	UpstreamRepo      string // "owner/name"
	Type              string
	Action            string
	Result            string
	OccurredAt        time.Time
	RecordedAt        time.Time
	Backfill          bool
	Actor             string
	AuthorAssociation string
	URL               string
	Title             string
	CommitSHA         string
	Branch            string
	// HeadRepo is the repository Branch lives in: a fork for outside PRs.
	HeadRepo string
	// TargetBranch is the branch a pull request merges into. Empty for other
	// events, and when Combine is too old to report it.
	TargetBranch string
	Number       int64
	RunID        int64
	RunAttempt   int64
	Tag          string
	// Source is the forge ("github") and UpstreamRepoID the immutable ID of
	// UpstreamRepo there. With Number they identify a pull request. Empty from a
	// Combine that doesn't send them yet.
	Source         string
	UpstreamRepoID string
	// MergeSHA is the commit on the target branch of a merged pull request.
	MergeSHA string
}

// UpstreamEventPage is one page of the feed, oldest event first.
type UpstreamEventPage struct {
	Events    []UpstreamEvent
	NextAfter int64
	// FeedID identifies the feed; it changes when the repository is re-created
	// and sequence numbers start over. Empty when not reported.
	FeedID string
	// OldestSeq is the oldest retained event; 0 when unknown.
	OldestSeq int64
	// LatestSeq is the newest event; nil when the forge does not report it.
	LatestSeq *int64
	HasMore   bool
}

// UpstreamEventFeed is an optional capability of forges (Combine) that record
// upstream events in an ordered, cursor-addressed feed.
type UpstreamEventFeed interface {
	// ListUpstreamEvents returns events with a sequence number above after.
	ListUpstreamEvents(ctx context.Context, repo string, after int64, limit int) (*UpstreamEventPage, error)
}

// EventFeed retrieves the named adapter if it implements UpstreamEventFeed.
func (r *ForgeRegistry) EventFeed(name string) (UpstreamEventFeed, bool) {
	f, ok := r.Get(name)
	if !ok {
		return nil, false
	}
	feed, ok := f.(UpstreamEventFeed)
	return feed, ok
}

// GitHubEventCursor is how far one workflow instance has read one
// repository's upstream event feed.
type GitHubEventCursor struct {
	InstanceID string
	Repo       string
	// FeedID is the feed that After refers to.
	FeedID string
	// After is the sequence number of the last handled event.
	After int64
	// Primed is set once the instance has caught up for the first time.
	// Events read before that are recorded without notifying anyone.
	Primed bool
	// BaselineAt is when the newest event read before priming was recorded.
	// It keeps that history silent if the feed is reset and read again.
	BaselineAt time.Time
}

// GitHubEventCursorStore persists feed positions.
type GitHubEventCursorStore interface {
	// GetGitHubEventCursor returns ErrNotFound when the feed was never read.
	GetGitHubEventCursor(ctx context.Context, instanceID, repo string) (*GitHubEventCursor, error)
	// PutGitHubEventCursor inserts or replaces the cursor.
	PutGitHubEventCursor(ctx context.Context, c *GitHubEventCursor) error
}
