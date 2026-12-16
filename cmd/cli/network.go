// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

const networkPath = "/v1/agent-network"

// networkVM mirrors GET /v1/agent-network.
type networkVM struct {
	HTTPProxy          string `json:"http_proxy"`
	HTTPProxyHasCreds  bool   `json:"http_proxy_has_credentials"`
	HTTPSProxy         string `json:"https_proxy"`
	HTTPSProxyHasCreds bool   `json:"https_proxy_has_credentials"`
	NoProxy            string `json:"no_proxy"`
	CABundle           string `json:"ca_bundle"`
}

func newNetworkCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "network",
		Short: "Manage the proxy and extra certificates of local workers and Flow's GitHub requests (local mode only)",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newNetworkGetCmd(opts), newNetworkSetCmd(opts))
	return cmd
}

// doNetwork sends a request and prints the resulting settings.
func doNetwork(c *cobra.Command, opts *cliOptions, method string, body any) error {
	client, err := opts.apiClient(c)
	if err != nil {
		return err
	}
	var n networkVM
	raw, err := client.DoJSON(c.Context(), method, networkPath, body, &n)
	if err != nil {
		return err
	}
	if opts.JSON {
		return writeJSONBytes(c.OutOrStdout(), raw)
	}
	return printNetwork(c.OutOrStdout(), n)
}

func printNetwork(w io.Writer, n networkVM) error {
	proxy := func(address string, hasCreds bool) string {
		if hasCreds {
			return address + " (with user name and password)"
		}
		return cmp.Or(address, "-")
	}
	certs := "-"
	if count := strings.Count(n.CABundle, "-----BEGIN CERTIFICATE-----"); count > 0 {
		certs = fmt.Sprintf("%d extra certificate(s)", count)
	}
	tw := newTabWriter(w)
	_, _ = fmt.Fprintf(tw, "HTTP proxy\t%s\nHTTPS proxy\t%s\nNo proxy\t%s\nCA bundle\t%s\n",
		proxy(n.HTTPProxy, n.HTTPProxyHasCreds), proxy(n.HTTPSProxy, n.HTTPSProxyHasCreds), cmp.Or(n.NoProxy, "-"), certs)
	return tw.Flush()
}

func newNetworkGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get",
		Short: "Show the network settings, without proxy user names and passwords",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return doNetwork(c, opts, http.MethodGet, nil) },
	}
}

func newNetworkSetCmd(opts *cliOptions) *cobra.Command {
	var httpFile, httpsFile, noProxy, caFile string
	var clearAll bool
	cmd := &cobra.Command{
		Use:   "set",
		Short: "Replace all network settings; the next worker and GitHub request use them",
		Long: "Replace all network settings; the next worker and GitHub request use them.\nSettings whose flag is left out are cleared.\n" +
			"Proxy addresses are read from files, because they may contain a password, which must be URL-encoded.",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			body := map[string]any{}
			stdin := 0
			for _, f := range []struct{ flag, path, field string }{
				{"http-proxy-file", httpFile, "http_proxy"}, {"https-proxy-file", httpsFile, "https_proxy"}, {"ca-bundle-file", caFile, "ca_bundle"},
			} {
				if f.path == "-" {
					if stdin++; stdin > 1 {
						return errors.New("only one setting can be read from stdin")
					}
				}
				v, set, err := readTextInput("", f.path, false, c.Flags().Changed(f.flag), c.InOrStdin())
				if err != nil {
					return err
				}
				if set {
					if v = strings.TrimSpace(v); v == "" {
						return fmt.Errorf("--%s is empty; leave it out to clear the setting", f.flag)
					}
					body[f.field] = v
				}
			}
			if c.Flags().Changed("no-proxy") {
				body["no_proxy"] = noProxy
			}
			if len(body) == 0 && !clearAll {
				return errors.New("nothing to set; use --clear to remove all network settings")
			}
			return doNetwork(c, opts, http.MethodPut, body)
		},
	}
	cmd.Flags().StringVar(&httpFile, "http-proxy-file", "", "Read the proxy URL for http addresses from this file (or - for stdin)")
	cmd.Flags().StringVar(&httpsFile, "https-proxy-file", "", "Read the proxy URL for https addresses from this file (or - for stdin)")
	cmd.Flags().StringVar(&noProxy, "no-proxy", "", "Comma-separated hosts to reach without the proxy; Flow adds this machine and the WorkFort services")
	cmd.Flags().StringVar(&caFile, "ca-bundle-file", "", "PEM file with certificates to trust in addition to the normal ones (or - for stdin)")
	cmd.Flags().BoolVar(&clearAll, "clear", false, "Remove all network settings")
	for _, f := range []string{"http-proxy-file", "https-proxy-file", "no-proxy", "ca-bundle-file"} {
		cmd.MarkFlagsMutuallyExclusive("clear", f)
	}
	return cmd
}
