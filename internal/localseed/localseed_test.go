// SPDX-License-Identifier: Apache-2.0
package localseed

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/charmbracelet/log"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/policy"
)

var (
	testKey  = "flk_" + strings.Repeat("ab", 32)
	testKey2 = "flk_" + strings.Repeat("cd", 32)
)

const testPeerKey = "hvk_peersecretvalue"

func validDoc() map[string]any {
	return map[string]any{
		"schema": "workfort.local-seed/v1", "service": "flow", "generated_at": "2026-12-14T00:00:00Z",
		"oidc":          map[string]any{"issuer": "http://127.0.0.1:16180", "jwks_url": "http://pylon:18000/.well-known/jwks.json", "audience": "workfort-local", "client_id": "workfort-app"},
		"human":         map[string]any{"sub": "6f1c-uuid", "username": "localuser", "role": "super_admin"},
		"identities":    []any{},
		"worker_policy": map[string]any{"principal_prefix": "local-worker-", "role": "local-worker"},
		"peers": map[string]any{
			"hive":    map[string]any{"base_url": "http://hive:1", "admin_key": testPeerKey, "worker_scopes": []string{"role:read"}},
			"unknown": "any shape",
		},
		"config": map[string]any{"future": true},
	}
}

func identityDoc(name, role string, keys ...string) map[string]any {
	return map[string]any{"username": name, "type": "service", "role": role, "keys": keys}
}

func write(t *testing.T, data []byte, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "seed.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func loadDoc(t *testing.T, doc map[string]any) error {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Load(write(t, data, 0o400))
	return err
}

func TestLoadValid(t *testing.T) {
	doc := validDoc()
	doc["identities"] = []any{identityDoc("svc", "admin", testKey), identityDoc("helper", "local-worker", testKey2), identityDoc("idle", "admin")}
	data, _ := json.Marshal(doc)
	seed, err := Load(write(t, data, 0o400))
	if err != nil {
		t.Fatal(err)
	}

	if len(seed.Keys) != 2 || seed.Keys[0].Principal != "svc" || seed.Keys[0].KeyHash != flowauth.HashKey(testKey) ||
		seed.Keys[0].ID != "flk_"+flowauth.HashKey(testKey)[:12] {
		t.Errorf("keys = %+v", seed.Keys)
	}
	s := seed.Settings
	if s.OIDCIssuer != "http://127.0.0.1:16180" || s.OIDCAudience != "workfort-local" || s.OIDCClientID != "workfort-app" ||
		len(s.Peers) != 1 || s.Peers["hive"].AdminKey.Reveal() != testPeerKey {
		t.Error("settings were not read correctly")
	}
	for _, out := range []string{fmt.Sprintf("%v %+v %#v %s", s, s, s, s), string(must(json.Marshal(s)))} {
		if strings.Contains(out, testPeerKey) {
			t.Error("a formatted peer reveals its admin key")
		}
	}
	if bytes.Contains(seed.Audit.Payload, []byte("flk_")) || seed.Policy.Source != "seed" || seed.Policy.Revision != 1 {
		t.Errorf("revision = %+v, audit = %s", seed.Policy, seed.Audit.Payload)
	}

	p := must(policy.FromRevision(seed.Policy))
	for _, c := range []struct {
		subject, username, capability string
		want                          bool
	}{
		{"6f1c-uuid", "localuser", policy.CapPolicySuperAdmin, true},
		{"other", "localuser", "project:read", false}, // the username is never granted
		{"local-worker-wi-1", "", "work_item:write", true},
		{"local-worker-wi-1", "", "instance:write", false},
		{"local-worker-wi-1", "", "bot:manage", false},
		{"local-worker-wi-1", "", policy.CapPolicyRead, false},
		{"other", "local-worker-x", "work_item:read", false},
		{"svc", "svc", "bot:manage", true},
		{"svc", "svc", policy.CapPolicyRead, true},
		{"6f1c-uuid", "localuser", policy.CapProviderManage, true},
		{"6f1c-uuid", "localuser", policy.CapProviderRead, true},
		{"local-worker-wi-1", "", policy.CapProviderRead, false},
		{"local-worker-wi-1", "", policy.CapProviderManage, false},
		{"svc", "svc", policy.CapProviderRead, true},
		{"svc", "svc", policy.CapProviderManage, false},
		{"svc", "svc", policy.CapWebhookReceiveSharkfin, true},
		{"svc", "svc", policy.CapWebhookReceive, false},
		{"svc", "svc", policy.CapPolicyOperate, false},
		{"svc", "svc", policy.CapPolicySuperAdmin, false},
		{"idle", "idle", "instance:write", true},
		{"helper", "helper", "work_item:write", true},
		{"helper", "helper", "bot:manage", false},
	} {
		if got := p.Can(c.subject, c.username, nil, c.capability, policy.ProjectRef{ID: "prj_any", Name: "any"}, policy.ProjectRef{}); got != c.want {
			t.Errorf("Can(%s/%s, %s) = %v, want %v", c.subject, c.username, c.capability, got, c.want)
		}
	}
}

