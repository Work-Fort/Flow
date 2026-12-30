// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
)

func TestNexusSubscriptions(t *testing.T) {
	dir := t.TempDir()
	keys := map[string]string{}
	file := func(name string) string {
		keys[name] = "whsec_" + base64.StdEncoding.EncodeToString([]byte("secret-of-"+name+"-0123456789"))
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(keys[name]+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	shared, own := file("shared"), file("own")
	file("env")

	const idFlag, secretFlag = "--nexus-webhook-id", "--nexus-webhook-secret-file"
	for name, tc := range map[string]struct {
		args    []string
		env     map[string]string
		want    []string // "<id> <name of its secret>"
		wantErr string
	}{
		"none":              {},
		"single":            {args: []string{idFlag, "wh_a", secretFlag, shared}, want: []string{"wh_a shared"}},
		"single from env":   {env: map[string]string{"FLOW_NEXUS_WEBHOOK_ID": "wh_a", "FLOW_NEXUS_WEBHOOK_SECRET": keys["env"]}, want: []string{"wh_a env"}},
		"repeated":          {args: []string{idFlag, "wh_a", idFlag, "wh_b", secretFlag, shared}, want: []string{"wh_a shared", "wh_b shared"}},
		"comma-separated":   {args: []string{idFlag, "wh_a, wh_b,wh_a", secretFlag, shared}, want: []string{"wh_a shared", "wh_b shared"}},
		"own and shared":    {args: []string{idFlag, "wh_a,wh_b", secretFlag, shared, secretFlag, "wh_b=" + own}, want: []string{"wh_a shared", "wh_b own"}},
		"own and env":       {args: []string{idFlag, "wh_a,wh_b", secretFlag, "wh_b=" + own}, env: map[string]string{"FLOW_NEXUS_WEBHOOK_SECRET": keys["env"]}, want: []string{"wh_a env", "wh_b own"}},
		"lists from env":    {env: map[string]string{"FLOW_NEXUS_WEBHOOK_ID": "wh_a, wh_b", "FLOW_NEXUS_WEBHOOK_SECRET_FILE": "wh_a=" + shared + ", wh_b=" + own}, want: []string{"wh_a shared", "wh_b own"}},
		"no secret":         {args: []string{idFlag, "wh_a"}, wantErr: "no webhook secret"},
		"no ID":             {args: []string{secretFlag, shared}},
		"one has no secret": {args: []string{idFlag, "wh_a,wh_b", secretFlag, "wh_b=" + own}, wantErr: "no webhook secret"},
		"secret of unknown": {args: []string{idFlag, "wh_a", secretFlag, shared, secretFlag, "wh_c=" + own}, want: []string{"wh_a shared"}},
		"two shared":        {args: []string{idFlag, "wh_a", secretFlag, shared, secretFlag, own}, wantErr: "more than one shared"},
		"own twice":         {args: []string{idFlag, "wh_a", secretFlag, "wh_a=" + own, secretFlag, "wh_a=" + shared}, wantErr: "given twice"},
		"no path":           {args: []string{idFlag, "wh_a", secretFlag, "wh_a="}, wantErr: "no path"},
	} {
		t.Run(name, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)
			viper.SetEnvPrefix("FLOW")
			viper.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
			viper.AutomaticEnv()
			viper.SetDefault("nexus-webhook-id", "")
			viper.SetDefault("nexus-webhook-secret-file", "")
			viper.SetDefault("nexus-webhook-secret", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if err := NewCmd().Flags().Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			ids := unique(listValue("nexus-webhook-id"))
			secrets, err := nexusWebhookSecrets()
			var subs []flowDaemon.NexusSubscription
			for i := 0; err == nil && i < len(ids); i++ {
				var v *stdwebhook.Verifier
				v, err = secrets.verifier(ids[i])
				subs = append(subs, flowDaemon.NexusSubscription{ID: ids[i], Verifier: v})
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || len(subs) != len(tc.want) {
				t.Fatalf("subscriptions = %+v, %v; want %v", subs, err, tc.want)
			}
			for i, want := range tc.want {
				id, secret, _ := strings.Cut(want, " ")
				signer, err := stdwebhook.NewVerifier(keys[secret])
				if err != nil {
					t.Fatal(err)
				}
				now, h := time.Now(), http.Header{}
				h.Set(stdwebhook.HeaderID, "msg_1")
				h.Set(stdwebhook.HeaderTimestamp, strconv.FormatInt(now.Unix(), 10))
				h.Set(stdwebhook.HeaderSignature, signer.Sign("msg_1", now, nil))
				if _, err := subs[i].Verifier.Verify(h, nil); subs[i].ID != id || err != nil {
					t.Errorf("subscription %d = %s, secret %s: %v; want %s", i, subs[i].ID, secret, err, want)
				}
			}
		})
	}
}

// TestInjectNexusJobs_URLs: the first --nexus-jobs-url is the default Nexus;
// each other one only takes jobs of the projects and instances it names.
func TestInjectNexusJobs_URLs(t *testing.T) {
	const flag, a, b, c = "--nexus-jobs-url", "https://a.example:7070", "https://b.example", "https://c.example"
	for name, tc := range map[string]struct {
		args    []string
		env     string
		want    []string // "<url> <scope>", first the default without one
		wantErr string
	}{
		"none":              {},
		"single":            {args: []string{flag, a + "/"}, want: []string{a}},
		"repeated":          {args: []string{flag, a, flag, b + "/=prj_1"}, want: []string{a, b + " prj_1"}},
		"comma-separated":   {args: []string{flag, a + ", " + b + " = ins_1"}, want: []string{a, b + " ins_1"}},
		"scopes of one URL": {args: []string{flag, a, flag, b + "=prj_1", flag, b + "/=ins_1"}, want: []string{a, b + " prj_1", b + " ins_1"}},
		"two brokers":       {args: []string{flag, a, flag, b + "=prj_1", flag, c + "=prj_2"}, want: []string{a, b + " prj_1", c + " prj_2"}},
		"from env":          {env: a + "/, " + b + "=prj_1", want: []string{a, b + " prj_1"}},

		"bare extra":            {args: []string{flag, a, flag, b}, wantErr: "needs a scope"},
		"bare and scoped extra": {args: []string{flag, a, flag, b + "=prj_1", flag, b}, wantErr: "needs a scope"},
		"empty scope":           {args: []string{flag, a, flag, b + "="}, wantErr: "needs a scope"},
		"bare extra from env":   {env: a + "," + b, wantErr: "needs a scope"},
		"unknown scope":         {args: []string{flag, a, flag, b + "=*"}, wantErr: "scoped_nexus_jobs_urls"},
		"scoped default":        {args: []string{flag, b + "=prj_1", flag, a}, wantErr: "can't have a scope"},
		"default again":         {args: []string{flag, a, flag, a + "/=prj_1"}, wantErr: "the default server takes the jobs of every project"},
	} {
		t.Run(name, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)
			viper.SetEnvPrefix("FLOW")
			viper.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
			viper.AutomaticEnv()
			viper.SetDefault("nexus-jobs-url", "")
			viper.SetDefault("nexus-config-dir", "")
			viper.SetDefault("nexus-urls", "https://node.example")
			if tc.env != "" {
				t.Setenv("FLOW_NEXUS_JOBS_URL", tc.env)
			}
			if err := NewCmd().Flags().Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			var cfg flowDaemon.ServerConfig
			access, err := resolveNexusAccess("token")
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(injectNexusSettings(&cfg, access), injectNexusJobs(&cfg, access)); err != nil {
				t.Fatal(err)
			}
			seed, err := nexusSeed()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || strings.Contains(err.Error(), "example") {
					t.Fatalf("err = %v, want %q and no URL", err, tc.wantErr)
				}
				return
			}
			cfg.NexusRuntime.Gate.Set(domain.SeedNexusOrigins(seed, access.uses))
			cfg.NexusRuntime.Configure(seed)
			if err != nil {
				t.Fatal(err)
			}
			if len(tc.want) == 0 {
				if _, err := cfg.Nexus.(domain.NexusJobsRouter).ForURL(""); !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("a job without a destination: %v", err)
				}
				return
			}
			if got := cfg.Nexus.(domain.NexusWebBase).WebBaseURL(); got != tc.want[0] {
				t.Errorf("default = %q, want %q", got, tc.want[0])
			}
			router := cfg.Nexus.(domain.NexusJobsRouter)
			for i, want := range tc.want {
				u, scope, _ := strings.Cut(want, " ")
				project, instance := scope, ""
				if strings.HasPrefix(scope, "ins_") {
					project, instance = "", scope
				}
				if c, err := router.ForURLFor(u, project, instance); err != nil || c.(domain.NexusWebBase).WebBaseURL() != u {
					t.Errorf("ForURLFor(%q, %q) = %v, %v", u, scope, c, err)
				}
				if _, err := router.ForURLFor(u, "prj_other", "ins_other"); i > 0 && !errors.Is(err, domain.ErrPermissionDenied) {
					t.Errorf("ForURLFor(%q) of another project = %v, want ErrPermissionDenied", u, err)
				}
			}
			// A node of the runtime driver is no target for jobs.
			for _, u := range []string{"https://node.example", "https://evil.example"} {
				if _, err := router.ForURLFor(u, "prj_1", "ins_1"); !errors.Is(err, domain.ErrValidation) {
					t.Errorf("ForURLFor(%q) = %v, want ErrValidation", u, err)
				}
			}
		})
	}
}

func TestNexusHiveProjects(t *testing.T) {
	for name, tc := range map[string]struct {
		in   []string
		want map[string]string // nil: refused
	}{
		"none":         {nil, map[string]string{}},
		"two":          {[]string{"prj_a=prj_ha", " prj_b = prj_hb "}, map[string]string{"prj_a": "prj_ha", "prj_b": "prj_hb"}},
		"same twice":   {[]string{"prj_a=prj_ha", "prj_a=prj_ha"}, map[string]string{"prj_a": "prj_ha"}},
		"conflict":     {[]string{"prj_a=prj_ha", "prj_a=prj_hb"}, nil},
		"no hive ID":   {[]string{"prj_a"}, nil},
		"empty ID":     {[]string{"prj_a=prj_"}, nil},
		"an instance":  {[]string{"ins_a=prj_ha"}, nil},
		"two equals":   {[]string{"prj_a=prj_b=prj_c"}, nil},
		"not a prefix": {[]string{"a=b"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			viper.Reset()
			t.Cleanup(viper.Reset)
			viper.Set("nexus-hive-projects", tc.in)
			got, err := nexusHiveProjects()
			if (err != nil) != (tc.want == nil) || err == nil && !maps.Equal(got, tc.want) {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}
