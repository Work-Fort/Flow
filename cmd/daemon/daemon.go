// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/log"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/Work-Fort/Flow/cmd/admin"
	"github.com/Work-Fort/Flow/internal/audit"
	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/config"
	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra"
	combineinfra "github.com/Work-Fort/Flow/internal/infra/combine"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	ghinfra "github.com/Work-Fort/Flow/internal/infra/github"
	"github.com/Work-Fort/Flow/internal/infra/runtime/docker"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/liveness"
	"github.com/Work-Fort/Flow/internal/metrics"
	"github.com/Work-Fort/Flow/internal/notifications"
	"github.com/Work-Fort/Flow/internal/peers"
	"github.com/Work-Fort/Flow/internal/scheduler"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// NewCmd returns the daemon cobra command.
func NewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Start the Flow daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			return run()
		},
	}

	flags := cmd.Flags()
	flags.String("bind", "127.0.0.1", "Bind address")
	flags.Int("port", 17200, "Listen port")
	flags.String("db", "", "Database file path or DSN (empty = default location)")
	flags.String("service-token-file", "", "Path to file containing outbound service token (or set FLOW_SERVICE_TOKEN)")
	flags.String("pylon-url", "", "Pylon service registry URL")
	flags.String("pylon-client-cert", "", "Path to TLS client certificate PEM for reading Pylon's ceremony origins over mTLS (default: the service token)")
	flags.String("pylon-client-key", "", "Path to TLS client private key PEM for Pylon mTLS")
	flags.String("pylon-ca-cert", "", "Path to PEM CA bundle for verifying Pylon")
	flags.String("fort-id", "", "ID of this fort in hardware-key ceremonies and for peer intakes; without it no peer intake is taken, and without it and --pylon-url no ceremony can start")
	flags.String("sharkfin-url", "", "Sharkfin base URL for chat notices (overrides Pylon discovery of Sharkfin and, with all other --sharkfin-* flags, a local-mode seed)")
	flags.String("sharkfin-token-file", "", "Path to file containing the Sharkfin API key (or set FLOW_SHARKFIN_TOKEN; default: the service token unless Sharkfin mTLS is configured)")
	flags.String("sharkfin-client-cert", "", "Path to TLS client certificate PEM for Sharkfin mTLS")
	flags.String("sharkfin-client-key", "", "Path to TLS client private key PEM for Sharkfin mTLS")
	flags.String("sharkfin-ca-cert", "", "Path to PEM CA bundle for verifying Sharkfin")
	flags.Duration("worker-liveness-interval", workflow.DefaultWorkerLivenessInterval, "How often to check that ephemeral workers are still alive (0 disables the periodic sweep and the heartbeats that keep quiet workers from being reaped as idle)")
	flags.Duration("hold-confirm-window", workflow.DefaultHoldConfirmWindow, "How long a runner has to confirm a hold quiesced before Flow marks it partial")
	flags.Duration("hold-stop-poll", workflow.DefaultHoldStopPoll, "First delay of the Nexus VM read that ends the wait for a VM stop after a paused_unconfirmed hold release (backs off to 2m)")
	flags.Duration("worker-spawn-grace", workflow.DefaultWorkerSpawnGrace, "How long after a spawn the liveness sweep leaves a worker alone, unless it is a local worker that exited")
	flags.Duration("worker-stop-grace", domain.DefaultWorkerSaveGrace, "How long a worker may take to push its unpushed work to wip/<item> and end after an operator's stop or restart, before it is killed (1m to 5m; any other removal allows 10s)")
	flags.String("webhook-base-url", "", "Flow's externally reachable base URL for webhook callbacks")
	flags.String("nexus-url", "", "Nexus daemon REST URL (default unified port :8377; enables RuntimeDriver)."+onlySeeds)
	flags.String("nexus-urls", "", "Comma-separated Nexus daemon REST URLs for placement affinity and failover."+onlySeeds)
	flags.String("nexus-token-file", "", "Path to file containing Nexus nxk_ token (or set FLOW_NEXUS_TOKEN)")
	flags.String("nexus-config-dir", "", "Path to .nexus directory containing config.yaml and identities/. Its servers are only read like --nexus-urls, and only without that flag")
	flags.String("nexus-client-cert", "", "Path to TLS client certificate PEM for Nexus mTLS")
	flags.String("nexus-client-key", "", "Path to TLS client private key PEM for Nexus mTLS")
	flags.String("nexus-ca-cert", "", "Path to PEM CA bundle for verifying Nexus servers")
	flags.String("nexus-vm-image", "localhost/adjutant-acp-dev:v0.9.0", "OCI image for Nexus VMs Flow starts (agent runtimes and ephemeral work-item workers)."+onlySeeds)
	flags.String("nexus-worker-shares", "workfort-auth-claude", "Comma-separated Nexus host-share names attached to ephemeral worker VMs, unless the instance's runtime config lists its own (read-only or writable is set on the share in Nexus)."+onlySeeds)
	flags.String(workerResourcesKey, "", "Deprecated: use 'flow worker-resources'. Comma-separated share:<name>=<project ID> and drive:<name>=<project ID> entries, imported once, at the first start with a Nexus runtime: an entry goes to the project's instances whose config names it, and stays without an owner otherwise")
	flags.Duration("nexus-teardown-reconcile-interval", workflow.DefaultTeardownReconcileInterval, "How often to retry outstanding ephemeral worker teardowns")
	flags.String("nexus-network", "", "Nexus virtual network (ID or name) for ephemeral worker VMs (empty uses the default bridge)."+onlySeeds)
	flags.Int("nexus-vm-cores", 0, "CPU cores for ephemeral worker VMs (0 uses the Nexus default)")
	flags.Int("nexus-vm-memory-gib", 0, "Memory in GiB for ephemeral worker VMs (0 uses the Nexus default)")
	flags.String("nexus-vm-root-size", "", "Root filesystem size limit for ephemeral worker VMs, e.g. 10G (empty uses the Nexus default)")
	flags.Int("nexus-vm-idle-timeout-sec", 0, "Reap a worker VM this many seconds after its last start, exec, heartbeat or new log output (0 uses the Nexus default). Flow sends a heartbeat every 5 minutes while the worker is needed, so use a longer value")
	flags.Int(workerTimeoutKey, int(domain.DefaultWorkerTimeoutSeconds), "How many seconds a run of a worker may take, unless its instance sets max_duration_sec (0 is unlimited)."+onlySeeds)

	// Worker runtime selection and the local Docker/Podman runtime (admin keys via *-file or FLOW_LOCAL_*_ADMIN_KEY env only)
	flags.StringSlice("nexus-jobs-url", nil, "Nexus job API (scheduler) base URLs, repeated or comma-separated; enables \"nexus\" submit_job hooks and worker jobs. The first is the default, open to every project. Each other one is <url>=<scope>, repeated per scope: the ID of a project (prj_...) or instance (ins_...) whose job_profiles and hooks may send jobs there with nexus_url."+onlySeeds)
	flags.StringSlice("nexus-hive-projects", nil, "The Hive project of each Flow project that no provisioning run made, <Flow project ID>=<Hive project ID>, repeated or comma-separated. Nexus jobs are submitted for the Hive project, which decides who may read them; without one, a project's jobs are refused")
	flags.String("nexus-jobs-token-file", "", "Path to the Nexus API key Flow submits jobs with, needing build:submit (or set FLOW_NEXUS_JOBS_TOKEN; default: the --nexus-token-file key)")
	flags.StringSlice("nexus-webhook-id", nil, "Flow's Nexus webhook subscription IDs (wh_...), one per Nexus node, repeated or comma-separated; owned by Flow's Nexus identity, as Flow asks each for a replay at start."+onlySeeds)
	flags.StringSlice("nexus-webhook-secret-file", nil, "Path to the whsec_ secret shared by the Nexus webhook subscriptions (or set FLOW_NEXUS_WEBHOOK_SECRET); wh_<id>=<path> gives one subscription its own. Repeated or comma-separated")
	flags.Duration("nexus-webhook-tolerance", stdwebhook.DefaultTolerance, "How far a Nexus webhook-timestamp may be from Flow's clock")
	flags.Duration("nexus-device-retry-delay", workflow.DefaultNexusDeviceRetryDelay, "First wait before Flow submits again a Nexus job whose remote device is leased (409); it doubles after each busy answer, up to 5m")
	flags.String("worker-runtime", "", "Ephemeral worker runtime: nexus (also if empty), whose servers are in the runtime settings, or local (Docker/Podman)")
	flags.String("seed-file", config.DefaultSeedFile, "Local-mode seed (workfort.local-seed/v1), imported on the first start with --worker-runtime=local")
	flags.String("local-engine-socket", docker.DefaultSocketPath, "Docker/Podman Engine API Unix socket for --worker-runtime=local")
	flags.String("local-network", docker.DefaultNetwork, "Container network local workers join")
	flags.String("local-worker-image", "", "OCI image of adjutant-acp for local workers (an instance's runtime config may override it)")
	flags.String("local-native-worker-image", "", "OCI image of adjutant-native, for local workers with an account from Hive or an agent provider that has an API key (an instance's runtime config may override it)")
	flags.String("local-openai-worker-image", "", "Deprecated: use --local-native-worker-image. Fallback image of local workers whose agent provider has an API key")
	flags.String("local-tools-volume", docker.DefaultToolsVolume, "Volume with agent tool binaries, mounted read-only into local workers (empty disables it)")
	flags.String("local-tools-mount", docker.DefaultToolsMount, "Where --local-tools-volume is mounted in local workers")
	flags.Int("local-max-workers", docker.DefaultMaxWorkers, "Maximum number of concurrently running local workers")
	flags.Int("local-worker-cores", docker.DefaultCores, "CPU cores per local worker")
	flags.Int("local-worker-memory-gib", docker.DefaultMemoryGiB, "Memory in GiB per local worker")
	flags.String("local-model-credentials-file", "", "File with model credentials to copy into every local worker (re-read at each spawn). Replaces the agent providers set up with flow providers")
	flags.String("local-login-keeper-dir", "", "Folder of the login keeper on the engine's host (not a path inside Flow's container), used only for Claude, Antigravity and Copilot accounts from Hive; --local-auth-keeper-dir is for all others. Each works without the other, and the two must be separate folders, neither inside the other. Each worker gets only its own account's subfolder, read-only, and runs the image of --local-worker-image (empty: no such accounts)")
	flags.String("local-auth-keeper-dir", "", "Folder of the account keeper on the engine's host (not a path inside Flow's container). With it, local workers and agents run on the accounts that Hive allows for them, and each gets only its own account's subfolder, read-only (empty: only Flow's own agent providers)")
	flags.String("local-model-credentials-path", docker.DefaultModelCredentialsPath, "Where the model credentials are placed in local workers (below /run/workfort)")
	flags.String("local-flow-url", "", "Flow base URL given to local workers as FLOW_URL")
	flags.String("local-flow-key-scopes", "", "Comma-separated policy groups for the Flow key minted per local worker (required with --worker-runtime=local unless a seed was imported, then default local-worker)")
	for _, svc := range localKeyServices {
		env := strings.ToUpper(svc.name)
		flags.String("local-"+svc.name+"-url", "", fmt.Sprintf("%s base URL, used to mint per-worker keys and given to local workers as %s_URL", svc.name, env))
		flags.String("local-"+svc.name+"-admin-key-file", "", fmt.Sprintf("Path to the %s admin key that mints per-worker keys (or set FLOW_LOCAL_%s_ADMIN_KEY)", svc.name, env))
		flags.String("local-"+svc.name+"-key-scopes", "", fmt.Sprintf("Comma-separated scopes for the %s key minted per local worker (required with an admin key)", svc.name))
	}

	flags.Duration("health-check-interval", flowDaemon.DefaultHealthCheckInterval, "How often to check the database, Sharkfin and the worker runtime for /v1/health")
	flags.String("metrics-listen", "", "Address to serve Prometheus metrics on at GET /metrics, such as 0.0.0.0:17209: plain HTTP without sign-in, for an internal network (empty: off)")

	flags.String("bot-keys-dir", "", "Directory for per-bot scoped key files (default: <state-dir>/bot-keys)")

	// OIDC flags
	flags.String("oidc-issuer", "", "OIDC issuer URL (enables Bearer JWT validation)")
	flags.String("oidc-jwks-url", "", "Explicit JWKS URL; skips OIDC discovery against --oidc-issuer (iss is still enforced)")
	flags.String("oidc-client-id", "", "Primary OIDC audience / client ID")
	flags.String("oidc-audiences", "", "Comma-separated extra allowed OIDC audiences")
	flags.String("oidc-refs-audiences", "", "Comma-separated OIDC audiences accepted only for POST /v1/refs")
	flags.String("oidc-groups-claim", "groups", "OIDC JWT claim name for groups")
	flags.String("oidc-ca-cert", "", "Path to PEM CA bundle for OIDC discovery/JWKS requests")
	flags.String("oidc-agent-claim", "type", "Claim in --oidc-issuer tokens that marks the caller as an agent or service (value agent, service or bot); without it nobody can sign in under an agent's or service's name")
	flags.String("oidc-extra-issuers", "", "JSON list of additional trusted issuers for outside people, kept apart from internal users by name prefixes (config file: a YAML list); needs an authorization policy")
	flags.String("service-principals", "", "Comma-separated service names no person may sign in with (agents are read from Hive's directory); only these services can hold, release or set up projects for a person")
	flags.String("jwks-cache-file", "", "Path to disk-cached OIDC discovery & JWKS file")

	// Policy flags
	flags.String("policy-file", "", "Path to a HuJSON authorization policy file that is imported once, while the database has no policy; ignored afterwards")
	flags.Bool("require-policy", false, "Deny everything except to bootstrap admins while no policy is active, instead of allowing everything (or set FLOW_REQUIRE_POLICY)")
	flags.String("bootstrap-admin", "", "Comma-separated principals that always hold every capability (env FLOW_BOOTSTRAP_ADMIN)")

	// Dedicated mTLS listener flags
	flags.String("mtls-addr", "", "Dedicated mTLS listen address (e.g. :17443)")
	flags.String("mtls-cert", "", "Path to server TLS certificate PEM for mTLS listener")
	flags.String("mtls-key", "", "Path to server TLS private key PEM for mTLS listener")
	flags.String("mtls-client-ca", "", "Path to client CA bundle PEM for mTLS listener")
	flags.String("mtls-san-suffix", "", "Expected DNS SAN suffix on agent/service client certs")

	// Audit retention and WORM sink flags (credentials via env, --audit-s3-credentials-file, or YAML only)
	flags.Duration("audit-retention-interval", time.Hour, "Periodic audit retention pruning interval (0 disables)")
	flags.String("audit-sink-file", "", "Path to append-only hash-chained JSONL audit log")
	flags.String("audit-s3-endpoint", "", "Generic S3-compatible Object Lock endpoint URL")
	flags.String("audit-s3-bucket", "", "S3 bucket name for immutable audit objects")
	flags.String("audit-s3-prefix", "flow-audit/", "Object key prefix inside the audit S3 bucket")
	flags.String("audit-s3-region", "us-east-1", "S3 signing region")
	flags.String("audit-s3-lock-mode", "GOVERNANCE", "S3 Object Lock retention mode: GOVERNANCE or COMPLIANCE")
	flags.Int("audit-s3-retain-days", 30, "S3 Object Lock retention duration in days")
	flags.String("audit-s3-ca-cert", "", "Path to PEM CA bundle for S3 Object Lock HTTPS endpoint")
	flags.String("audit-s3-credentials-file", "", "Path to YAML/JSON file containing S3 access_key and secret_key")

	// Forge adapter & GitHub PR reconciler flags (tokens/secrets via *-file or FLOW_* env only)
	flags.String("combine-url", "", "Combine daemon base URL for GitForge/upstream branch publish (with all other --combine-* flags, overrides a local-mode seed)")
	flags.String("combine-token-file", "", "Path to Combine Bearer token file (or set FLOW_COMBINE_TOKEN)")
	flags.String("combine-client-cert", "", "Path to client TLS certificate PEM for Combine mTLS")
	flags.String("combine-client-key", "", "Path to client TLS private key PEM for Combine mTLS")
	flags.String("combine-ca-cert", "", "Path to PEM CA bundle for Combine HTTPS")
	flags.String("github-api-url", ghinfra.DefaultAPIBaseURL, "GitHub REST API base URL")
	flags.String("github-token-file", "", "Path to GitHub Bearer token file (or set FLOW_GITHUB_TOKEN)")
	flags.StringSlice("github-org-token-file", nil, "Per-owner GitHub token file as Owner=/path (repeatable or comma-separated; re-read per request; overrides --github-token-file for that owner)")
	flags.String("github-ca-cert", "", "Path to PEM CA bundle for GitHub Enterprise HTTPS")
	flags.String("github-webhook-secret-file", "", "Path to GitHub webhook HMAC-SHA256 secret file (or set FLOW_GITHUB_WEBHOOK_SECRET)")
	flags.Duration("github-sync-interval", 0, "Periodic polling interval for open GitHub PR reconciliation (0 disables)")
	flags.Bool("advertise-notification-path", false, "Advertise the notification stream (GET /v1/notifications/subscribe) as notification_path in /ui/health, so Scope subscribes to it; the stream is served either way (or set FLOW_ADVERTISE_NOTIFICATION_PATH)."+onlySeeds)
	flags.String("push-relay-url", "", "Origin (https) of the push relay that wakes mobile devices, such as https://push.example.com; empty turns the relay off (or set FLOW_PUSH_RELAY_URL)")
	addScheduleFlags(flags)
	addWebhookFlags(flags)
	addMediaFlags(flags)
	addRoutingFlags(flags)
	addAutoSwitchFlags(flags)
	addWakeFlags(flags)
	flags.Duration("rule-schedule-interval", workflow.DefaultRuleScheduleInterval, "How often to check instance rules with on: schedule (0 disables them)")
	flags.Duration("stale-sweep-interval", workflow.DefaultStaleSweepInterval, "How often to check instance rules with on: item.stale (0 disables them)")
	flags.Duration("model-issue-interval", workflow.DefaultModelIssueInterval, "How often to read Hive's model issues for instance rules with on: hive.model_issue, while an active instance has one (0 disables them)")
	flags.Duration("advisory-interval", workflow.DefaultAdvisoryInterval, "How often to read the security advisories of the catalogs that Pylon approves and compare them with the imported templates (0 disables it)")
	flags.Duration("github-events-interval", workflow.DefaultGitHubEventsInterval, "How often to read Combine's upstream event feed for instances with \"events\": true in their github config (0 disables)")

	bindKeys := []string{
		"bind", "port", "db", "service-token-file",
		"webhook-base-url", "health-check-interval", "metrics-listen",
		"pylon-client-cert", "pylon-client-key", "pylon-ca-cert", "fort-id",
		"sharkfin-url", "sharkfin-token-file", "sharkfin-client-cert", "sharkfin-client-key", "sharkfin-ca-cert",
		"worker-liveness-interval", "worker-spawn-grace", "worker-stop-grace", "hold-confirm-window", "hold-stop-poll",
		"nexus-url", "nexus-urls", "nexus-token-file", "nexus-config-dir",
		"nexus-client-cert", "nexus-client-key", "nexus-ca-cert",
		"nexus-vm-image", "nexus-worker-shares", workerResourcesKey,
		"nexus-teardown-reconcile-interval", "nexus-device-retry-delay", "nexus-network", "nexus-vm-cores", "nexus-vm-memory-gib", "nexus-vm-root-size",
		"nexus-vm-idle-timeout-sec", workerTimeoutKey,
		"worker-runtime", "seed-file", "local-engine-socket", "local-network", "local-worker-image", "local-native-worker-image", "local-openai-worker-image", "local-tools-volume", "local-tools-mount",
		"local-max-workers", "local-worker-cores", "local-worker-memory-gib",
		"local-model-credentials-file", "local-model-credentials-path", "local-auth-keeper-dir", "local-login-keeper-dir", "local-flow-url", "local-flow-key-scopes",
		"oidc-issuer", "oidc-jwks-url", "oidc-client-id", "oidc-audiences", "oidc-refs-audiences", "oidc-groups-claim", "oidc-ca-cert", "oidc-agent-claim", "oidc-extra-issuers", "service-principals", "jwks-cache-file",
		"policy-file", "bootstrap-admin", "require-policy",
		"mtls-addr", "mtls-cert", "mtls-key", "mtls-client-ca", "mtls-san-suffix",
		"audit-retention-interval", "audit-sink-file",
		"audit-s3-endpoint", "audit-s3-bucket", "audit-s3-prefix", "audit-s3-region",
		"audit-s3-lock-mode", "audit-s3-retain-days", "audit-s3-ca-cert", "audit-s3-credentials-file",
		"combine-url", "combine-token-file", "combine-client-cert", "combine-client-key", "combine-ca-cert",
		"github-api-url", "github-token-file", "github-org-token-file", "github-ca-cert", "github-webhook-secret-file", "github-sync-interval",
		"github-events-interval", "rule-schedule-interval", "stale-sweep-interval", "model-issue-interval", "advisory-interval", "advertise-notification-path", "push-relay-url",
	}
	bindKeys = append(bindKeys, nexusJobsKeys...)
	bindKeys = append(bindKeys, scheduleKeys...)
	bindKeys = append(bindKeys, webhookKeys...)
	bindKeys = append(bindKeys, mediaKeys...)
	bindKeys = append(bindKeys, routingKeys...)
	bindKeys = append(bindKeys, wakeKeys...)
	bindKeys = append(bindKeys, autoSwitchKeys...)
	for _, svc := range localKeyServices {
		prefix := "local-" + svc.name
		bindKeys = append(bindKeys, prefix+"-url", prefix+"-admin-key-file", prefix+"-key-scopes")
	}
	for _, k := range bindKeys {
		viper.BindPFlag(k, flags.Lookup(k)) //nolint:errcheck
	}
	viper.BindPFlag("pylon.url", flags.Lookup("pylon-url"))       //nolint:errcheck
	viper.BindPFlag("bot.keys-dir", flags.Lookup("bot-keys-dir")) //nolint:errcheck

	return cmd
}