func TestSeededWorkers(t *testing.T) {
	doc := validDoc()
	doc["identities"] = []any{identityDoc("svc", "admin", testKey), identityDoc("helper", "local-worker", testKey2), identityDoc("idle", "local-worker")}
	data, _ := json.Marshal(doc)
	seed, err := Load(write(t, data, 0o400))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := SeededWorkers(seed.Policy); err != nil || !slices.Equal(got, []string{"helper", "idle"}) {
		t.Errorf("SeededWorkers = %v, %v", got, err)
	}
	// Only the seed's revision counts: later ones could name anyone.
	later := *seed.Policy
	later.Source = policy.RevisionAPI
	if got, err := SeededWorkers(&later); err != nil || got != nil {
		t.Errorf("SeededWorkers(api revision) = %v, %v", got, err)
	}
	if got, err := SeededWorkers(nil); err != nil || got != nil {
		t.Errorf("SeededWorkers(nil) = %v, %v", got, err)
	}
	broken := *seed.Policy
	broken.RulesJSON = json.RawMessage("not json")
	if _, err := SeededWorkers(&broken); err == nil {
		t.Error("SeededWorkers accepted broken rules")
	}
}

func ruleIDs(p *policy.Policy) []string {
	var ids []string
	for _, r := range p.Flow {
		ids = append(ids, r.ID)
	}
	return ids
}

func TestLoadAgentRuntimeRole(t *testing.T) {
	doc := validDoc()
	doc["identities"] = []any{identityDoc("svc", "admin", testKey), identityDoc("hive", "agent-runtime", testKey2)}
	seed := must(Load(write(t, must(json.Marshal(doc)), 0o400)))
	if len(seed.Keys) != 2 || seed.Keys[1].Principal != "hive" || seed.Keys[1].KeyHash != flowauth.HashKey(testKey2) || len(seed.Keys[1].Groups) != 0 {
		t.Errorf("keys = %+v", seed.Keys)
	}
	p := must(policy.FromRevision(seed.Policy))
	if got, want := ruleIDs(p), []string{"seed-super-admin", "seed-local-worker", "seed-admin", "seed-agent-runtime"}; !slices.Equal(got, want) {
		t.Errorf("rules = %v, want %v", got, want)
	}
	for c := range policy.KnownCapabilities {
		for _, project := range []policy.ProjectRef{{}, {ID: "prj_any", Name: "any"}} {
			if got, want := p.Can("hive", "hive", nil, c, project, policy.ProjectRef{}), c == policy.CapRuntimeAgentsWrite; got != want {
				t.Errorf("Can(hive, %s, %v) = %v, want %v", c, project, got, want)
			}
		}
	}

	// Without such an identity there is no such rule.
	doc["identities"] = []any{}
	p = must(policy.FromRevision(must(Load(write(t, must(json.Marshal(doc)), 0o400))).Policy))
	if got, want := ruleIDs(p), []string{"seed-super-admin", "seed-local-worker"}; !slices.Equal(got, want) {
		t.Errorf("rules without identities = %v, want %v", got, want)
	}
}

