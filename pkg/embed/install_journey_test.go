// SPDX-License-Identifier: Apache-2.0
package embed_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/Work-Fort/Flow/internal/infra/catalog/catalogtest"
	"github.com/Work-Fort/Flow/pkg/embed"
)

// signIn is an issuer that people sign in at.
type signIn struct {
	url    string
	signer jose.Signer
}

func newSignIn(t *testing.T) *signIn {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
	if err != nil {
		t.Fatal(err)
	}
	s := &signIn{signer: signer}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": s.url, "jwks_uri": s.url + "/jwks"})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	s.url = srv.URL
	return s
}

func (s *signIn) token(t *testing.T, name string, groups ...string) string {
	t.Helper()
	claims, _ := json.Marshal(map[string]any{
		"iss": s.url, "sub": "usr-" + name, "aud": "flow", "preferred_username": name, "username": name, "groups": groups,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	})
	sig, err := s.signer.Sign(claims)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sig.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// journeyBundle is the contract's workflow with a gate for people only, and without the
// hooks that need a forge.
func journeyBundle(t *testing.T) []byte {
	return catalogtest.Edit(t, catalogtest.Bundle(t, "release-approval"), func(doc map[string]any) {
		approval := doc["steps"].([]any)[2].(map[string]any)["approval"].(map[string]any)
		approval["human_only"] = true
		delete(approval, "subject_kind")
		hooks := doc["hooks"].([]any)
		doc["hooks"] = []any{hooks[1], hooks[3], hooks[4]}
	})
}

// TestWorkflowInstallJourney takes a workflow from the catalog to an item that a person
// released, in a Flow that is embedded in another program.
func TestWorkflowInstallJourney(t *testing.T) {
	t.Parallel()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		installJourney(t, filepath.Join(t.TempDir(), "flow.db"))
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		admin, dsn := postgresDSN(t)
		name := "flow_embed_journey_" + strings.ToLower(rand.Text())
		if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
				t.Error(err)
			}
		})
		installJourney(t, dsn(name, ""))
	})
}