func resolveServiceToken() (string, error) {
	if f := strings.TrimSpace(viper.GetString("service-token-file")); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", fmt.Errorf("read service-token-file %q: %w", f, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return strings.TrimSpace(viper.GetString("service-token")), nil
}

// seededNotifyChannel gets the notices that name no channel, and the project
// bot messages, when the Sharkfin connection comes from the seed. A new install has no other channel, and Flow
// may not create any there.
const seededNotifyChannel = "general"

// resolveSharkfinConfig builds the direct Sharkfin chat config from the
// --sharkfin-* flags or, without --sharkfin-url, from the seed; a zero BaseURL
// leaves Sharkfin to Pylon discovery. With flags, the API key comes from
// --sharkfin-token-file or FLOW_SHARKFIN_TOKEN; otherwise Flow's service token
// is reused, but never forwarded under mTLS.
func resolveSharkfinConfig(serviceToken string, stored *domain.LocalSettings) (sharkfininfra.Config, error) {
	if rootURL, key, ok := seededConnection(stored, "sharkfin"); ok {
		return sharkfininfra.Config{BaseURL: rootURL, APIKey: key}, nil
	}
	cfg := sharkfininfra.Config{
		BaseURL:        strings.TrimSpace(viper.GetString("sharkfin-url")),
		ClientCertFile: strings.TrimSpace(viper.GetString("sharkfin-client-cert")),
		ClientKeyFile:  strings.TrimSpace(viper.GetString("sharkfin-client-key")),
		CACertFile:     strings.TrimSpace(viper.GetString("sharkfin-ca-cert")),
	}
	if cfg.BaseURL == "" {
		return sharkfininfra.Config{}, nil
	}
	if (cfg.ClientCertFile == "") != (cfg.ClientKeyFile == "") {
		return sharkfininfra.Config{}, errors.New("--sharkfin-client-cert and --sharkfin-client-key must be set together")
	}
	token := strings.TrimSpace(viper.GetString("sharkfin-token"))
	if f := strings.TrimSpace(viper.GetString("sharkfin-token-file")); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return sharkfininfra.Config{}, fmt.Errorf("read sharkfin-token-file %q: %w", f, err)
		}
		token = strings.TrimSpace(string(b))
	}
	if token == "" && cfg.ClientCertFile == "" {
		token = serviceToken
	}
	cfg.APIKey = token
	return cfg, nil
}

