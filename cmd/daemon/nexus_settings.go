// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
	"github.com/Work-Fort/Flow/internal/nexustrust"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
	"github.com/Work-Fort/Flow/internal/workflow"
	"github.com/spf13/viper"
)

// splitCSV splits a comma-separated flag into trimmed, non-empty values.
func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// nexusAccess is how Flow authenticates to Nexus: for workers, and for jobs and
// webhook replays. Which servers get that is up to the approvals in the database.
type nexusAccess struct {
	tls nexus.TLSConfig
	// workerToken is sent when workerTokenFile is empty or can't be read.
	workerToken, workerTokenFile string
	jobsToken, jobsTokenFile     string
	uses                         domain.NexusCredentials
}

// resolveNexusAccess reads the flags and files of the credentials. The key for jobs
// is --nexus-jobs-token-file or FLOW_NEXUS_JOBS_TOKEN, else the one for workers from
// --nexus-token-file or FLOW_NEXUS_TOKEN, else Flow's service token (never under
// mTLS). A file that is named but empty never makes Flow send something else.
func resolveNexusAccess(serviceToken string) (nexusAccess, error) {
	a := nexusAccess{
		tls:             nexus.TLSConfig{ClientCertFile: viperTrimmed("nexus-client-cert"), ClientKeyFile: viperTrimmed("nexus-client-key"), CACertFile: viperTrimmed("nexus-ca-cert")},
		workerTokenFile: viperTrimmed("nexus-token-file"),
	}
	mtls := a.tls.ClientCertFile != ""
	_, key, err := nexus.ResolveCredentials(nil, viperTrimmed("nexus-token"), a.workerTokenFile, viperTrimmed("nexus-config-dir"))
	if err != nil {
		return a, err
	}
	var workers, jobs []domain.NexusCredential
	switch {
	case key != "" || a.workerTokenFile != "":
		a.workerToken, workers = key, append(workers, domain.NexusCredentialWorkerKey)
	default:
		if a.workerToken = nexus.ResolveBearer("", serviceToken, mtls); a.workerToken != "" {
			workers = append(workers, domain.NexusCredentialServiceToken)
		}
	}
	switch {
	case viperTrimmed("nexus-jobs-token-file") != "":
		a.jobsTokenFile, jobs = viperTrimmed("nexus-jobs-token-file"), append(jobs, domain.NexusCredentialJobsKey)
	case viperTrimmed("nexus-jobs-token") != "":
		a.jobsToken, jobs = viperTrimmed("nexus-jobs-token"), append(jobs, domain.NexusCredentialJobsKey)
	case a.workerTokenFile != "":
		a.jobsTokenFile, jobs = a.workerTokenFile, append(jobs, domain.NexusCredentialWorkerKey)
	case viperTrimmed("nexus-token") != "":
		a.jobsToken, jobs = viperTrimmed("nexus-token"), append(jobs, domain.NexusCredentialWorkerKey)
	default:
		if a.jobsToken = nexus.ResolveBearer("", serviceToken, mtls); a.jobsToken != "" {
			jobs = append(jobs, domain.NexusCredentialServiceToken)
		}
	}
	if mtls {
		workers, jobs = append(workers, domain.NexusCredentialClientCertificate), append(jobs, domain.NexusCredentialClientCertificate)
	}
	a.uses = domain.NexusCredentials{domain.NexusPurposeWorkers: workers, domain.NexusPurposeJobs: jobs, domain.NexusPurposeReplay: jobs}
	return a, nil
}

// injectNexusSettings prepares cfg for the Nexus clients, which add themselves with
// onNexusSettings.
func injectNexusSettings(cfg *flowDaemon.ServerConfig, access nexusAccess) error {
	secrets, err := nexusWebhookSecrets()
	if err != nil {
		return err
	}
	gate := nexustrust.New(access.uses)
	cfg.NexusRuntime = &flowDaemon.NexusRuntime{
		Gate: gate, Live: workflow.NewNexusLive(gate), Seed: nexusSeed, Verifier: secrets.verifier, Configure: func(domain.NexusSettings) {},
	}
	return nil
}

// onNexusSettings calls f with the settings now in effect, at every change.
func onNexusSettings(cfg *flowDaemon.ServerConfig, f func(domain.NexusSettings)) {
	before := cfg.NexusRuntime.Configure
	cfg.NexusRuntime.Configure = func(s domain.NexusSettings) {
		before(s)
		f(s)
	}
}

