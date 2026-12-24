// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

type sharedPolicyView struct {
	Snapshot struct {
		Revision struct {
			Revision  string `json:"revision"`
			SHA256    string `json:"sha256"`
			CreatedBy string `json:"created_by"`
			Note      string `json:"note"`
			CreatedAt string `json:"created_at"`
		} `json:"revision"`
		Policy struct {
			Groups []struct {
				Name    string   `json:"name"`
				Members []string `json:"members"`
			} `json:"groups"`
			Rules []struct {
				ID     string `json:"id"`
				Grants []struct {
					Permission string            `json:"permission"`
					Scope      map[string]string `json:"scope"`
				} `json:"grants"`
			} `json:"rules"`
		} `json:"policy"`
		Hujson string `json:"hujson"`
	} `json:"snapshot"`
	CanReplace bool `json:"can_replace"`
}

func TestSharedPolicy_DiscoveryAndReading(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	defer env.Cleanup(t)
	client := func(name string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
	}
	kaz, reader, scoped := client("kazw"), client("reader"), client("scoped")

	// Clients take the base path from the manifest.
	var manifest struct {
		Capabilities []string          `json:"capabilities"`
		BasePaths    map[string]string `json:"capability_base_paths"`
	}
	// Without a built UI it answers 503, with the manifest.
	if _, body, err := kaz.GetJSON("/ui/health", nil); err != nil || json.Unmarshal(body, &manifest) != nil {
		t.Fatalf("/ui/health: %v: %s", err, body)
	}
	base := manifest.BasePaths["workfort.policy.v1"]
	if !slices.Contains(manifest.Capabilities, "workfort.policy.v1") || base != "/v1/policy/shared" {
		t.Fatalf("manifest = %+v", manifest)
	}

	// Without a saved policy there is no revision.
	var view sharedPolicyView
	expect(t, kaz, http.StatusOK, "GET", base, nil, &view)
	if r := view.Snapshot.Revision; r.Revision != "" || r.CreatedAt != "" || !view.CanReplace || view.Snapshot.Hujson == "" {
		t.Errorf("before the first revision: %+v", view)
	}

	var ids []string
	for _, name := range []string{"alpha", "beta"} {
		var project struct {
			ID string `json:"id"`
		}
		expect(t, kaz, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": name, "channel_name": "#" + name}, &project)
		ids = append(ids, project.ID)
	}
	expect(t, kaz, http.StatusOK, "POST", "/v1/policy/import?comment=first", map[string]any{
		"groups": map[string]any{"readers": []string{"reader"}},
		"flow": []any{
			map[string]any{"id": "r-admin", "project": "*", "principals": []string{"boss"}, "capabilities": []string{"*"}},
			map[string]any{"id": "r-read", "project": "*", "principals": []string{"group:readers"}, "capabilities": []string{"policy:read"}},
			map[string]any{"id": "r-scoped", "project": "alpha", "principals": []string{"scoped"}, "capabilities": []string{"*"}},
		},
	}, nil)

	for _, path := range []string{"", "/capabilities"} {
		expect(t, reader, http.StatusOK, "GET", base+path, nil, nil)
		expect(t, scoped, http.StatusForbidden, "GET", base+path, nil, nil)
		expect(t, client("nobody"), http.StatusForbidden, "GET", base+path, nil, nil)
	}

	view = sharedPolicyView{}
	expect(t, reader, http.StatusOK, "GET", base, nil, &view)
	if r := view.Snapshot.Revision; r.Revision != "1" || len(r.SHA256) != 64 || r.CreatedBy != "kazw" || r.Note != "first" || r.CreatedAt == "" {
		t.Errorf("revision = %+v", r)
	}
	if view.CanReplace {
		t.Error("policy:read may replace the policy")
	}
	if !strings.Contains(view.Snapshot.Hujson, `"r-scoped"`) {
		t.Errorf("hujson = %s", view.Snapshot.Hujson)
	}
	p := view.Snapshot.Policy
	if len(p.Groups) != 1 || p.Groups[0].Name != "readers" || len(p.Rules) != 3 {
		t.Fatalf("policy = %+v", p)
	}
	if g := p.Rules[0].Grants; len(g) != 1 || g[0].Permission != "*" || len(g[0].Scope) != 0 {
		t.Errorf("* for all projects = %+v", g)
	}
	var got []string
	for _, g := range p.Rules[2].Grants {
		got = append(got, g.Permission)
		if g.Scope["project"] != "alpha" {
			t.Errorf("grant without its project: %+v", g)
		}
	}
	if !slices.Contains(got, "flow:work_item:write") || slices.Contains(got, "*") || slices.Contains(got, "flow:audit:read") {
		t.Errorf("* on one project = %q", got)
	}
	expect(t, client("boss"), http.StatusOK, "GET", base, nil, &view)
	if !view.CanReplace {
		t.Error("* for all projects may not replace the policy")
	}

	var caps struct {
		Service      string `json:"service"`
		Capabilities []struct {
			Name       string   `json:"name"`
			Aliases    []string `json:"aliases"`
			Privileged bool     `json:"privileged"`
		} `json:"capabilities"`
		BundlesSupported *bool `json:"bundles_supported"`
	}
	expect(t, reader, http.StatusOK, "GET", base+"/capabilities", nil, &caps)
	// Absent would mean unknown, so false must be on the wire.
	if caps.BundlesSupported == nil || *caps.BundlesSupported {
		t.Errorf("bundles_supported = %v, want false to be sent", caps.BundlesSupported)
	}
	found := false
	for _, c := range caps.Capabilities {
		found = found || c.Name == "flow:audit:read" && c.Privileged && slices.Equal(c.Aliases, []string{"audit:read"})
	}
	if caps.Service != "flow" || !found {
		t.Errorf("capabilities = %+v", caps)
	}

	// The checks agree: "*" on one project gives ordinary permissions there.
	expect(t, scoped, http.StatusOK, "GET", "/v1/projects/"+ids[0], nil, nil)
	expect(t, scoped, http.StatusForbidden, "GET", "/v1/projects/"+ids[1], nil, nil)
	expect(t, scoped, http.StatusForbidden, "GET", "/v1/audit?project_id="+ids[0], nil, nil)
	expect(t, client("boss"), http.StatusOK, "GET", "/v1/audit?project_id="+ids[0], nil, nil)
}

// Without a policy everyone may read, and nobody may save.
func TestSharedPolicy_Inactive(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	c := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-x", "x", "X", nil))
	var view sharedPolicyView
	expect(t, c, http.StatusOK, "GET", "/v1/policy/shared", nil, &view)
	if view.CanReplace {
		t.Error("can_replace without an active policy, although a save is refused")
	}
}
