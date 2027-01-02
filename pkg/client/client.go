// SPDX-License-Identifier: Apache-2.0

// Package client is the public Go client for Flow's REST API. Other programs
// import it to talk to a Flow daemon; Flow's own CLI and MCP bridge are built
// on it.
//
// An [APIClient] comes from [Options]: set the fields directly (BaseURL,
// TokenFile or CredentialsFile, and ClientCert, ClientKey and CACert for
// mTLS), or register them as Cobra flags with [RegisterFlags] and fill the
// rest from FLOW_* environment variables, workspace .flow/ discovery and XDG
// configuration with [Options.Resolve]. Secret values are never accepted in
// CLI argv.
//
//	opts := &client.Options{BaseURL: "https://flow.example", TokenFile: "/run/secrets/flow"}
//	c, err := opts.NewAPIClient(30 * time.Second)
//	...
//	var tmpl map[string]any
//	_, err = c.DoJSON(ctx, http.MethodGet, "/v1/templates/"+url.PathEscape("flow-sdlc"), nil, &tmpl)
//
// Paths that name a project, vocabulary, template or instance take its ID or
// its key.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"go.yaml.in/yaml/v3"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/config"
)

// Options holds common connection and auth options for Flow CLI subcommands.
// Raw secret flags (--token) are intentionally omitted so credentials never
// leak via process argv.
type Options struct {
	BaseURL         string
	Host            string
	Port            int
	Identity        string
	TokenFile       string
	CredentialsFile string
	ClientCert      string
	ClientKey       string
	CACert          string

	flagTokenFile       string
	flagCredentialsFile string
	wsFlowDir           string
	xdgConfigDir        string
}

type fileConfig struct {
	URL        string `yaml:"url"`
	Identity   string `yaml:"identity"`
	CACert     string `yaml:"ca_cert"`
	ClientCert string `yaml:"client_cert"`
	ClientKey  string `yaml:"client_key"`
}

// RegisterFlags adds standard connection and file/env/mTLS auth flags to cmd.
func RegisterFlags(cmd *cobra.Command, opts *Options) {
	registerFlagsOn(cmd.Flags(), opts)
}

// RegisterPersistentFlags adds standard connection and file/env/mTLS auth flags
// to cmd.PersistentFlags so subcommands inherit them automatically.
func RegisterPersistentFlags(cmd *cobra.Command, opts *Options) {
	registerFlagsOn(cmd.PersistentFlags(), opts)
}

func registerFlagsOn(f *pflag.FlagSet, opts *Options) {
	f.StringVar(&opts.BaseURL, "url", "", "Daemon base URL (overrides --host/--port; env: FLOW_URL)")
	f.StringVar(&opts.Host, "host", config.DefaultBind, "Daemon host (env: FLOW_BIND)")
	f.IntVar(&opts.Port, "port", config.DefaultPort, "Daemon port (env: FLOW_PORT)")
	f.StringVar(&opts.Identity, "identity", "", "Identity name under .flow/identities/<name> (env: FLOW_IDENTITY)")
	f.StringVar(&opts.TokenFile, "token-file", "", "Path to file containing Bearer token or flk_ key (env: FLOW_TOKEN_FILE)")
	f.StringVar(&opts.CredentialsFile, "credentials-file", "", "Path to credentials file containing token or JSON {\"token\":...} (env: FLOW_CREDENTIALS_FILE)")
	f.StringVar(&opts.ClientCert, "client-cert", "", "Path to client TLS certificate PEM for mTLS (env: FLOW_CLIENT_CERT)")
	f.StringVar(&opts.ClientKey, "client-key", "", "Path to client TLS private key PEM for mTLS (env: FLOW_CLIENT_KEY)")
	f.StringVar(&opts.CACert, "ca-cert", "", "Path to CA bundle PEM for verifying the daemon TLS cert (env: FLOW_CA_CERT)")
}

// Resolve populates unset fields from CLI flags, FLOW_* environment variables,
// workspace .flow/ discovery (walking up from CWD), and XDG fallback configuration.
func (o *Options) Resolve(cmd *cobra.Command) {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}
	o.ResolveFromDir(cmd, cwd)
}

