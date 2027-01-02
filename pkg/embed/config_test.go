// SPDX-License-Identifier: Apache-2.0
package embed

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestConfigDirectories checks which directories a configuration leads to. With files
// in a bucket or the database there are none that weren't asked for by name.
func TestConfigDirectories(t *testing.T) {
	t.Parallel()
	s3 := &MediaS3Config{Endpoint: "https://s3.invalid", Bucket: "b"}
	data := filepath.Join("srv", "flow")
	for name, c := range map[string]struct {
		cfg               Config
		media, keys, fail string
	}{
		"nothing":               {},
		"data":                  {cfg: Config{DataDir: data}, media: filepath.Join(data, "media"), keys: filepath.Join(data, "bot-keys")},
		"bucket":                {cfg: Config{MediaS3: s3, MediaSigningSecret: "x"}},
		"bucket and data":       {cfg: Config{MediaS3: s3, MediaSigningSecret: "x", DataDir: data, MediaDir: "media"}},
		"database and data":     {cfg: Config{MediaInDatabase: true, MediaSigningSecret: "x", DataDir: data}},
		"bucket and keys":       {cfg: Config{MediaS3: s3, MediaSigningSecret: "x", BotKeysDir: "keys"}, keys: "keys"},
		"bucket, no secret":     {cfg: Config{MediaS3: s3, DataDir: data}, fail: "MediaSigningSecret"},
		"bucket, blank secret":  {cfg: Config{MediaS3: s3, MediaSigningSecret: " ", MediaDir: "media"}, fail: "MediaSigningSecret"},
		"database, no secret":   {cfg: Config{MediaInDatabase: true, DataDir: data}, fail: "MediaSigningSecret"},
		"secret without a file": {cfg: Config{MediaSigningSecret: "x"}, fail: "MediaSigningSecret"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.cfg.DatabaseDSN = "postgres://db.invalid/flow"
			got, err := c.cfg.withDefaults()
			if c.fail != "" {
				if err == nil || !strings.Contains(err.Error(), c.fail) {
					t.Fatalf("error = %v, want one about %s", err, c.fail)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.MediaDir != c.media || got.BotKeysDir != c.keys {
				t.Errorf("MediaDir %q, BotKeysDir %q; want %q and %q", got.MediaDir, got.BotKeysDir, c.media, c.keys)
			}
		})
	}
}

// TestIssuersKeepNoCacheFile checks that the keys of issuers stay in memory.
func TestIssuersKeepNoCacheFile(t *testing.T) {
	t.Parallel()
	main, extra, err := Config{DataDir: "data", OIDCIssuer: "https://a.invalid", ExtraIssuers: []Issuer{
		{URL: "https://b.invalid", Audiences: []string{"flow"}},
	}}.issuers()
	if err != nil || len(extra) != 1 {
		t.Fatalf("issuers = %v, %v", extra, err)
	}
	if main.CacheFile != "" || extra[0].CacheFile != "" {
		t.Errorf("cache files %q and %q", main.CacheFile, extra[0].CacheFile)
	}
}
