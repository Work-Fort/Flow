// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// DirectoryTTL is how long a fetched principal directory is served without
// asking Hive again.
const DirectoryTTL = 30 * time.Second

const directoryPath = "/v1/directory/principals"

// Directory implements domain.PrincipalDirectory with Hive's
// GET /v1/directory/principals. It caches the answer for its TTL and then
// revalidates it with If-None-Match, so an unchanged directory costs a 304.
// When Hive cannot be reached and a copy is cached, the stale copy is served.
type Directory struct {
	client *svcclient.Client
	ttl    time.Duration
	now    func() time.Time

	mu        sync.Mutex
	cached    []domain.Principal
	hasCache  bool
	etag      string
	fetchedAt time.Time
	warnedAt  time.Time
}

// NewDirectory returns a Directory using the Hive connection settings cfg
// (Bearer token, token file or mTLS, as for the identity adapter).
func NewDirectory(cfg svcclient.Config) (*Directory, error) {
	if cfg.Name == "" {
		cfg.Name = "hive"
	}
	c, err := svcclient.New(cfg)
	if err != nil {
		return nil, err
	}
	return &Directory{client: c, ttl: DirectoryTTL, now: time.Now}, nil
}

// WithTTL sets the cache lifetime (tests). Returns d for chaining.
func (d *Directory) WithTTL(ttl time.Duration) *Directory {
	d.ttl = ttl
	return d
}

// ListPrincipals returns the directory's principals (a copy the caller may
// change).
func (d *Directory) ListPrincipals(ctx context.Context) ([]domain.Principal, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.hasCache && d.now().Sub(d.fetchedAt) < d.ttl {
		return slices.Clone(d.cached), nil
	}
	header := http.Header{}
	if d.hasCache && d.etag != "" {
		header.Set("If-None-Match", d.etag)
	}
	status, respHeader, body, err := d.client.GetWithStatus(ctx, directoryPath, header)
	if err != nil {
		if d.hasCache {
			d.warnStale(err)
			return slices.Clone(d.cached), nil
		}
		return nil, err
	}
	switch {
	case status == http.StatusNotModified && d.hasCache:
		d.fetchedAt = d.now()
		return slices.Clone(d.cached), nil
	case status >= 200 && status <= 299:
	default:
		statusErr := d.client.StatusError(directoryPath, status, body)
		if d.hasCache && status >= 500 {
			d.warnStale(statusErr)
			return slices.Clone(d.cached), nil
		}
		return nil, statusErr
	}
	principals, etag, err := decodeDirectory(body)
	if err != nil {
		return nil, err
	}
	if h := strings.TrimSpace(respHeader.Get("ETag")); h != "" {
		etag = h
	}
	d.cached, d.hasCache, d.etag, d.fetchedAt = principals, true, etag, d.now()
	return slices.Clone(principals), nil
}

// warnStale logs, at most once per TTL, that an old copy is served.
func (d *Directory) warnStale(err error) {
	if d.now().Sub(d.warnedAt) < d.ttl {
		return
	}
	d.warnedAt = d.now()
	log.Warn("hive principal directory unavailable, using the last copy", "age", d.now().Sub(d.fetchedAt).Round(time.Second), "err", err)
}

// directoryEntry is a principal as Hive sends it. Teams may be a list of
// slugs or of team objects.
type directoryEntry struct {
	Kind        string          `json:"kind"`
	Principal   string          `json:"principal"`
	Username    string          `json:"username"`
	DisplayName string          `json:"display_name"`
	Teams       json.RawMessage `json:"teams"`
	TeamID      string          `json:"team_id"`
	IsLead      bool            `json:"is_lead"`
	Enabled     *bool           `json:"enabled"`
}

// decodeDirectory decodes {"principals": [...], "etag": "..."} or a bare
// list of principals.
func decodeDirectory(body []byte) ([]domain.Principal, string, error) {
	var wrapped struct {
		Principals []directoryEntry `json:"principals"`
		ETag       string           `json:"etag"`
	}
	var entries []directoryEntry
	if err := json.Unmarshal(body, &wrapped); err == nil {
		entries = wrapped.Principals
	} else if err := json.Unmarshal(body, &entries); err != nil {
		return nil, "", fmt.Errorf("decode hive principal directory: %w", err)
	}
	out := make([]domain.Principal, 0, len(entries))
	for _, e := range entries {
		if strings.TrimSpace(e.Principal) == "" {
			continue
		}
		p := domain.Principal{
			Kind: e.Kind, Principal: e.Principal, Username: e.Username, DisplayName: e.DisplayName,
			Teams: decodeTeams(e.Teams), TeamID: e.TeamID, IsLead: e.IsLead, Enabled: e.Enabled == nil || *e.Enabled,
		}
		out = append(out, p)
	}
	return out, wrapped.ETag, nil
}

func decodeTeams(raw json.RawMessage) []string {
	teams := []string{}
	if len(raw) == 0 {
		return teams
	}
	var names []string
	if json.Unmarshal(raw, &names) == nil {
		return append(teams, names...)
	}
	var objs []struct {
		Slug string `json:"slug"`
		ID   string `json:"id"`
	}
	if json.Unmarshal(raw, &objs) == nil {
		for _, o := range objs {
			if s := firstNonBlank(o.Slug, o.ID); s != "" {
				teams = append(teams, s)
			}
		}
	}
	return teams
}

func firstNonBlank(ss ...string) string {
	for _, s := range ss {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}
