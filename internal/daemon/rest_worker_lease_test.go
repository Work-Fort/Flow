// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

type fakeLeases struct {
	domain.WorkerLeaseStore
	lease *domain.WorkerLease
	err   error
	asked []string
}

func (f *fakeLeases) GetWorkerLease(_ context.Context, attemptID string) (*domain.WorkerLease, error) {
	f.asked = append(f.asked, attemptID)
	if f.err != nil {
		return nil, f.err
	}
	if f.lease == nil || f.lease.AttemptID != attemptID {
		return nil, domain.ErrNotFound
	}
	return f.lease, nil
}

func testLease() *domain.WorkerLease {
	now := time.Now().UTC().Truncate(time.Millisecond)
	return &domain.WorkerLease{AttemptID: "spa_1", WorkItemID: "wi_secret", AgentID: "app-dev", Generation: 3, NodeID: "node-1", SecretsDriveID: "drv-1",
		GrantedAt: now, ExpiresAt: now.Add(time.Hour)}
}

func getLease(store domain.WorkerLeaseStore, authz *AuthzService, id *flowauth.Identity, attempt string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	registerWorkerLeaseRoutes(mux, store, authz)
	r := httptest.NewRequest(http.MethodGet, "/v1/worker-attempts/"+attempt+"/lease", nil)
	if id != nil {
		r = r.WithContext(flowauth.ContextWithIdentity(r.Context(), *id))
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func leaseReader(t *testing.T) (*AuthzService, *flowauth.Identity) {
	t.Helper()
	pol := mustPolicy(t, `{"flow": [{"project": "*", "principals": ["service-hive"], "capabilities": ["worker_lease:read"]}]}`)
	return NewAuthzService(nil, pol), &flowauth.Identity{Subject: "service-hive", Username: "service-hive"}
}

// Only a rule for all projects that names worker_lease:read opens the route.
func TestWorkerLease_Authorization(t *testing.T) {
	pol := mustPolicy(t, `{"groups": {"admin": ["ada"]}, "flow": [
		{"project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
		{"project": "*", "principals": ["super"], "capabilities": ["policy:super_admin"]},
		{"project": "*", "principals": ["service-hive"], "capabilities": ["worker_lease:read"]},
		{"project": "*", "principals": ["member"], "capabilities": ["work_item:read", "work_item:write", "instance:write", "worker_trace:read", "provisioning:delegate_create", "provisioning:delegate_cleanup"]},
		{"project": "flow", "principals": ["scoped"], "capabilities": ["worker_lease:read"]}]}`)
	withPolicy := NewAuthzService(nil, pol, "root")
	id := func(name string) *flowauth.Identity { return &flowauth.Identity{Subject: name, Username: name} }
	for _, c := range []struct {
		name  string
		authz *AuthzService
		id    *flowauth.Identity
		want  int
	}{
		{"service with worker_lease:read", withPolicy, id("service-hive"), http.StatusOK},
		{"everything", withPolicy, id("ada"), http.StatusForbidden},
		{"super admin", withPolicy, id("super"), http.StatusForbidden},
		{"bootstrap admin", withPolicy, id("root"), http.StatusForbidden},
		{"other rights", withPolicy, id("member"), http.StatusForbidden},
		{"worker_lease:read on one project", withPolicy, id("scoped"), http.StatusForbidden},
		{"nobody signed in", withPolicy, nil, http.StatusForbidden},
		{"no policy", NewAuthzService(nil, nil, "service-hive"), id("service-hive"), http.StatusForbidden},
		{"no authorization", nil, id("service-hive"), http.StatusForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, attempt := range []string{"spa_1", "spa_unknown"} { // a refusal doesn't tell which exist
				store := &fakeLeases{lease: testLease()}
				w := getLease(store, c.authz, c.id, attempt)
				want := c.want
				if want == http.StatusOK && attempt != "spa_1" {
					want = http.StatusNotFound
				}
				if w.Code != want {
					t.Fatalf("%s: status = %d, want %d: %s", attempt, w.Code, want, w.Body)
				}
				if want == http.StatusForbidden && (len(store.asked) != 0 || strings.Contains(w.Body.String(), "app-dev")) {
					t.Errorf("refused, but read %v and answered %s", store.asked, w.Body)
				}
			}
		})
	}
}

// The right to read leases opens nothing else.
func TestWorkerLease_GivesNoOtherRight(t *testing.T) {
	authz, id := leaseReader(t)
	ctx := flowauth.ContextWithIdentity(t.Context(), *id)
	for _, capability := range []string{"work_item:read", "work_item:write", "work_item:transition", "instance:read", "project:read", "policy:read"} {
		if err := authz.AuthorizeAnywhere(ctx, capability); !errors.Is(err, domain.ErrPermissionDenied) {
			t.Errorf("%s: %v, want it denied", capability, err)
		}
	}
}

func TestWorkerLease_Answer(t *testing.T) {
	authz, id := leaseReader(t)
	bound := func() *flowv1.WorkerAttemptLease {
		return &flowv1.WorkerAttemptLease{AttemptId: "spa_1", AgentId: "app-dev", LeaseGeneration: 3, NodeId: "node-1", DriveId: "drv-1"}
	}
	ended := time.Now()
	for name, c := range map[string]struct {
		change func(*domain.WorkerLease)
		active bool
	}{
		"active":         {func(*domain.WorkerLease) {}, true},
		"ended":          {func(l *domain.WorkerLease) { l.EndedAt = &ended }, false},
		"stop requested": {func(l *domain.WorkerLease) { l.StopRequested = true }, false},
		"past its end":   {func(l *domain.WorkerLease) { l.ExpiresAt = ended }, false},
	} {
		l := testLease()
		c.change(l)
		want := bound()
		if c.active {
			want.Active, want.LeaseExpiresAt = true, timestamppb.New(l.ExpiresAt)
		}
		w := getLease(&fakeLeases{lease: l}, authz, id, "spa_1")
		var got flowv1.WorkerAttemptLease
		if err := wire.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s: %v", name, w.Code, w.Body, err)
		}
		if !proto.Equal(&got, want) {
			t.Errorf("%s: got %v, want %v", name, &got, want)
		}
		if strings.Contains(w.Body.String(), "wi_secret") {
			t.Errorf("%s: the answer names the work item: %s", name, w.Body)
		}
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("%s: Cache-Control = %q", name, cc)
		}
	}
}

// An unreadable store is neither a lease nor an unknown attempt.
func TestWorkerLease_StoreError(t *testing.T) {
	authz, id := leaseReader(t)
	w := getLease(&fakeLeases{err: errors.New("disk on fire")}, authz, id, "spa_1")
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "fire") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
