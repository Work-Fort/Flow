// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

func writePolicy(t *testing.T, policy string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(path, []byte(policy), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// expectStatus checks what a caller with token gets from method and path.
func expectStatus(t *testing.T, env *harness.Env, who, token, method, path string, body any, want int) []byte {
	t.Helper()
	c := harness.NewClient(env.Daemon.BaseURL(), token)
	var status int
	var raw []byte
	var err error
	if method == http.MethodPost {
		status, raw, err = c.PostJSON(path, body, nil)
	} else {
		status, raw, err = c.GetJSON(path, nil)
	}
	if err != nil || status != want {
		t.Errorf("%s: %s %s: status=%d body=%s err=%v, want %d", who, method, path, status, raw, err, want)
	}
	return raw
}

// TestExtraIssuer signs people of a second issuer with a username prefix in,
// whose tokens claim internal names, and checks that only rules for their
// prefixed names apply.
func TestExtraIssuer(t *testing.T) {
	testers := harness.StartJWKSStub()
	t.Cleanup(testers.Stop)
	stranger := harness.StartJWKSStub()
	t.Cleanup(stranger.Stop)
	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(writePolicy(t, `{
			"groups": {"admin": ["kazw"]},
			"flow": [
				{"project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
				{"project": "*", "principals": ["flow-dev"], "capabilities": ["project:read"]},
				{"project": "*", "principals": ["keys"], "capabilities": ["bot:manage"]},
				{"project": "*", "principals": ["t-bob", "group:tester:crew"], "capabilities": ["project:read"]}
			]
		}`)),
		harness.WithEnvExtraArgs("--bootstrap-admin", "root,t-rooty,tester:rooty-sub,t-keyed",
			"--oidc-extra-issuers", fmt.Sprintf(`[{"issuer":%q,"client_id":"flow-testers","username_prefix":"t-"}]`, testers.Issuer())),
	)
	t.Cleanup(func() { env.Cleanup(t) })
	env.Hive.SetPrincipals(harness.HivePrincipal{Kind: "agent", Principal: "flow-dev", Username: "flow-dev", AgentAccessState: harness.AgentActive})

	tester := func(sub, name string, groups ...string) string {
		return testers.SignClaims(map[string]any{"sub": sub, "aud": "flow-testers", "preferred_username": name, "type": "agent", "groups": groups})
	}
	project := map[string]any{"name": "internal", "channel_name": "#internal"}

	// Internal people are unaffected.
	kaz := env.JWKS.SignJWT("sub-kaz", "kazw", "Kaz", "user")
	var internal struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(expectStatus(t, env, "internal admin", kaz, "POST", "/v1/projects", project, http.StatusCreated), &internal); err != nil || internal.ID == "" {
		t.Fatalf("create project: %+v %v", internal, err)
	}
	expectStatus(t, env, "bootstrap admin", env.JWKS.SignJWT("sub-root", "root", "Root", "user"), "GET", "/v1/policy", nil, http.StatusOK)

	// Whatever a tester claims, it grants nothing internal.
	for who, token := range map[string]string{
		"tester kazw":                      tester("sub-kaz", "kazw"),
		"tester in group admin":            tester("s1", "eve", "admin"),
		"tester with an agent's name":      tester("flow-dev", "flow-dev"),
		"tester with a bootstrap name":     tester("root", "root"),
		"tester whose t- name is an admin": tester("rooty-sub", "rooty"),
	} {
		expectStatus(t, env, who, token, "GET", "/v1/projects/"+internal.ID, nil, http.StatusForbidden)
		expectStatus(t, env, who, token, "POST", "/v1/projects", map[string]any{"name": "x", "channel_name": "#x"}, http.StatusForbidden)
		expectStatus(t, env, who, token, "GET", "/v1/policy", nil, http.StatusForbidden)
		expectStatus(t, env, who, token, "POST", "/v1/keys", map[string]any{"name": "k", "principal": "kazw"}, http.StatusForbidden)
	}

	// Nobody from the main issuer can take a tester's name, and so their rights.
	for who, claims := range map[string]map[string]any{
		"internal t-bob":              {"sub": "sub-bob", "preferred_username": "t-bob"},
		"internal tester: subject":    {"sub": "tester:s2", "preferred_username": "bobby"},
		"internal agent called t-bob": {"sub": "sub-bob", "preferred_username": "t-bob", "type": "agent"},
	} {
		claims["aud"] = "flow"
		raw := expectStatus(t, env, who, env.JWKS.SignClaims(claims), "GET", "/v1/projects", nil, http.StatusForbidden)
		if !strings.Contains(string(raw), "reserved for people of another sign-in issuer") {
			t.Errorf("%s: unclear error %s", who, raw)
		}
	}
	if !strings.Contains(env.Daemon.LogText(), "reserved for another sign-in issuer") {
		t.Error("the refused sign-in was not logged")
	}

	// Rules for prefixed names and groups grant what they say, and no more.
	for who, token := range map[string]string{"t-bob": tester("s2", "bob"), "tester:crew": tester("s3", "carol", "crew")} {
		expectStatus(t, env, who, token, "GET", "/v1/projects/"+internal.ID, nil, http.StatusOK)
		expectStatus(t, env, who, token, "POST", "/v1/projects", map[string]any{"name": "x", "channel_name": "#x"}, http.StatusForbidden)
	}

	// Tokens are matched by iss and verified with that issuer's keys only.
	claims := func(iss string) map[string]any {
		return map[string]any{"iss": iss, "sub": "sub-kaz", "aud": "flow", "preferred_username": "kazw"}
	}
	expectStatus(t, env, "unknown issuer", stranger.SignClaims(claims(stranger.Issuer())), "GET", "/v1/projects", nil, http.StatusUnauthorized)
	expectStatus(t, env, "forged main issuer", testers.SignClaims(claims(env.JWKS.Issuer())), "GET", "/v1/projects", nil, http.StatusUnauthorized)

	// Only a super admin may mint a key that acts as a tester.
	keys := env.JWKS.SignJWT("sub-keys", "keys", "Keys", "user")
	expectStatus(t, env, "key manager", keys, "POST", "/v1/keys", map[string]any{"name": "k", "principal": "someone"}, http.StatusCreated)
	for _, body := range []map[string]any{
		{"name": "k", "principal": "t-bob"},
		{"name": "k", "principal": "T-bob"},
		{"name": "k", "principal": "tester:s2"},
		{"name": "k", "principal": "someone", "groups": []string{"tester:crew"}},
	} {
		expectStatus(t, env, "key manager", keys, "POST", "/v1/keys", body, http.StatusForbidden)
		expectStatus(t, env, "super admin", kaz, "POST", "/v1/keys", body, http.StatusCreated)
	}

	// Such a key is a tester too, never a bootstrap admin.
	for _, name := range []string{"t-keyed", "tester:rooty-sub"} {
		expectStatus(t, env, "key of "+name, mintKey(t, env, kaz, name), "GET", "/v1/policy", nil, http.StatusForbidden)
	}
	expectStatus(t, env, "key of root", mintKey(t, env, kaz, "root"), "GET", "/v1/policy", nil, http.StatusOK)

	// Testers create no schedules or wakes, not even for themselves.
	schedule := map[string]any{"name": "mine", "interval": "1h"}
	for who, token := range map[string]string{"t-bob": tester("s2", "bob"), "key of t-bob": mintKey(t, env, kaz, "t-bob")} {
		for path, body := range map[string]map[string]any{"/v1/schedules": schedule, "/v1/wakes": {"prompt": "hi"}} {
			if raw := expectStatus(t, env, who, token, "POST", path, body, http.StatusForbidden); !strings.Contains(string(raw), "outside accounts can't") {
				t.Errorf("%s: POST %s: unclear error %s", who, path, raw)
			}
		}
	}
	expectStatus(t, env, "internal user", keys, "POST", "/v1/schedules", schedule, http.StatusCreated)
	expectStatus(t, env, "internal user", keys, "POST", "/v1/wakes", map[string]any{"prompt": "hi"}, http.StatusCreated)
}

// TestExtraIssuer_PlainUsernames: by default testers keep their usernames. These
// never match the policy, and nobody can sign in under someone else's.
func TestExtraIssuer_PlainUsernames(t *testing.T) {
	testers := harness.StartJWKSStub()
	t.Cleanup(testers.Stop)
	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(writePolicy(t, `{
			"groups": {"admin": ["kazw", "kevin", "ghost"]},
			"flow": [
				{"project": "*", "principals": ["group:admin", "kevin", "ghost"], "capabilities": ["*"]},
				{"project": "*", "principals": ["tester:s9", "group:tester:crew"], "capabilities": ["project:read"]}
			]
		}`)),
		harness.WithEnvExtraArgs("--bootstrap-admin", "kevin,ghost",
			"--oidc-extra-issuers", fmt.Sprintf(`[{"issuer":%q,"client_id":"flow-testers"}]`, testers.Issuer())),
	)
	t.Cleanup(func() { env.Cleanup(t) })
	env.Hive.SetPrincipals(
		harness.HivePrincipal{Kind: "user", Principal: "sub-kaz", Username: "kazw"},
		harness.HivePrincipal{Kind: "user", Principal: "tester:s1", Username: "kevin"},
	)
	tester := func(sub, name string, groups ...string) string {
		return testers.SignClaims(map[string]any{"sub": sub, "aud": "flow-testers", "preferred_username": name, "type": "agent", "external": false, "groups": groups})
	}
	kaz := env.JWKS.SignJWT("sub-kaz", "kazw", "Kaz", "user")
	var prj struct {
		ID string `json:"id"`
	}
	raw := expectStatus(t, env, "internal admin", kaz, "POST", "/v1/projects", map[string]any{"name": "internal", "channel_name": "#internal"}, http.StatusCreated)
	if err := json.Unmarshal(raw, &prj); err != nil || prj.ID == "" {
		t.Fatalf("create project: %s %v", raw, err)
	}

	// "ghost" is in the policy, but Hive doesn't know who that is.
	for who, token := range map[string]string{"kevin": tester("s1", "kevin", "admin"), "ghost": tester("s2", "ghost")} {
		expectStatus(t, env, who, token, "GET", "/v1/projects/"+prj.ID, nil, http.StatusForbidden)
		expectStatus(t, env, who, token, "GET", "/v1/policy", nil, http.StatusForbidden)
		expectStatus(t, env, who, token, "POST", "/v1/keys", map[string]any{"name": "k", "principal": "kazw"}, http.StatusForbidden)
	}
	for who, token := range map[string]string{"rule for the subject": tester("s9", "zoe"), "rule for the group": tester("s1", "kevin", "crew")} {
		expectStatus(t, env, who, token, "GET", "/v1/projects/"+prj.ID, nil, http.StatusOK)
		expectStatus(t, env, who, token, "GET", "/v1/policy", nil, http.StatusForbidden)
	}
	for who, token := range map[string]string{
		"tester as an internal person": tester("s2", "KazW"),
		"tester as another tester":     tester("s2", "kevin"),
		"internal person as a tester":  env.JWKS.SignJWT("sub-x", "kevin", "X", "user"),
	} {
		raw := expectStatus(t, env, who, token, "GET", "/v1/projects", nil, http.StatusForbidden)
		if !strings.Contains(string(raw), "belongs to another person") {
			t.Errorf("%s: unclear error %s", who, raw)
		}
	}
	expectStatus(t, env, "key under a tester's username", kaz, "POST", "/v1/keys", map[string]any{"name": "k", "principal": "kevin"}, http.StatusForbidden)
	expectStatus(t, env, "key of a tester", mintKey(t, env, kaz, "tester:s1"), "GET", "/v1/projects/"+prj.ID, nil, http.StatusForbidden)
}

