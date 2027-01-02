// SPDX-License-Identifier: Apache-2.0
package embed

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	flowdaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const (
	defaultAuditRetentionInterval = time.Hour
	// defaultExternalPrefix is that of the daemon's --oidc-extra-issuers.
	defaultExternalPrefix = "tester:"
)

// ModuleConfig is another name for Config.
type ModuleConfig = Config

// Config configures a Module. Only DatabaseDSN is required. Flow reads nothing else: no
// flags, environment variables or config files.
//
// The intervals of the background loops have defaults for 0; a negative one turns
// the loop off.
type Config struct {
	// FortID names the fort in hardware-key ceremonies and for its peers. Without
	// it no ceremony starts and no peer intake is taken.
	FortID string
	// Version is shown in /ui/health and the metrics. Default: "dev".
	Version string
	// DatabaseDSN is a postgres:// URL or the path of a SQLite file. On Postgres,
	// every module needs a database or a schema (search_path) of its own.
	DatabaseDSN string
	// DSN is another name for DatabaseDSN. Set one of them, or both to the same.
	DSN string
	// DataDir, when set, is where BotKeysDir ("bot-keys") and MediaDir ("media") are
	// by default.
	DataDir string
	// PublicURL is the default of WebhookBaseURL. It includes the prefix that the
	// handler is mounted below, if any.
	PublicURL string
	// Logger gets the events of the module's life: start, stop, and what went wrong
	// then. Default: slog.Default(). Flow's other messages go to the default logger
	// of github.com/charmbracelet/log, which the whole process shares. The module
	// changes neither default.
	Logger *slog.Logger

	// OIDCIssuer turns on sign-in with the JWTs of this issuer.
	OIDCIssuer string
	// OIDCJWKSURL has the issuer's keys. Without it they are discovered.
	OIDCJWKSURL string
	// OIDCAudience is the audience that tokens must have. Without it any will do.
	OIDCAudience string
	// OIDCInsecureSkipVerify turns off the check of the TLS certificates of all
	// issuers. Only for development.
	OIDCInsecureSkipVerify bool
	// OIDCClientCAFile is a PEM bundle to check the issuer's TLS certificate with,
	// besides the system's.
	OIDCClientCAFile string
	// ExtraIssuers are trusted for people from outside. They need OIDCIssuer and a
	// policy.
	ExtraIssuers []Issuer
	// ServicePrincipals are names of services, with which no person may sign in.
	// Only these services can act for a person.
	ServicePrincipals []string

	// PolicyFile and PolicyContent are the authorization policy (HuJSON), as a file
	// or inline; set one at most. It is imported once, while the database has none.
	// After that the policy in the database counts.
	PolicyFile    string
	PolicyContent string
	// BootstrapAdmins always have every capability.
	BootstrapAdmins []string
	// RequireAuth demands credentials even if there is no issuer or policy.
	RequireAuth bool
	// RequirePolicy denies everything, except to BootstrapAdmins, while there is no
	// policy. Otherwise everything is allowed then.
	RequirePolicy bool

	// EnableMTLS turns on Module.MTLSHandler, and so does MTLSSANSuffix. With a
	// suffix such as ".agents.example.com", a client certificate needs a DNS name that
	// ends in it, and the label before it is the caller's name. Without one the common
	// name is.
	EnableMTLS    bool
	MTLSSANSuffix string

	// PylonURL is asked, once at the start, for Hive and Sharkfin if their URLs
	// aren't set. Ceremonies need it, and so do imports of published workflows.
	PylonURL    string
	HiveURL     string
	SharkfinURL string
	CombineURL  string
	// ServiceToken is Flow's credential for these services.
	ServiceToken string
	// HTTPTransport, when set, sends all requests to these services, so that they
	// can be handled in the process. It must end a request with its context. It
	// isn't used for OIDC issuers, GitHub, Nexus and outgoing webhooks.
	HTTPTransport http.RoundTripper
	// BotKeysDir is where the keys of bots are kept. Without it and DataDir bots get
	// none.
	BotKeysDir string
	// WebhookBaseURL is the address of the handler for the other services.
	WebhookBaseURL string
	// DefaultNotifyChannel gets the notices that name no channel.
	DefaultNotifyChannel string
	// ProjectChatChannel gets the bot messages of all projects. Flow then creates
	// no channels for projects.
	ProjectChatChannel string
	// GitHubToken is for the GitHub API.
	GitHubToken string

	// MediaDir keeps the attachments of work items. Without it and DataDir there are
	// none.
	MediaDir string
	// MediaSigningSecret signs the URLs of attachments. Without it a secret is
	// created in MediaDir at the first start.
	MediaSigningSecret string
	// AuditSinkFile, when set, also gets every audit event, as a hash chain.
	AuditSinkFile string

	// Nexus runs ephemeral workers and jobs. nil: Flow starts neither.
	Nexus *Nexus
	// WakeController starts sleeping agents through Hive. Like the settings in
	// Nexus, it is stored at the first start on a database and ignored after that:
	// the runtime settings API changes it.
	WakeController bool

	// HealthCheckInterval is how often the database and the services are checked
	// for GET /v1/health.
	HealthCheckInterval time.Duration
	// AuditRetentionInterval is how often old audit events are deleted.
	AuditRetentionInterval time.Duration
	// LeaseRenewerInterval is how often the leases of agents in Hive are renewed,
	// each time for LeaseTTL.
	LeaseRenewerInterval time.Duration
	LeaseTTL             time.Duration
	// GitHubSyncInterval is how often open GitHub pull requests are read. It is
	// also off at 0.
	GitHubSyncInterval time.Duration
	// GitHubEventsInterval is how often Combine's feed of GitHub events is read.
	GitHubEventsInterval time.Duration
	// ScheduleTickInterval is how often due schedules fire.
	ScheduleTickInterval time.Duration
	// RuleScheduleInterval, StaleSweepInterval and ModelIssueInterval are how often
	// the instance rules on schedule, item.stale and hive.model_issue are checked.
	RuleScheduleInterval time.Duration
	StaleSweepInterval   time.Duration
	ModelIssueInterval   time.Duration
	// AdvisoryInterval is how often the security advisories of the catalogs that Pylon
	// approves are read and compared with the imported templates.
	AdvisoryInterval time.Duration
	// WorkerLivenessInterval is how often workers are checked, and
	// TeardownReconcileInterval how often failed removals of them are tried again,
	// which can't be turned off. Both only count with Nexus.
	WorkerLivenessInterval    time.Duration
	TeardownReconcileInterval time.Duration
}

