// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

const providersPath = "/v1/agent-providers"

// providerVM mirrors GET /v1/agent-providers.
type providerVM struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	Model     string    `json:"model"`
	BaseURL   string    `json:"base_url"`
	Auth      string    `json:"auth"`
	IsDefault bool      `json:"is_default"`
	HasSecret bool      `json:"has_secret"`
	UpdatedAt time.Time `json:"updated_at"`
	Status    string    `json:"status"`

	StatusChangedAt time.Time `json:"status_changed_at"`
	VolumeName      string    `json:"volume_name,omitempty"`
}

func newProvidersCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "providers",
		Short: "Manage the agent providers of local workers (local mode only)",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newProvidersListCmd(opts), newProvidersAddCmd(opts), newProvidersUpdateCmd(opts),
		newProvidersDeleteCmd(opts), newProvidersSetDefaultCmd(opts), newProvidersTestCmd(opts), newProvidersSignedInCmd(opts))
	return cmd
}

func newProvidersListCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List agent providers",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var list []providerVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, providersPath, nil, &list)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tNAME\tKIND\tMODEL\tBASE_URL\tDEFAULT\tSECRET\tSTATUS\tSTATUS_SINCE\tVOLUME")
			for _, p := range list {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					p.ID, p.Name, p.Kind, p.Model, p.BaseURL, strconv.FormatBool(p.IsDefault), strconv.FormatBool(p.HasSecret), p.Status, fmtTime(&p.StatusChangedAt), p.VolumeName)
			}
			return tw.Flush()
		},
	}
}

// providerFlags are the settings that add and update share.
type providerFlags struct {
	model, baseURL, auth, secretFile, caCertFile string
}

func (f *providerFlags) bind(c *cobra.Command) {
	c.Flags().StringVar(&f.model, "model", "", "Model name")
	c.Flags().StringVar(&f.baseURL, "base-url", "", "Base URL, e.g. http://localhost:11434/v1 (required for openai_compatible)")
	c.Flags().StringVar(&f.auth, "auth", "", "How to send the key to an anthropic provider: api_key (x-api-key header, the default) or bearer")
	c.Flags().StringVar(&f.secretFile, "secret-file", "", "Read the API key from this file (or - for stdin)")
	c.Flags().StringVar(&f.caCertFile, "ca-cert-file", "", "PEM file with certificates to trust in addition to the system's")
}

// body returns the settings whose flags were given.
func (f *providerFlags) body(c *cobra.Command) (map[string]any, error) {
	body := map[string]any{}
	if c.Flags().Changed("model") {
		body["model"] = f.model
	}
	if c.Flags().Changed("base-url") {
		body["base_url"] = f.baseURL
	}
	if c.Flags().Changed("auth") {
		body["auth"] = f.auth
	}
	if f.secretFile == "-" && f.caCertFile == "-" {
		return nil, errors.New("only one of --secret-file and --ca-cert-file can read stdin")
	}
	secret, set, err := readTextInput("", f.secretFile, false, c.Flags().Changed("secret-file"), c.InOrStdin())
	if err != nil {
		return nil, err
	}
	if set {
		if secret = strings.TrimSpace(secret); secret == "" {
			return nil, errors.New("--secret-file is empty")
		}
		body["secret"] = secret
	}
	cert, set, err := readTextInput("", f.caCertFile, false, c.Flags().Changed("ca-cert-file"), c.InOrStdin())
	if err != nil {
		return nil, err
	}
	if set {
		if strings.TrimSpace(cert) == "" {
			return nil, errors.New("--ca-cert-file is empty")
		}
		body["ca_cert"] = cert
	}
	return body, nil
}

// writeProvider sends a change and prints the resulting provider.
func writeProvider(c *cobra.Command, opts *cliOptions, client *flowclient.APIClient, method, path string, body any, done string) error {
	var p providerVM
	raw, err := client.DoJSON(c.Context(), method, path, body, &p)
	if err != nil {
		return err
	}
	if opts.JSON {
		return writeJSONBytes(c.OutOrStdout(), raw)
	}
	if _, err = fmt.Fprintf(c.OutOrStdout(), "%s %s (%s)\n", done, p.Name, p.ID); err != nil {
		return err
	}
	if p.VolumeName != "" && p.Status == "sign_in_required" {
		_, err = fmt.Fprintf(c.OutOrStdout(), "Status: sign_in_required. Sign in with the vendor's CLI in the volume %s, then run: flow providers signed-in %s\n", p.VolumeName, p.Name)
	}
	return err
}

