// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/infra/nexusjobs"
	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
)

// nexusJobsKeys are the flags of the Nexus job integration.
var nexusJobsKeys = []string{
	"nexus-jobs-url", "nexus-jobs-token-file", "nexus-webhook-id", "nexus-webhook-secret-file", "nexus-webhook-tolerance",
}

// readSecret returns the trimmed content of file, or value when file is empty.
func readSecret(file, value, flag string) (string, error) {
	if f := strings.TrimSpace(file); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", fmt.Errorf("read %s %q: %w", flag, f, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return strings.TrimSpace(value), nil
}

// injectNexusJobs connects the Nexus job API (--nexus-jobs-url) and the
// receiver of its webhook events (--nexus-webhook-id and its secret). The
// API key is --nexus-jobs-token-file or FLOW_NEXUS_JOBS_TOKEN, else the
// Nexus runtime's key, else Flow's service token (never under mTLS). The
// webhook secret comes from --nexus-webhook-secret-file or
// FLOW_NEXUS_WEBHOOK_SECRET and is never logged.
func injectNexusJobs(cfg *flowDaemon.ServerConfig, serviceToken string) error {
	baseURL := strings.TrimSpace(viper.GetString("nexus-jobs-url"))
	if baseURL == "" {
		log.Info("nexus jobs disabled (no --nexus-jobs-url)")
		return nil
	}
	tlsCfg := nexus.TLSConfig{
		ClientCertFile: strings.TrimSpace(viper.GetString("nexus-client-cert")),
		ClientKeyFile:  strings.TrimSpace(viper.GetString("nexus-client-key")),
		CACertFile:     strings.TrimSpace(viper.GetString("nexus-ca-cert")),
	}
	jcfg := nexusjobs.Config{BaseURL: baseURL, TLS: tlsCfg}
	switch {
	case strings.TrimSpace(viper.GetString("nexus-jobs-token-file")) != "":
		jcfg.TokenFile = strings.TrimSpace(viper.GetString("nexus-jobs-token-file"))
	case strings.TrimSpace(viper.GetString("nexus-jobs-token")) != "":
		jcfg.Token = strings.TrimSpace(viper.GetString("nexus-jobs-token"))
	case strings.TrimSpace(viper.GetString("nexus-token-file")) != "":
		jcfg.TokenFile = strings.TrimSpace(viper.GetString("nexus-token-file"))
	case strings.TrimSpace(viper.GetString("nexus-token")) != "":
		jcfg.Token = strings.TrimSpace(viper.GetString("nexus-token"))
	case tlsCfg.ClientCertFile == "":
		jcfg.Token = serviceToken
	}
	client, err := nexusjobs.New(jcfg)
	if err != nil {
		return err
	}
	cfg.Nexus = client

	subscription := strings.TrimSpace(viper.GetString("nexus-webhook-id"))
	secret, err := readSecret(viper.GetString("nexus-webhook-secret-file"), viper.GetString("nexus-webhook-secret"), "--nexus-webhook-secret-file")
	if err != nil {
		return err
	}
	switch {
	case subscription == "" && secret == "":
		log.Warn("nexus jobs enabled without webhooks: job results arrive only with flow items sync (set --nexus-webhook-id and --nexus-webhook-secret-file)")
	case subscription == "" || secret == "":
		return errors.New("--nexus-webhook-id and --nexus-webhook-secret-file (or FLOW_NEXUS_WEBHOOK_SECRET) must be set together")
	default:
		v, err := stdwebhook.NewVerifier(secret)
		if err != nil {
			return fmt.Errorf("nexus webhook secret: %w", err)
		}
		v.Tolerance = viper.GetDuration("nexus-webhook-tolerance")
		cfg.NexusWebhook, cfg.NexusSubscriptionID = v, subscription
	}
	log.Info("nexus jobs enabled", "webhook_subscription", subscription, "mtls", tlsCfg.ClientCertFile != "")
	return nil
}
