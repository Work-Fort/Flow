// SPDX-License-Identifier: GPL-2.0-only

// Package cliclient builds configured HTTP clients for Flow CLI subcommands
// from Cobra flags and Viper/environment settings.
package cliclient

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
)

// Options holds common connection and auth options for Flow CLI subcommands.
type Options struct {
	BaseURL    string
	Host       string
	Port       int
	Token      string
	TokenFile  string
	ClientCert string
	ClientKey  string
	CACert     string
}

// RegisterFlags adds standard connection and auth flags to cmd.
func RegisterFlags(cmd *cobra.Command, opts *Options) {
	f := cmd.Flags()
	f.StringVar(&opts.BaseURL, "url", "", "Daemon base URL (overrides --host/--port)")
	f.StringVar(&opts.Host, "host", "127.0.0.1", "Daemon host")
	f.IntVar(&opts.Port, "port", 17200, "Daemon port")
	f.StringVar(&opts.Token, "token", "", "Bearer token or scoped key (env: FLOW_TOKEN)")
	f.StringVar(&opts.TokenFile, "token-file", "", "Path to file containing Bearer token (env: FLOW_TOKEN_FILE)")
	f.StringVar(&opts.ClientCert, "client-cert", "", "Path to client TLS certificate PEM for mTLS")
	f.StringVar(&opts.ClientKey, "client-key", "", "Path to client TLS private key PEM for mTLS")
	f.StringVar(&opts.CACert, "ca-cert", "", "Path to CA bundle PEM for verifying the daemon TLS cert")
}

// Resolve populates unset fields from Viper (config file / FLOW_* env vars).
func (o *Options) Resolve(cmd *cobra.Command) {
	if !cmd.Flags().Changed("url") {
		o.BaseURL = viper.GetString("url")
	}
	if !cmd.Flags().Changed("host") {
		if b := viper.GetString("bind"); b != "" {
			o.Host = b
		}
	}
	if !cmd.Flags().Changed("port") {
		if p := viper.GetInt("port"); p != 0 {
			o.Port = p
		}
	}
	if !cmd.Flags().Changed("token") {
		o.Token = viper.GetString("token")
	}
	if !cmd.Flags().Changed("token-file") {
		o.TokenFile = viper.GetString("token-file")
	}
	if !cmd.Flags().Changed("client-cert") {
		o.ClientCert = viper.GetString("client-cert")
	}
	if !cmd.Flags().Changed("client-key") {
		o.ClientKey = viper.GetString("client-key")
	}
	if !cmd.Flags().Changed("ca-cert") {
		o.CACert = viper.GetString("ca-cert")
	}
}

// EffectiveURL returns the resolved daemon base URL without trailing slash.
func (o *Options) EffectiveURL() string {
	if strings.TrimSpace(o.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(o.BaseURL), "/")
	}
	scheme := "http"
	if o.ClientCert != "" || o.CACert != "" {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s:%d", scheme, o.Host, o.Port)
}

// ReadToken returns the Bearer token from Token or TokenFile (if set).
func (o *Options) ReadToken() (string, error) {
	if t := strings.TrimSpace(o.Token); t != "" {
		return t, nil
	}
	if tf := strings.TrimSpace(o.TokenFile); tf != "" {
		b, err := os.ReadFile(tf)
		if err != nil {
			return "", fmt.Errorf("read token file %q: %w", tf, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return "", nil
}

// HTTPClient builds an *http.Client honoring mTLS client cert/key and/or CA bundle.
func (o *Options) HTTPClient(timeout time.Duration) (*http.Client, error) {
	if o.ClientCert != "" || o.ClientKey != "" {
		return flowauth.NewMTLSHTTPClient(o.ClientCert, o.ClientKey, o.CACert, timeout)
	}
	return flowauth.NewHTTPClient(o.CACert, timeout)
}