// findProvider returns the ID of the provider with the given ID or name.
func findProvider(c *cobra.Command, client *flowclient.APIClient, ref string) (string, error) {
	p, err := lookupProvider(c, client, ref)
	if err != nil {
		return "", err
	}
	return p.ID, nil
}

// lookupProvider returns the provider with the given ID or name.
func lookupProvider(c *cobra.Command, client *flowclient.APIClient, ref string) (*providerVM, error) {
	var list []providerVM
	if _, err := client.DoJSON(c.Context(), http.MethodGet, providersPath, nil, &list); err != nil {
		return nil, err
	}
	for i := range list {
		if p := &list[i]; p.ID == ref || p.Name == ref {
			return p, nil
		}
	}
	return nil, fmt.Errorf("no agent provider has the ID or name %q", ref)
}

func newProvidersAddCmd(opts *cliOptions) *cobra.Command {
	var f providerFlags
	var kind string
	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "Add an agent provider; the first one becomes the default",
		Long: "Add an agent provider; the first one becomes the default.\n" +
			"The API key is read from --secret-file. Leave that out for a server that needs no key.\n" +
			"Sign-in kinds (claude, antigravity, github_copilot) take no key, URL or certificates: they start as\n" +
			"sign_in_required with a volume of their own. Sign in with the vendor's CLI in that volume, then run\n" +
			"flow providers signed-in <name>.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			body, err := f.body(c)
			if err != nil {
				return err
			}
			body["name"], body["kind"] = args[0], kind
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			return writeProvider(c, opts, client, http.MethodPost, providersPath, body, "Added")
		},
	}
	f.bind(cmd)
	cmd.Flags().StringVar(&kind, "kind", "", "anthropic, openai_compatible, claude, antigravity or github_copilot")
	_ = cmd.MarkFlagRequired("kind")
	return cmd
}

func newProvidersUpdateCmd(opts *cliOptions) *cobra.Command {
	var f providerFlags
	var name string
	var noSecret, noCACert bool
	cmd := &cobra.Command{
		Use:   "update <id-or-name>",
		Short: "Change an agent provider; the next worker uses the new settings",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			body, err := f.body(c)
			if err != nil {
				return err
			}
			if c.Flags().Changed("name") {
				body["name"] = name
			}
			if noSecret {
				body["secret"] = ""
			}
			if noCACert {
				body["ca_cert"] = ""
			}
			if len(body) == 0 {
				return errors.New("nothing to change; give at least one setting")
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			id, err := findProvider(c, client, args[0])
			if err != nil {
				return err
			}
			return writeProvider(c, opts, client, http.MethodPatch, providersPath+"/"+url.PathEscape(id), body, "Updated")
		},
	}
	f.bind(cmd)
	cmd.Flags().StringVar(&name, "name", "", "New name")
	cmd.Flags().BoolVar(&noSecret, "no-secret", false, "Remove the stored API key")
	cmd.Flags().BoolVar(&noCACert, "no-ca-cert", false, "Remove the stored CA certificates")
	cmd.MarkFlagsMutuallyExclusive("secret-file", "no-secret")
	cmd.MarkFlagsMutuallyExclusive("ca-cert-file", "no-ca-cert")
	return cmd
}

func newProvidersDeleteCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id-or-name>",
		Short: "Remove an agent provider and its API key",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			id, err := findProvider(c, client, args[0])
			if err != nil {
				return err
			}
			if _, err := client.DoJSON(c.Context(), http.MethodDelete, providersPath+"/"+url.PathEscape(id), nil, nil); err != nil {
				return err
			}
			if opts.JSON {
				return nil
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "Deleted %s\n", args[0])
			return err
		},
	}
}

func newProvidersSetDefaultCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "set-default <id-or-name>",
		Short: "Use this provider for work that names none",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			id, err := findProvider(c, client, args[0])
			if err != nil {
				return err
			}
			return writeProvider(c, opts, client, http.MethodPut, providersPath+"/default", map[string]any{"id": id}, "Default is now")
		},
	}
}

// providerTestTimeout is longer than the 100 seconds in which Flow answers.
const providerTestTimeout = 120 * time.Second

// providerTestHints say what to do about each result.
var providerTestHints = map[string]string{
	"ok":               "The key, URL and model work.",
	"sign_in_rejected": "The provider refused the API key, or needs one. Save a new one: flow providers update <name> --secret-file <file>",
	"model_not_found":  "The provider does not offer this model to this account. Check its name.",
	"unreachable":      "No connection to the provider. Check the base URL, the CA certificate and the proxy (flow network get), and that a local model server is running.",
	"limit_reached":    "The provider reports a rate limit, a used-up quota or too much load. Check the account, or try again later.",
	"tool_missing":     "The worker image lacks the provider's program. Check the installed tools.",
	"timeout":          "No answer in time. Try again: a local model may still have been loading.",
	"failed":           "Check that the worker image is on Flow's machine and has Adjutant v0.35.0 or later, that the base URL is a model API and that the model supports tools.",
}

// signInTestHints replace providerTestHints for sign-in kinds.
var signInTestHints = map[string]string{
	"ok":               "The sign-in and the model work.",
	"sign_in_rejected": "There is no sign-in, or it was rejected. Sign in with the vendor's CLI in the provider's volume, then run: flow providers signed-in <name>",
	"unreachable":      "No connection to the vendor. Check the proxy and certificates (flow network get).",
	"failed":           "Check that the worker image (--local-worker-image) is on Flow's machine and recent enough for this kind, and that the tools volume is set up.",
}

func newProvidersTestCmd(opts *cliOptions) *cobra.Command {
	var model string
	cmd := &cobra.Command{
		Use:   "test <id-or-name>",
		Short: "Test an agent provider with one tiny request",
		Long:  "Test an agent provider with one tiny request, which takes up to 100 seconds.\nThe exit code is 0 only if the result is ok.",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClientTimeout(c, providerTestTimeout)
			if err != nil {
				return err
			}
			p, err := lookupProvider(c, client, args[0])
			if err != nil {
				return err
			}
			id := p.ID
			body := map[string]any{}
			if c.Flags().Changed("model") {
				body["model"] = model
			}
			var t struct {
				Result     string `json:"result"`
				Model      string `json:"model"`
				DurationMS int64  `json:"duration_ms"`
			}
			raw, err := client.DoJSON(c.Context(), http.MethodPost, providersPath+"/"+url.PathEscape(id)+"/test", body, &t)
			if err != nil {
				return err
			}
			if opts.JSON {
				err = writeJSONBytes(c.OutOrStdout(), raw)
			} else {
				hint := providerTestHints[t.Result]
				if h, ok := signInTestHints[t.Result]; ok && p.VolumeName != "" {
					hint = h
				}
				_, err = fmt.Fprintf(c.OutOrStdout(), "%s (model %s, %.1fs)\n%s\n", t.Result, t.Model, float64(t.DurationMS)/1000, hint)
			}
			if err == nil && t.Result != "ok" {
				err = fmt.Errorf("provider test result: %s", t.Result)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&model, "model", "", "Test this model instead of the provider's")
	return cmd
}

func newProvidersSignedInCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "signed-in <id-or-name>",
		Short: "Report that a sign-in provider is signed in",
		Long: "Report that someone signed a sign-in provider (claude, antigravity, github_copilot) in with the vendor's CLI\n" +
			"in its volume. The provider becomes ready, and the work that waited for the sign-in starts again.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			id, err := findProvider(c, client, args[0])
			if err != nil {
				return err
			}
			return writeProvider(c, opts, client, http.MethodPost, providersPath+"/"+url.PathEscape(id)+"/signed-in", nil, "Signed in")
		},
	}
}