// nexusSeed reads the runtime settings for Nexus from the flags and the environment.
// Its errors never have a URL, which may have a password in it.
func nexusSeed() (domain.NexusSettings, error) {
	s := domain.NexusSettings{
		VMImage: viperTrimmed("nexus-vm-image"), Network: viperTrimmed("nexus-network"),
		WorkerShares: unique(splitCSV(viper.GetString("nexus-worker-shares"))), WebhookSubscriptions: unique(listValue("nexus-webhook-id")),
	}
	// The nodes of an explicit --nexus-config-dir count if no flag names one.
	nodes, _, err := nexus.ResolveCredentials([]string{viper.GetString("nexus-url"), viper.GetString("nexus-urls")}, "", "", viperTrimmed("nexus-config-dir"))
	if err != nil {
		return s, err
	}
	for i, u := range nodes {
		c, ok := domain.CanonicalNexusURL(u)
		if !ok {
			return s, fmt.Errorf("--nexus-url, --nexus-urls or the config in --nexus-config-dir: server %d is not an http or https origin (scheme, host and optional port only)", i+1)
		}
		s.URLs = append(s.URLs, c)
	}
	s.URLs = unique(s.URLs)
	if s.DefaultJobsURL, s.ScopedJobsURLs, err = nexusJobURLs(); err != nil {
		return s, err
	}
	overrideNexusSeed(&s)
	if s, err = s.Canonical(); err != nil {
		return s, fmt.Errorf("the --nexus-* flags: %w", err)
	}
	return s, nil
}

// unique returns list without its repeated values.
func unique(list []string) []string {
	var out []string
	for _, v := range list {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// nexusJobURLs reads --nexus-jobs-url: first the default Nexus, then
// <url>=<scope> for each project (prj_...) or instance (ins_...) whose jobs may
// go to another one. Instances name these URLs in their configs, and Flow
// submits with its own credentials, so one without a scope is an error, not
// open to every project.
func nexusJobURLs() (base string, scoped []domain.NexusJobDestination, err error) {
	const flag = "--nexus-jobs-url"
	for i, entry := range listValue("nexus-jobs-url") {
		u, scope, hasScope := entry, "", false
		if at := strings.LastIndex(entry, "="); at >= 0 {
			u, scope, hasScope = strings.TrimSpace(entry[:at]), strings.TrimSpace(entry[at+1:]), true
		}
		switch {
		case i == 0 && hasScope:
			return "", nil, fmt.Errorf("%s: the first URL is the default Nexus of every project and can't have a scope", flag)
		case i > 0 && scope == "":
			return "", nil, fmt.Errorf("%s: value %d needs a scope, as only the first URL is open to every project: write <url>=<project or instance ID>", flag, i+1)
		}
		// Older versions took a slash at the end, also more than one.
		c, ok := domain.CanonicalNexusURL(strings.TrimRight(u, "/"))
		if !ok {
			return "", nil, fmt.Errorf("%s: value %d is not an http or https origin (scheme, host and optional port only)", flag, i+1)
		}
		if i == 0 {
			base = c
			continue
		}
		at := slices.IndexFunc(scoped, func(d domain.NexusJobDestination) bool { return d.URL == c })
		if at < 0 {
			at, scoped = len(scoped), append(scoped, domain.NexusJobDestination{URL: c})
		}
		scoped[at].Scopes = unique(append(scoped[at].Scopes, scope))
	}
	return base, scoped, nil
}

// webhookSecrets says where the secrets of the webhook subscriptions are.
type webhookSecrets struct {
	sharedFile, shared string
	own                map[string]string // files by subscription ID
}

// nexusWebhookSecrets reads --nexus-webhook-secret-file, without the files: a
// wh_<id>=<path> entry is the secret of that subscription, and the entry without an
// ID, or else FLOW_NEXUS_WEBHOOK_SECRET, that of all others. The subscriptions
// themselves are runtime settings.
func nexusWebhookSecrets() (webhookSecrets, error) {
	const flag = "--nexus-webhook-secret-file"
	s := webhookSecrets{shared: viperTrimmed("nexus-webhook-secret"), own: map[string]string{}}
	for _, entry := range listValue("nexus-webhook-secret-file") {
		id, file, ok := strings.Cut(entry, "=")
		id, file = strings.TrimSpace(id), strings.TrimSpace(file)
		switch {
		case !ok || !strings.HasPrefix(id, "wh_"):
			if s.sharedFile != "" {
				return s, fmt.Errorf("%s: more than one shared secret file; write wh_<id>=<path> for a subscription's own", flag)
			}
			s.sharedFile = entry
		case file == "":
			return s, fmt.Errorf("%s: no path for %s", flag, id)
		case s.own[id] != "":
			return s, fmt.Errorf("%s: %s is given twice", flag, id)
		default:
			s.own[id] = file
		}
	}
	return s, nil
}

// verifier reads the secret of a subscription now.
func (s webhookSecrets) verifier(id string) (*stdwebhook.Verifier, error) {
	file := s.own[id]
	if file == "" {
		file = s.sharedFile
	}
	secret, err := readSecret(file, s.shared, "--nexus-webhook-secret-file")
	if err != nil {
		return nil, err
	}
	if secret == "" {
		return nil, errors.New("no webhook secret")
	}
	v, err := stdwebhook.NewVerifier(secret)
	if err != nil {
		return nil, fmt.Errorf("nexus webhook secret of %s: %w", id, err)
	}
	v.Tolerance = viper.GetDuration("nexus-webhook-tolerance")
	return v, nil
}
