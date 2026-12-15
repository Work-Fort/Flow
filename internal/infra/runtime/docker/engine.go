// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	engineDialTimeout = 5 * time.Second
	// engineRequestTimeout bounds one non-streaming call so that a hung
	// engine cannot hold the spawn lock for the whole operation timeout.
	engineRequestTimeout = 2 * time.Minute
	maxErrorBody         = 4 << 10
)

// engineClient is a minimal Docker Engine API client bound to a Unix socket.
type engineClient struct {
	http *http.Client
}

func newEngineClient(socketPath string) *engineClient {
	dialer := &net.Dialer{Timeout: engineDialTimeout}
	return &engineClient{http: &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socketPath)
			},
			MaxIdleConns:    4,
			IdleConnTimeout: 30 * time.Second,
		},
		CheckRedirect: noRedirects,
	}}
}

func noRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// stream sends a request and returns the open response; the caller closes its
// body. Any status of 300 or above, other than 304 (already in the requested
// state), becomes an error.
func (c *engineClient) stream(ctx context.Context, method, path string, query url.Values, contentType string, body io.Reader) (*http.Response, error) {
	u := url.URL{Scheme: "http", Host: "engine", Path: path, RawQuery: query.Encode()}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, fmt.Errorf("build engine request: %w", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("container engine unreachable: %w: %w", domain.ErrRuntimeUnavailable, err)
	}
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotModified {
		defer resp.Body.Close()
		return nil, statusError(resp)
	}
	return resp, nil
}

// do sends a bounded request and decodes a JSON response into out (if set).
func (c *engineClient) do(ctx context.Context, method, path string, query url.Values, contentType string, body io.Reader, out any) error {
	ctx, cancel := context.WithTimeout(ctx, engineRequestTimeout)
	defer cancel()
	resp, err := c.stream(ctx, method, path, query, contentType, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode engine response: %w", err)
	}
	return nil
}

func (c *engineClient) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, "", nil, out)
}

func (c *engineClient) post(ctx context.Context, path string, query url.Values, in, out any) error {
	if in == nil {
		return c.do(ctx, http.MethodPost, path, query, "", nil, out)
	}
	b, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("encode engine request: %w", err)
	}
	return c.do(ctx, http.MethodPost, path, query, "application/json", bytes.NewReader(b), out)
}

func (c *engineClient) delete(ctx context.Context, path string, query url.Values) error {
	return c.do(ctx, http.MethodDelete, path, query, "", nil, nil)
}

// statusError maps a failed HTTP response to a domain sentinel.
func statusError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	msg := strings.TrimSpace(string(b))
	var parsed struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &parsed) == nil && parsed.Message != "" {
		msg = parsed.Message
	}
	err := fmt.Errorf("status %d: %s", resp.StatusCode, msg)
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: %w", err, domain.ErrNotFound)
	case resp.StatusCode == http.StatusBadRequest:
		return fmt.Errorf("%w: %w", err, domain.ErrValidation)
	case resp.StatusCode == http.StatusConflict:
		return fmt.Errorf("%w: %w", err, domain.ErrInvalidState)
	case resp.StatusCode >= 500:
		return fmt.Errorf("%w: %w", err, domain.ErrRuntimeUnavailable)
	}
	return err
}
