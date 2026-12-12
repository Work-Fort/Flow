// SPDX-License-Identifier: GPL-2.0-only
package nexus

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

// TLSConfig configures optional TLS 1.3 mTLS and multi-root CA verification for
// outbound Nexus daemon requests. Files are reloaded dynamically on mtime changes.
type TLSConfig struct {
	ClientCertFile string
	ClientKeyFile  string
	CACertFile     string
}

type tlsReloader struct {
	cfg     TLSConfig
	mu      sync.RWMutex
	cert    *tls.Certificate
	rootCAs *x509.CertPool
	certMT  time.Time
	keyMT   time.Time
	caMT    time.Time
	dialer  *net.Dialer
}

func newTLSReloader(cfg TLSConfig) (*tlsReloader, error) {
	if (cfg.ClientCertFile == "") != (cfg.ClientKeyFile == "") {
		return nil, errors.New("nexus tls requires both client_cert and client_key")
	}
	r := &tlsReloader{
		cfg:    cfg,
		dialer: &net.Dialer{Timeout: 10 * time.Second},
	}
	if err := r.reloadLocked(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *tlsReloader) tlsConfigForDial() (*tls.Config, error) {
	if err := r.reloadIfChanged(); err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()

	cfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    r.rootCAs,
		NextProtos: []string{"http/1.1"},
	}
	if r.cert != nil {
		cfg.Certificates = []tls.Certificate{*r.cert}
	}
	return cfg, nil
}

func (r *tlsReloader) reloadIfChanged() error {
	r.mu.RLock()
	need := false
	if r.cfg.ClientCertFile != "" {
		st, err := os.Stat(r.cfg.ClientCertFile)
		if err != nil {
			r.mu.RUnlock()
			return fmt.Errorf("stat nexus client cert: %w", err)
		}
		if !st.ModTime().Equal(r.certMT) {
			need = true
		}
		kst, err := os.Stat(r.cfg.ClientKeyFile)
		if err != nil {
			r.mu.RUnlock()
			return fmt.Errorf("stat nexus client key: %w", err)
		}
		if !kst.ModTime().Equal(r.keyMT) {
			need = true
		}
	}
	if r.cfg.CACertFile != "" {
		cst, err := os.Stat(r.cfg.CACertFile)
		if err != nil {
			r.mu.RUnlock()
			return fmt.Errorf("stat nexus ca cert: %w", err)
		}
		if !cst.ModTime().Equal(r.caMT) {
			need = true
		}
	}
	r.mu.RUnlock()
	if !need {
		return nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reloadLocked()
}

func (r *tlsReloader) reloadLocked() error {
	if r.cfg.ClientCertFile != "" {
		cStat, err := os.Stat(r.cfg.ClientCertFile)
		if err != nil {
			return fmt.Errorf("stat nexus client cert: %w", err)
		}
		kStat, err := os.Stat(r.cfg.ClientKeyFile)
		if err != nil {
			return fmt.Errorf("stat nexus client key: %w", err)
		}
		pair, err := tls.LoadX509KeyPair(r.cfg.ClientCertFile, r.cfg.ClientKeyFile)
		if err != nil {
			return fmt.Errorf("load nexus client keypair: %w", err)
		}
		r.cert = &pair
		r.certMT = cStat.ModTime()
		r.keyMT = kStat.ModTime()
	}

	if r.cfg.CACertFile != "" {
		caStat, err := os.Stat(r.cfg.CACertFile)
		if err != nil {
			return fmt.Errorf("stat nexus ca bundle: %w", err)
		}
		pemBytes, err := os.ReadFile(r.cfg.CACertFile)
		if err != nil {
			return fmt.Errorf("read nexus ca bundle: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemBytes) {
			return fmt.Errorf("no valid PEM certificates found in %s", r.cfg.CACertFile)
		}
		r.rootCAs = pool
		r.caMT = caStat.ModTime()
	}

	return nil
}

// NewTLSHTTPClient returns an *http.Client enforcing TLS 1.3 (preserving Go's
// default X25519MLKEM768 key exchange) and dynamically reloading client cert/key
// and multi-root CA bundles when files change on disk.
func NewTLSHTTPClient(cfg TLSConfig, timeout time.Duration) (*http.Client, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	reloader, err := newTLSReloader(cfg)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		tlsCfg, err := reloader.tlsConfigForDial()
		if err != nil {
			return nil, err
		}
		d := tls.Dialer{
			NetDialer: reloader.dialer,
			Config:    tlsCfg,
		}
		return d.DialContext(ctx, network, addr)
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}, nil
}
