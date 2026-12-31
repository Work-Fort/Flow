// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

func TestFleetPauseClient(t *testing.T) {
	var code int
	var body, uri string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uri = r.Method + " " + r.URL.RequestURI()
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	c, err := NewFleetPauseClient(svcclient.Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// "every-scope" of Proto's contract-tests/hive_agent_pause.json, with a second team.
	code, body = 200, `{"revision":"45","fort":{"paused":true,"mode":"AGENT_PAUSE_MODE_AFTER_TURN","revision":"45","reason":"Maintenance","paused_at":"2026-12-31T05:03:00Z","updated_by":"usr_1"},
		"teams":[{"target_id":"team_1","state":{"paused":true,"mode":"AGENT_PAUSE_MODE_AFTER_TURN","revision":"43"}},
			{"target_id":"team_2","state":{"paused":true,"mode":"AGENT_PAUSE_MODE_IMMEDIATE","revision":"44","last_stop_revision":"9007199254740993"}}],
		"agents":[{"target_id":"agt_1","state":{"paused":true,"mode":"AGENT_PAUSE_MODE_IMMEDIATE","revision":"44","last_stop_revision":"44"}}]}`
	want := &domain.FleetPause{Revision: 45, Fort: domain.AgentPauseState{Paused: true, Mode: domain.AgentPauseAfterTurn, Reason: "Maintenance"},
		Teams: map[string]domain.AgentPauseState{
			"team_1": {Paused: true, Mode: domain.AgentPauseAfterTurn},
			"team_2": {Paused: true, Mode: domain.AgentPauseImmediate, LastStopRevision: 9007199254740993},
		}}
	if got, err := c.ReadFleetPause(ctx); err != nil || !reflect.DeepEqual(got, want) || uri != "GET /v1/fleet/pause" {
		t.Errorf("%s = %+v, %v; want %+v", uri, got, err, want)
	}
	if got, err := c.WatchFleetPause(ctx, 1<<64-1); err != nil || !reflect.DeepEqual(got, want) || uri != "GET /v1/fleet/pause/watch?after_revision=18446744073709551615" {
		t.Errorf("%s = %+v, %v; want %+v", uri, got, err, want)
	}

	body = `{}`
	if got, err := c.ReadFleetPause(ctx); err != nil || !reflect.DeepEqual(got, &domain.FleetPause{}) {
		t.Errorf("never paused = %+v, %v", got, err)
	}
	code, body = 204, ""
	if got, err := c.WatchFleetPause(ctx, 45); err != nil || got != nil {
		t.Errorf("a wait without a change = %+v, %v", got, err)
	}
	for status, want := range map[int]error{404: domain.ErrNotFound, 403: domain.ErrPermissionDenied, 503: domain.ErrRuntimeUnavailable} {
		code, body = status, `{}`
		if got, err := c.ReadFleetPause(ctx); got != nil || !errors.Is(err, want) {
			t.Errorf("HTTP %d: %+v, %v", status, got, err)
		}
	}
}
