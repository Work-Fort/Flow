// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"google.golang.org/protobuf/proto"
)

const runtimeSettingsPath = "/v1/settings/runtime"

// autoSwitchModes are the modes as the CLI writes them.
var autoSwitchModes = map[string]flowv1.AutoSwitchMode{
	"off":     flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_OFF,
	"dry-run": flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_DRY_RUN,
	"on":      flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_ON,
}

func newSettingsCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{Use: "settings", Short: "Show and change Flow's settings"}
	opts.bindPersistentFlags(cmd)
	runtime := &cobra.Command{Use: "runtime", Short: "Settings that change while Flow runs, without a restart"}
	runtime.AddCommand(newSettingsRuntimeGetCmd(opts), newSettingsRuntimeSetCmd(opts))
	cmd.AddCommand(runtime, newSettingsNexusOriginsCmd(opts))
	return cmd
}

// doRuntimeSettings sends a request (nil: GET) and returns the answer with its
// raw form.
func doRuntimeSettings(c *cobra.Command, opts *cliOptions, req *flowv1.PatchRuntimeSettingsRequest) (*flowv1.GetRuntimeSettingsResponse, []byte, error) {
	var out flowv1.GetRuntimeSettingsResponse
	var body proto.Message
	if req != nil {
		body = req
	}
	raw, err := doSettings(c, opts, runtimeSettingsPath, body, &out)
	return &out, raw, err
}

// doSettings sends body (nil: GET) to path, reads the answer into out and returns
// its raw form.
func doSettings(c *cobra.Command, opts *cliOptions, path string, body, out proto.Message) ([]byte, error) {
	client, err := opts.apiClient(c)
	if err != nil {
		return nil, err
	}
	method, in := http.MethodGet, any(nil)
	if body != nil {
		raw, err := wire.Marshal(body)
		if err != nil {
			return nil, err
		}
		method, in = http.MethodPatch, json.RawMessage(raw)
	}
	raw, err := client.DoJSON(c.Context(), method, path, in, nil)
	if err != nil {
		return nil, err
	}
	if err := wire.Unmarshal(raw, out); err != nil {
		return nil, fmt.Errorf("decode the settings: %w", err)
	}
	return raw, nil
}

func printRuntimeSettings(w io.Writer, s *flowv1.GetRuntimeSettingsResponse) error {
	mode := "unknown"
	for name, m := range autoSwitchModes {
		if m == s.GetSettings().GetAutoSwitch() {
			mode = name
		}
	}
	effect := "yes"
	if s.GetAppliedRevision() != s.GetSavedRevision() {
		effect = "no: " + cmp.Or(s.GetApplyError(), "not applied yet")
	}
	tw := newTabWriter(w)
	timeout := "not available" // in an older Flow
	if v := s.GetSettings().WorkerTimeoutSeconds; v != nil {
		timeout = formatWorkerTimeout(*v)
	}
	_, _ = fmt.Fprintf(tw, "Worker timeout\t%s\nAuto switch\t%s\nWake controller\t%s\nAdvertise notification path\t%s\n",
		timeout, mode, onOff(s.GetSettings().GetWakeController()), onOff(s.GetSettings().GetAdvertiseNotificationPath()))
	n := s.GetSettings()
	var scoped, subs []string
	for _, d := range n.GetScopedNexusJobsUrls() {
		scoped = append(scoped, d.GetUrl()+"="+strings.Join(d.GetScopes(), ","))
	}
	for _, w := range n.GetNexusWebhookSubscriptions() {
		subs = append(subs, w.GetSubscriptionId())
	}
	for _, row := range [][2]string{
		{"Nexus VM image", n.GetNexusVmImage()}, {"Nexus network", n.GetNexusNetwork()}, {"Nexus worker shares", strings.Join(n.GetNexusWorkerShares(), ", ")},
		{"Nexus nodes", strings.Join(n.GetNexusUrls(), ", ")}, {"Default Nexus for jobs", n.GetDefaultNexusJobsUrl()},
		{"Scoped Nexus for jobs", strings.Join(scoped, " ")}, {"Nexus webhook subscriptions", strings.Join(subs, ", ")},
	} {
		_, _ = fmt.Fprintf(tw, "%s\t%s\n", row[0], cmp.Or(row[1], "-"))
	}
	_, _ = fmt.Fprintf(tw, "Revision\t%d\nIn effect\t%s\nChanged\t%s by %s\n", s.GetSavedRevision(), effect,
		s.GetUpdatedAt().AsTime().Format(time.RFC3339), cmp.Or(s.GetUpdatedBy(), "the startup flags"))
	return tw.Flush()
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func newSettingsRuntimeGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get",
		Short: "Show the runtime settings and whether they are in effect (settings:read)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			s, raw, err := doRuntimeSettings(c, opts, nil)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return printRuntimeSettings(c.OutOrStdout(), s)
		},
	}
}

