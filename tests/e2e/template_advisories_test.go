// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestTemplateAdvisories runs the daemon against a catalog that pauses installs and
// publishes advisories: who signed in, who has a key and a worker are all refused, and
// the daemon finds what is affected at its start and while it runs, without the chat.
func TestTemplateAdvisories(t *testing.T) {
	cat := harness.NewCatalogStub(t)
	env := harness.NewEnv(t, harness.WithEnvCatalog(cat), harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [
		{"project": "*", "principals": ["root"], "capabilities": ["*"]},
		{"project": "*", "principals": ["sam", "cli", "worker-wi-1"], "capabilities": ["template:read", "template:write"]}]}`)))
	defer env.Cleanup(t)
	root := env.JWKS.SignJWTWithGroups("usr-root", "root", "root", nil)
	do := func(status int, method, path, who string, body any) string {
		t.Helper()
		st, raw, err := harness.NewClient(env.Daemon.BaseURL(), who).Do(method, path, body, nil)
		if err != nil || st != status {
			t.Errorf("%s %s = %d, %v, want %d: %s", method, path, st, err, status, raw)
		}
		return string(raw)
	}
	key := func(name string) string {
		t.Helper()
		raw := do(http.StatusCreated, "POST", "/v1/keys", root, map[string]any{"name": name, "principal": name})
		_, rest, _ := strings.Cut(strings.ReplaceAll(raw, `": "`, `":"`), `"plaintext_api_key":"`)
		k, _, ok := strings.Cut(rest, `"`)
		if !ok {
			t.Fatalf("no key in the answer for %s", name)
		}
		return k
	}
	callers := map[string]string{"web": env.JWKS.SignJWTWithGroups("usr-sam", "sam", "sam", nil), "cli": key("cli"), "worker": key("worker-wi-1")}
	bundle := harness.ContractBundle(t, "release-approval")
	request := func(digest, key string) map[string]any {
		return map[string]any{"source_id": harness.CatalogSource, "entry_id": "release-approval", "expected_digest": digest, "key_override": key}
	}
	const path = "/v1/templates/import"

	entry, _ := cat.Publish("release-approval", "1.0.0", bundle, nil)
	do(http.StatusCreated, "POST", path, callers["web"], request(entry, "installed"))
	cat.Publish("release-approval", "1.0.0", bundle, map[string]any{"security_scan": map[string]any{"status": "failed", "installs_paused": true, "severity_counts": map[string]any{"critical": 1}}})
	for name, who := range callers {
		if got := do(http.StatusConflict, "POST", path, who, request(entry, name)); !strings.Contains(got, `"installs_paused"`) {
			t.Errorf("%s: %s", name, got)
		}
	}
	do(http.StatusOK, "GET", "/v1/templates/installed", callers["cli"], nil)

	advisory := func(id string) map[string]any {
		return map[string]any{
			"advisory_id": id, "advisory_version": 1, "status": "ADVISORY_STATUS_ACTIVE", "entry_kind": "CATALOG_ENTRY_KIND_WORKFLOW", "entry_id": "release-approval",
			"affected_entry_digests": []string{entry}, "affected_content_digests": []string{}, "severity": "SECURITY_SCAN_SEVERITY_CRITICAL",
			"summary": "A hook merges without a review.", "published_at": "2027-01-02T03:04:05Z", "updated_at": "2027-01-02T03:04:05Z",
		}
	}
	reported := func() int {
		return strings.Count(do(http.StatusOK, "GET", "/v1/audit?event_type=template_advisory", root, nil), `"template_advisory"`)
	}
	await := func(id string, n int) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); reported() < n; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s was never reported", id)
			}
		}
		if got := do(http.StatusOK, "GET", "/v1/templates/installed/advisories", callers["web"], nil); !strings.Contains(got, `"`+id+`"`) {
			t.Errorf("advisories = %s, want %s", got, id)
		}
	}

	// At the start, with the default interval; then the workflow is gone from the catalog.
	cat.Advise(advisory("CVE-2027-1"))
	cat.Withdraw("release-approval")
	env.Daemon.Restart(t)
	await("CVE-2027-1", 1)
	// While it runs, and what was reported before the restart isn't again.
	env.Daemon.Restart(t, "--advisory-interval", "100ms")
	cat.Advise(advisory("CVE-2027-1"), advisory("CVE-2027-2"))
	await("CVE-2027-2", 2)
	time.Sleep(500 * time.Millisecond) // a few more polls
	if n := reported(); n != 2 {
		t.Errorf("%d reports of two advisories", n)
	}
	for _, r := range cat.Requests() {
		if strings.Contains(r, "advisories") && !strings.HasPrefix(r, "GET /advisories.json 0 ") {
			t.Errorf("the catalog was asked %q", r)
		}
	}
	if got := cat.Credentials(); len(got) != 0 {
		t.Errorf("the catalog was sent %d credentials", len(got))
	}
	if got := env.Sharkfin.Messages(); len(got) != 0 {
		t.Errorf("%d messages in the chat", len(got))
	}
}
