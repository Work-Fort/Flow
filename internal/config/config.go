// SPDX-License-Identifier: Apache-2.0
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"
)

const (
	EnvPrefix      = "FLOW"
	ConfigFileName = "config"
	ConfigType     = "yaml"
	DefaultBind    = "127.0.0.1"
	DefaultPort    = 17200
	// DefaultSeedFile is where the local-mode seed volume is mounted.
	DefaultSeedFile = "/seed/seed.json"
)

// Paths holds XDG-compliant directory paths.
type Paths struct {
	ConfigDir string
	StateDir  string
}

// BuildVersion holds the binary's version injected at link time via cmd.Version.
var BuildVersion = "dev"

var GlobalPaths *Paths

func init() {
	GlobalPaths = GetPaths()
}

// GetPaths returns XDG-compliant directory paths.
func GetPaths() *Paths {
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: failed to get home directory: %v\n", err)
			os.Exit(1)
		}
		configHome = filepath.Join(home, ".config")
	}

	stateHome := os.Getenv("XDG_STATE_HOME")
	if stateHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: failed to get home directory: %v\n", err)
			os.Exit(1)
		}
		stateHome = filepath.Join(home, ".local", "state")
	}

	return &Paths{
		ConfigDir: filepath.Join(configHome, "flow"),
		StateDir:  filepath.Join(stateHome, "flow"),
	}
}

// InitDirs creates all necessary directories.
func InitDirs() error {
	dirs := []string{
		GlobalPaths.ConfigDir,
		GlobalPaths.StateDir,
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create directory %s: %w", dir, err)
		}
	}
	return nil
}