func newSettingsRuntimeSetCmd(opts *cliOptions) *cobra.Command {
	var mode, timeout string
	var wake, advertise bool
	var expected uint64
	var nexus nexusFlags
	cmd := &cobra.Command{
		Use:   "set",
		Short: "Change runtime settings; those without a flag stay as they are (settings:read and settings:write)",
		Long: "Change runtime settings; those without a flag stay as they are.\n" +
			"The command fails if the change was saved but is not in effect, and says why.\n\n" +
			"--auto-switch=dry-run only reports the switches it would make, but instance rules with on: allot.pool_reset still fire.\n\n" +
			"The flags for Nexus replace the whole value, and an empty value clears it: --nexus-urls=\"\". " +
			"A server has to be approved first: see flow settings nexus-origins.",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			req := &flowv1.PatchRuntimeSettingsRequest{}
			f := c.Flags()
			if f.Changed("auto-switch") {
				m, ok := autoSwitchModes[strings.TrimSpace(mode)]
				if !ok {
					return fmt.Errorf("--auto-switch: %q is not off, dry-run or on", mode)
				}
				req.AutoSwitch = m.Enum()
			}
			if f.Changed("wake-controller") {
				req.WakeController = proto.Bool(wake)
			}
			if f.Changed("worker-timeout") {
				seconds, err := parseWorkerTimeout(timeout)
				if err != nil {
					return fmt.Errorf("--worker-timeout: %w", err)
				}
				req.WorkerTimeoutSeconds = proto.Uint32(seconds)
			}
			if f.Changed("advertise-notification-path") {
				req.AdvertiseNotificationPath = proto.Bool(advertise)
			}
			if err := nexus.apply(f, req); err != nil {
				return err
			}
			if proto.Equal(req, &flowv1.PatchRuntimeSettingsRequest{}) {
				return errors.New("nothing to set; see --help for the settings")
			}
			if req.ExpectedRevision = expected; !f.Changed("expected-revision") {
				cur, _, err := doRuntimeSettings(c, opts, nil)
				if err != nil {
					return err
				}
				req.ExpectedRevision = cur.GetSavedRevision()
			}
			s, raw, err := doRuntimeSettings(c, opts, req)
			if err != nil {
				return err
			}
			if opts.JSON {
				err = writeJSONBytes(c.OutOrStdout(), raw)
			} else {
				err = printRuntimeSettings(c.OutOrStdout(), s)
			}
			if err != nil {
				return err
			}
			if req.GetAutoSwitch() == flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_DRY_RUN {
				_, _ = fmt.Fprintln(c.ErrOrStderr(), "Note: in dry-run, instance rules with on: allot.pool_reset still fire.")
			}
			if s.GetAppliedRevision() != s.GetSavedRevision() {
				return fmt.Errorf("the change is saved, but not in effect: %s", cmp.Or(s.GetApplyError(), "not applied yet"))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&mode, "auto-switch", "", "Switch agents between model accounts: off, dry-run (pool_reset rules still fire) or on")
	cmd.Flags().StringVar(&timeout, "worker-timeout", "", "How long a run of a new worker may take, unless its instance says otherwise: a duration such as 2h or 90m, or unlimited (also 0)")
	cmd.Flags().BoolVar(&wake, "wake-controller", false, "Start sleeping agents that have a wake waiting")
	cmd.Flags().BoolVar(&advertise, "advertise-notification-path", false, "Name the notification stream in /ui/health, so that Scope subscribes to it")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Fail unless this is the saved revision (default: the one read just before)")
	nexus.bind(cmd.Flags())
	return cmd
}

// nexusFlags are the flags for the settings of Nexus.
type nexusFlags struct {
	image, network, jobsURL string
	shares, urls, subs      []string
	scoped                  []string
}

func (n *nexusFlags) bind(f *pflag.FlagSet) {
	f.StringVar(&n.image, "nexus-vm-image", "", "VM image of new workers")
	f.StringVar(&n.network, "nexus-network", "", "Network of new workers")
	f.StringSliceVar(&n.shares, "nexus-worker-shares", nil, "Shares of new workers, comma-separated")
	f.StringSliceVar(&n.urls, "nexus-urls", nil, "Nexus nodes for workers, comma-separated")
	f.StringVar(&n.jobsURL, "default-nexus-jobs-url", "", "Nexus that takes jobs of every project")
	f.StringArrayVar(&n.scoped, "scoped-nexus-jobs-url", nil, "Nexus for jobs of some projects or instances only: URL=prj_...,ins_... (repeat for more)")
	f.StringSliceVar(&n.subs, "nexus-webhook-subscriptions", nil, "Webhook subscriptions at Nexus, comma-separated IDs; their secrets stay in the startup flags")
}

// apply puts the flags that are set in req.
func (n *nexusFlags) apply(f *pflag.FlagSet, req *flowv1.PatchRuntimeSettingsRequest) error {
	for name, v := range map[string]struct {
		from string
		to   **string
	}{
		"nexus-vm-image": {n.image, &req.NexusVmImage}, "nexus-network": {n.network, &req.NexusNetwork},
		"default-nexus-jobs-url": {n.jobsURL, &req.DefaultNexusJobsUrl},
	} {
		if f.Changed(name) {
			*v.to = proto.String(strings.TrimSpace(v.from))
		}
	}
	if f.Changed("nexus-worker-shares") {
		req.NexusWorkerShares = &flowv1.NexusWorkerSharesPatch{Shares: trimmed(n.shares)}
	}
	if f.Changed("nexus-urls") {
		req.NexusUrls = &flowv1.NexusWorkerNodesPatch{Urls: trimmed(n.urls)}
	}
	if f.Changed("nexus-webhook-subscriptions") {
		req.NexusWebhookSubscriptions = &flowv1.NexusWebhookSubscriptionsPatch{}
		for _, id := range trimmed(n.subs) {
			req.NexusWebhookSubscriptions.Subscriptions = append(req.NexusWebhookSubscriptions.Subscriptions, &flowv1.NexusWebhookSubscription{SubscriptionId: id})
		}
	}
	if f.Changed("scoped-nexus-jobs-url") {
		req.ScopedNexusJobsUrls = &flowv1.NexusJobDestinationsPatch{}
		for _, v := range trimmed(n.scoped) {
			url, scopes, ok := strings.Cut(v, "=")
			ids := trimmed(strings.Split(scopes, ","))
			if !ok || len(ids) == 0 {
				return errors.New("--scoped-nexus-jobs-url: not URL=SCOPE,...") // the value could hold a secret
			}
			req.ScopedNexusJobsUrls.Destinations = append(req.ScopedNexusJobsUrls.Destinations, &flowv1.NexusJobDestination{Url: strings.TrimSpace(url), Scopes: ids})
		}
	}
	return nil
}

// trimmed returns the values of list without spaces around them and without empty
// ones.
func trimmed(list []string) []string {
	var out []string
	for _, v := range list {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

const nexusOriginsPath = "/v1/settings/nexus-origins"

// nexusCredentials and nexusPurposes are the names that the CLI uses.
var (
	nexusCredentials = map[string]flowv1.NexusCredential{
		"none":               flowv1.NexusCredential_NEXUS_CREDENTIAL_NONE,
		"worker-key":         flowv1.NexusCredential_NEXUS_CREDENTIAL_WORKER_KEY,
		"jobs-key":           flowv1.NexusCredential_NEXUS_CREDENTIAL_JOBS_KEY,
		"service-token":      flowv1.NexusCredential_NEXUS_CREDENTIAL_SERVICE_TOKEN,
		"client-certificate": flowv1.NexusCredential_NEXUS_CREDENTIAL_CLIENT_CERTIFICATE,
	}
	nexusPurposes = map[string]flowv1.NexusPurpose{
		"workers":        flowv1.NexusPurpose_NEXUS_PURPOSE_WORKERS,
		"jobs":           flowv1.NexusPurpose_NEXUS_PURPOSE_JOBS,
		"webhook-replay": flowv1.NexusPurpose_NEXUS_PURPOSE_WEBHOOK_REPLAY,
	}
)

// nexusPurpose returns the purpose with the CLI's name. "replays" is short for
// webhook-replay.
func nexusPurpose(name string) (flowv1.NexusPurpose, bool) {
	if name = strings.TrimSpace(name); name == "replays" {
		name = "webhook-replay"
	}
	p, ok := nexusPurposes[name]
	return p, ok
}

// nameOf returns the CLI's name of v, or "unknown".
func nameOf[V comparable](names map[string]V, v V) string {
	for name, have := range names {
		if have == v {
			return name
		}
	}
	return "unknown"
}

func newSettingsNexusOriginsCmd(opts *cliOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "nexus-origins", Short: "The Nexus servers that Flow may send its credentials to"}
	cmd.AddCommand(&cobra.Command{
		Use:     "get",
		Aliases: []string{"list"},
		Short:   "Show the approved servers and what is blocked (settings:read or policy:operate)",
		Args:    cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			var out flowv1.GetTrustedNexusOriginsResponse
			raw, err := doSettings(c, opts, nexusOriginsPath, nil, &out)
			if err != nil {
				return err
			}
			return printNexusOrigins(c.OutOrStdout(), opts, &out, raw)
		},
	},
		newSettingsNexusOriginsChangeCmd(opts, "approve", "Approve a server for a purpose and the credentials for it (policy:operate)",
			func(r *flowv1.PatchTrustedNexusOriginsRequest, l []*flowv1.TrustedNexusOrigin) { r.Add = l }),
		newSettingsNexusOriginsChangeCmd(opts, "revoke", "Take an approval back at once; workers and jobs at the server are blocked, not moved (policy:operate)",
			func(r *flowv1.PatchTrustedNexusOriginsRequest, l []*flowv1.TrustedNexusOrigin) { r.Remove = l }))
	return cmd
}

func newSettingsNexusOriginsChangeCmd(opts *cliOptions, use, short string, put func(*flowv1.PatchTrustedNexusOriginsRequest, []*flowv1.TrustedNexusOrigin)) *cobra.Command {
	var purpose string
	var credentials []string
	var expected uint64
	cmd := &cobra.Command{
		Use:   use + " <server-url>",
		Short: short,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return errors.New("name one Nexus server as the argument; --url is the address of Flow")
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			p, ok := nexusPurpose(purpose)
			if !ok {
				return errors.New("--purpose: use workers, jobs or replays (also called webhook-replay)")
			}
			var list []*flowv1.TrustedNexusOrigin
			for _, name := range trimmed(credentials) {
				cred, ok := nexusCredentials[name]
				if !ok {
					return errors.New("--credential: use none, worker-key, jobs-key, service-token or client-certificate")
				}
				list = append(list, &flowv1.TrustedNexusOrigin{Url: args[0], Purpose: p, Credential: cred})
			}
			if len(list) == 0 {
				return errors.New("--credential is required")
			}
			req := &flowv1.PatchTrustedNexusOriginsRequest{ExpectedRevision: expected}
			put(req, list)
			var out flowv1.GetTrustedNexusOriginsResponse
			if !c.Flags().Changed("expected-revision") {
				if _, err := doSettings(c, opts, nexusOriginsPath, nil, &out); err != nil {
					return err
				}
				req.ExpectedRevision = out.GetRevision()
				out.Reset()
			}
			raw, err := doSettings(c, opts, nexusOriginsPath, req, &out)
			if err != nil {
				return err
			}
			return printNexusOrigins(c.OutOrStdout(), opts, &out, raw)
		},
	}
	cmd.Flags().StringVar(&purpose, "purpose", "", "What Flow uses the server for: workers, jobs or replays (also called webhook-replay)")
	cmd.Flags().StringSliceVar(&credentials, "credential", nil, "Credential that Flow may send: none, worker-key, jobs-key, service-token or client-certificate; comma-separated for more")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Fail unless this is the saved revision (default: the one read just before)")
	return cmd
}