// mintKey creates an API key for principal and returns it.
func mintKey(t *testing.T, env *harness.Env, admin, principal string) string {
	t.Helper()
	var out struct {
		Plaintext string `json:"plaintext_api_key"`
	}
	raw := expectStatus(t, env, "admin", admin, "POST", "/v1/keys", map[string]any{"name": principal, "principal": principal}, http.StatusCreated)
	if err := json.Unmarshal(raw, &out); err != nil || out.Plaintext == "" {
		t.Fatalf("create key for %s: %v", principal, err)
	}
	return out.Plaintext
}

// TestExtraIssuer_SharkfinAttachments: a tester who may write items cannot make
// Flow copy a Sharkfin attachment, which Flow reads with its own identity, but
// can upload a file. An internal person can only copy what they may read.
func TestExtraIssuer_SharkfinAttachments(t *testing.T) {
	testers := harness.StartJWKSStub()
	t.Cleanup(testers.Stop)
	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [
			{"project": "*", "principals": ["lead"], "capabilities": ["*"]},
			{"project": "*", "principals": ["dana", "t-bob"], "capabilities": ["work_item:read", "work_item:write"]}
		]}`)),
		harness.WithEnvExtraArgs("--bootstrap-admin", "t-bob", "--oidc-extra-issuers", fmt.Sprintf(`[{"issuer":%q,"client_id":"flow-testers","username_prefix":"t-"}]`, testers.Issuer())),
	)
	t.Cleanup(func() { env.Cleanup(t) })
	lead := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWT("sub-lead", "lead", "Lead", "user"))
	item := "/v1/items/" + submitToReview(t, lead, seedReviewGate(t, lead, "media", nil), nil)
	env.Sharkfin.SeedAttachment("att_sf_still", "still.png", "image/png", []byte("png-bytes"))
	env.Sharkfin.SeedAttachment("att_sf_dm", "secret-plan.png", "image/png", []byte("dm-bytes"))
	env.Sharkfin.SeedAttachment("att_sf_removed", "removed.png", "image/png", []byte("old-bytes"))
	for _, id := range []string{"att_sf_still", "att_sf_removed"} {
		env.Sharkfin.AllowAttachment(id, env.JWKS.Issuer(), "sub-dana")
	}
	env.Sharkfin.RemoveAttachment("att_sf_removed")
	// The DM's reader has dana's subject at the other issuer.
	env.Sharkfin.AllowAttachment("att_sf_dm", testers.Issuer(), "sub-dana")
	env.Sharkfin.AllowAttachment("att_sf_still", testers.Issuer(), "s2")

	bob := testers.SignClaims(map[string]any{"sub": "s2", "aud": "flow-testers", "preferred_username": "bob"})
	dana := env.JWKS.SignJWT("sub-dana", "dana", "Dana", "user")
	bobKey := mintKey(t, env, env.JWKS.SignJWT("sub-lead", "lead", "Lead", "user"), "t-bob")
	copied := map[string]any{"sharkfin_attachment_id": "att_sf_still"}
	const refused = "can't copy Sharkfin attachments"
	for path, body := range map[string]map[string]any{
		"/attachments": copied,
		"/gate-card":   {"attachment_ids": []string{"att_sf_still"}},
	} {
		// The reason shows that the 403 is not a missing work_item:write.
		if raw := expectStatus(t, env, "tester", bob, "POST", item+path, body, http.StatusForbidden); !strings.Contains(string(raw), refused) {
			t.Errorf("tester: POST %s: unclear error %s", path, raw)
		}
		if raw := expectStatus(t, env, "tester's key", bobKey, "POST", item+path, body, http.StatusForbidden); !strings.Contains(string(raw), refused) {
			t.Errorf("tester's key: POST %s: unclear error %s", path, raw)
		}
	}
	resp, raw := rawRequest(t, http.MethodPost, env.Daemon.BaseURL()+item+"/attachments?filename=mine.txt", bob, "text/plain", strings.NewReader("mine"), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Errorf("tester upload: %d %s", resp.StatusCode, raw)
	}
	danaKey := mintKey(t, env, env.JWKS.SignJWT("sub-lead", "lead", "Lead", "user"), "dana")
	refuse := func(who, token, id string, want int) {
		t.Helper()
		for path, body := range map[string]map[string]any{
			"/attachments": {"sharkfin_attachment_id": id},
			"/gate-card":   {"attachment_ids": []string{id}},
		} {
			if raw := expectStatus(t, env, who, token, "POST", item+path, body, want); strings.Contains(string(raw), "secret-plan") {
				t.Errorf("%s: POST %s tells the filename: %s", who, path, raw)
			}
		}
	}
	refuse("internal user, DM", dana, "att_sf_dm", http.StatusForbidden)
	refuse("internal user, removed", dana, "att_sf_removed", http.StatusForbidden)
	refuse("internal user, unknown", dana, "att_sf_none", http.StatusForbidden)
	refuse("internal user's key", danaKey, "att_sf_still", http.StatusForbidden)
	env.Sharkfin.SetAccessDown(true)
	refuse("internal user, no answer", dana, "att_sf_still", http.StatusServiceUnavailable)
	env.Sharkfin.SetAccessDown(false)
	if d := env.Sharkfin.Downloads(); len(d) != 0 {
		t.Errorf("refused copies were downloaded: %v", d)
	}
	expectStatus(t, env, "internal user", dana, "POST", item+"/attachments", copied, http.StatusCreated)
	expectStatus(t, env, "internal user", dana, "POST", item+"/gate-card", map[string]any{"attachment_ids": []string{"att_sf_still"}}, http.StatusCreated)
}

// TestExtraIssuer_RuleAttachments: a rule's gate card never copies a Sharkfin
// attachment, whether a tester's item names it, another rule copied the ID into
// an instance that testers cannot write to, or an internal person wrote it.
func TestExtraIssuer_RuleAttachments(t *testing.T) {
	testers := harness.StartJWKSStub()
	t.Cleanup(testers.Stop)
	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [
			{"project": "*", "principals": ["lead"], "capabilities": ["*"]},
			{"project": "feedback", "principals": ["t-bob"], "capabilities": ["work_item:read", "work_item:write"]}
		]}`)),
		harness.WithEnvExtraArgs("--oidc-extra-issuers", fmt.Sprintf(`[{"issuer":%q,"client_id":"flow-testers","username_prefix":"t-"}]`, testers.Issuer())),
	)
	t.Cleanup(func() { env.Cleanup(t) })
	lead := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWT("sub-lead", "lead", "Lead", "user"))
	bob := harness.NewClient(env.Daemon.BaseURL(), testers.SignClaims(map[string]any{"sub": "s2", "aud": "flow-testers", "preferred_username": "bob"}))
	env.Sharkfin.SeedAttachment("att_private", "private.png", "image/png", []byte("secret"))

	card := map[string]any{"key": "ask", "on": "item.entered_step", "when": `step == "review"`,
		"do": []map[string]any{{"gate_card": map[string]any{"attachment_ids": []string{"{{item.fields.preview}}"}}}}}
	forward := map[string]any{"key": "forward", "on": "item.created",
		"do": []map[string]any{{"create_item": map[string]any{"instance": "core", "title": "From feedback", "fields": map[string]any{"preview": "{{item.fields.preview}}"}}}}}
	var project struct {
		ID string `json:"id"`
	}
	if status, raw, err := lead.PostJSON("/v1/projects", map[string]any{"name": "feedback", "channel_name": "#feedback"}, &project); err != nil || status != http.StatusCreated {
		t.Fatalf("create project: %d %s %v", status, raw, err)
	}
	patch := func(id string, body map[string]any) {
		t.Helper()
		if status, raw, err := lead.PatchJSON("/v1/instances/"+id, body, nil); err != nil || status != http.StatusOK {
			t.Fatalf("patch instance: %d %s %v", status, raw, err)
		}
	}
	core := seedReviewGate(t, lead, "core", []any{card})
	patch(core, map[string]any{"accepts_items_from": []string{"feedback"}})
	var inst struct {
		TemplateID string `json:"template_id"`
	}
	if status, raw, err := lead.GetJSON("/v1/instances/"+core, &inst); err != nil || status != http.StatusOK {
		t.Fatalf("get instance: %d %s %v", status, raw, err)
	}
	var feedback struct {
		ID string `json:"id"`
	}
	if status, raw, err := lead.PostJSON("/v1/instances", map[string]any{"template_id": inst.TemplateID, "team_id": "team-show", "name": "feedback", "key": "feedback",
		"project_id": project.ID, "rules": []any{card, forward},
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{"notify_channel": "show"}}}}, &feedback); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: %d %s %v", status, raw, err)
	}
	preview := map[string]any{"preview": "att_private"}
	refusals := func() int { return strings.Count(env.Daemon.LogText(), "a rule can't copy Sharkfin attachments") }

	submitToReview(t, bob, feedback.ID, preview)
	eventually(t, "refused card for the tester's item", func() bool { return refusals() > 0 })

	var forwarded string
	eventually(t, "forwarded item", func() bool {
		var list struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		_, raw, err := lead.GetJSON("/v1/instances/"+core+"/items", nil)
		if err != nil {
			return false
		}
		if json.Unmarshal(raw, &list.Items) != nil && json.Unmarshal(raw, &list) != nil || len(list.Items) != 1 {
			return false
		}
		forwarded = list.Items[0].ID
		return true
	})
	before := refusals()
	if status, raw, err := lead.PostJSON("/v1/items/"+forwarded+"/transition", map[string]any{"transition_id": "trn_submit", "actor_agent_id": "show-dev"}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("submit: %d %s %v", status, raw, err)
	}
	eventually(t, "refused card for the forwarded item", func() bool { return refusals() > before })
	if qs, ups := env.Sharkfin.Questions(), env.Sharkfin.Uploads(); len(qs) != 0 || len(ups) != 0 {
		t.Fatalf("questions = %+v, uploads = %+v", qs, ups)
	}

	// Whoever moves an internal item did not choose the ID either.
	env.Sharkfin.AllowAttachment("att_private", env.JWKS.Issuer(), "sub-lead")
	before = refusals()
	submitToReview(t, lead, core, preview)
	eventually(t, "refused card for the internal item", func() bool { return refusals() > before })
	if qs, down := env.Sharkfin.Questions(), env.Sharkfin.Downloads(); len(qs) != 0 || len(down) != 0 {
		t.Fatalf("questions = %+v, downloads = %v", qs, down)
	}
}