// ResolveFromDir performs Resolve using startDir for workspace .flow/ walk-up.
func (o *Options) ResolveFromDir(cmd *cobra.Command, startDir string) {
	o.xdgConfigDir = config.GetPaths().ConfigDir
	o.wsFlowDir = findWorkspaceFlowDir(startDir)

	wsCfg := loadYAMLConfig(filepath.Join(o.wsFlowDir, "config.yaml"), o.wsFlowDir)
	xdgCfg := loadYAMLConfig(filepath.Join(o.xdgConfigDir, "config.yaml"), o.xdgConfigDir)

	flagChanged := func(name string) bool {
		return cmd != nil && cmd.Flags().Changed(name)
	}

	if flagChanged("token-file") {
		o.flagTokenFile = strings.TrimSpace(o.TokenFile)
	} else {
		o.flagTokenFile = ""
	}
	if flagChanged("credentials-file") {
		o.flagCredentialsFile = strings.TrimSpace(o.CredentialsFile)
	} else {
		o.flagCredentialsFile = ""
	}

	envURL := strings.TrimSpace(os.Getenv("FLOW_URL"))
	switch {
	case flagChanged("url"):
		o.BaseURL = strings.TrimSpace(o.BaseURL)
	case envURL != "":
		o.BaseURL = envURL
	case strings.TrimSpace(viper.GetString("url")) != "":
		o.BaseURL = strings.TrimSpace(viper.GetString("url"))
	case wsCfg.URL != "":
		o.BaseURL = wsCfg.URL
	case xdgCfg.URL != "":
		o.BaseURL = xdgCfg.URL
	}

	if !flagChanged("host") {
		if envBind := strings.TrimSpace(os.Getenv("FLOW_BIND")); envBind != "" {
			o.Host = envBind
		} else if b := strings.TrimSpace(viper.GetString("bind")); b != "" {
			o.Host = b
		} else if o.Host == "" {
			o.Host = config.DefaultBind
		}
	}
	if !flagChanged("port") {
		if envPort := strings.TrimSpace(os.Getenv("FLOW_PORT")); envPort != "" {
			if p, err := strconv.Atoi(envPort); err == nil && p > 0 {
				o.Port = p
			}
		} else if p := viper.GetInt("port"); p != 0 {
			o.Port = p
		} else if o.Port == 0 {
			o.Port = config.DefaultPort
		}
	}

	resolveString := func(flagName, envName, viperKey, wsVal, xdgVal string, target *string) {
		envVal := strings.TrimSpace(os.Getenv(envName))
		switch {
		case flagChanged(flagName):
			*target = strings.TrimSpace(*target)
		case envVal != "":
			*target = envVal
		case strings.TrimSpace(viper.GetString(viperKey)) != "":
			*target = strings.TrimSpace(viper.GetString(viperKey))
		case wsVal != "":
			*target = wsVal
		case xdgVal != "":
			*target = xdgVal
		}
	}

	resolveString("identity", "FLOW_IDENTITY", "identity", wsCfg.Identity, xdgCfg.Identity, &o.Identity)
	resolveString("ca-cert", "FLOW_CA_CERT", "ca-cert", wsCfg.CACert, xdgCfg.CACert, &o.CACert)
	resolveString("client-cert", "FLOW_CLIENT_CERT", "client-cert", wsCfg.ClientCert, xdgCfg.ClientCert, &o.ClientCert)
	resolveString("client-key", "FLOW_CLIENT_KEY", "client-key", wsCfg.ClientKey, xdgCfg.ClientKey, &o.ClientKey)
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
	host := o.Host
	if host == "" {
		host = config.DefaultBind
	}
	port := o.Port
	if port == 0 {
		port = config.DefaultPort
	}
	return fmt.Sprintf("%s://%s:%d", scheme, host, port)
}

// ReadToken resolves a Bearer token (OIDC JWT or flk_ scoped key) using strict
// precedence:
//  1. --token-file flag
//  2. --credentials-file flag
//  3. FLOW_TOKEN_FILE env var
//  4. FLOW_CREDENTIALS_FILE env var
//  5. FLOW_TOKEN env var
//  6. Workspace .flow/identities/<identity>, then XDG flow/identities/<identity>
//  7. Workspace .flow/credentials, then XDG flow/credentials
func (o *Options) ReadToken() (string, error) {
	tok, _, err := o.resolveCredential()
	return tok, err
}

