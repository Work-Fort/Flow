// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// holdBody is the part of a workfort.flow.v1.Hold (ProtoJSON) the tests read.
type holdBody struct {
	HoldID     string `json:"hold_id"`
	Generation uint32 `json:"generation"`
	State      string `json:"state"`
	Origin     string `json:"origin"`
	Target     struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"target"`
	Actor struct {
		Username string `json:"username"`
		Kind     string `json:"kind"`
	} `json:"actor"`
	Delegate struct {
		Username string `json:"username"`
	} `json:"delegate"`
	ReleasedBy struct {
		Username string `json:"username"`
	} `json:"released_by"`
	ReleasedAt string `json:"released_at"`
}

func decodeHold(t *testing.T, raw []byte) holdBody {
	t.Helper()
	var h holdBody
	if err := json.Unmarshal(raw, &h); err != nil {
		t.Fatalf("decode hold %s: %v", raw, err)
	}
	return h
}

// TestHolds_REST covers the hold routes: idempotent create, reads, the
// active query that never 404s, generation-checked release, and that agents
// may neither hold nor release.
func TestHolds_REST(t *testing.T) {
	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(writePolicy(t, `{
			"flow": [
				{"project": "*", "principals": ["alice", "flow-dev", "adjutant"], "capabilities": ["agent_control:hold", "agent_control:release", "agent_control:read"]},
				{"project": "*", "principals": ["adjutant"], "capabilities": ["agent_control:delegate"]},
				{"project": "*", "principals": ["bob"], "capabilities": ["agent_control:read"]}
			]
		}`)),
	)
	t.Cleanup(func() { env.Cleanup(t) })
	alice := env.JWKS.SignJWT("sub-alice", "alice", "Alice", "user")
	bob := env.JWKS.SignJWT("sub-bob", "bob", "Bob", "user")
	agent := env.JWKS.SignClaims(map[string]any{"aud": "flow", "sub": "flow-dev", "preferred_username": "flow-dev", "type": "agent"})
	adjutant := env.JWKS.SignClaims(map[string]any{"aud": "flow", "sub": "adjutant", "preferred_username": "adjutant", "type": "agent"})

	create := map[string]any{"target_kind": "worker", "target_id": "wkr_wi_073f0387", "reason": "look at it"}
	h := decodeHold(t, expectStatus(t, env, "alice creates", alice, "POST", "/v1/holds", create, http.StatusCreated))
	if h.HoldID == "" || h.Generation != 1 || h.State != "accepted" || h.Target.Kind != "worker" || h.Target.ID != "wkr_wi_073f0387" || h.Actor.Username != "alice" || h.Origin != "flow" {
		t.Fatalf("created hold = %+v", h)
	}
	again := decodeHold(t, expectStatus(t, env, "alice creates again", alice, "POST", "/v1/holds", create, http.StatusOK))
	if again.HoldID != h.HoldID || again.Generation != 1 {
		t.Fatalf("second create = %+v, want the open hold %s", again, h.HoldID)
	}
	if got := decodeHold(t, expectStatus(t, env, "bob reads", bob, "GET", "/v1/holds/"+h.HoldID, nil, http.StatusOK)); got.HoldID != h.HoldID {
		t.Errorf("get = %+v", got)
	}
	expectStatus(t, env, "unknown hold", alice, "GET", "/v1/holds/hld_nope", nil, http.StatusNotFound)

	var active struct {
		Active *bool    `json:"active"`
		Hold   holdBody `json:"hold"`
	}
	raw := expectStatus(t, env, "active", bob, "GET", "/v1/holds?target=worker:wkr_wi_073f0387&active=true", nil, http.StatusOK)
	if err := json.Unmarshal(raw, &active); err != nil || active.Active == nil || !*active.Active || active.Hold.HoldID != h.HoldID {
		t.Fatalf("active = %s (%v)", raw, err)
	}
	raw = expectStatus(t, env, "no hold", bob, "GET", "/v1/holds?target=agent:ag_none&active=true", nil, http.StatusOK)
	if string(raw) != `{"active":false}` {
		t.Errorf("active without a hold = %s, want {\"active\":false}", raw)
	}
	expectStatus(t, env, "bad target", bob, "GET", "/v1/holds?target=worker:wi_1&active=true", nil, http.StatusBadRequest)

	// Agents never hold or release, even with the permissions.
	expectStatus(t, env, "agent creates", agent, "POST", "/v1/holds", map[string]any{"target_kind": "agent", "target_id": "flow-dev"}, http.StatusForbidden)
	expectStatus(t, env, "agent releases", agent, "POST", "/v1/holds/"+h.HoldID+"/release", map[string]any{"generation": 1}, http.StatusForbidden)
	expectStatus(t, env, "bob creates", bob, "POST", "/v1/holds", map[string]any{"target_kind": "agent", "target_id": "x"}, http.StatusForbidden)

	var conflict struct {
		Code string   `json:"code"`
		Hold holdBody `json:"hold"`
	}
	raw = expectStatus(t, env, "stale release", alice, "POST", "/v1/holds/"+h.HoldID+"/release", map[string]any{"generation": 2}, http.StatusConflict)
	if err := json.Unmarshal(raw, &conflict); err != nil || conflict.Code != "stale_generation" || conflict.Hold.HoldID != h.HoldID {
		t.Errorf("stale release = %s (%v)", raw, err)
	}
	rel := decodeHold(t, expectStatus(t, env, "release", alice, "POST", "/v1/holds/"+h.HoldID+"/release", map[string]any{"generation": 1}, http.StatusOK))
	if rel.State != "released" || rel.ReleasedBy.Username != "alice" || rel.ReleasedAt == "" {
		t.Errorf("released hold = %+v", rel)
	}
	raw = expectStatus(t, env, "release again", alice, "POST", "/v1/holds/"+h.HoldID+"/release", map[string]any{"generation": 1}, http.StatusConflict)
	if err := json.Unmarshal(raw, &conflict); err != nil || conflict.Code != "already_released" {
		t.Errorf("second release = %s (%v)", raw, err)
	}
	raw = expectStatus(t, env, "active after release", bob, "GET", "/v1/holds?target=worker:wkr_wi_073f0387&active=true", nil, http.StatusOK)
	if string(raw) != `{"active":false}` {
		t.Errorf("active after release = %s", raw)
	}
	next := decodeHold(t, expectStatus(t, env, "next hold", alice, "POST", "/v1/holds", create, http.StatusCreated))
	if next.Generation != 2 || next.HoldID == h.HoldID {
		t.Errorf("next hold = %+v, want generation 2", next)
	}

	// A delegate service acts for a person; both are recorded.
	d := decodeHold(t, expectStatus(t, env, "delegate creates", adjutant, "POST", "/v1/holds",
		map[string]any{"target_kind": "agent", "target_id": "flow-dev", "actor": map[string]any{"username": "alice", "kind": "user"}}, http.StatusCreated))
	if d.Actor.Username != "alice" || d.Delegate.Username != "adjutant" {
		t.Errorf("delegated hold = %+v", d)
	}
	expectStatus(t, env, "delegate for bob", adjutant, "POST", "/v1/holds",
		map[string]any{"target_kind": "agent", "target_id": "other", "actor": map[string]any{"username": "bob"}}, http.StatusForbidden)
}
