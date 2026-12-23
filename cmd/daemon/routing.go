// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	"github.com/Work-Fort/Flow/internal/config"
	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	allotinfra "github.com/Work-Fort/Flow/internal/infra/allot"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// imageByRuntimeKey is accepted and ignored: Hive names the image of a runtime.
const imageByRuntimeKey = "nexus-vm-image-by-runtime"

// routingSharesKey replaces --nexus-worker-shares for routed workers.
// It has no viper default: unset and "" (no shares) differ.
const routingSharesKey = "nexus-routing-shares"

// credentialSourceSharesKey maps credential refs to the shares holding them.
const credentialSourceSharesKey = "nexus-credential-source-shares"

// authParentShareKey names the share with one folder per account.
const authParentShareKey = "nexus-auth-parent-share"

var shareNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// routingKeys are the flags of quota-aware worker routing.
var routingKeys = []string{
	"hive-url", "hive-token-file", "hive-client-cert", "hive-client-key", "hive-ca-cert",
	"allot-url", "allot-token-file", "allot-client-cert", "allot-client-key", "allot-ca-cert",
	imageByRuntimeKey, routingSharesKey, credentialSourceSharesKey, authParentShareKey,
}

func addRoutingFlags(flags *pflag.FlagSet) {
	flags.String("hive-url", "", "Hive base URL, addressed directly with the --hive-* credentials for identity and agent APIs, the wake controller and quota-aware worker routing (overrides Pylon discovery of Hive)")
	flags.String("hive-token-file", "", "Path to file containing the Hive API key (or set FLOW_HIVE_TOKEN; default: the service token unless Hive mTLS is configured)")
	flags.String("hive-client-cert", "", "Path to TLS client certificate PEM for Hive mTLS")
	flags.String("hive-client-key", "", "Path to TLS client private key PEM for Hive mTLS")
	flags.String("hive-ca-cert", "", "Path to PEM CA bundle for verifying Hive")
	flags.String("allot-url", "", "Allot base URL for quota-aware candidate selection (POST /v1/select); without it workers take Hive's first candidate; also defaults ALLOT_HUB_URL in worker VM env (overridable via runtime.env)")
	flags.String("allot-token-file", "", "Path to file containing the Allot API key (or set FLOW_ALLOT_TOKEN)")
	flags.String("allot-client-cert", "", "Path to TLS client certificate PEM for Allot mTLS")
	flags.String("allot-client-key", "", "Path to TLS client private key PEM for Allot mTLS")
	flags.String("allot-ca-cert", "", "Path to PEM CA bundle for verifying Allot")
	flags.String(imageByRuntimeKey, "", "Ignored: Hive names the worker image of a routed runtime (hive runtime-images)")
	_ = flags.MarkDeprecated(imageByRuntimeKey, "it has no effect; Hive names the worker image of a routed runtime")
	flags.String(routingSharesKey, "", "Comma-separated Nexus host shares attached to routed workers instead of --nexus-worker-shares, plus the chosen candidate's credential share (an instance's runtime.routing_shares overrides it; set to \"\" for none; default: --nexus-worker-shares)")
	flags.String(credentialSourceSharesKey, "", "Host share holding each routing credential: comma-separated <credential_ref>=<share> entries (an instance's runtime.credential_source_shares overrides them; default: an auth_share candidate's credential_ref)")
	flags.String(authParentShareKey, "", "Nexus host share (with allow_subpaths) that holds one folder per account, e.g. workfort-auth: an auth_share candidate without a credential source share entry gets only <share>/<credential_ref> (empty: the share named like its credential_ref)")
}

