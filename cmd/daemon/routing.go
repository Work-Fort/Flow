// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	allotinfra "github.com/Work-Fort/Flow/internal/infra/allot"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// imageByRuntimeKey maps routed candidates' runtimes to worker images.
const imageByRuntimeKey = "nexus-vm-image-by-runtime"

// routingKeys are the flags of quota-aware worker routing.
var routingKeys = []string{
	"hive-url", "hive-token-file", "hive-client-cert", "hive-client-key", "hive-ca-cert",
	"allot-url", "allot-token-file", "allot-client-cert", "allot-client-key", "allot-ca-cert",
	imageByRuntimeKey,
}

func addRoutingFlags(flags *pflag.FlagSet) {
	flags.String("hive-url", "", "Hive base URL for routing candidates of ephemeral workers (POST /v1/profiles/resolve-candidates); enables quota-aware routing")
	flags.String("hive-token-file", "", "Path to file containing the Hive API key (or set FLOW_HIVE_TOKEN; default: the service token unless Hive mTLS is configured)")
	flags.String("hive-client-cert", "", "Path to TLS client certificate PEM for Hive mTLS")
	flags.String("hive-client-key", "", "Path to TLS client private key PEM for Hive mTLS")
	flags.String("hive-ca-cert", "", "Path to PEM CA bundle for verifying Hive")
	flags.String("allot-url", "", "Allot base URL for quota-aware candidate selection (POST /v1/select); without it workers take Hive's first candidate")
	flags.String("allot-token-file", "", "Path to file containing the Allot API key (or set FLOW_ALLOT_TOKEN)")
	flags.String("allot-client-cert", "", "Path to TLS client certificate PEM for Allot mTLS")
	flags.String("allot-client-key", "", "Path to TLS client private key PEM for Allot mTLS")
	flags.String("allot-ca-cert", "", "Path to PEM CA bundle for verifying Allot")
	flags.String(imageByRuntimeKey, "", "Worker image per routed runtime: comma-separated <runtime>=<image> entries (an instance's runtime.image_by_runtime overrides them; default: --nexus-vm-image)")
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

// parseImageByRuntime parses <runtime>=<image> entries.
func parseImageByRuntime(raw string) (map[string]string, error) {
	out := map[string]string{}
	for _, entry := range splitList(raw) {
		rt, img, ok := strings.Cut(entry, "=")
		rt, img = strings.TrimSpace(rt), strings.TrimSpace(img)
		if !ok || rt == "" || img == "" {
			return nil, fmt.Errorf("--%s: %q is not <runtime>=<image>", imageByRuntimeKey, entry)
		}
		out[rt] = img
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// injectRouting enables quota-aware worker routing when --hive-url is set.
func injectRouting(cfg *flowDaemon.ServerConfig, serviceToken string) error {
	images, err := parseImageByRuntime(viper.GetString(imageByRuntimeKey))
	if err != nil {
		return err
	}
	cfg.WorkerDefaults.ImageByRuntime = images

	hiveCfg, err := serviceClientConfig("hive", serviceToken)
	if err != nil {
		return err
	}
	if hiveCfg.BaseURL == "" {
		return nil
	}
	resolver, err := hiveinfra.NewCandidateClient(hiveCfg)
	if err != nil {
		return fmt.Errorf("init hive candidate client: %w", err)
	}
	routing := &workflow.RoutingDefaults{Resolver: resolver}

	allotCfg, err := serviceClientConfig("allot", "")
	if err != nil {
		return err
	}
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
		"allot_mtls", allotCfg.ClientCert != "", "image_by_runtime", len(images))
	return nil
}
