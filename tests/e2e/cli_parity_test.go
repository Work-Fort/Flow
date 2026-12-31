// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// flowCLI runs the flow command against env as its users.
type flowCLI struct {
	env *harness.Env
	dir string
}

func (f flowCLI) run(t *testing.T, user string, args ...string) (out string, err error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), f.env.Daemon.Binary(), args...)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "FLOW_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Dir = f.dir
	cmd.Env = append(cmd.Env, "FLOW_URL="+f.env.Daemon.BaseURL(), "FLOW_TOKEN="+f.env.Daemon.SignJWT(user, user, user, "user"),
		"XDG_CONFIG_HOME="+f.dir, "XDG_STATE_HOME="+f.dir)
	b, err := cmd.CombinedOutput()
	return string(b), err
}

func (f flowCLI) ok(t *testing.T, user string, args ...string) string {
	t.Helper()
	out, err := f.run(t, user, args...)
	if err != nil {
		t.Fatalf("%s: flow %v: %v\n%s", user, args, err, out)
	}
	return out
}

// json runs the command with --json and reads its output into v.
func (f flowCLI) json(t *testing.T, v any, user string, args ...string) {
	t.Helper()
	out := f.ok(t, user, append(args, "--json")...)
	if err := json.Unmarshal([]byte(out), v); err != nil {
		t.Fatalf("%s: flow %v: %v\n%s", user, args, err, out)
	}
}

// fails wants the command to fail and to say why.
func (f flowCLI) fails(t *testing.T, want, user string, args ...string) {
	t.Helper()
	if out, err := f.run(t, user, args...); err == nil || !strings.Contains(out, want) {
		t.Errorf("%s: flow %v: %v, want it to fail with %q\n%s", user, args, err, want, out)
	}
}

