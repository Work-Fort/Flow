// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

const mintRequestTimeout = 15 * time.Second

// requireScopes trims scopes and rejects an empty list: on some services a key
// without scopes is unrestricted, so one must never be minted.
func requireScopes(service string, scopes []string) ([]string, error) {
	var out []string
	for _, s := range scopes {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("refusing to mint %s worker keys without explicit scopes: %w", service, domain.ErrValidation)
	}
	return out, nil
}

// FlowKeyMinter mints flk_ keys directly in Flow's own key store.
type FlowKeyMinter struct {
	store  domain.APIKeyStore
	groups []string
}

// NewFlowKeyMinter returns a minter over Flow's key store. Flow keys carry
// policy groups rather than scopes, so scopes become the key's groups.
func NewFlowKeyMinter(store domain.APIKeyStore, scopes []string) (*FlowKeyMinter, error) {
	groups, err := requireScopes("flow", scopes)
	if err != nil {
		return nil, err
	}
	return &FlowKeyMinter{store: store, groups: groups}, nil
}

// Service implements KeyMinter.
func (m *FlowKeyMinter) Service() string { return "flow" }

// Mint implements KeyMinter.
func (m *FlowKeyMinter) Mint(ctx context.Context, principal, _ string) (string, error) {
	plaintext, id, hash, err := flowauth.GenerateKey()
	if err != nil {
		return "", err
	}
	if err := m.store.CreateAPIKey(ctx, &domain.APIKey{
		ID: id, Name: principal, Principal: principal, Groups: m.groups, KeyHash: hash, CreatedAt: time.Now().UTC(),
		// Besides workers, only agents of Hive get keys, by their ID.
		Agent: !strings.HasPrefix(principal, domain.LocalWorkerPrincipalPrefix),
	}); err != nil {
		return "", err
	}
	return plaintext, nil
}

// Revoke implements KeyMinter.
func (m *FlowKeyMinter) Revoke(ctx context.Context, principal string) error {
	keys, err := m.store.ListAPIKeys(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, k := range keys {
		if k.Principal != principal || k.RevokedAt != nil {
			continue
		}
		if err := m.store.RevokeAPIKey(ctx, k.ID, time.Now().UTC()); err != nil && !errors.Is(err, domain.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// HTTPKeyMinterConfig configures an HTTPKeyMinter.
type HTTPKeyMinterConfig struct {
	Service string
	// BaseURL is the prefix of /v1/api-keys, e.g. http://sharkfin:16000/api.
	BaseURL string
	// AdminKey authorizes minting. AdminKeyFile, when set, takes precedence
	// and is re-read for every request, so the key can be rotated in place.
	AdminKey     string
	AdminKeyFile string
	Scopes       []string
	// SendRuntime adds the worker's runtime to mint requests. Only Hive knows
	// the field; other services may refuse it.
	SendRuntime bool
}

// HTTPKeyMinter mints keys through the /v1/api-keys API that Hive, Combine and
// Sharkfin share.
type HTTPKeyMinter struct {
	cfg  HTTPKeyMinterConfig
	http *http.Client
}

// NewHTTPKeyMinter validates cfg and returns the minter.
func NewHTTPKeyMinter(cfg HTTPKeyMinterConfig) (*HTTPKeyMinter, error) {
	scopes, err := requireScopes(cfg.Service, cfg.Scopes)
	if err != nil {
		return nil, err
	}
	cfg.Scopes = scopes
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("%s key minter needs an http(s) base URL: %w", cfg.Service, domain.ErrValidation)
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if cfg.AdminKey == "" && cfg.AdminKeyFile == "" {
		return nil, fmt.Errorf("%s key minter needs an admin key: %w", cfg.Service, domain.ErrValidation)
	}
	return &HTTPKeyMinter{cfg: cfg, http: &http.Client{Timeout: mintRequestTimeout, CheckRedirect: noRedirects}}, nil
}

// Service implements KeyMinter.
func (m *HTTPKeyMinter) Service() string { return m.cfg.Service }

// Mint implements KeyMinter.
func (m *HTTPKeyMinter) Mint(ctx context.Context, principal, runtime string) (string, error) {
	if !m.cfg.SendRuntime {
		runtime = ""
	}
	body, err := json.Marshal(struct {
		Name      string   `json:"name"`
		Principal string   `json:"principal"`
		Scopes    []string `json:"scopes"`
		Runtime   string   `json:"runtime,omitempty"`
	}{principal, principal, m.cfg.Scopes, runtime})
	if err != nil {
		return "", err
	}
	var out struct {
		Key string `json:"key"`
	}
	if err := m.call(ctx, http.MethodPost, "/v1/api-keys", body, http.StatusCreated, &out); err != nil {
		return "", err
	}
	if out.Key == "" {
		return "", errors.New("service returned no key")
	}
	return out.Key, nil
}

// Revoke implements KeyMinter.
func (m *HTTPKeyMinter) Revoke(ctx context.Context, principal string) error {
	var keys []struct {
		ID        string `json:"id"`
		Principal string `json:"principal"`
		RevokedAt string `json:"revoked_at"`
	}
	q := url.Values{"principal": {principal}}
	if err := m.call(ctx, http.MethodGet, "/v1/api-keys?"+q.Encode(), nil, http.StatusOK, &keys); err != nil {
		return fmt.Errorf("list keys: %w", err)
	}
	var errs []error
	for _, k := range keys {
		// The principal check guards against a service that ignores the
		// filter: the admin key could otherwise revoke everyone's keys.
		if k.Principal != principal || k.RevokedAt != "" {
			continue
		}
		err := m.call(ctx, http.MethodDelete, "/v1/api-keys/"+url.PathEscape(k.ID), nil, http.StatusNoContent, nil)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			errs = append(errs, fmt.Errorf("key %s: %w", k.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (m *HTTPKeyMinter) call(ctx context.Context, method, pathAndQuery string, body []byte, wantStatus int, out any) error {
	token := m.cfg.AdminKey
	if f := m.cfg.AdminKeyFile; f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return fmt.Errorf("read admin key: %w", err)
		}
		token = strings.TrimSpace(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, m.cfg.BaseURL+pathAndQuery, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", domain.ErrRuntimeUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != wantStatus {
		if resp.StatusCode < 300 {
			// Not echoed: a success body may contain a key.
			return fmt.Errorf("unexpected status %d (want %d)", resp.StatusCode, wantStatus)
		}
		return statusError(resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}