func (o *Options) resolveCredential() (token, filePath string, err error) {
	tokenFileFlag := o.flagTokenFile
	if tokenFileFlag == "" && o.xdgConfigDir == "" && strings.TrimSpace(o.TokenFile) != "" {
		tokenFileFlag = strings.TrimSpace(o.TokenFile)
	}
	if tokenFileFlag != "" {
		t, err := readCredentialFile(tokenFileFlag)
		return t, tokenFileFlag, err
	}

	credFileFlag := o.flagCredentialsFile
	if credFileFlag == "" && o.xdgConfigDir == "" && strings.TrimSpace(o.CredentialsFile) != "" {
		credFileFlag = strings.TrimSpace(o.CredentialsFile)
	}
	if credFileFlag != "" {
		t, err := readCredentialFile(credFileFlag)
		return t, credFileFlag, err
	}

	if envTF := strings.TrimSpace(os.Getenv("FLOW_TOKEN_FILE")); envTF != "" {
		t, err := readCredentialFile(envTF)
		return t, envTF, err
	}
	if envCF := strings.TrimSpace(os.Getenv("FLOW_CREDENTIALS_FILE")); envCF != "" {
		t, err := readCredentialFile(envCF)
		return t, envCF, err
	}
	if envTok := strings.TrimSpace(os.Getenv("FLOW_TOKEN")); envTok != "" {
		return envTok, "", nil
	}

	if o.Identity != "" {
		return o.resolveIdentityFile(o.Identity)
	}

	var credCandidates []string
	if o.wsFlowDir != "" {
		credCandidates = append(credCandidates, filepath.Join(o.wsFlowDir, "credentials"))
	}
	xdgDir := o.xdgConfigDir
	if xdgDir == "" {
		xdgDir = config.GetPaths().ConfigDir
	}
	credCandidates = append(credCandidates, filepath.Join(xdgDir, "credentials"))
	for _, p := range credCandidates {
		info, err := os.Stat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", "", fmt.Errorf("stat credentials file %q: %w", p, err)
		}
		if info.IsDir() {
			continue
		}
		warnBroadPerms(p, info)
		t, err := readCredentialFile(p)
		if err != nil {
			return "", "", err
		}
		return t, p, nil
	}

	return "", "", nil
}

func (o *Options) resolveIdentityFile(identity string) (string, string, error) {
	if err := validateIdentityName(identity); err != nil {
		return "", "", err
	}
	var candidates []string
	if o.wsFlowDir != "" {
		candidates = append(candidates, filepath.Join(o.wsFlowDir, "identities", identity))
	}
	xdgDir := o.xdgConfigDir
	if xdgDir == "" {
		xdgDir = config.GetPaths().ConfigDir
	}
	candidates = append(candidates, filepath.Join(xdgDir, "identities", identity))

	for _, p := range candidates {
		info, err := os.Stat(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", "", fmt.Errorf("stat identity file %q: %w", p, err)
		}
		if info.IsDir() {
			continue
		}
		warnBroadPerms(p, info)
		tok, err := readCredentialFile(p)
		if err != nil {
			return "", "", err
		}
		return tok, p, nil
	}

	if o.ClientCert != "" {
		return "", "", nil
	}
	return "", "", fmt.Errorf("identity %q credentials not found (searched: %s)", identity, strings.Join(candidates, ", "))
}

func warnBroadPerms(path string, info os.FileInfo) {
	if info.Mode().Perm()&0o077 != 0 {
		log.Warn("credential file permissions are too broad; recommend 0600", "path", path, "mode", fmt.Sprintf("%04o", info.Mode().Perm()))
	}
}

