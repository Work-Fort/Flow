// SPDX-License-Identifier: Apache-2.0

// Package svcclient is a small JSON-over-HTTP client for WorkFort services,
// with a Bearer token (fixed, or re-read from a file per request) or TLS 1.3
// mTLS client certificates.
package svcclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

// DefaultTimeout bounds one request.
const DefaultTimeout = 10 * time.Second

// maxResponse bounds the response body that is read.
const maxResponse = 8 << 20

// Config configures a Client. ClientCert and ClientKey enable mTLS, and then no
// Bearer token is sent.
type Config struct {
	// Name names the service in errors.
	Name       string
	BaseURL    string
	Token      string
	TokenFile  string
	ClientCert string
	ClientKey  string
	CACert     string
	Timeout    time.Duration
	// Transport, when set, sends the requests instead of a transport made from the
	// certificates above.
	Transport http.RoundTripper
}

// Client calls one service.
type Client struct {
	name      string
	baseURL   string
	token     string
	tokenFile string
	mtls      bool
	hc        *http.Client
}

// New builds a Client.
func New(cfg Config) (*Client, error) {
	name := strings.TrimSpace(cfg.Name)
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("%s base URL is required", name)
	}
	if (cfg.ClientCert == "") != (cfg.ClientKey == "") {
		return nil, fmt.Errorf("%s client certificate and key must be set together", name)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	var hc *http.Client
	var err error
	if cfg.ClientCert != "" {
		hc, err = flowauth.NewMTLSHTTPClient(cfg.ClientCert, cfg.ClientKey, cfg.CACert, timeout)
	} else {
		hc, err = flowauth.NewHTTPClient(cfg.CACert, timeout)
	}
	if err != nil {
		return nil, fmt.Errorf("%s HTTP client: %w", name, err)
	}
	if cfg.Transport != nil {
		hc.Transport = cfg.Transport
	}
	return &Client{name: name, baseURL: baseURL, token: strings.TrimSpace(cfg.Token),
		tokenFile: strings.TrimSpace(cfg.TokenFile), mtls: cfg.ClientCert != "", hc: hc}, nil
}

func (c *Client) bearer() (string, error) {
	if c.mtls {
		return "", nil
	}
	if c.tokenFile != "" {
		b, err := os.ReadFile(c.tokenFile)
		if err != nil {
			return "", fmt.Errorf("read %s token file: %w", c.name, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return c.token, nil
}

// PostJSON posts body and decodes the answer into out. A transport failure or
// a 5xx answer wraps domain.ErrRuntimeUnavailable; 404 wraps ErrNotFound,
// 401/403 ErrPermissionDenied, and 400/422 ErrValidation.
func (c *Client) PostJSON(ctx context.Context, path string, body, out any) error {
	status, data, err := c.PostJSONWithStatus(ctx, path, body)
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return c.StatusError(path, status, data)
	}
	if out == nil {
		return nil
	}
	if err := Decode(data, out); err != nil {
		return fmt.Errorf("decode %s response: %w", c.name, err)
	}
	return nil
}

// PostJSONWithStatus posts body and returns the answer's status and body,
// whatever the status, so that callers can decode structured refusals. Only a
// transport failure is an error (wrapping domain.ErrRuntimeUnavailable).
func (c *Client) PostJSONWithStatus(ctx context.Context, path string, body any) (int, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, fmt.Errorf("marshal %s request: %w", c.name, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(b))
	if err != nil {
		return 0, nil, fmt.Errorf("build %s request: %w", c.name, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	tok, err := c.bearer()
	if err != nil {
		return 0, nil, err
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %s POST %s: %v", domain.ErrRuntimeUnavailable, c.name, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %s POST %s: read: %v", domain.ErrRuntimeUnavailable, c.name, path, err)
	}
	return resp.StatusCode, data, nil
}

// GetWithStatus sends a GET with the extra header and returns the answer's
// status, header and body, whatever the status. Only a transport failure is
// an error (wrapping domain.ErrRuntimeUnavailable).
func (c *Client) GetWithStatus(ctx context.Context, path string, header http.Header) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("build %s request: %w", c.name, err)
	}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Accept", "application/json")
	tok, err := c.bearer()
	if err != nil {
		return 0, nil, nil, err
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%w: %s GET %s: %v", domain.ErrRuntimeUnavailable, c.name, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%w: %s GET %s: read: %v", domain.ErrRuntimeUnavailable, c.name, path, err)
	}
	return resp.StatusCode, resp.Header, data, nil
}

// StatusError describes a non-2xx answer: 5xx wraps
// domain.ErrRuntimeUnavailable, 404 ErrNotFound, 401/403 ErrPermissionDenied,
// and 400/422 ErrValidation.
func (c *Client) StatusError(path string, status int, data []byte) error {
	detail := strings.TrimSpace(string(data))
	if len(detail) > 512 {
		detail = detail[:512]
	}
	var kind error
	switch {
	case status >= 500:
		kind = domain.ErrRuntimeUnavailable
	case status == http.StatusNotFound:
		kind = domain.ErrNotFound
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		kind = domain.ErrPermissionDenied
	case status == http.StatusBadRequest, status == http.StatusUnprocessableEntity:
		kind = domain.ErrValidation
	default:
		kind = errors.New("unexpected status")
	}
	return fmt.Errorf("%w: %s POST %s: HTTP %d: %s", kind, c.name, path, status, detail)
}