// newFlowCLI starts Flow with an admin, who may do everything, and a reader.
func newFlowCLI(t *testing.T) (flowCLI, *harness.Client) {
	t.Helper()
	env := harness.NewEnv(t, harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [
		{"project": "*", "principals": ["admin"], "capabilities": ["*"]},
		{"project": "*", "principals": ["reader"], "capabilities": ["project:read", "work_item:read", "settings:read"]}]}`)))
	t.Cleanup(func() { env.Cleanup(t) })
	return flowCLI{env, t.TempDir()}, harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("admin", "admin", "admin", "user"))
}

func cliProject(t *testing.T, c *harness.Client, name string) (id string) {
	t.Helper()
	var p struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/projects", map[string]any{"name": name, "key": name, "channel_name": "#" + name}, &p); err != nil || status != http.StatusCreated {
		t.Fatalf("create the project: %d %s %v", status, body, err)
	}
	return p.ID
}

func TestCLIParity_Settings(t *testing.T) {
	f, _ := newFlowCLI(t)
	const server = "https://nexus.example:8377"
	origins := func(args ...string) []string { return append([]string{"settings", "nexus-origins"}, args...) }
	approval := []string{server, "--purpose", "replays", "--credential", "none"}
	change := func(op string, more ...string) []string { return append(append(origins(op), approval...), more...) }

	var before, after originsBody
	f.json(t, &before, "reader", origins("list")...)
	f.fails(t, "403", "reader", change("approve")...)
	f.json(t, &after, "admin", change("approve", "--expected-revision", before.Revision)...)
	if after.Revision == before.Revision || len(after.Origins) != len(before.Origins)+1 {
		t.Fatalf("approved: %+v, before %+v", after, before)
	}
	f.fails(t, "409", "admin", change("revoke", "--expected-revision", before.Revision)...)
	if out := f.ok(t, "reader", origins("get")...); !strings.Contains(out, server) || !strings.Contains(out, "webhook-replay") || !strings.Contains(out, "by admin") {
		t.Errorf("approved servers:\n%s", out)
	}
	if out := f.ok(t, "admin", change("revoke")...); strings.Contains(out, server) {
		t.Errorf("revoked, but still there:\n%s", out)
	}
	f.fails(t, "--url is the address of Flow", "admin", origins("approve", "--purpose", "jobs", "--credential", "none")...)
	f.fails(t, "--purpose", "admin", origins("approve", server, "--purpose", "x", "--credential", "none")...)

	runtime := func(args ...string) []string { return append([]string{"settings", "runtime"}, args...) }
	var s nexusSettingsBody
	f.json(t, &s, "admin", runtime("set", "--nexus-vm-image", "worker-2", "--nexus-worker-shares", "a,b")...)
	if s.Settings.Image != "worker-2" || len(s.Settings.Shares) != 2 || s.Saved != s.Applied {
		t.Fatalf("set: %+v", s)
	}
	if out := f.ok(t, "reader", runtime("get")...); !strings.Contains(out, "worker-2") || !strings.Contains(out, "a, b") {
		t.Errorf("runtime settings:\n%s", out)
	}
	f.fails(t, "409", "admin", runtime("set", "--nexus-vm-image=", "--expected-revision", "1")...)
	f.fails(t, "403", "reader", runtime("set", "--nexus-vm-image=")...)
	f.fails(t, "422", "admin", runtime("set", "--default-nexus-jobs-url", server)...) // not approved
	s = nexusSettingsBody{}
	f.json(t, &s, "admin", runtime("set", "--nexus-worker-shares=")...)
	if len(s.Settings.Shares) != 0 || s.Settings.Image != "worker-2" {
		t.Errorf("cleared the shares: %+v", s)
	}
	// Without Allot the change is saved, but not in effect.
	f.fails(t, "saved, but not in effect", "admin", runtime("set", "--auto-switch", "on")...)
}

func TestCLIParity_Bots(t *testing.T) {
	f, c := newFlowCLI(t)
	id := cliProject(t, c, "botted")
	cliProject(t, c, "botless")
	type bot struct {
		Project string   `json:"project_id"`
		KeyID   string   `json:"api_key_id"`
		Roles   []string `json:"hive_role_assignments"`
	}
	type botKey struct {
		Bot bot    `json:"bot"`
		Key string `json:"plaintext_api_key"`
	}
	works := func(key string) bool {
		t.Helper()
		status, _, _ := harness.NewClient(f.env.Daemon.BaseURL(), key).GetJSON("/v1/projects", nil)
		return status == http.StatusOK
	}

	f.fails(t, "403", "reader", "bots", "create", "botted")
	var made, rotated botKey
	f.json(t, &made, "admin", "bots", "create", "botted", "--roles", "developer,reviewer")
	if made.Bot.Project != id || len(made.Bot.Roles) != 2 || !works(made.Key) {
		t.Fatalf("created: project %q, roles %q, key works: %v", made.Bot.Project, made.Bot.Roles, works(made.Key))
	}
	f.fails(t, "409", "admin", "bots", "create", "botted")

	var list []bot
	f.json(t, &list, "reader", "bots", "list")
	if len(list) != 1 || list[0].KeyID != made.Bot.KeyID {
		t.Fatalf("list = %+v", list)
	}
	for _, args := range [][]string{{"bots", "list"}, {"bots", "get", "botted"}} {
		if out := f.ok(t, "reader", args...); !strings.Contains(out, made.Bot.KeyID) || strings.Contains(out, made.Key) {
			t.Errorf("flow %v lacks the key's ID or shows the key", args)
		}
	}
	f.fails(t, "404", "reader", "bots", "get", "botless")

	f.fails(t, "403", "reader", "bots", "rotate-key", "botted")
	f.json(t, &rotated, "admin", "bots", "rotate-key", "botted")
	if works(made.Key) || !works(rotated.Key) {
		t.Errorf("after rotating: old key works: %v, new key works: %v", works(made.Key), works(rotated.Key))
	}

	f.fails(t, "403", "reader", "bots", "delete", "botted")
	f.ok(t, "admin", "bots", "delete", "botted")
	f.fails(t, "404", "admin", "bots", "delete", "botted")
	if works(rotated.Key) {
		t.Error("the key works after the bot is deleted")
	}

	// A key of one's own, which isn't shown.
	const own = "flk_e2e_key_of_my_own"
	file := filepath.Join(f.dir, "bot.key")
	if err := os.WriteFile(file, []byte(own+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := f.ok(t, "admin", "bots", "create", "botted", "--api-key-file", file); strings.Contains(out, own) || !works(own) {
		t.Errorf("own key: works: %v\n%s", works(own), out)
	}
}

func TestCLIParity_AttachmentsStorageRetention(t *testing.T) {
	f, c := newFlowCLI(t)
	id := cliProject(t, c, "stored")
	inst := seedReviewGate(t, c, "stored-items", nil)
	if status, body, err := c.PatchJSON("/v1/instances/"+inst, map[string]any{"project_id": id}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("put the instance in the project: %d %s %v", status, body, err)
	}
	wi := submitToReview(t, c, inst, nil)
	file := filepath.Join(f.dir, "shot.txt")
	if err := os.WriteFile(file, []byte("nine byte"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ok(t, "admin", "items", "attach", wi, file)
	attachments := func() (ids []string) {
		t.Helper()
		var list struct {
			Attachments []struct {
				ID string `json:"id"`
			} `json:"attachments"`
		}
		if status, body, err := c.GetJSON("/v1/items/"+wi+"/attachments", &list); err != nil || status != http.StatusOK {
			t.Fatalf("attachments: %d %s %v", status, body, err)
		}
		for _, a := range list.Attachments {
			ids = append(ids, a.ID)
		}
		return ids
	}
	atts := attachments()
	if len(atts) != 1 {
		t.Fatalf("attachments = %q", atts)
	}

	var usage struct {
		Buckets []struct {
			ID   string `json:"id"`
			Live string `json:"live_bytes"`
		} `json:"buckets"`
	}
	f.json(t, &usage, "reader", "projects", "storage", "stored")
	if len(usage.Buckets) != 1 || usage.Buckets[0].ID != id || usage.Buckets[0].Live != "9" {
		t.Fatalf("storage = %+v", usage)
	}
	if out := f.ok(t, "admin", "projects", "storage"); !strings.Contains(out, id) {
		t.Errorf("storage of all projects:\n%s", out)
	}
	f.fails(t, "404", "reader", "projects", "storage", "no-such-project")
	f.fails(t, "403", "stranger", "projects", "storage", "stored")

	f.fails(t, "403", "reader", "items", "attachment", "delete", wi, atts[0])
	f.ok(t, "admin", "items", "attachment", "delete", wi, atts[0])
	if left := attachments(); len(left) != 0 {
		t.Errorf("attachments after deleting: %q", left)
	}
	f.fails(t, "404", "admin", "items", "attachment", "delete", wi, atts[0])
	if out := f.ok(t, "reader", "projects", "storage", "stored"); !strings.Contains(out, "No attachments") {
		t.Errorf("storage after deleting:\n%s", out)
	}

	var p struct {
		Days *int `json:"retention_days"`
	}
	f.fails(t, "403", "reader", "projects", "update", "stored", "--retention-days", "30")
	f.fails(t, "not a number of days", "admin", "projects", "update", "stored", "--retention-days", "-1")
	f.json(t, &p, "admin", "projects", "update", "stored", "--retention-days", "30")
	if p.Days == nil || *p.Days != 30 {
		t.Errorf("retention = %v, want 30", p.Days)
	}
	f.ok(t, "admin", "projects", "update", "stored", "--retention-days", "permanent")
	if out := f.ok(t, "reader", "projects", "get", "stored"); !strings.Contains(out, "permanent") {
		t.Errorf("project:\n%s", out)
	}
}
