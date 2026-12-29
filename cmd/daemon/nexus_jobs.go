// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/nexusjobs"
	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
)

// nexusJobsKeys are the flags of the Nexus job integration.
var nexusJobsKeys = []string{
	"nexus-jobs-url", "nexus-hive-projects", "nexus-jobs-token-file", "nexus-webhook-id", "nexus-webhook-secret-file", "nexus-webhook-tolerance",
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

// listValue returns the values of a repeatable flag, each of which may itself
// be a comma-separated list, as may its environment variable.
func listValue(key string) []string {
	var raw []string
	switch v := viper.Get(key).(type) {
	case string: // not GetStringSlice, which splits a string at spaces
		raw = []string{v}
	default:
		raw = viper.GetStringSlice(key)
	}
	var out []string
	for _, r := range raw {
		for _, p := range strings.Split(r, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// nexusSubscriptions reads --nexus-webhook-id and the secret of each
// subscription: its own wh_<id>=<path> entry of --nexus-webhook-secret-file,
// else the shared secret (the entry without an ID, or
// FLOW_NEXUS_WEBHOOK_SECRET). It returns none when neither is set.
func nexusSubscriptions() ([]flowDaemon.NexusSubscription, error) {
	const idFlag, secretFlag = "--nexus-webhook-id", "--nexus-webhook-secret-file"
	var ids []string
	for _, id := range listValue("nexus-webhook-id") {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	sharedFile, own := "", map[string]string{}
	for _, entry := range listValue("nexus-webhook-secret-file") {
		id, file, ok := strings.Cut(entry, "=")
		id, file = strings.TrimSpace(id), strings.TrimSpace(file)
		switch {
		case !ok || !strings.HasPrefix(id, "wh_"):
			if sharedFile != "" {
				return nil, fmt.Errorf("%s: more than one shared secret file; write wh_<id>=<path> for a subscription's own", secretFlag)
			}
			sharedFile = entry
		case file == "":
			return nil, fmt.Errorf("%s: no path for %s", secretFlag, id)
		case own[id] != "":
			return nil, fmt.Errorf("%s: %s is given twice", secretFlag, id)
		case !slices.Contains(ids, id):
			return nil, fmt.Errorf("%s: %s is not in %s", secretFlag, id, idFlag)
		default:
			own[id] = file
		}
	}
	shared, err := readSecret(sharedFile, viper.GetString("nexus-webhook-secret"), secretFlag)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 && shared != "" {
		return nil, fmt.Errorf("%s and %s (or FLOW_NEXUS_WEBHOOK_SECRET) must be set together", idFlag, secretFlag)
	}
	subs := make([]flowDaemon.NexusSubscription, 0, len(ids))
	for _, id := range ids {
		secret := shared
		if file := own[id]; file != "" {
			if secret, err = readSecret(file, "", secretFlag); err != nil {
				return nil, err
			}
		}
		if secret == "" {
			return nil, fmt.Errorf("no webhook secret for %s: %s and %s (or FLOW_NEXUS_WEBHOOK_SECRET) must be set together", id, idFlag, secretFlag)
		}
		v, err := stdwebhook.NewVerifier(secret)
		if err != nil {
			return nil, fmt.Errorf("nexus webhook secret of %s: %w", id, err)
		}
		v.Tolerance = viper.GetDuration("nexus-webhook-tolerance")
		subs = append(subs, flowDaemon.NexusSubscription{ID: id, Verifier: v})
	}
	return subs, nil
}

// nexusJobURLs reads --nexus-jobs-url: first the default Nexus, then
// <url>=<scope> for each project (prj_...) or instance (ins_...) whose jobs may
// go to another one. Instances name these URLs in their configs, and Flow
// submits with its own credentials, so one without a scope is an error, not
// open to every project.
func nexusJobURLs() (base string, brokers []nexusjobs.Broker, err error) {
	const flag = "--nexus-jobs-url"
	for i, entry := range listValue("nexus-jobs-url") {
		u, scope := entry, ""
		if at := strings.LastIndex(entry, "="); at >= 0 {
			u, scope = strings.TrimSpace(entry[:at]), strings.TrimSpace(entry[at+1:])
		}
		switch scoped := u != entry; {
		case i == 0 && scoped:
			return "", nil, fmt.Errorf("%s: the first URL is the default Nexus of every project and can't have a scope: %q", flag, entry)
		case i == 0:
			base = u
		case scope == "":
			return "", nil, fmt.Errorf("%s: %q needs a scope, as only the first URL is open to every project: write <url>=<project or instance ID>", flag, entry)
		default:
			brokers = append(brokers, nexusjobs.Broker{URL: u, Scopes: []string{scope}})
		}
	}
	return base, brokers, nil
}

// nexusHiveProjects reads --nexus-hive-projects.
func nexusHiveProjects() (map[string]string, error) {
	const flag = "--nexus-hive-projects"
	out := map[string]string{}
	for _, entry := range listValue("nexus-hive-projects") {
		flow, hive, _ := strings.Cut(entry, "=")
		flow, hive = strings.TrimSpace(flow), strings.TrimSpace(hive)
		for _, id := range []string{flow, hive} {
			if rest, ok := strings.CutPrefix(id, domain.ProjectIDPrefix); !ok || rest == "" || strings.Contains(rest, "=") {
				return nil, fmt.Errorf("%s: %q: write <Flow project ID>=<Hive project ID>, both prj_...", flag, entry)
			}
		}
		if have, ok := out[flow]; ok && have != hive {
			return nil, fmt.Errorf("%s: %s has two Hive projects", flag, flow)
		}
		out[flow] = hive
	}
	return out, nil
}

// injectNexusJobs connects the Nexus job API (--nexus-jobs-url) and the
// receiver of its webhook events (--nexus-webhook-id and the secrets). The
// first URL is the default one; the others are where the nexus_url of the
// projects and instances they name may send jobs, with the same credentials
// (see nexusJobURLs). The API key is
// --nexus-jobs-token-file or FLOW_NEXUS_JOBS_TOKEN, else the Nexus runtime's
// key, else Flow's service token (never under mTLS). The webhook secrets (see
// nexusSubscriptions) are never logged.
func injectNexusJobs(cfg *flowDaemon.ServerConfig, serviceToken string) error {
	base, brokers, err := nexusJobURLs()
	if err != nil {
		return err
	}
	if base == "" {
		log.Info("nexus jobs disabled (no --nexus-jobs-url)")
		return nil
	}
	tlsCfg := nexus.TLSConfig{
		ClientCertFile: strings.TrimSpace(viper.GetString("nexus-client-cert")),
		ClientKeyFile:  strings.TrimSpace(viper.GetString("nexus-client-key")),
		CACertFile:     strings.TrimSpace(viper.GetString("nexus-ca-cert")),
	}
	// The nodes of the runtime driver: a subscription may live on any of them.
	nodes, _, err := nexus.ResolveCredentials([]string{viper.GetString("nexus-url"), viper.GetString("nexus-urls")}, "", "", viper.GetString("nexus-config-dir"))
	if err != nil {
		return err
	}
	jcfg := nexusjobs.Config{BaseURL: base, Brokers: brokers, NodeURLs: nodes, TLS: tlsCfg}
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
	if cfg.NexusHiveProjects, err = nexusHiveProjects(); err != nil {
		return err
	}
	for flow, hive := range cfg.NexusHiveProjects {
		log.Info("operator's hive project for nexus jobs", "project", flow, "hive_project", hive)
	}

	cfg.NexusSubscriptions, err = nexusSubscriptions()
	if err != nil {
		return err
	}
	ids := make([]string, 0, len(cfg.NexusSubscriptions))
	for _, sub := range cfg.NexusSubscriptions {
		ids = append(ids, sub.ID)
	}
	if len(ids) == 0 {
		log.Warn("nexus jobs enabled without webhooks: job results arrive only with flow items sync (set --nexus-webhook-id and --nexus-webhook-secret-file)")
	}
	log.Info("nexus jobs enabled", "broker_scopes", len(brokers), "webhook_subscriptions", ids, "mtls", tlsCfg.ClientCertFile != "")
	return nil
}
