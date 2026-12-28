// SPDX-License-Identifier: Apache-2.0
package schedules_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/webhook"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
)

type recordingMetrics struct {
	domain.NopMetrics
	mu     sync.Mutex
	events []string
}

func (m *recordingMetrics) add(e string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, e)
}

func (m *recordingMetrics) ScheduleRun(result string)         { m.add("run " + result) }
func (m *recordingMetrics) NotificationFailed(adapter string) { m.add("notify " + adapter) }

type offSwitch struct{}

func (offSwitch) GetAgentSwitch(context.Context, string) (*domain.AgentSwitch, error) {
	return &domain.AgentSwitch{Enabled: false}, nil
}

func TestMetrics(t *testing.T) {
	verifier, err := stdwebhook.NewVerifier("whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	for _, tc := range []struct {
		name  string
		sc    domain.Schedule
		agent domain.AgentSwitchReader
		want  []string
	}{
		{"fired", domain.Schedule{AgentID: "a"}, nil, []string{"run succeeded"}},
		{"agent off", domain.Schedule{AgentID: "a"}, offSwitch{}, []string{"run skipped"}},
		{"webhook refused", domain.Schedule{Target: srv.URL}, nil, []string{"run succeeded", "notify webhook"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &recordingMetrics{}
			e := newEnv(t, schedules.Config{Webhooks: webhook.New(verifier), Metrics: m, Switches: tc.agent})
			tc.sc.Name, tc.sc.Interval, tc.sc.Enabled = "s", time.Minute, true
			if err := e.svc.Create(context.Background(), &tc.sc); err != nil {
				t.Fatal(err)
			}
			e.advance(time.Minute)
			e.svc.Tick(context.Background())
			e.svc.WaitDeliveries()
			if !slices.Equal(m.events, tc.want) {
				t.Errorf("metrics = %v, want %v", m.events, tc.want)
			}
		})
	}
}
