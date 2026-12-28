// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

type fakeUsage struct {
	counts     domain.UsageCounts
	err        error
	calls      int
	start, end time.Time
}

func (f *fakeUsage) CountUsage(_ context.Context, start, end time.Time) (domain.UsageCounts, error) {
	f.calls++
	f.start, f.end = start, end
	return f.counts, f.err
}

const usageWindow = "window_start=2026-12-21T00:00:00Z&window_end=2026-12-28T00:00:00Z"

func getUsage(store domain.UsageStore, authz *AuthzService, id *flowauth.Identity, query string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	registerUsageRoutes(mux, store, authz)
	r := httptest.NewRequest(http.MethodGet, "/v1/usage/activity?"+query, nil)
	if id != nil {
		r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), *id))
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func TestUsageActivity_Authorization(t *testing.T) {
	pol := mustPolicy(t, `{"groups": {"admin": ["ada"]}, "flow": [
		{"project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
		{"project": "*", "principals": ["service-pylon"], "capabilities": ["usage:read"]},
		{"project": "*", "principals": ["member"], "capabilities": ["work_item:read", "work_item:write", "instance:read", "project:read"]},
		{"project": "flow", "principals": ["lead"], "capabilities": ["*"]},
		{"project": "flow", "principals": ["scoped"], "capabilities": ["usage:read"]}]}`)
	withPolicy := NewAuthzService(nil, pol, "root")
	id := func(name string) *flowauth.Identity { return &flowauth.Identity{Subject: name, Username: name} }
	external := id("root")
	external.External = true
	for _, c := range []struct {
		name  string
		authz *AuthzService
		id    *flowauth.Identity
		want  int
	}{
		{"service with usage:read", withPolicy, id("service-pylon"), http.StatusOK},
		{"admin", withPolicy, id("ada"), http.StatusOK},
		{"bootstrap admin", withPolicy, id("root"), http.StatusOK},
		{"external person named like the bootstrap admin", withPolicy, external, http.StatusForbidden},
		{"nobody signed in", withPolicy, nil, http.StatusForbidden},
		{"member who may read work items", withPolicy, id("member"), http.StatusForbidden},
		{"everything on one project", withPolicy, id("lead"), http.StatusForbidden},
		{"usage:read on one project", withPolicy, id("scoped"), http.StatusForbidden},
		{"unknown", withPolicy, id("eve"), http.StatusForbidden},
		{"no policy", NewAuthzService(nil, nil, "root"), id("root"), http.StatusForbidden},
		{"no authorization", nil, id("root"), http.StatusForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			store := &fakeUsage{}
			w := getUsage(store, c.authz, c.id, usageWindow)
			if w.Code != c.want {
				t.Fatalf("status = %d, want %d: %s", w.Code, c.want, w.Body)
			}
			if c.want != http.StatusOK && (store.calls != 0 || strings.Contains(w.Body.String(), "BUCKET")) {
				t.Errorf("refused, but read the store %d times and answered %s", store.calls, w.Body)
			}
		})
	}
}

func usageReader(t *testing.T) (*AuthzService, *flowauth.Identity) {
	t.Helper()
	pol := mustPolicy(t, `{"flow": [{"project": "*", "principals": ["service-pylon"], "capabilities": ["usage:read"]}]}`)
	return NewAuthzService(nil, pol), &flowauth.Identity{Subject: "service-pylon", Username: "service-pylon"}
}

func TestUsageActivity_AnswersRangesOnly(t *testing.T) {
	authz, id := usageReader(t)
	store := &fakeUsage{counts: domain.UsageCounts{ItemsWorkedOn: 17, StepChanges: 4321}}
	q := url.Values{"window_start": {"2026-12-21T02:00:00+02:00"}, "window_end": {"2026-12-28T00:00:00.5Z"}}
	w := getUsage(store, authz, id, q.Encode())
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
	// Zero is an answer, so it must be there.
	if want := map[string]any{
		"flow_items_created":   "FLOW_ACTIVITY_BUCKET_ZERO",
		"flow_items_worked_on": "FLOW_ACTIVITY_BUCKET_SIX_TO_TWENTY",
		"flow_step_changes":    "FLOW_ACTIVITY_BUCKET_ONE_HUNDRED_ONE_PLUS",
	}; !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	start, end := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 28, 0, 0, 0, 5e8, time.UTC)
	if !store.start.Equal(start) || !store.end.Equal(end) {
		t.Errorf("window = %s to %s", store.start, store.end)
	}
}

func TestUsageActivity_BadWindow(t *testing.T) {
	authz, id := usageReader(t)
	const start, end = "window_start=2026-12-21T00:00:00Z", "window_end=2026-12-28T00:00:00Z"
	for name, q := range map[string]string{
		"nothing": "", "no end": start, "no start": end,
		"not a time": start + "&window_end=tomorrow", "no zone": start + "&window_end=2026-12-28T00:00:00",
		"empty":    start + "&window_end=2026-12-21T00:00:00Z",
		"reversed": "window_start=2026-12-28T00:00:01Z&" + end,
	} {
		store := &fakeUsage{}
		if w := getUsage(store, authz, id, q); w.Code != http.StatusBadRequest || store.calls != 0 {
			t.Errorf("%s: status %d after %d reads: %s", name, w.Code, store.calls, w.Body)
		}
	}
}

func TestUsageActivity_StoreError(t *testing.T) {
	authz, id := usageReader(t)
	w := getUsage(&fakeUsage{err: errors.New("table work_items is gone")}, authz, id, usageWindow)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "BUCKET") || strings.Contains(w.Body.String(), "work_items") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