// splitList splits a comma-separated value, dropping empty entries.
func splitList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

const workerResourcesKey = "worker-resource-projects"

// workerResources reads the deprecated --worker-resource-projects; nil means
// that it is not set.
func workerResources() (domain.WorkerResourceProjects, error) {
	// GetString would turn a YAML list into "", which means not set.
	raw, ok := viper.Get(workerResourcesKey).(string)
	if !ok {
		return nil, fmt.Errorf("%s must be one comma-separated string", workerResourcesKey)
	}
	r, err := domain.ParseWorkerResourceProjects(raw)
	if err != nil {
		return nil, fmt.Errorf("--%s: %w", workerResourcesKey, err)
	}
	return r, nil
}

// combineConnection returns how Combine is reached: the --combine-* flags or,
// without --combine-url, the seed.
func combineConnection(stored *domain.LocalSettings) combineinfra.Config {
	if rootURL, key, ok := seededConnection(stored, "combine"); ok {
		return combineinfra.Config{BaseURL: rootURL, Token: key}
	}
	return combineinfra.Config{
		BaseURL:    viperTrimmed("combine-url"),
		Token:      strings.TrimSpace(viper.GetString("combine-token")),
		TokenFile:  strings.TrimSpace(viper.GetString("combine-token-file")),
		ClientCert: strings.TrimSpace(viper.GetString("combine-client-cert")),
		ClientKey:  strings.TrimSpace(viper.GetString("combine-client-key")),
		CACert:     strings.TrimSpace(viper.GetString("combine-ca-cert")),
	}
}

