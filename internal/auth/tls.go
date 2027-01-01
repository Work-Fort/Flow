// SPDX-License-Identifier: Apache-2.0
package auth

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"os"
	"time"
)

// LoadCertPool returns a copy of the system cert pool (or an empty pool if
// unavailable) with PEM certificates from caCertPath appended when non-empty.
func LoadCertPool(caCertPath string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if caCertPath == "" {
		return pool, nil
	}
	pemBytes, err := os.ReadFile(caCertPath)
	if err != nil {
		return nil, fmt.Errorf("read CA bundle %s: %w", caCertPath, err)
	}
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, fmt.Errorf("no valid PEM certificates found in %s", caCertPath)
	}
	return pool, nil
}

// NewHTTPClient returns an *http.Client trusting the system cert pool plus
// caCertPath (if non-empty).
func NewHTTPClient(caCertPath string, timeout time.Duration) (*http.Client, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if caCertPath == "" {
		return &http.Client{Timeout: timeout}, nil
	}
	pool, err := LoadCertPool(caCertPath)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}, nil
}

// skipTLSVerify makes c accept any server certificate.
func skipTLSVerify(c *http.Client) {
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		tr = http.DefaultTransport.(*http.Transport).Clone()
	}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	tr.TLSClientConfig.InsecureSkipVerify = true //nolint:gosec // asked for by the operator
	c.Transport = tr
}
