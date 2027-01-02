// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/liveness"
)

// getHealth asks the health endpoint for its status code, its checks by name
// and its raw body.
func getHealth(t *testing.T, h *HealthService) (int, map[string]CheckResult, string) {
	t.Helper()
	rr := httptest.NewRecorder()
	HandleHealth(h)(rr, httptest.NewRequest(http.MethodGet, "/v1/health", nil))
	var rep HealthReport
	if err := json.Unmarshal(rr.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	checks := map[string]CheckResult{}
	for _, c := range rep.Checks {
		checks[c.Name] = c
	}
	return rr.Code, checks, rr.Body.String()
}

type fakePinger struct{ err error }

func (p *fakePinger) Ping(context.Context) error { return p.err }

type fakeProber struct {
	up, total int
	err       error
}

func (p *fakeProber) ProbeNodes(context.Context) (int, int, error) { return p.up, p.total, p.err }

func TestHealthStatusPerDependency(t *testing.T) {
	secret := errors.New("dial tcp secret-host.internal:5432: password=hunter2")
	down := func(context.Context) error { return secret }
	up := func(context.Context) error { return nil }
	for _, tc := range []struct {
		name  string
		check CheckFunc
		want  int
	}{
		{"db up", databaseCheck(&fakePinger{}), 200},
		{"db down", databaseCheck(&fakePinger{secret}), 503},
		{"sharkfin up", sharkfinCheck(up), 200},
		{"sharkfin down", sharkfinCheck(down), 218},
		{"nexus up", nexusCheck(&fakeProber{up: 2, total: 2}), 200},
		{"nexus partly down", nexusCheck(&fakeProber{up: 1, total: 2, err: secret}), 218},
		{"nexus down", nexusCheck(&fakeProber{total: 2, err: secret}), 218},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHealthService()
			h.RegisterPeriodicCheck("dep", tc.check)
			code, checks, body := getHealth(t, h)
			if code != tc.want {
				t.Errorf("status = %d, want %d: %s", code, tc.want, body)
			}
			if checks["dep"].AgeSeconds == nil {
				t.Errorf("no age: %s", body)
			}
			if strings.Contains(body, "secret-host") || strings.Contains(body, "hunter2") {
				t.Errorf("error text leaked: %s", body)
			}
		})
	}
}

func TestHealthSlowDependencyDelaysNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		h := NewHealthService()
		slowRuns, fastRuns := 0, 0
		h.RegisterBackgroundCheck("slow", sharkfinCheck(func(ctx context.Context) error {
			slowRuns++
			<-ctx.Done()
			return ctx.Err()
		}))
		h.RegisterBackgroundCheck("fast", func(context.Context) CheckResult {
			fastRuns++
			return CheckResult{Severity: SeverityOK}
		})
		if slowRuns+fastRuns != 0 {
			t.Fatal("a background check ran at registration")
		}
		if code, checks, _ := getHealth(t, h); code != 200 || checks["slow"].AgeSeconds != nil {
			t.Fatalf("before the first run: %d %+v", code, checks["slow"])
		}

		go h.StartPeriodic(ctx, 2*time.Second)
		synctest.Wait()
		if code, checks, _ := getHealth(t, h); code != 200 || checks["fast"].AgeSeconds == nil || checks["slow"].AgeSeconds != nil {
			t.Fatalf("the slow check held up the fast one: %d %+v", code, checks)
		}
		time.Sleep(healthCheckTimeout)
		synctest.Wait()
		code, checks, _ := getHealth(t, h)
		if code != 218 || checks["slow"].Severity != SeverityWarning {
			t.Fatalf("after the timeout: %d %+v", code, checks["slow"])
		}
		// Ticks at 2 s and 4 s found the slow check still running.
		if slowRuns != 1 || fastRuns != 3 {
			t.Errorf("runs: slow %d, fast %d; want 1 and 3", slowRuns, fastRuns)
		}
		cancel()
		synctest.Wait()
	})
}

// TestHealthStopWaitsForChecks checks that StartPeriodic returns only after a check
// that was running when ctx ended: the database is closed next.
func TestHealthStopWaitsForChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		h := NewHealthService()
		release, stopped := make(chan struct{}), make(chan struct{})
		h.RegisterBackgroundCheck("db", func(context.Context) CheckResult {
			<-release
			return CheckResult{Severity: SeverityOK}
		})
		go func() {
			defer close(stopped)
			h.StartPeriodic(ctx, time.Minute)
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case <-stopped:
			t.Error("StartPeriodic returned while a check was running")
		default:
		}
		close(release)
		<-stopped
	})
}

func TestHealthLoops(t *testing.T) {
	now := time.Now()
	loops := liveness.NewWithClock(func() time.Time { return now })
	h := NewHealthService()
	h.WatchLoops(loops)
	loops.Add(liveness.StaleSweep, time.Minute, time.Minute)
	loops.Add(liveness.GitHubSync, 0, time.Minute)

	now = now.Add(time.Minute)
	loops.Beat(liveness.StaleSweep)
	if code, _, body := getHealth(t, h); code != 200 {
		t.Fatalf("ticking loop: %d %s", code, body)
	}
	now = now.Add(5 * time.Minute)
	code, checks, body := getHealth(t, h)
	if code != 218 || checks["loop:stale-sweep"].Severity != SeverityWarning {
		t.Errorf("stuck loop: %d %s", code, body)
	}
	if c := checks["loop:github-sync"]; c.Severity != SeverityOK || c.Message != "switched off" {
		t.Errorf("switched-off loop = %+v", c)
	}
}

func TestProbes(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	srv, _, _, err := NewServers(ServerConfig{Evaluators: evaluators.New(), Health: NewHealthService(), Store: store, RequireAuth: true})
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != want {
			t.Errorf("GET %s = %d, want %d", path, w.Code, want)
		}
	}
	get("/healthz", http.StatusOK)
	get("/readyz", http.StatusOK)
	store.Close()
	get("/healthz", http.StatusOK)
	get("/readyz", http.StatusServiceUnavailable)
}