// An identity with an unknown role gets nothing and does not stop the import.
func TestLoadSkipsUnknownRoles(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	// Even a key in the place of the role is not logged.
	for _, role := range []string{"future", "super_admin", "", testKey} {
		logs.Reset()
		doc := validDoc()
		doc["identities"] = []any{identityDoc("svc", "admin", testKey), identityDoc("newer", role, testKey2)}
		seed, err := Load(write(t, must(json.Marshal(doc)), 0o400))
		if err != nil {
			t.Fatal(err)
		}
		if len(seed.Keys) != 1 || seed.Keys[0].Principal != "svc" {
			t.Errorf("keys = %+v", seed.Keys)
		}
		p := must(policy.FromRevision(seed.Policy))
		for c := range policy.KnownCapabilities {
			if p.Can("newer", "newer", nil, c, policy.ProjectRef{ID: "prj_any", Name: "any"}, policy.ProjectRef{}) {
				t.Errorf("an identity with an unknown role may %s", c)
			}
		}
		if !strings.Contains(logs.String(), "identities[1].role") || strings.Contains(logs.String(), "identities[0]") {
			t.Errorf("logs = %s", logs.String())
		}
		assertNoKey(t, "logs", logs.String())
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestLoadRejectsInvalidDocuments(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	set := func(path string, v any) func(map[string]any) {
		return func(doc map[string]any) {
			m := doc
			parts := strings.Split(path, ".")
			for _, p := range parts[:len(parts)-1] {
				next := maps.Clone(m[p].(map[string]any))
				m[p] = next
				m = next
			}
			m[parts[len(parts)-1]] = v
		}
	}
	ids := func(v ...any) func(map[string]any) { return set("identities", v) }
	for name, c := range map[string]struct {
		edit func(map[string]any)
		want string
	}{
		"schema":               {set("schema", "workfort.local-seed/v2"), "schema"},
		"service":              {set("service", "hive"), "service"},
		"no issuer":            {set("oidc.issuer", ""), "oidc.issuer"},
		"issuer scheme":        {set("oidc.issuer", "ftp://x"), "oidc.issuer"},
		"no jwks url":          {set("oidc.jwks_url", ""), "oidc.jwks_url"},
		"no audience":          {set("oidc.audience", " "), "oidc.audience"},
		"no sub":               {set("human.sub", ""), "human.sub"},
		"wildcard sub":         {set("human.sub", "*"), "human.sub"},
		"prefix sub":           {set("human.sub", "a*"), "human.sub"},
		"group sub":            {set("human.sub", "group:x"), "human.sub"},
		"worker sub":           {set("human.sub", "local-worker-x"), "human.sub"},
		"human role":           {set("human.role", "admin"), "human.role"},
		"no prefix":            {set("worker_policy.principal_prefix", ""), "principal_prefix"},
		"other prefix":         {set("worker_policy.principal_prefix", "worker-"), "principal_prefix"},
		"worker role":          {set("worker_policy.role", "admin"), "worker_policy.role"},
		"peer url":             {set("peers.hive.base_url", "hive:1"), "peers.hive.base_url"},
		"peer url credentials": {set("peers.hive.base_url", "http://u:"+testPeerKey+"@hive"), "peers.hive.base_url"},
		"broken peer url":      {set("peers.hive.base_url", "http://hive:"+testPeerKey), "peers.hive.base_url"},
		"peer key":             {set("peers.hive.admin_key", ""), "peers.hive.admin_key"},
		"peer key newline":     {set("peers.hive.admin_key", testPeerKey+"\n"), "peers.hive.admin_key"},
		"peer scopes":          {set("peers.hive.worker_scopes", []string{}), "peers.hive.worker_scopes"},
		"blank peer scope":     {set("peers.hive.worker_scopes", []string{" "}), "peers.hive.worker_scopes"},
		"peer type":            {set("peers.hive", testPeerKey), "peers.hive"},
		"key as number field":  {set("identities", testKey), "wrong JSON type"},
		"unknown role, key":    {ids(identityDoc("a", "future", testKey[:60])), "identities[0].keys[0]"},
		"unknown role, name":   {ids(identityDoc("*", "future", testKey)), "identities[0].username"},
		"unknown role, twice":  {ids(identityDoc("a", "future", testKey), identityDoc("a", "admin", testKey2)), "identities[1].username"},
		"unknown role, reused": {ids(identityDoc("a", "future", testKey), identityDoc("b", "admin", testKey)), "identities[1].keys[0]"},
		"key format":           {ids(identityDoc("a", "admin", strings.ToUpper(testKey))), "identities[0].keys[0]"},
		"short key":            {ids(identityDoc("a", "admin", testKey[:60])), "identities[0].keys[0]"},
		"duplicate name":       {ids(identityDoc("a", "admin", testKey), identityDoc("a", "admin", testKey2)), "identities[1].username"},
		"duplicate key":        {ids(identityDoc("a", "admin", testKey), identityDoc("b", "admin", testKey)), "identities[1].keys[0]"},
		"name is human":        {ids(identityDoc("6f1c-uuid", "admin", testKey)), "human.sub"},
		"worker name":          {ids(identityDoc("local-worker-1", "admin", testKey)), "identities[0].username"},
		"wildcard name":        {ids(identityDoc("*", "admin", testKey)), "identities[0].username"},
		"group name":           {ids(identityDoc("group:admin", "admin", testKey)), "identities[0].username"},
	} {
		doc := validDoc()
		c.edit(doc)
		err := loadDoc(t, doc)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want mention of %q", name, err, c.want)
			continue
		}
		assertNoKey(t, name, err.Error())
	}

	// A key in the place of a peer name is not logged either.
	doc := validDoc()
	doc["peers"] = map[string]any{testKey: 1, testPeerKey: 2}
	if err := loadDoc(t, doc); err != nil {
		t.Errorf("unknown peers: %v", err)
	}
	assertNoKey(t, "logs", logs.String())
}

func assertNoKey(t *testing.T, name, out string) {
	t.Helper()
	for _, k := range []string{testKey[4:40], testKey2[4:40], "peersecret", strings.ToUpper(testKey[4:40])} {
		if strings.Contains(out, k) {
			t.Errorf("%s: output reveals a key", name)
		}
	}
}

func TestLoadRejectsBrokenJSON(t *testing.T) {
	for _, data := range []string{"", "{", `{"schema": ` + testKey + `}`, `{"schema":"` + testKey, `["` + testKey + `"]`} {
		_, err := Load(write(t, []byte(data), 0o600))
		if err == nil {
			t.Error("broken JSON was accepted")
			continue
		}
		assertNoKey(t, "broken JSON", err.Error())
	}
}

func TestLoadChecksTheFile(t *testing.T) {
	data, _ := json.Marshal(validDoc())
	for _, mode := range []os.FileMode{0o440, 0o404, 0o644, 0o420, 0o401} {
		if _, err := Load(write(t, data, mode)); err == nil || !strings.Contains(err.Error(), "group or others") {
			t.Errorf("mode %04o: %v", mode, err)
		}
	}
	dir := t.TempDir()
	if _, err := Load(dir); err == nil {
		t.Error("a directory was accepted")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(fifo); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Errorf("fifo: %v", err)
	}
	if _, err := Load(write(t, bytes.Repeat([]byte(" "), maxFileSize+1), 0o600)); err == nil {
		t.Error("an oversized file was accepted")
	}
	if _, err := Load(filepath.Join(dir, "absent")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("absent: %v", err)
	}
}