// combineAPI is combineConnection for the calls that set up projects.
func combineAPI(stored *domain.LocalSettings) svcclient.Config {
	c := combineConnection(stored)
	return svcclient.Config{BaseURL: c.BaseURL, Token: c.Token, TokenFile: c.TokenFile, ClientCert: c.ClientCert, ClientKey: c.ClientKey, CACert: c.CACert}
}

// buildForgeRegistry connects Combine from the --combine-* flags or, without
// --combine-url, from the seed, and GitHub from its flags. In local mode GitHub is
// reached with the network settings in store; Combine never is.
func buildForgeRegistry(store domain.AgentNetworkStore, stored *domain.LocalSettings) (*domain.ForgeRegistry, error) {
	reg := domain.NewForgeRegistry()

	combineCfg := combineConnection(stored)
	if combineCfg.BaseURL != "" {
		ad, err := combineinfra.New(combineCfg)
		if err != nil {
			return nil, fmt.Errorf("init combine adapter: %w", err)
		}
		reg.Register(ad)
	}

	ghToken := strings.TrimSpace(viper.GetString("github-token"))
	ghTokenFile := strings.TrimSpace(viper.GetString("github-token-file"))
	ghAPI := strings.TrimSpace(viper.GetString("github-api-url"))
	ghSync := viper.GetDuration("github-sync-interval")
	ghOrgTokens, err := ghinfra.ParseOrgTokenFiles(viper.GetStringSlice("github-org-token-file"))
	if err != nil {
		return nil, err
	}
	if ghToken != "" || ghTokenFile != "" || len(ghOrgTokens) > 0 || ghSync > 0 || (ghAPI != "" && ghAPI != ghinfra.DefaultAPIBaseURL) {
		ghCfg := ghinfra.Config{
			APIBaseURL:    ghAPI,
			Token:         ghToken,
			TokenFile:     ghTokenFile,
			OrgTokenFiles: ghOrgTokens,
			CACert:        strings.TrimSpace(viper.GetString("github-ca-cert")),
		}
		if localMode() {
			ghCfg.Network = store.GetAgentNetwork
		}
		ad, err := ghinfra.New(ghCfg)
		if err != nil {
			return nil, fmt.Errorf("init github adapter: %w", err)
		}
		reg.Register(ad)
	}

	return reg, nil
}