// InitViper sets up viper defaults and config file search paths.
func InitViper() {
	viper.SetDefault("bind", DefaultBind)
	viper.SetDefault("port", DefaultPort)
	viper.SetDefault("log-level", "debug")
	viper.SetDefault("log-output", "auto")
	viper.SetDefault("db", "")
	viper.SetDefault("service-token", "")
	viper.SetDefault("service-token-file", "")
	viper.SetDefault("pylon.url", "")
	viper.SetDefault("pylon.services.hive", "hive")
	viper.SetDefault("pylon.services.sharkfin", "sharkfin")
	viper.SetDefault("sharkfin-url", "")
	viper.SetDefault("sharkfin-token", "")
	viper.SetDefault("sharkfin-token-file", "")
	viper.SetDefault("fort-id", "")
	viper.SetDefault("pylon-client-cert", "")
	viper.SetDefault("pylon-client-key", "")
	viper.SetDefault("pylon-ca-cert", "")
	viper.SetDefault("sharkfin-client-cert", "")
	viper.SetDefault("sharkfin-client-key", "")
	viper.SetDefault("sharkfin-ca-cert", "")
	for _, svc := range []string{"hive", "allot"} {
		viper.SetDefault(svc+"-url", "")
		viper.SetDefault(svc+"-token", "")
		viper.SetDefault(svc+"-token-file", "")
		viper.SetDefault(svc+"-client-cert", "")
		viper.SetDefault(svc+"-client-key", "")
		viper.SetDefault(svc+"-ca-cert", "")
	}
	viper.SetDefault("worker-liveness-interval", 30*time.Second)
	viper.SetDefault("worker-spawn-grace", 2*time.Minute)
	viper.SetDefault("worker-stop-grace", 90*time.Second)
	viper.SetDefault("webhook-base-url", "")
	viper.SetDefault("nexus-url", "")
	viper.SetDefault("nexus-urls", "")
	viper.SetDefault("nexus-token", "")
	viper.SetDefault("nexus-token-file", "")
	viper.SetDefault("nexus-config-dir", "")
	viper.SetDefault("nexus-client-cert", "")
	viper.SetDefault("nexus-client-key", "")
	viper.SetDefault("nexus-ca-cert", "")
	viper.SetDefault("nexus-vm-image", "localhost/adjutant-acp-dev:v0.9.0")
	viper.SetDefault("nexus-worker-shares", "workfort-auth-claude")
	viper.SetDefault("nexus-jobs-url", "")
	viper.SetDefault("nexus-jobs-token", "")
	viper.SetDefault("nexus-jobs-token-file", "")
	viper.SetDefault("nexus-webhook-id", "")
	viper.SetDefault("nexus-webhook-secret", "")
	viper.SetDefault("nexus-webhook-secret-file", "")
	viper.SetDefault("nexus-webhook-tolerance", 5*time.Minute)
	viper.SetDefault("worker-resource-projects", "")
	viper.SetDefault("worker-runtime", "")
	viper.SetDefault("seed-file", DefaultSeedFile)
	viper.SetDefault("local-engine-socket", "/run/workfort/engine.sock")
	viper.SetDefault("local-network", "workfort-local")
	viper.SetDefault("local-worker-image", "")
	viper.SetDefault("local-native-worker-image", "")
	viper.SetDefault("local-openai-worker-image", "")
	viper.SetDefault("local-tools-volume", "workfort-tools")
	viper.SetDefault("local-tools-mount", "/opt/workfort/tools")
	viper.SetDefault("local-max-workers", 2)
	viper.SetDefault("local-worker-cores", 2)
	viper.SetDefault("local-worker-memory-gib", 4)
	viper.SetDefault("local-model-credentials-file", "")
	viper.SetDefault("local-auth-keeper-dir", "")
	viper.SetDefault("local-login-keeper-dir", "")
	viper.SetDefault("local-model-credentials-path", "/run/workfort/model/credentials")
	viper.SetDefault("local-flow-url", "")
	viper.SetDefault("local-flow-key-scopes", "")
	for _, svc := range []string{"sharkfin", "hive", "combine"} {
		viper.SetDefault("local-"+svc+"-url", "")
		viper.SetDefault("local-"+svc+"-admin-key", "")
		viper.SetDefault("local-"+svc+"-admin-key-file", "")
		viper.SetDefault("local-"+svc+"-key-scopes", "")
	}
	viper.SetDefault("bot.keys-dir", "")
	viper.SetDefault("lease-renewer-interval", 30*time.Second)
	viper.SetDefault("lease-ttl", 2*time.Minute)

	// OIDC defaults
	viper.SetDefault("oidc-issuer", "")
	viper.SetDefault("oidc-jwks-url", "")
	viper.SetDefault("oidc-client-id", "")
	viper.SetDefault("oidc-audiences", "")
	viper.SetDefault("oidc-refs-audiences", "")
	viper.SetDefault("oidc-groups-claim", "groups")
	viper.SetDefault("oidc-ca-cert", "")
	viper.SetDefault("oidc-agent-claim", "type")
	viper.SetDefault("oidc-extra-issuers", "")
	viper.SetDefault("service-principals", "")
	viper.SetDefault("jwks-cache-file", "")

	// Policy defaults
	viper.SetDefault("policy-file", "")
	viper.SetDefault("bootstrap-admin", "")

	// Dedicated mTLS listener defaults
	viper.SetDefault("mtls-addr", "")
	viper.SetDefault("mtls-cert", "")
	viper.SetDefault("mtls-key", "")
	viper.SetDefault("mtls-client-ca", "")
	viper.SetDefault("mtls-san-suffix", "")

	// Audit retention and WORM sink defaults
	viper.SetDefault("audit-retention-interval", time.Hour)
	viper.SetDefault("audit-sink-file", "")
	viper.SetDefault("audit-s3-endpoint", "")
	viper.SetDefault("audit-s3-bucket", "")
	viper.SetDefault("audit-s3-prefix", "flow-audit/")
	viper.SetDefault("audit-s3-region", "us-east-1")
	viper.SetDefault("audit-s3-lock-mode", "GOVERNANCE")
	viper.SetDefault("audit-s3-retain-days", 30)
	viper.SetDefault("audit-s3-ca-cert", "")
	viper.SetDefault("audit-s3-credentials-file", "")
	viper.SetDefault("audit-s3-access-key", "")
	viper.SetDefault("audit-s3-secret-key", "")
	viper.SetDefault("media-signing-secret", "")
	viper.SetDefault("media-s3-access-key", "")
	viper.SetDefault("media-s3-secret-key", "")

	// CLI / mcp-bridge defaults
	viper.SetDefault("url", "")
	viper.SetDefault("identity", "")
	viper.SetDefault("token-file", "")
	viper.SetDefault("credentials-file", "")
	viper.SetDefault("client-cert", "")
	viper.SetDefault("client-key", "")
	viper.SetDefault("ca-cert", "")

	// Forge adapters & GitHub reconciler defaults (secrets via *-file or FLOW_* env only)
	viper.SetDefault("combine-url", "")
	viper.SetDefault("combine-token", "")
	viper.SetDefault("combine-token-file", "")
	viper.SetDefault("combine-client-cert", "")
	viper.SetDefault("combine-client-key", "")
	viper.SetDefault("combine-ca-cert", "")
	viper.SetDefault("github-api-url", "https://api.github.com")
	viper.SetDefault("github-token", "")
	viper.SetDefault("github-token-file", "")
	viper.SetDefault("github-org-token-file", []string{})
	viper.SetDefault("github-ca-cert", "")
	viper.SetDefault("github-webhook-secret", "")
	viper.SetDefault("github-webhook-secret-file", "")
	viper.SetDefault("github-sync-interval", time.Duration(0))
	viper.SetDefault("github-events-interval", 30*time.Second)
	viper.SetDefault("advertise-notification-path", false)
	viper.SetDefault("push-relay-url", "")

	viper.BindEnv("lease-renewer-interval", "FLOW_LEASE_RENEWER_INTERVAL") //nolint:errcheck
	viper.BindEnv("lease-ttl", "FLOW_LEASE_TTL")                           //nolint:errcheck

	viper.SetConfigName(ConfigFileName)
	viper.SetConfigType(ConfigType)
	viper.AddConfigPath(GlobalPaths.ConfigDir)

	viper.SetEnvPrefix(EnvPrefix)
	viper.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	viper.AutomaticEnv()
}

// LoadConfig reads the config file if present.
func LoadConfig() error {
	if err := viper.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); ok {
			return nil
		}
		return fmt.Errorf("read config: %w", err)
	}
	return nil
}

// BindFlags binds cobra flags to viper.
func BindFlags(flags *pflag.FlagSet) error {
	flagsToBind := []string{"log-level", "log-output"}
	for _, name := range flagsToBind {
		if err := viper.BindPFlag(name, flags.Lookup(name)); err != nil {
			return fmt.Errorf("bind flag %s: %w", name, err)
		}
	}
	return nil
}