// serviceClientConfig reads the --<name>-* flags. fallbackToken is used when
// neither a token nor mTLS is configured.
func serviceClientConfig(name, fallbackToken string) (svcclient.Config, error) {
	cfg := svcclient.Config{
		Name:       name,
		BaseURL:    viperTrimmed(name + "-url"),
		Token:      strings.TrimSpace(viper.GetString(name + "-token")),
		TokenFile:  viperTrimmed(name + "-token-file"),
		ClientCert: viperTrimmed(name + "-client-cert"),
		ClientKey:  viperTrimmed(name + "-client-key"),
		CACert:     viperTrimmed(name + "-ca-cert"),
	}
	if (cfg.ClientCert == "") != (cfg.ClientKey == "") {
		return cfg, fmt.Errorf("--%s-client-cert and --%s-client-key must be set together", name, name)
	}
	if cfg.TokenFile != "" {
		if _, err := os.Stat(cfg.TokenFile); err != nil {
			return cfg, fmt.Errorf("--%s-token-file: %w", name, err)
		}
	}
	if cfg.Token == "" && cfg.TokenFile == "" && cfg.ClientCert == "" {
		cfg.Token = fallbackToken
	}
	return cfg, nil
}

// parsePairs parses comma-separated <key>=<value> entries of flag key; what
// names the parts in errors.
func parsePairs(key, raw, what string) (map[string]string, error) {
	out := map[string]string{}
	for _, entry := range splitList(raw) {
		k, v, ok := strings.Cut(entry, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" || v == "" {
			return nil, fmt.Errorf("--%s: %q is not %s", key, entry, what)
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// parseCredentialSourceShares parses <credential_ref>=<share> entries.
func parseCredentialSourceShares(raw string) (map[string]string, error) {
	return parsePairs(credentialSourceSharesKey, raw, "<credential_ref>=<share>")
}

// routingShares reads --nexus-routing-shares: nil when unset, empty (not nil)
// when set to "".
func routingShares() ([]string, error) {
	if !configured(routingSharesKey) {
		return nil, nil
	}
	raw, ok := viper.Get(routingSharesKey).(string)
	if !ok {
		return nil, fmt.Errorf("%s must be one comma-separated string", routingSharesKey)
	}
	shares := splitList(raw)
	if shares == nil {
		shares = []string{}
	}
	return shares, nil
}

// configured reports whether key is set by flag, config file or environment,
// including an empty FLOW_* variable (which viper.IsSet does not see).
func configured(key string) bool {
	if viper.IsSet(key) {
		return true
	}
	_, ok := os.LookupEnv(config.EnvPrefix + "_" + strings.ToUpper(strings.ReplaceAll(key, "-", "_")))
	return ok
}

// injectHive addresses Hive directly for identity, agent pool and agent
// switches when --hive-url is set (overriding Pylon discovery of Hive).
func injectHive(cfg *flowDaemon.ServerConfig, serviceToken string) error {
	hiveCfg, err := serviceClientConfig("hive", serviceToken)
	if err != nil {
		return err
	}
	if hiveCfg.BaseURL != "" {
		cfg.Hive = hiveCfg
	}
	return nil
}

// allotHubURLEnv is the worker env var Adjutant's allot-push post-turn hook
// reads to report usage to Allot.
const allotHubURLEnv = "ALLOT_HUB_URL"

// defaultAllotHubURL defaults ALLOT_HUB_URL in the worker VM env to the
// daemon's --allot-url unless the daemon worker env already sets it. The map
// is cloned so a caller-shared map is never mutated; instance runtime.env
// still overrides (or clears) it per worker.
func defaultAllotHubURL(cfg *flowDaemon.ServerConfig, allotURL string) {
	if allotURL == "" {
		return
	}
	if _, ok := cfg.WorkerDefaults.Env[allotHubURLEnv]; ok {
		return
	}
	env := maps.Clone(cfg.WorkerDefaults.Env)
	if env == nil {
		env = map[string]string{}
	}
	env[allotHubURLEnv] = strings.TrimRight(allotURL, "/")
	cfg.WorkerDefaults.Env = env
}

// localHiveConfig is how Flow reaches Hive in local mode: at --hive-url (with
// the --hive-* credentials) or else as the seeded peer. BaseURL is empty without
// either.
func localHiveConfig(serviceToken string, stored *domain.LocalSettings) (svcclient.Config, error) {
	cfg, err := serviceClientConfig("hive", serviceToken)
	if err != nil || cfg.BaseURL != "" {
		return cfg, err
	}
	rootURL, key, ok := seededConnection(stored, "hive")
	if !ok {
		return svcclient.Config{}, nil
	}
	return svcclient.Config{Name: "hive", BaseURL: rootURL, Token: key}, nil
}

// injectRouting enables quota-aware worker routing when --hive-url is set, or
// with --local-auth-keeper-dir or --local-login-keeper-dir in local mode.
func injectRouting(cfg *flowDaemon.ServerConfig, serviceToken string, stored *domain.LocalSettings) error {
	if viperTrimmed(imageByRuntimeKey) != "" {
		log.Warn("--" + imageByRuntimeKey + " has no effect any more; Hive names the worker image of a routed runtime")
	}
	credShares, err := parseCredentialSourceShares(viper.GetString(credentialSourceSharesKey))
	if err != nil {
		return err
	}
	cfg.WorkerDefaults.CredentialSourceShares = credShares
	baseShares, err := routingShares()
	if err != nil {
		return err
	}
	cfg.WorkerDefaults.RoutingShares = baseShares
	parent := viperTrimmed(authParentShareKey)
	if parent != "" && !shareNamePattern.MatchString(parent) {
		return fmt.Errorf("--%s: %q is not the name of one share", authParentShareKey, parent)
	}
	cfg.WorkerDefaults.AuthParentShare = parent
	if parent != "" {
		log.Info("accounts are mounted from a parent share", "share", parent)
		if slices.Contains(cfg.WorkerDefaults.Shares, parent) || slices.Contains(baseShares, parent) {
			log.Warn("the parent auth share is never mounted as a whole; remove it from the worker share lists", "share", parent)
		}
	}
	if baseShares != nil || credShares != nil {
		log.Info("routing share defaults", "routing_shares", baseShares, "routing_shares_set", baseShares != nil,
			"credential_source_shares", credShares)
	}

	hiveCfg, err := serviceClientConfig("hive", serviceToken)
	if accounts := viperTrimmed("local-auth-keeper-dir") != "" || viperTrimmed("local-login-keeper-dir") != ""; accounts && viperTrimmed("worker-runtime") == workerRuntimeLocal {
		if hiveCfg, err = localHiveConfig(serviceToken, stored); err == nil && hiveCfg.BaseURL == "" {
			log.Warn("--local-auth-keeper-dir and --local-login-keeper-dir have no effect: there is neither --hive-url nor a seeded Hive to ask for accounts")
		}
	}
	if err != nil {
		return err
	}
	allotCfg, err := serviceClientConfig("allot", "")
	if err != nil {
		return err
	}
	defaultAllotHubURL(cfg, allotCfg.BaseURL)
	if hiveCfg.BaseURL == "" {
		return nil
	}
	resolver, err := hiveinfra.NewCandidateClient(hiveCfg)
	if err != nil {
		return fmt.Errorf("init hive candidate client: %w", err)
	}
	images, err := hiveinfra.NewWithConfig(hiveCfg)
	if err != nil {
		return fmt.Errorf("init hive runtime image client: %w", err)
	}
	teams, err := hiveinfra.NewTeamClient(hiveCfg)
	if err != nil {
		return fmt.Errorf("init hive team client: %w", err)
	}
	routing := &workflow.RoutingDefaults{Resolver: resolver, Images: images, Teams: teams}

	if allotCfg.BaseURL != "" {
		if routing.Selector, err = allotinfra.New(allotCfg); err != nil {
			return fmt.Errorf("init allot client: %w", err)
		}
	}
	cfg.WorkerDefaults.Routing = routing
	if cfg.Workers == nil {
		log.Warn("--hive-url is set but no worker runtime is configured; routing has nothing to route")
	}
	log.Info("quota-aware worker routing enabled", "hive_mtls", hiveCfg.ClientCert != "", "allot", allotCfg.BaseURL != "",
		"allot_mtls", allotCfg.ClientCert != "")
	return nil
}
