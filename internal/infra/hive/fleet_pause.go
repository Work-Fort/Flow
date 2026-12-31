// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// FleetPausePath is Hive's endpoint of the pauses of the Fort, teams and agents.
const FleetPausePath = "/v1/fleet/pause"

// fleetPauseWatchTimeout is how long Flow waits for an answer of the long poll.
const fleetPauseWatchTimeout = 90 * time.Second

var _ domain.FleetPauseSource = (*FleetPauseClient)(nil)

// FleetPauseClient reads Hive's GET /v1/fleet/pause and its long poll.
type FleetPauseClient struct{ read, watch *svcclient.Client }

// NewFleetPauseClient builds a FleetPauseClient; cfg.Name defaults to "hive".
func NewFleetPauseClient(cfg svcclient.Config) (*FleetPauseClient, error) {
	cfg.Name = cmp.Or(cfg.Name, "hive")
	read, err := svcclient.New(cfg)
	if err != nil {
		return nil, err
	}
	cfg.Timeout = fleetPauseWatchTimeout
	watch, err := svcclient.New(cfg)
	if err != nil {
		return nil, err
	}
	return &FleetPauseClient{read: read, watch: watch}, nil
}

// ReadFleetPause implements domain.FleetPauseSource.
func (c *FleetPauseClient) ReadFleetPause(ctx context.Context) (*domain.FleetPause, error) {
	p, err := getFleetPause(ctx, c.read, FleetPausePath)
	if err == nil && p == nil {
		err = fmt.Errorf("%w: hive GET %s: no content", domain.ErrRuntimeUnavailable, FleetPausePath)
	}
	return p, err
}

// WatchFleetPause implements domain.FleetPauseSource.
func (c *FleetPauseClient) WatchFleetPause(ctx context.Context, after uint64) (*domain.FleetPause, error) {
	return getFleetPause(ctx, c.watch, FleetPausePath+"/watch?after_revision="+strconv.FormatUint(after, 10))
}

func getFleetPause(ctx context.Context, c *svcclient.Client, path string) (*domain.FleetPause, error) {
	code, _, data, err := c.GetWithStatus(ctx, path, http.Header{"Cache-Control": {"no-cache"}})
	switch {
	case err != nil:
		return nil, err
	case code == http.StatusNoContent || code == http.StatusNotModified:
		return nil, nil
	case code != http.StatusOK:
		return nil, c.StatusError(path, code, data)
	}
	var snap hivev1.FleetPauseSnapshot
	if err := svcclient.Decode(data, &snap); err != nil {
		return nil, fmt.Errorf("decode hive fleet pause: %w", err)
	}
	out := &domain.FleetPause{Revision: snap.GetRevision(), Fort: pauseState(snap.GetFort())}
	for _, t := range snap.GetTeams() {
		if st := pauseState(t.GetState()); st.Paused && t.GetTargetId() != "" {
			if out.Teams == nil {
				out.Teams = map[string]domain.AgentPauseState{}
			}
			out.Teams[t.GetTargetId()] = st
		}
	}
	return out, nil
}

// pauseState reads a paused state of a mode that Flow doesn't know as one after the
// turn: nothing new starts.
func pauseState(s *hivev1.AgentPauseState) domain.AgentPauseState {
	out := domain.AgentPauseState{Paused: s.GetPaused(), LastStopRevision: s.GetLastStopRevision(), Reason: s.GetReason()}
	switch {
	case !out.Paused:
	case s.GetMode() == hivev1.AgentPauseMode_AGENT_PAUSE_MODE_IMMEDIATE:
		out.Mode = domain.AgentPauseImmediate
	default:
		out.Mode = domain.AgentPauseAfterTurn
	}
	return out
}
