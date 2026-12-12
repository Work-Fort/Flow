// SPDX-License-Identifier: GPL-2.0-only

//go:build !e2e

package daemon

import (
	"strings"

	"github.com/charmbracelet/log"
	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
)

// injectStubRuntime is a no-op in production builds — the e2e build
// tag overrides this with the env-gated stub injector.
func injectStubRuntime(_ *flowDaemon.ServerConfig) {}

// injectNexusRuntime constructs the Nexus RuntimeDriver when one or more Nexus
// endpoints (or --nexus-config-dir) are configured. When empty, cfg.Runtime
// remains nil and /v1/runtime/_diag/* returns 503 (operator opt-in).
func injectNexusRuntime(cfg *flowDaemon.ServerConfig, serviceToken string) error {
	if cfg.Runtime != nil {
		return nil // already populated
	}

	rawURLs := []string{
		viper.GetString("nexus-url"),
		viper.GetString("nexus-urls"),
	}
	configDir := strings.TrimSpace(viper.GetString("nexus-config-dir"))
	tokenFile := strings.TrimSpace(viper.GetString("nexus-token-file"))
	explicitToken := strings.TrimSpace(viper.GetString("nexus-token"))

	hasExplicitEndpoint := false
	for _, u := range rawURLs {
		if strings.TrimSpace(u) != "" {
			hasExplicitEndpoint = true
			break
		}
	}
	if !hasExplicitEndpoint && configDir == "" {
		log.Info("nexus runtime driver disabled (no --nexus-url or --nexus-urls)")
		return nil
	}

	urls, resolvedToken, err := nexus.ResolveCredentials(rawURLs, explicitToken, tokenFile, configDir)
	if err != nil {
		return err
	}
	if len(urls) == 0 {
		log.Info("nexus runtime driver disabled (no nexus daemon URLs resolved)")
		return nil
	}
	if resolvedToken == "" {
		resolvedToken = serviceToken
	}

	cfg.Runtime = nexus.New(nexus.Config{
		BaseURLs:       urls,
		ServiceToken:   resolvedToken,
		TokenFile:      tokenFile,
		ClientCertFile: strings.TrimSpace(viper.GetString("nexus-client-cert")),
		ClientKeyFile:  strings.TrimSpace(viper.GetString("nexus-client-key")),
		CACertFile:     strings.TrimSpace(viper.GetString("nexus-ca-cert")),
	})
	log.Info("nexus runtime driver enabled", "urls", urls)
	return nil
}
