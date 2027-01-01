// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/tracescrub"
	"github.com/Work-Fort/Proto/wire"
)

// keyPrefix starts Sharkfin's own API keys.
const keyPrefix = "sfk_"

// restClient calls Sharkfin's REST API. The released Sharkfin Go client cannot
// send Sharkfin's own keys, nor the idempotency_key and mentions fields.
type restClient struct {
	baseURL string
	apiKey  string
	http    *http.Client
	initErr error
}

func newRESTClient(cfg Config) restClient {
	const timeout = 30 * time.Second
	c := restClient{baseURL: strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"), apiKey: cfg.APIKey}
	if cfg.Transport != nil {
		c.http = &http.Client{Timeout: timeout, Transport: cfg.Transport}
		return c
	}
	if cfg.ClientCertFile == "" && cfg.ClientKeyFile == "" {
		c.http, c.initErr = flowauth.NewHTTPClient(cfg.CACertFile, timeout)
		return c
	}
	tlsCfg, err := flowauth.ClientTLSConfig(cfg.ClientCertFile, cfg.ClientKeyFile, cfg.CACertFile)
	if err != nil {
		c.initErr = err
		return c
	}
	tlsCfg.MinVersion = tls.VersionTLS12
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	c.http = &http.Client{Timeout: timeout, Transport: tr}
	return c
}

// do sends body as send does and decodes the response into out, unless that is
// nil. ProtoJSON reads int64 fields both as the numbers Sharkfin sends today
// and as strings.
func (c *restClient) do(ctx context.Context, method, path string, body, out proto.Message) error {
	respBody, _, err := c.send(ctx, method, path, body)
	if err != nil || out == nil {
		return err
	}
	if err := wire.Unmarshal(respBody, out); err != nil {
		return fmt.Errorf("decode sharkfin response: %w", err)
	}
	return nil
}

// send sends body as ProtoJSON, unless it is nil, and returns the response's
// body and its status, which is 2xx. Every request body has a Proto type, so
// send takes nothing else (internal/protocheck checks that no call bypasses it).
func (c *restClient) send(ctx context.Context, method, path string, body proto.Message) ([]byte, int, error) {
	if c.initErr != nil {
		return nil, 0, fmt.Errorf("sharkfin client: %w", c.initErr)
	}
	var payload io.Reader
	if body != nil {
		raw, err := wire.Marshal(body)
		if err != nil {
			return nil, 0, fmt.Errorf("marshal sharkfin request: %w", err)
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, payload)
	if err != nil {
		return nil, 0, fmt.Errorf("create sharkfin request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.authorize(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, 0, fmt.Errorf("read sharkfin response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, 0, responseError(resp.StatusCode, respBody)
	}
	return respBody, resp.StatusCode, nil
}

// responseError is the error for an error response: a *domain.ChatError, with
// the domain error of its status if there is one.
func responseError(status int, body []byte) error {
	err := &domain.ChatError{Status: status, Text: errorText(body)}
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: %w", domain.ErrValidation, err)
	case http.StatusNotFound:
		return fmt.Errorf("%w: %w", domain.ErrNotFound, err)
	case http.StatusConflict:
		return fmt.Errorf("%w: %w", domain.ErrInvalidState, err)
	}
	return err
}

// errorText returns the text of an error response, without credentials. Of a
// JSON object it is only the error's own text: the rest may name the host.
func errorText(body []byte) string {
	text := strings.TrimSpace(string(body))
	if obj := (&structpb.Struct{}); wire.Unmarshal(body, obj) == nil {
		text = "no error text"
		for _, name := range []string{"detail", "error", "message", "title"} {
			if v := strings.TrimSpace(obj.Fields[name].GetStringValue()); v != "" {
				text = v
				break
			}
		}
	}
	return tracescrub.Text(text, nil)
}

// validText replaces invalid UTF-8 in s, which ProtoJSON refuses to encode, so
// that a text cut inside a character is still sent.
func validText(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }

// authorize sets the request's API key, if there is one.
func (c *restClient) authorize(req *http.Request) {
	if c.apiKey == "" {
		return
	}
	// Sharkfin takes its own keys only as bearer tokens, and keys of an
	// outside identity service only as ApiKey-v1.
	scheme := "ApiKey-v1 "
	if strings.HasPrefix(c.apiKey, keyPrefix) {
		scheme = "Bearer "
	}
	req.Header.Set("Authorization", scheme+c.apiKey)
}