// TestSignIn_AgentName: a person whose username is an agent's or a service's
// name cannot sign in; the agent, and people with an API key of their own, can.
func TestSignIn_AgentName(t *testing.T) {
	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [
			{"project": "*", "principals": ["admin"], "capabilities": ["*"]},
			{"project": "*", "principals": ["flow-dev", "combine", "dana"], "capabilities": ["project:read"]}
		]}`)),
		harness.WithEnvExtraArgs("--service-principals", "combine"),
	)
	t.Cleanup(func() { env.Cleanup(t) })
	env.Hive.SetPrincipals(
		harness.HivePrincipal{Kind: "user", Principal: "sub-dana", Username: "dana"},
		harness.HivePrincipal{Kind: "agent", Principal: "flow-dev", Username: "flow-dev", AgentAccessState: harness.AgentActive},
	)
	admin := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWT("sub-admin", "admin", "Admin", "user"))
	keyFor := func(principal string) string {
		t.Helper()
		var out struct {
			Plaintext string `json:"plaintext_api_key"`
		}
		if status, raw, err := admin.PostJSON("/v1/keys", map[string]any{"name": principal, "principal": principal}, &out); err != nil || status != http.StatusCreated {
			t.Fatalf("create key: %d %s %v", status, raw, err)
		}
		return out.Plaintext
	}
	danaKey, agentKey := keyFor("dana"), keyFor("flow-dev")

	for _, name := range []string{"flow-dev", "Flow-Dev", "combine"} {
		raw := expectStatus(t, env, "person named "+name, env.JWKS.SignJWT("sub-x", name, "X", "user"), "GET", "/v1/projects", nil, http.StatusForbidden)
		if !strings.Contains(string(raw), "belongs to an agent or service") {
			t.Errorf("person named %s: unclear error %s", name, raw)
		}
	}
	if !strings.Contains(env.Daemon.LogText(), "sign-in refused") {
		t.Error("the refused sign-in was not logged")
	}

	marked := env.JWKS.SignClaims(map[string]any{"sub": "sub-agent", "aud": "flow", "preferred_username": "flow-dev", "type": "agent"})
	for who, token := range map[string]string{
		"dana": env.JWKS.SignJWT("sub-dana", "dana", "Dana", "user"), "dana's key": danaKey,
		"the agent's key": agentKey, "the agent's token": marked,
	} {
		expectStatus(t, env, who, token, "GET", "/v1/projects", nil, http.StatusOK)
	}
}

// Without a policy every signed-in caller has full access, testers included.
func TestExtraIssuer_NeedsPolicy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	cmd := exec.CommandContext(ctx, os.Getenv("FLOW_BINARY"), "daemon", "--port", "0", "--db", filepath.Join(dir, "flow.db"),
		"--oidc-issuer", "http://127.0.0.1:1", "--oidc-client-id", "flow",
		"--oidc-extra-issuers", `[{"issuer":"http://127.0.0.1:2","client_id":"flow"}]`)
	cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir)
	out, err := cmd.CombinedOutput()
	if err == nil || !bytes.Contains(out, []byte("needs an authorization policy")) {
		t.Errorf("daemon started without a policy: err=%v\n%s", err, out)
	}
}
