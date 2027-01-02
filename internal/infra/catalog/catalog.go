// SPDX-License-Identifier: Apache-2.0

// Package catalog reads published workflows from the catalogs that the fort approves.
//
// What a catalog answers is untrusted: this package only makes sure that Flow asks no
// other host for it than it may. Nothing here sends a credential.
package catalog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/publicnet"
)

const (
	requestTimeout = 15 * time.Second
	maxEntry       = 1 << 20
)

var errInternalAddress = errors.New("the address is not on the public internet")

// Client implements domain.WorkflowCatalog.
type Client struct {
	// catalog reaches the catalog itself, which an operator approved and which may be
	// on the local network; others reaches every other host.
	catalog, others *http.Client
}

var _ domain.WorkflowCatalog = (*Client)(nil)

// New returns a Client.
func New() *Client { return newClient(publicnet.Public) }

func newClient(allowed func(netip.Addr) bool) *Client {
	client := func(allowed func(netip.Addr) bool) *http.Client {
		tr := publicnet.Transport(requestTimeout, allowed, errInternalAddress)
		tr.DisableCompression = true // the digest is of the bytes as they are sent
		return &http.Client{
			Timeout:       requestTimeout,
			Transport:     tr,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return &Client{catalog: client(func(netip.Addr) bool { return true }), others: client(allowed)}
}

func parseCatalog(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" || u.User != nil {
		return nil, errors.New("the catalog's address is not usable")
	}
	return u, nil
}

// Entry implements domain.WorkflowCatalog.
func (c *Client) Entry(ctx context.Context, catalogURL, entryID string) ([]byte, error) {
	base, err := parseCatalog(catalogURL)
	if err != nil {
		return nil, err
	}
	if entryID == "" || entryID == "." || entryID == ".." {
		return nil, fmt.Errorf("%w: workflow %q", domain.ErrNotFound, entryID)
	}
	u, err := base.Parse("api/v1/workflows/" + url.PathEscape(entryID))
	if err != nil {
		return nil, err
	}
	body, err := get(ctx, c.catalog, u, maxEntry)
	if err == nil && len(body) > maxEntry {
		return nil, errors.New("the catalog's answer is too long")
	}
	return body, err
}

// Bundle implements domain.WorkflowCatalog.
func (c *Client) Bundle(ctx context.Context, catalogURL, bundleURL string, max int64) ([]byte, error) {
	base, err := parseCatalog(catalogURL)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(bundleURL)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.ContainsAny(bundleURL, "#\\") {
		return nil, errors.New("the workflow's address is not usable")
	}
	client := c.catalog
	switch {
	case u.Scheme == "" && u.Host == "" && strings.HasPrefix(bundleURL, "/") && !strings.HasPrefix(bundleURL, "//"):
		u = base.ResolveReference(u)
	case u.Scheme == "https" && u.Hostname() != "":
		if !strings.EqualFold(u.Hostname(), base.Hostname()) {
			client = c.others
		}
	default:
		return nil, errors.New("the workflow's address is not usable")
	}
	return get(ctx, client, u, max)
}

// get reads at most max+1 bytes.
func get(ctx context.Context, client *http.Client, u *url.URL, max int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Cache-Control", "no-cache, no-store")
	req.Header.Set("Pragma", "no-cache")
	req.Header.Set("User-Agent", "flow")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the catalog can't be reached: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, fmt.Errorf("%w: the catalog has nothing at %s", domain.ErrNotFound, u.Path)
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, errors.New("the catalog answered with a redirect, which Flow doesn't follow")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("the catalog answered %d", resp.StatusCode)
	case resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity":
		return nil, errors.New("the catalog's answer is encoded, which Flow didn't ask for")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, fmt.Errorf("the catalog's answer can't be read: %w", err)
	}
	return body, nil
}