func run() error {
	bind := viper.GetString("bind")
	port := viper.GetInt("port")
	db := viper.GetString("db")
	pylonURL := viper.GetString("pylon.url")
	pylonCfg := svcclient.Config{Name: "pylon", ClientCert: viperTrimmed("pylon-client-cert"), ClientKey: viperTrimmed("pylon-client-key"), CACert: viperTrimmed("pylon-ca-cert")}
	if (pylonCfg.ClientCert == "") != (pylonCfg.ClientKey == "") {
		return errors.New("--pylon-client-cert and --pylon-client-key must be set together")
	}
	hiveSvcName := viper.GetString("pylon.services.hive")
	sharkfinSvcName := viper.GetString("pylon.services.sharkfin")
	webhookBaseURL := viper.GetString("webhook-base-url")
	botKeysDir := viper.GetString("bot.keys-dir")

	policyFile := strings.TrimSpace(viper.GetString("policy-file"))
	mtlsAddr := strings.TrimSpace(viper.GetString("mtls-addr"))
	mtlsCert := strings.TrimSpace(viper.GetString("mtls-cert"))
	mtlsKey := strings.TrimSpace(viper.GetString("mtls-key"))
	mtlsClientCA := strings.TrimSpace(viper.GetString("mtls-client-ca"))
	mtlsSANSuffix := strings.TrimSpace(viper.GetString("mtls-san-suffix"))

	serviceToken, err := resolveServiceToken()
	if err != nil {
		return err
	}

	health := flowDaemon.NewHealthService()
	healthInterval := viper.GetDuration("health-check-interval")
	if healthInterval <= 0 {
		return errors.New("--health-check-interval must be positive")
	}

	dsn := db
	if dsn == "" {
		dsn = filepath.Join(config.GlobalPaths.StateDir, "flow.db")
	}

	store, err := infra.Open(dsn)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer store.Close()

	activeStore, auditSink, err := initAuditSink(store)
	if err != nil {
		return fmt.Errorf("init audit sink: %w", err)
	}
	if auditSink != nil {
		defer auditSink.Close()
	}
	// Every writer of work items (the server, the reconcilers) shares one
	// notification stream.
	activeStore = notifications.WrapStore(activeStore)

	if err := importLocalSeed(context.Background(), activeStore); err != nil {
		return err
	}
	localSettings, err := storedLocalSettings(context.Background(), activeStore)
	if err != nil {
		return err
	}

	if err := admin.SeedVocabularies(context.Background(), activeStore); err != nil {
		return fmt.Errorf("seed vocabularies: %w", err)
	}
	if err := workflow.SeedBuiltinTemplates(context.Background(), activeStore); err != nil {
		return fmt.Errorf("seed builtin templates: %w", err)
	}

	if botKeysDir == "" {
		botKeysDir = filepath.Join(config.GlobalPaths.StateDir, "bot-keys")
	}
	flowDaemon.SweepOrphanBotKeyFiles(context.Background(), botKeysDir, activeStore)

	health.RegisterDatabaseCheck(activeStore)
	loops := liveness.New()
	health.WatchLoops(loops)
	recorder := metrics.New(metrics.Config{Version: config.BuildVersion, Store: activeStore, Loops: loops})

	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	oidcCfg := resolveOIDCConfig(localSettings)
	extraIssuers, err := resolveExtraIssuers(viper.Get(extraIssuersKey), oidcCfg)
	if err != nil {
		return err
	}
	var oidcValidator flowauth.Validator
	var externalNamespaces []flowauth.Namespace
	externalIssuers := map[string]flowauth.Namespace{}
	mainIssuer := ""
	if oidcCfg.Issuer != "" {
		oidcCfg.Loops = loops
		prov, err := flowauth.NewOIDCProvider(rootCtx, oidcCfg)
		if err != nil {
			return fmt.Errorf("init oidc provider: %w", err)
		}
		defer prov.Close()
		oidcValidator, mainIssuer = prov, prov.Issuer()
		if len(extraIssuers) > 0 {
			providers := []*flowauth.OIDCProvider{prov}
			for _, cfg := range extraIssuers {
				extra, err := flowauth.NewOIDCProvider(rootCtx, cfg)
				if err != nil {
					return fmt.Errorf("init additional oidc provider: %w", err)
				}
				defer extra.Close()
				providers = append(providers, extra)
				externalNamespaces = append(externalNamespaces, *cfg.Namespace)
				externalIssuers[extra.Issuer()] = *cfg.Namespace
				log.Info("additional sign-in issuer trusted", "issuer", cfg.Issuer, "subject_prefix", cfg.Namespace.SubjectPrefix,
					"username_prefix", cfg.Namespace.UsernamePrefix, "groups_prefix", cfg.Namespace.GroupsPrefix)
			}
			if oidcValidator, err = flowauth.NewMultiIssuer(providers...); err != nil {
				return err
			}
		}
	}

	policyManager, err := loadPolicy(rootCtx, activeStore, policyFile, strings.Split(viper.GetString("bootstrap-admin"), ","))
	if err != nil {
		return err
	}
	if err := requireLocalPolicy(policyManager.Current() != nil); err != nil {
		return err
	}
	if len(extraIssuers) > 0 && policyManager.Current() == nil {
		return fmt.Errorf("refusing to start: --%s needs an authorization policy; without one every signed-in caller has full access (set --bootstrap-admin or --policy-file)", extraIssuersKey)
	}

	var mtlsCfg *flowauth.MTLSConfig
	if mtlsAddr != "" {
		if mtlsCert == "" || mtlsKey == "" || mtlsClientCA == "" {
			return errors.New("--mtls-addr requires --mtls-cert, --mtls-key, and --mtls-client-ca")
		}
		mtlsCfg = &flowauth.MTLSConfig{
			Addr:         mtlsAddr,
			CertFile:     mtlsCert,
			KeyFile:      mtlsKey,
			ClientCAFile: mtlsClientCA,
			SANSuffix:    mtlsSANSuffix,
		}
	}

	forges, err := buildForgeRegistry(activeStore, localSettings)
	if err != nil {
		return err
	}

	serverCfg := flowDaemon.ServerConfig{
		Bind:          bind,
		Port:          port,
		Version:       config.BuildVersion,
		OIDCValidator: oidcValidator,
		Evaluators:    evaluators.New(),

		OIDCIssuer:         mainIssuer,
		ExternalNamespaces: externalNamespaces,
		ExternalIssuers:    externalIssuers,
		ServicePrincipals:  splitList(viper.GetString("service-principals")),

		MTLSConfig:              mtlsCfg,
		Policy:                  policyManager,
		RequirePolicy:           viper.GetBool("require-policy"),
		FortID:                  viperTrimmed("fort-id"),
		WebhookBaseURL:          webhookBaseURL,
		Health:                  health,
		Store:                   activeStore,
		AuditArchive:            auditSink != nil,
		Metrics:                 recorder,
		Loops:                   loops,
		BotKeysDir:              botKeysDir,
		Forges:                  forges,
		GitHubWebhookSecret:     strings.TrimSpace(viper.GetString("github-webhook-secret")),
		GitHubWebhookSecretFile: strings.TrimSpace(viper.GetString("github-webhook-secret-file")),

		RuntimeSeed:       runtimeSeed,
		WorkerTimeoutSeed: workerTimeoutSeed,
	}
	if serverCfg.Push, err = pushConfig(activeStore, viperTrimmed("push-relay-url")); err != nil {
		return err
	}
	access, err := resolveNexusAccess(serviceToken)
	if err != nil {
		return err
	}
	if err := injectNexusSettings(&serverCfg, access); err != nil {
		return err
	}
	if err := injectNexusJobs(&serverCfg, access); err != nil {
		return err
	}
	if err := injectSchedules(&serverCfg); err != nil {
		return err
	}
	if err := injectWebhooks(&serverCfg, store, activeStore); err != nil {
		return err
	}
	if err := injectMedia(&serverCfg); err != nil {
		return err
	}
	injectStubRuntime(&serverCfg)
	if err := injectWorkerRuntime(&serverCfg, access, localSettings); err != nil {
		return err
	}
	services := peers.Config{
		ServiceToken: serviceToken,
		PylonURL:     pylonURL, Pylon: pylonCfg, PylonHive: hiveSvcName, PylonSharkfin: sharkfinSvcName,
		Combine: combineAPI(localSettings),
	}
	if services.Hive, err = serviceClientConfig("hive", serviceToken); err != nil {
		return err
	}
	if err := injectRouting(&serverCfg, serviceToken, localSettings); err != nil {
		return err
	}
	injectAutoSwitch(&serverCfg, serviceToken)
	if services.WakeViaPylon, err = injectWakeController(&serverCfg, serviceToken, localSettings); err != nil {
		return err
	}

	serverCfg.BackgroundCtx = rootCtx
	serverCfg.TeardownReconcileInterval = viper.GetDuration("nexus-teardown-reconcile-interval")
	serverCfg.NexusDeviceRetryDelay = viper.GetDuration("nexus-device-retry-delay")
	serverCfg.WorkerLivenessInterval = viper.GetDuration("worker-liveness-interval")
	serverCfg.GitHubEventsInterval = viper.GetDuration("github-events-interval")
	serverCfg.RuleScheduleInterval = viper.GetDuration("rule-schedule-interval")
	serverCfg.StaleSweepInterval = viper.GetDuration("stale-sweep-interval")
	serverCfg.ModelIssueInterval = viper.GetDuration("model-issue-interval")
	serverCfg.AdvisoryInterval = viper.GetDuration("advisory-interval")
	drains := &flowDaemon.Drains{}
	serverCfg.Drains = drains
	serverCfg.WorkerSpawnGrace = viper.GetDuration("worker-spawn-grace")
	serverCfg.WorkerSaveGrace = viper.GetDuration("worker-stop-grace")
	if err := domain.ValidateWorkerSaveGrace(serverCfg.WorkerSaveGrace); err != nil {
		return fmt.Errorf("--worker-stop-grace: %w", err)
	}
	serverCfg.HoldConfirmWindow = viper.GetDuration("hold-confirm-window")
	serverCfg.HoldStopPoll = viper.GetDuration("hold-stop-poll")
	if services.Sharkfin, err = resolveSharkfinConfig(serviceToken, localSettings); err != nil {
		return err
	}
	if _, _, ok := seededConnection(localSettings, "sharkfin"); ok {
		serverCfg.DefaultNotifyChannel = seededNotifyChannel
		serverCfg.ProjectChatChannel = seededNotifyChannel
	}
	// Listen first: a bad address must fail the start, not go unnoticed.
	var metricsLn net.Listener
	if addr := viperTrimmed("metrics-listen"); addr != "" {
		if metricsLn, err = net.Listen("tcp", addr); err != nil {
			return fmt.Errorf("--metrics-listen: %w", err)
		}
		defer metricsLn.Close()
	}
	if err := services.Connect(&serverCfg); err != nil {
		return err
	}
	mainSrv, mtlsSrv, sched, err := flowDaemon.NewServers(serverCfg)
	if err != nil {
		return err
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	hupCh := make(chan os.Signal, 1)
	signal.Notify(hupCh, syscall.SIGHUP)
	defer signal.Stop(hupCh)

	errCh := make(chan error, 3)
	go func() {
		if err := flowDaemon.ListenAndServe(mainSrv); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	if mtlsSrv != nil {
		go func() {
			if err := flowDaemon.ListenAndServeTLS(mtlsSrv); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

	var metricsSrv *http.Server
	if metricsLn != nil {
		metricsSrv = recorder.Server()
		fmt.Printf("Flow metrics listening on %s\n", metricsLn.Addr())
		go func() {
			if err := metricsSrv.Serve(metricsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

	go health.StartPeriodic(rootCtx, healthInterval)

	if retentionInterval := viper.GetDuration("audit-retention-interval"); retentionInterval > 0 {
		pruner := audit.NewRetentionPruner(audit.RetentionConfig{
			Projects: activeStore,
			Audit:    activeStore,
			Interval: retentionInterval,
			Loops:    loops,
		})
		go pruner.Run(rootCtx)
		log.Info("audit retention pruner started", "interval", retentionInterval)
	} else {
		loops.Add(liveness.AuditRetention, 0, 0)
	}

	if sched != nil {
		renewer := scheduler.NewLeaseRenewer(scheduler.RenewerConfig{
			Scheduler: sched,
			Hive:      sched.HiveClient(),
			Interval:  viper.GetDuration("lease-renewer-interval"),
			LeaseTTL:  viper.GetDuration("lease-ttl"),
			Loops:     loops,
		})
		go renewer.Run(rootCtx)
		log.Info("lease renewer started")
	}

	if syncInterval := viper.GetDuration("github-sync-interval"); syncInterval > 0 {
		reconciler := flowDaemon.NewGitHubReconciler(
			activeStore,
			workflow.New(activeStore, nil, serverCfg.Evaluators).WithForges(forges).WithWorkers(serverCfg.Workers, serverCfg.WorkerDefaults).WithNexusLive(serverCfg.NexusRuntime.Live).WithMetrics(recorder),
			syncInterval,
		).WithLoops(loops)
		go reconciler.Run(rootCtx)
		log.Info("github pr reconciler started", "interval", syncInterval)
	} else {
		loops.Add(liveness.GitHubSync, 0, 0)
	}

	for {
		select {
		case <-hupCh:
			if rErr := policyManager.Refresh(rootCtx); rErr != nil {
				log.Warn("SIGHUP policy reload failed; keeping previous policy", "err", rErr)
			} else {
				log.Info("policy reloaded via SIGHUP")
			}
		case sig := <-sigCh:
			log.Info("received signal, shutting down", "signal", sig)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := mainSrv.Shutdown(ctx); err != nil {
				log.Error("http shutdown", "err", err)
			}
			if mtlsSrv != nil {
				if err := mtlsSrv.Shutdown(ctx); err != nil {
					log.Error("mtls shutdown", "err", err)
				}
			}
			if metricsSrv != nil {
				_ = metricsSrv.Close()
			}
			// Let running rule runs finish: one cut off is never retried.
			if !drains.Wait(ctx) {
				log.Warn("shutdown: background work (rule runs) did not finish in time")
			}
			return nil
		case err := <-errCh:
			return fmt.Errorf("server error: %w", err)
		}
	}
}
