// SPDX-License-Identifier: Apache-2.0

// Package nexustrust decides which Nexus servers Flow may contact, for what, and
// keeps changes of that apart from the work that relies on it.
package nexustrust

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// exclusiveTimeout bounds how long a change waits for running work.
const exclusiveTimeout = 30 * time.Second

// Gate holds the approvals and the credentials in use. A new Gate approves
// nothing. It keeps apart the admissions and changes of one Flow only; there must
// not be two on one database.
type Gate struct {
	uses domain.NexusCredentials

	mu      sync.Mutex
	origins []domain.TrustedNexusOrigin
	flights map[*flight]struct{}

	// readers counts the running admissions, exclusive says that a change runs.
	readers   int
	exclusive bool
	changed   chan struct{} // closed and replaced when either ends
}

// flight is a request whose answer may still be read.
type flight struct {
	url     string
	purpose domain.NexusPurpose
	cancel  context.CancelCauseFunc
}

// New returns a Gate for a run of Flow that sends the credentials in uses.
func New(uses domain.NexusCredentials) *Gate {
	full := domain.NexusCredentials{}
	for _, p := range domain.NexusPurposes {
		if full[p] = slices.Clone(uses[p]); len(full[p]) == 0 {
			full[p] = []domain.NexusCredential{domain.NexusCredentialNone}
		}
	}
	return &Gate{uses: full, flights: map[*flight]struct{}{}, changed: make(chan struct{})}
}

// Uses returns the credentials in use, with every purpose.
func (g *Gate) Uses() domain.NexusCredentials { return g.uses }

// Set replaces the approvals. Requests that they no longer allow end at once.
func (g *Gate) Set(origins []domain.TrustedNexusOrigin) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.origins = slices.Clone(origins)
	for f := range g.flights {
		if !g.allowed(f.url, f.purpose) {
			f.cancel(errBlocked)
		}
	}
}

func (g *Gate) allowed(url string, purpose domain.NexusPurpose) bool {
	return len(domain.MissingNexusApprovals(g.origins, g.uses, url, purpose)) == 0
}

// Allowed reports whether Flow may contact url for purpose with all that it sends.
func (g *Gate) Allowed(url string, purpose domain.NexusPurpose) bool {
	return len(g.Missing(url, purpose)) == 0
}

// Missing returns the credentials in use that url isn't approved for.
func (g *Gate) Missing(url string, purpose domain.NexusPurpose) []domain.NexusCredential {
	g.mu.Lock()
	defer g.mu.Unlock()
	return domain.MissingNexusApprovals(g.origins, g.uses, domain.NormalizeNexusURL(url), purpose)
}

// Admit keeps changes out until release is called. Admissions may overlap and
// nest; a waiting change doesn't hold them up.
func (g *Gate) Admit() (release func()) {
	g.mu.Lock()
	for g.exclusive {
		wait := g.changed
		g.mu.Unlock()
		<-wait
		g.mu.Lock()
	}
	g.readers++
	g.mu.Unlock()
	return sync.OnceFunc(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.readers--; g.readers == 0 {
			g.wake()
		}
	})
}

func (g *Gate) wake() {
	close(g.changed)
	g.changed = make(chan struct{})
}

// Exclusive waits until no admission runs and keeps them out until release is
// called. Whoever holds an Admit must not call it.
func (g *Gate) Exclusive(ctx context.Context) (release func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, exclusiveTimeout)
	defer cancel()
	g.mu.Lock()
	for g.exclusive || g.readers > 0 {
		wait := g.changed
		g.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: Flow is busy starting work; try again", domain.ErrRuntimeUnavailable)
		}
		g.mu.Lock()
	}
	g.exclusive = true
	g.mu.Unlock()
	return sync.OnceFunc(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.exclusive = false
		g.wake()
	}), nil
}

var errBlocked = fmt.Errorf("%w: %w", domain.ErrRuntimeUnavailable, domain.ErrNexusBlocked)

// Transport returns next with a check before each request, also those after a
// redirect. A request that a change blocks while it runs fails with ErrNexusBlocked.
func (g *Gate) Transport(purpose domain.NexusPurpose, next http.RoundTripper) http.RoundTripper {
	if next == nil {
		next = http.DefaultTransport
	}
	return &transport{gate: g, purpose: purpose, next: next}
}

type transport struct {
	gate    *Gate
	purpose domain.NexusPurpose
	next    http.RoundTripper
}

// CloseIdleConnections lets http.Client.CloseIdleConnections reach next.
func (t *transport) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	refuse := func(err error) (*http.Response, error) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	url, ok := domain.CanonicalNexusURL(req.URL.Scheme + "://" + req.URL.Host)
	if !ok || req.URL.User != nil {
		return refuse(errBlocked)
	}
	ctx, cancel := context.WithCancelCause(req.Context())
	f := &flight{url: url, purpose: t.purpose, cancel: cancel}
	g := t.gate
	g.mu.Lock()
	if !g.allowed(url, t.purpose) {
		g.mu.Unlock()
		cancel(nil)
		return refuse(errBlocked)
	}
	g.flights[f] = struct{}{}
	g.mu.Unlock()
	end := sync.OnceFunc(func() {
		g.mu.Lock()
		delete(g.flights, f)
		g.mu.Unlock()
		cancel(nil)
	})
	resp, err := t.next.RoundTrip(req.WithContext(ctx))
	if err != nil {
		err = blockedErr(ctx, err)
		end()
		return nil, err
	}
	resp.Body = &body{ReadCloser: resp.Body, ctx: ctx, end: end}
	return resp, nil
}

// blockedErr returns why ctx ended if a change of the approvals ended it.
func blockedErr(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); errors.Is(cause, domain.ErrNexusBlocked) {
		return cause
	}
	return err
}

type body struct {
	io.ReadCloser
	ctx context.Context
	end func()
}

func (b *body) Read(p []byte) (int, error) {
	// What has arrived already doesn't count any more either.
	if err := blockedErr(b.ctx, nil); err != nil {
		return 0, err
	}
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = blockedErr(b.ctx, err)
	}
	return n, err
}

func (b *body) Close() error {
	defer b.end()
	return b.ReadCloser.Close()
}

// SameOrigin is a CheckRedirect that follows no redirect to another origin.
func SameOrigin(req *http.Request, via []*http.Request) error {
	from, ok1 := domain.CanonicalNexusURL(via[0].URL.Scheme + "://" + via[0].URL.Host)
	to, ok2 := domain.CanonicalNexusURL(req.URL.Scheme + "://" + req.URL.Host)
	switch {
	case !ok1 || !ok2 || from != to || req.URL.User != nil:
		return errors.New("nexus redirected to another server, which Flow doesn't follow")
	case len(via) >= 10:
		return errors.New("nexus redirected too often")
	}
	return nil
}
