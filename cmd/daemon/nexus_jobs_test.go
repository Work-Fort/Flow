// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"

	"github.com/Work-Fort/Flow/internal/stdwebhook"
)

func TestNexusSubscriptions(t *testing.T) {
	dir := t.TempDir()
	secrets := map[string]string{}
	file := func(name string) string {
		secrets[name] = "whsec_" + base64.StdEncoding.EncodeToString([]byte("secret-of-"+name+"-0123456789"))
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(secrets[name]+"\n"), 0o600); err != nil {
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
		"single from env":   {env: map[string]string{"FLOW_NEXUS_WEBHOOK_ID": "wh_a", "FLOW_NEXUS_WEBHOOK_SECRET": secrets["env"]}, want: []string{"wh_a env"}},
		"repeated":          {args: []string{idFlag, "wh_a", idFlag, "wh_b", secretFlag, shared}, want: []string{"wh_a shared", "wh_b shared"}},
		"comma-separated":   {args: []string{idFlag, "wh_a, wh_b,wh_a", secretFlag, shared}, want: []string{"wh_a shared", "wh_b shared"}},
		"own and shared":    {args: []string{idFlag, "wh_a,wh_b", secretFlag, shared, secretFlag, "wh_b=" + own}, want: []string{"wh_a shared", "wh_b own"}},
		"own and env":       {args: []string{idFlag, "wh_a,wh_b", secretFlag, "wh_b=" + own}, env: map[string]string{"FLOW_NEXUS_WEBHOOK_SECRET": secrets["env"]}, want: []string{"wh_a env", "wh_b own"}},
		"lists from env":    {env: map[string]string{"FLOW_NEXUS_WEBHOOK_ID": "wh_a, wh_b", "FLOW_NEXUS_WEBHOOK_SECRET_FILE": "wh_a=" + shared + ", wh_b=" + own}, want: []string{"wh_a shared", "wh_b own"}},
		"no secret":         {args: []string{idFlag, "wh_a"}, wantErr: "must be set together"},
		"no ID":             {args: []string{secretFlag, shared}, wantErr: "must be set together"},
		"one has no secret": {args: []string{idFlag, "wh_a,wh_b", secretFlag, "wh_b=" + own}, wantErr: "no webhook secret for wh_a"},
		"secret of unknown": {args: []string{idFlag, "wh_a", secretFlag, shared, secretFlag, "wh_c=" + own}, wantErr: "wh_c is not in"},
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
			subs, err := nexusSubscriptions()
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
				signer, err := stdwebhook.NewVerifier(secrets[secret])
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