func installJourney(t *testing.T, dsn string) {
	cat, people := catalogtest.New(t), newSignIn(t)
	f := newFort("journey", dsn)
	const builders = `"capabilities": ["template:read", "template:write", "instance:read", "instance:write", "work_item:read", "work_item:write", "work_item:transition"]`
	const workers = `"capabilities": ["template:read", "instance:read", "work_item:read", "work_item:write", "work_item:transition"]`
	m, err := embed.Start(t.Context(), embed.Config{
		FortID: "fort-journey", Version: "v1.4.0", DatabaseDSN: dsn, Logger: slog.New(slog.DiscardHandler), RequireAuth: true, RequirePolicy: true,
		OIDCIssuer: people.url, OIDCAudience: "flow", PylonURL: cat.URL, ServiceToken: "svc",
		PolicyContent: `{"flow": [
			{"project": "*", "principals": ["admin-journey"], "capabilities": ["*"]},
			{"project": "*", "principals": ["sam", "worker-wi-1"], ` + builders + `},
			{"project": "*", "principals": ["ann", "worker-wi-2"], ` + workers + `}]}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close(t.Context()) })
	h := m.Handler()
	admin, worker, otherWorker := f.key(t, "admin-journey"), f.key(t, "worker-wi-1"), f.key(t, "worker-wi-2")
	sam, ann := people.token(t, "sam"), people.token(t, "ann", "role-approver", "slot:approvers")

	const path = "/v1/templates/import"
	request := func(digest string, extra map[string]any) map[string]any {
		body := map[string]any{"source_id": catalogtest.Source, "entry_id": "release-approval", "expected_digest": digest}
		maps.Copy(body, extra)
		return body
	}
	type answer struct {
		EntryDigest  string         `json:"entry_digest"`
		BundleDigest string         `json:"bundle_digest"`
		Template     map[string]any `json:"template"`
		Code         string         `json:"code"`
	}
	send := func(status int, code, who string, body map[string]any) (out answer) {
		t.Helper()
		if err := json.Unmarshal([]byte(want(t, h, status, "POST", path, who, body)), &out); err != nil || out.Code != code {
			t.Errorf("answer %+v, %v, want the code %q", out, err, code)
		}
		return out
	}

	// Who has the right decides, not what they are.
	entry, digest := cat.Publish("release-approval", "1.0.0", journeyBundle(t), nil)
	for _, who := range []string{ann, otherWorker} {
		want(t, h, http.StatusForbidden, "POST", path, who, request(entry, map[string]any{"dry_run": true}))
		want(t, h, http.StatusForbidden, "POST", path, who, request(entry, nil))
	}
	for _, who := range []string{sam, worker} {
		if got := send(http.StatusOK, "", who, request(entry, map[string]any{"dry_run": true})); got.Template != nil || got.EntryDigest != entry || got.BundleDigest != digest {
			t.Errorf("dry run = %+v", got)
		}
	}

	// Only what the catalog publishes now, and what was reviewed.
	forger := catalogtest.New(t)
	forged := catalogtest.Edit(t, journeyBundle(t), func(doc map[string]any) { delete(doc["transitions"].([]any)[2].(map[string]any), "required_role_slot") })
	forgedEntry, forgedDigest := forger.Publish("release-approval", "1.0.0", forged, nil)
	send(http.StatusConflict, "entry_digest_mismatch", sam, request(forgedEntry, map[string]any{"expected_bundle_digest": forgedDigest}))
	want(t, h, http.StatusUnprocessableEntity, "POST", path, sam, request(forgedEntry, map[string]any{"bundle": string(forged)}))
	cat.Swap(digest, forged)
	send(http.StatusConflict, "bundle_digest_mismatch", sam, request(entry, nil))
	cat.Swap(digest, nil)
	cat.Publish("release-approval", "1.0.1", forged, nil)
	send(http.StatusConflict, "entry_digest_mismatch", sam, request(entry, map[string]any{"expected_bundle_digest": digest}))
	cat.Withdraw("release-approval")
	send(http.StatusNotFound, "entry_not_found", sam, request(entry, nil))
	cat.Publish("release-approval", "1.0.0", journeyBundle(t), nil)

	made := send(http.StatusCreated, "", worker, request(entry, map[string]any{"expected_bundle_digest": digest}))
	if again := send(http.StatusOK, "", sam, request(entry, nil)); again.Template["id"] != made.Template["id"] {
		t.Errorf("the retry made %v", again.Template["id"])
	}
	if got := want(t, h, http.StatusOK, "GET", "/v1/instances", admin, nil); strings.Contains(got, "release") {
		t.Errorf("instances after the import: %s", got)
	}

	// With empty slots nobody gets past the gate, whatever groups they claim.
	instance := create(t, h, "/v1/instances", sam, map[string]any{"template_id": "release-approval", "team_id": "team", "name": "Releases"})
	var tmpl struct {
		Steps       []map[string]any `json:"steps"`
		Transitions []map[string]any `json:"transitions"`
	}
	if err := json.Unmarshal([]byte(want(t, h, http.StatusOK, "GET", "/v1/templates/release-approval", sam, nil)), &tmpl); err != nil {
		t.Fatal(err)
	}
	atGate := func(title string) string {
		t.Helper()
		item := create(t, h, "/v1/instances/"+instance+"/items", worker, map[string]any{"title": title, "fields": map[string]any{"risk": "low"}})
		for _, tr := range []string{"start", "submit"} {
			want(t, h, http.StatusOK, "POST", "/v1/items/"+item+"/transition", worker, map[string]any{"transition_id": tr})
		}
		return item
	}
	step := func(item string) string {
		t.Helper()
		var w struct {
			Step string `json:"current_step_id"`
		}
		if err := json.Unmarshal([]byte(want(t, h, http.StatusOK, "GET", "/v1/items/"+item, sam, nil)), &w); err != nil {
			t.Fatal(err)
		}
		for _, s := range tmpl.Steps {
			if s["id"] == w.Step {
				return fmt.Sprint(s["key"])
			}
		}
		return w.Step
	}
	approve := func(status int, who, item string) {
		t.Helper()
		want(t, h, status, "POST", "/v1/items/"+item+"/approve", who, map[string]any{})
	}
	first := atGate("First")
	for _, who := range []string{ann, sam, worker, admin} {
		approve(http.StatusForbidden, who, first)
	}

	// Choosing who approves changes a gate for people, so only a person may.
	tmpl.Steps[2]["approval"].(map[string]any)["approver_role_id"] = "role-approver"
	tmpl.Transitions[2]["required_role_id"] = "role-approver"
	for _, x := range slices.Concat(tmpl.Steps, tmpl.Transitions) {
		delete(x, "template_id") // only in answers
	}
	fill := map[string]any{"steps": tmpl.Steps, "transitions": tmpl.Transitions}
	want(t, h, http.StatusForbidden, "PATCH", "/v1/templates/release-approval", worker, fill)
	want(t, h, http.StatusOK, "PATCH", "/v1/templates/release-approval", sam, fill)

	for _, who := range []string{sam, worker, admin} { // no role, and no person
		approve(http.StatusForbidden, who, first)
	}
	if got := step(first); got != "approval" {
		t.Errorf("the item is at %s before the approval", got)
	}
	approve(http.StatusOK, ann, first)
	if got := step(first); got != "released" {
		t.Errorf("the item is at %s after the approval", got)
	}

	// Taking rights back works at once, and a withdrawn workflow stays where it is used.
	second := atGate("Second")
	approve(http.StatusForbidden, people.token(t, "ann"), second)
	cat.Withdraw("release-approval")
	send(http.StatusNotFound, "entry_not_found", sam, request(entry, nil))
	approve(http.StatusOK, ann, second)
	cat.Publish("release-approval", "1.0.0", journeyBundle(t), nil)
	cat.Approve(false)
	send(http.StatusNotFound, "source_not_approved", sam, request(entry, nil))
	cat.Approve(true)
	rule := func(caps []string, who ...string) map[string]any {
		return map[string]any{"project": "*", "principals": who, "capabilities": caps}
	}
	want(t, h, http.StatusOK, "POST", "/v1/policy/import", admin, map[string]any{"flow": []any{
		rule([]string{"*"}, "admin-journey"), rule([]string{"template:read", "work_item:read", "work_item:write"}, "ann", "sam", "worker-wi-1", "worker-wi-2"),
	}})
	for _, who := range []string{sam, worker} {
		want(t, h, http.StatusForbidden, "POST", path, who, request(entry, nil))
	}
	if got := cat.Credentials(); len(got) != 0 {
		t.Errorf("the catalog was sent %d credentials", len(got))
	}
}
