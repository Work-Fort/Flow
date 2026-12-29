// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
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

// principalEnabled reports whether a principal may act. An agent needs an explicit
// active state: a disabled, missing or unknown one denies. Hive gives no such
// state for people.
func principalEnabled(e *hivev1.DirectoryPrincipal) bool {
	return e.GetKind() != "agent" || e.GetAgentAccessState() == hivev1.AgentAccessState_AGENT_ACCESS_STATE_ACTIVE
}

// decodeDirectory reads workfort.hive.v1.PrincipalDirectory, or a bare list of
// its principals.
func decodeDirectory(body []byte) ([]domain.Principal, string, error) {
	etag := ""
	entries, err := svcclient.DecodeList(body, func(d *hivev1.PrincipalDirectory) []*hivev1.DirectoryPrincipal {
		etag = d.GetEtag()
		return d.GetPrincipals()
	})
	if err != nil {
		return nil, "", fmt.Errorf("decode hive principal directory: %w", err)
	}
	out := make([]domain.Principal, 0, len(entries))
	for _, e := range entries {
		if strings.TrimSpace(e.GetPrincipal()) == "" {
			continue
		}
		out = append(out, domain.Principal{
			Kind: e.GetKind(), Principal: e.GetPrincipal(), Username: e.GetUsername(), DisplayName: e.GetDisplayName(),
			Teams: append([]string{}, e.GetTeams()...), TeamID: e.GetTeamId(), IsLead: e.GetIsLead(),
			Enabled: principalEnabled(e),
		})
	}
	return out, etag, nil
}
