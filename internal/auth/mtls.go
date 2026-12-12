// SPDX-License-Identifier: GPL-2.0-only
package auth

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// MTLSConfig configures the dedicated agent/service mutual-TLS listener.
type MTLSConfig struct {
	Addr         string
	CertFile     string
	KeyFile      string
	ClientCAFile string
	SANSuffix    string
}

// MTLSReloader serves TLS config for the mTLS listener and dynamically reloads
// the server certificate, key, and client CA bundle when files change on disk.
type MTLSReloader struct {
	cfg       MTLSConfig
	mu        sync.RWMutex
	cert      *tls.Certificate
	clientCAs *x509.CertPool
	certMTime time.Time
	keyMTime  time.Time
	caMTime   time.Time
}

// NewMTLSReloader loads the server cert/key and client CA pool immediately.
func NewMTLSReloader(cfg MTLSConfig) (*MTLSReloader, error) {
	if cfg.CertFile == "" || cfg.KeyFile == "" || cfg.ClientCAFile == "" {
		return nil, errors.New("mtls requires cert, key, and client CA files")
	}
	r := &MTLSReloader{cfg: cfg}
	if err := r.reloadLocked(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *MTLSReloader) reloadIfChanged() error {
	cStat, err := os.Stat(r.cfg.CertFile)
	if err != nil {
		return err
	}
	kStat, err := os.Stat(r.cfg.KeyFile)
	if err != nil {
		return err
	}
	caStat, err := os.Stat(r.cfg.ClientCAFile)
	if err != nil {
		return err
	}

	r.mu.RLock()
	unchanged := r.cert != nil &&
		cStat.ModTime().Equal(r.certMTime) &&
		kStat.ModTime().Equal(r.keyMTime) &&
		caStat.ModTime().Equal(r.caMTime)
	r.mu.RUnlock()
	if unchanged {
		return nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reloadLocked()
}

func (r *MTLSReloader) reloadLocked() error {
	cStat, err := os.Stat(r.cfg.CertFile)
	if err != nil {
		return fmt.Errorf("stat mtls cert: %w", err)
	}
	kStat, err := os.Stat(r.cfg.KeyFile)
	if err != nil {
		return fmt.Errorf("stat mtls key: %w", err)
	}
	caStat, err := os.Stat(r.cfg.ClientCAFile)
	if err != nil {
		return fmt.Errorf("stat mtls client CA: %w", err)
	}

	cert, err := tls.LoadX509KeyPair(r.cfg.CertFile, r.cfg.KeyFile)
	if err != nil {
		return fmt.Errorf("load mtls server keypair: %w", err)
	}
	caPEM, err := os.ReadFile(r.cfg.ClientCAFile)
	if err != nil {
		return fmt.Errorf("read mtls client CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return fmt.Errorf("no valid CA certs in %s", r.cfg.ClientCAFile)
	}

	r.cert = &cert
	r.clientCAs = pool
	r.certMTime = cStat.ModTime()
	r.keyMTime = kStat.ModTime()
	r.caMTime = caStat.ModTime()
	return nil
}

// TLSConfig returns a TLS 1.3 *tls.Config that enforces verified client
// certificates against ClientCAFile and refreshes materials dynamically.
func (r *MTLSReloader) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		GetConfigForClient: func(_ *tls.ClientHelloInfo) (*tls.Config, error) {
			_ = r.reloadIfChanged()
			r.mu.RLock()
			defer r.mu.RUnlock()
			return &tls.Config{
				MinVersion:   tls.VersionTLS13,
				Certificates: []tls.Certificate{*r.cert},
				ClientCAs:    r.clientCAs,
				ClientAuth:   tls.RequireAndVerifyClientCert,
			}, nil
		},
	}
}

// ExtractMTLSIdentity extracts an Identity from a verified TLS peer
// certificate. When sanSuffix is non-empty, it finds a DNS SAN matching
// <single-label><normalized-suffix>. Otherwise it falls back to Subject.CN.
func ExtractMTLSIdentity(state *tls.ConnectionState, sanSuffix string) (Identity, error) {
	if state == nil || len(state.VerifiedChains) == 0 || len(state.VerifiedChains[0]) == 0 {
		return Identity{}, errors.New("client certificate required")
	}
	leaf := state.VerifiedChains[0][0]

	var name string
	if sanSuffix != "" {
		suffix := "." + strings.TrimPrefix(sanSuffix, ".")
		for _, dns := range leaf.DNSNames {
			if strings.HasSuffix(dns, suffix) {
				label := strings.TrimSuffix(dns, suffix)
				if label != "" && !strings.Contains(label, ".") {
					name = label
					break
				}
			}
		}
		if name == "" {
			return Identity{}, fmt.Errorf("client certificate missing DNS SAN with suffix %q", suffix)
		}
	} else {
		name = strings.TrimSpace(leaf.Subject.CommonName)
		if name == "" {
			return Identity{}, errors.New("client certificate missing subject common name")
		}
	}

	return Identity{
		Subject:    name,
		Username:   name,
		Name:       name,
		AuthMethod: "mtls",
	}, nil
}

// ClientTLSConfig builds a TLS 1.3 client configuration presenting certFile/keyFile
// and verifying the server against caCertFile (if non-empty).
func ClientTLSConfig(certFile, keyFile, caCertFile string) (*tls.Config, error) {
	if certFile == "" || keyFile == "" {
		return nil, errors.New("client cert and key are required")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load client keypair: %w", err)
	}
	pool, err := LoadCertPool(caCertFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		RootCAs:      pool,
	}, nil
}

// NewMTLSHTTPClient constructs an *http.Client configured with ClientTLSConfig.
func NewMTLSHTTPClient(certFile, keyFile, caCertFile string, timeout time.Duration) (*http.Client, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	tlsCfg, err := ClientTLSConfig(certFile, keyFile, caCertFile)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = tlsCfg
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}, nil
}
