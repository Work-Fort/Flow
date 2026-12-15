// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

// noticeClient sends messages with the idempotency_key and mentions fields,
// which the released Sharkfin Go client cannot express yet.
type noticeClient struct {
	baseURL string
	apiKey  string
	http    *http.Client
	initErr error
}

func newNoticeClient(cfg Config) noticeClient {
	const timeout = 30 * time.Second
	c := noticeClient{baseURL: strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"), apiKey: cfg.APIKey}
	if cfg.ClientCertFile == "" && cfg.ClientKeyFile == "" {
		c.http, c.initErr = flowauth.NewHTTPClient(cfg.CACertFile, timeout)
		return c
	}
	tlsCfg, err := flowauth.ClientTLSConfig(cfg.ClientCertFile, cfg.ClientKeyFile, cfg.CACertFile)
	if err != nil {
		c.initErr = err
		return c
	}
	tlsCfg.MinVersion = tls.VersionTLS12 // as the Sharkfin Go client
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	c.http = &http.Client{Timeout: timeout, Transport: tr}
	return c
}

// PostNotice implements domain.ChatProvider. Sharkfin answers 201 for a new
// message and 200 for a repeated idempotency key: both mean delivered.
func (a *Adapter) PostNotice(ctx context.Context, n domain.ChatNotice) (*domain.ChatNoticeResult, error) {
	if a.notice.initErr != nil {
		return nil, fmt.Errorf("sharkfin client: %w", a.notice.initErr)
	}
	// mentions is always sent: omitting it would make Sharkfin parse the body.
	body := map[string]any{"body": n.Content, "mentions": append([]string{}, n.Mentions...)}
	if n.IdempotencyKey != "" {
		body["idempotency_key"] = n.IdempotencyKey
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal sharkfin notice: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		a.notice.baseURL+"/api/v1/channels/"+url.PathEscape(n.Channel)+"/messages", bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("create sharkfin request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if a.notice.apiKey != "" {
		req.Header.Set("Authorization", "ApiKey-v1 "+a.notice.apiKey)
	}
	resp, err := a.notice.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sharkfin post notice to %s: %w", n.Channel, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read sharkfin response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		err := fmt.Errorf("sharkfin post notice to %s: HTTP %d: %s", n.Channel, resp.StatusCode, strings.TrimSpace(string(respBody)))
		switch resp.StatusCode {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
			return nil, fmt.Errorf("%w: %w", domain.ErrValidation, err)
		case http.StatusNotFound:
			return nil, fmt.Errorf("%w: %w", domain.ErrNotFound, err)
		case http.StatusConflict:
			return nil, fmt.Errorf("%w: %w", domain.ErrInvalidState, err)
		}
		return nil, err
	}
	var out struct {
		ID         int64    `json:"id"`
		Unresolved []string `json:"unresolved_mentions"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return nil, fmt.Errorf("decode sharkfin response: %w", err)
	}
	return &domain.ChatNoticeResult{MessageID: out.ID, UnresolvedMentions: out.Unresolved}, nil
}