func printNexusOrigins(w io.Writer, opts *cliOptions, s *flowv1.GetTrustedNexusOriginsResponse, raw []byte) error {
	if opts.JSON {
		return writeJSONBytes(w, raw)
	}
	tw := newTabWriter(w)
	_, _ = fmt.Fprintln(tw, "URL\tPURPOSE\tCREDENTIAL\tSTATE")
	for _, o := range s.GetOrigins() {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\tapproved\n", o.GetUrl(), nameOf(nexusPurposes, o.GetPurpose()), nameOf(nexusCredentials, o.GetCredential()))
	}
	for _, b := range s.GetBlocked() {
		for _, c := range b.GetMissingApprovals() {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\tblocked, not approved (%d references)\n", b.GetUrl(), nameOf(nexusPurposes, b.GetPurpose()), nameOf(nexusCredentials, c), b.GetBlockedReferences())
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, u := range s.GetCredentialsInUse() {
		var names []string
		for _, c := range u.GetCredentials() {
			names = append(names, nameOf(nexusCredentials, c))
		}
		_, _ = fmt.Fprintf(w, "Flow sends for %s: %s\n", nameOf(nexusPurposes, u.GetPurpose()), strings.Join(names, ", "))
	}
	_, err := fmt.Fprintf(w, "Revision %d", s.GetRevision())
	if at := s.GetUpdatedAt(); at != nil {
		_, err = fmt.Fprintf(w, ", changed %s by %s", at.AsTime().Format(time.RFC3339), cmp.Or(s.GetUpdatedBy(), "the startup flags"))
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w)
	return err
}