// Issuer is an additional OIDC issuer. The prefixes keep its people apart from
// those of the main issuer.
type Issuer struct {
	URL string
	// JWKSURL has the issuer's keys. Without it they are discovered.
	JWKSURL string
	// Audiences are those that tokens may have; one is required.
	Audiences []string
	// GroupsClaim defaults to "groups".
	GroupsClaim string
	CAFile      string
	// SubjectPrefix and GroupsPrefix default to "tester:"; UsernamePrefix may be
	// empty.
	SubjectPrefix, UsernamePrefix, GroupsPrefix string
}

// Nexus is how Flow runs workers and jobs on Nexus.
type Nexus struct {
	// Token, TokenFile or the client certificate authenticate Flow. TokenFile is
	// read at every request.
	Token, TokenFile              string
	ClientCertFile, ClientKeyFile string
	CAFile                        string

	// The rest is stored at the first start on a database and ignored after that.

	// URLs are the nodes that workers start on.
	URLs []string
	// JobsURL takes the jobs of every project.
	JobsURL      string
	VMImage      string
	Network      string
	WorkerShares []string
	// WorkerTimeout limits a worker's run, in whole seconds. 0 is the default of
	// 2 hours, a negative one is unlimited.
	WorkerTimeout time.Duration
}

// withDefaults returns c, checked and with its defaults.
func (c Config) withDefaults() (Config, error) {
	c.DatabaseDSN, c.DSN = strings.TrimSpace(c.DatabaseDSN), strings.TrimSpace(c.DSN)
	switch {
	case c.DatabaseDSN == "" && c.DSN == "":
		return c, errors.New("DatabaseDSN is required")
	case c.DatabaseDSN == "":
		c.DatabaseDSN = c.DSN
	case c.DSN != "" && c.DSN != c.DatabaseDSN:
		return c, errors.New("DatabaseDSN and DSN are both set, and differ")
	}
	if c.DataDir != "" {
		c.BotKeysDir = cmp.Or(c.BotKeysDir, filepath.Join(c.DataDir, "bot-keys"))
		c.MediaDir = cmp.Or(c.MediaDir, filepath.Join(c.DataDir, "media"))
	}
	c.WebhookBaseURL = cmp.Or(c.WebhookBaseURL, c.PublicURL)
	c.MTLSSANSuffix = strings.TrimSpace(c.MTLSSANSuffix)
	c.EnableMTLS = c.EnableMTLS || c.MTLSSANSuffix != ""
	if c.PolicyFile != "" && c.PolicyContent != "" {
		return c, errors.New("PolicyFile and PolicyContent are both set")
	}
	if c.OIDCIssuer = strings.TrimSpace(c.OIDCIssuer); c.OIDCIssuer == "" {
		if len(c.ExtraIssuers) > 0 {
			return c, errors.New("ExtraIssuers need an OIDCIssuer")
		}
		if c.OIDCJWKSURL != "" || c.OIDCAudience != "" {
			return c, errors.New("OIDCJWKSURL and OIDCAudience need an OIDCIssuer")
		}
	}
	if c.MediaSigningSecret != "" && c.MediaDir == "" {
		return c, errors.New("MediaSigningSecret needs a MediaDir or DataDir")
	}
	if c.LeaseTTL < 0 {
		return c, errors.New("LeaseTTL must not be negative")
	}
	if c.Version == "" {
		c.Version = "dev"
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	for _, i := range []struct {
		interval *time.Duration
		def      time.Duration
	}{
		{&c.HealthCheckInterval, flowdaemon.DefaultHealthCheckInterval},
		{&c.AuditRetentionInterval, defaultAuditRetentionInterval},
		{&c.GitHubEventsInterval, workflow.DefaultGitHubEventsInterval},
		{&c.ScheduleTickInterval, schedules.DefaultTickInterval},
		{&c.RuleScheduleInterval, workflow.DefaultRuleScheduleInterval},
		{&c.StaleSweepInterval, workflow.DefaultStaleSweepInterval},
		{&c.ModelIssueInterval, workflow.DefaultModelIssueInterval},
		{&c.AdvisoryInterval, workflow.DefaultAdvisoryInterval},
		{&c.WorkerLivenessInterval, workflow.DefaultWorkerLivenessInterval},
	} {
		if *i.interval == 0 {
			*i.interval = i.def
		}
	}
	return c, nil
}

// issuers returns the configurations of the main issuer and the additional ones.
func (c Config) issuers() (main flowauth.OIDCConfig, extra []flowauth.OIDCConfig, err error) {
	main = flowauth.OIDCConfig{
		Issuer: c.OIDCIssuer, JWKSURL: c.OIDCJWKSURL, ClientID: c.OIDCAudience,
		CACertPath: c.OIDCClientCAFile, InsecureSkipVerify: c.OIDCInsecureSkipVerify, AgentClaim: "type",
	}
	for _, i := range c.ExtraIssuers {
		url := strings.TrimSpace(i.URL)
		if url == "" {
			return main, nil, errors.New("an extra issuer has no URL")
		}
		// Without one, tokens that the issuer made for any other app would do.
		if strings.TrimSpace(strings.Join(i.Audiences, "")) == "" {
			return main, nil, fmt.Errorf("extra issuer %s needs an audience", url)
		}
		ns := &flowauth.Namespace{SubjectPrefix: i.SubjectPrefix, UsernamePrefix: i.UsernamePrefix, GroupsPrefix: i.GroupsPrefix}
		if ns.SubjectPrefix == "" {
			ns.SubjectPrefix = defaultExternalPrefix
		}
		if ns.GroupsPrefix == "" {
			ns.GroupsPrefix = defaultExternalPrefix
		}
		extra = append(extra, flowauth.OIDCConfig{
			Issuer: url, JWKSURL: i.JWKSURL, Audiences: i.Audiences, GroupsClaim: i.GroupsClaim,
			CACertPath: i.CAFile, InsecureSkipVerify: c.OIDCInsecureSkipVerify, Namespace: ns,
		})
	}
	return main, extra, nil
}
