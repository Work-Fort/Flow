// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/spf13/viper"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/nexusjobs"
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

// injectNexusJobs connects the Nexus job API. Where jobs go, and whose webhook events
// Flow takes, is up to the runtime settings.
func injectNexusJobs(cfg *flowDaemon.ServerConfig, access nexusAccess) error {
	client, err := nexusjobs.New(nexusjobs.Config{Token: access.jobsToken, TokenFile: access.jobsTokenFile, TLS: access.tls, Gate: cfg.NexusRuntime.Gate})
	if err != nil {
		return err
	}
	cfg.Nexus = client
	onNexusSettings(cfg, client.Configure)
	if cfg.NexusHiveProjects, err = nexusHiveProjects(); err != nil {
		return err
	}
	for flow, hive := range cfg.NexusHiveProjects {
		log.Info("operator's hive project for nexus jobs", "project", flow, "hive_project", hive)
	}
	return nil
}