func validateIdentityName(name string) error {
	if name == "" || name == "." || name == ".." ||
		strings.ContainsAny(name, `/\`) ||
		strings.Contains(name, "..") ||
		strings.IndexByte(name, 0) >= 0 {
		return fmt.Errorf("invalid identity name %q", name)
	}
	return nil
}

func readCredentialFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read credentials file %q: %w", path, err)
	}
	trimmed := strings.TrimSpace(string(b))
	if trimmed == "" {
		return "", fmt.Errorf("credentials file %q is empty", path)
	}
	if strings.HasPrefix(trimmed, "{") {
		var creds struct {
			Token  string `json:"token"`
			APIKey string `json:"api_key"`
		}
		if err := json.Unmarshal([]byte(trimmed), &creds); err != nil {
			return "", fmt.Errorf("parse credentials file %q: %w", path, err)
		}
		if t := strings.TrimSpace(creds.Token); t != "" {
			return t, nil
		}
		if t := strings.TrimSpace(creds.APIKey); t != "" {
			return t, nil
		}
		return "", fmt.Errorf("credentials file %q missing token or api_key", path)
	}
	return trimmed, nil
}

func findWorkspaceFlowDir(startDir string) string {
	dir := startDir
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	for {
		candidate := filepath.Join(dir, ".flow")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			if hasFlowArtifacts(candidate) {
				return candidate
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func hasFlowArtifacts(flowDir string) bool {
	for _, sub := range []string{"config.yaml", "credentials"} {
		if _, err := os.Stat(filepath.Join(flowDir, sub)); err == nil {
			return true
		}
	}
	if info, err := os.Stat(filepath.Join(flowDir, "identities")); err == nil && info.IsDir() {
		return true
	}
	return false
}

func loadYAMLConfig(path, baseDir string) fileConfig {
	if path == "" || baseDir == "" {
		return fileConfig{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fileConfig{}
	}
	var cfg fileConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		log.Warn("failed to parse config yaml", "path", path, "err", err)
		return fileConfig{}
	}
	resolveRel := func(v string) string {
		v = strings.TrimSpace(v)
		if v != "" && !filepath.IsAbs(v) {
			return filepath.Join(baseDir, v)
		}
		return v
	}
	cfg.URL = strings.TrimSpace(cfg.URL)
	cfg.Identity = strings.TrimSpace(cfg.Identity)
	cfg.CACert = resolveRel(cfg.CACert)
	cfg.ClientCert = resolveRel(cfg.ClientCert)
	cfg.ClientKey = resolveRel(cfg.ClientKey)
	return cfg
}

// HTTPClient builds an *http.Client honoring mTLS client cert/key and/or CA bundle.
func (o *Options) HTTPClient(timeout time.Duration) (*http.Client, error) {
	if o.ClientCert != "" || o.ClientKey != "" {
		return flowauth.NewMTLSHTTPClient(o.ClientCert, o.ClientKey, o.CACert, timeout)
	}
	return flowauth.NewHTTPClient(o.CACert, timeout)
}

// APIError represents a non-2xx JSON or text error returned by Flow's REST API.
type APIError struct {
	StatusCode int
	Message    string
	RawBody    string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("API %d: %s", e.StatusCode, e.Message)
	}
	if e.RawBody != "" {
		return fmt.Sprintf("API %d: %s", e.StatusCode, e.RawBody)
	}
	return fmt.Sprintf("API %d", e.StatusCode)
}

// APIClient calls Flow's REST API over HTTP or TLS 1.3 mTLS, resolving
// credentials dynamically per call.
type APIClient struct {
	opts       *Options
	baseURL    string
	httpClient *http.Client
}

// NewAPIClient constructs an APIClient from resolved Options.
func (o *Options) NewAPIClient(timeout time.Duration) (*APIClient, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	hc, err := o.HTTPClient(timeout)
	if err != nil {
		return nil, err
	}
	return &APIClient{
		opts:       o,
		baseURL:    o.EffectiveURL(),
		httpClient: hc,
	}, nil
}

// Do executes an HTTP request and returns raw response bytes and HTTP status.
func (c *APIClient) Do(ctx context.Context, method, reqPath string, body any) ([]byte, int, error) {
	var bodyReader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, 0, fmt.Errorf("marshal request: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+reqPath, bodyReader)
	if err != nil {
		return nil, 0, fmt.Errorf("create request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if IsConfigApply(ctx) {
		req.Header.Set(ConfigApplyHeader, "true")
	}

	if c.opts != nil && c.opts.ClientCert == "" {
		tok, err := c.opts.ReadToken()
		if err != nil {
			return nil, 0, err
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("request %s %s: %w", method, reqPath, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("read response: %w", err)
	}
	return respBody, resp.StatusCode, nil
}

// Stream executes a GET without the client's overall timeout (ctx bounds it)
// and returns the open response for status < 400; the caller closes its body.
// Larger statuses yield *APIError.
func (c *APIClient) Stream(ctx context.Context, reqPath, accept string) (*http.Response, error) {
	return c.stream(ctx, reqPath, accept, nil)
}

func (c *APIClient) stream(ctx context.Context, reqPath, accept string, redirect func(*http.Request, []*http.Request) error) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+reqPath, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if c.opts != nil && c.opts.ClientCert == "" {
		tok, err := c.opts.ReadToken()
		if err != nil {
			return nil, err
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	hc := *c.httpClient
	hc.Timeout = 0
	if redirect != nil {
		hc.CheckRedirect = redirect
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request GET %s: %w", reqPath, err)
	}
	if resp.StatusCode < http.StatusBadRequest {
		return resp, nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return nil, apiErrorFrom(resp.StatusCode, body)
}

// DoJSON executes an HTTP request, returning *APIError for status >= 400 and
// unmarshaling JSON into out when non-nil.
func (c *APIClient) DoJSON(ctx context.Context, method, reqPath string, body, out any) ([]byte, error) {
	respBody, status, err := c.Do(ctx, method, reqPath, body)
	if err != nil {
		return nil, err
	}
	if status >= http.StatusBadRequest {
		return respBody, apiErrorFrom(status, respBody)
	}
	if out != nil && len(bytes.TrimSpace(respBody)) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return respBody, fmt.Errorf("decode response: %w", err)
		}
	}
	return respBody, nil
}

// apiErrorFrom builds an *APIError from an error response body.
func apiErrorFrom(status int, body []byte) *APIError {
	var errPayload struct {
		Detail string `json:"detail"`
		Title  string `json:"title"`
		Error  string `json:"error"`
	}
	_ = json.Unmarshal(body, &errPayload)
	msg := strings.TrimSpace(errPayload.Detail)
	if msg == "" {
		msg = strings.TrimSpace(errPayload.Error)
	}
	if msg == "" {
		msg = strings.TrimSpace(errPayload.Title)
	}
	return &APIError{
		StatusCode: status,
		Message:    msg,
		RawBody:    strings.TrimSpace(string(body)),
	}
}
