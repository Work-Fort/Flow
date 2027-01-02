// SPDX-License-Identifier: Apache-2.0
package media

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

// S3Config configures an S3-compatible bucket (path-style addressing).
type S3Config struct {
	Endpoint   string
	Bucket     string
	Prefix     string
	Region     string
	AccessKey  string
	SecretKey  string
	CACertPath string
	// Direct makes clients send and get files straight from the bucket, by presigned
	// URLs. They must be able to reach Endpoint, and it needs the keys.
	Direct bool
	// HTTPClient is for tests.
	HTTPClient *http.Client
	Now        func() time.Time
}

// S3Store keeps objects in an S3-compatible bucket. It streams them through Flow,
// or, when it is direct, redirects Flow's signed /media URLs to presigned ones.
type S3Store struct {
	endpoint  *url.URL
	bucket    string
	prefix    string
	region    string
	accessKey string
	secretKey string
	direct    bool
	client    *http.Client
	now       func() time.Time
}

// unsignedPayload lets uploads stream without hashing the body first.
const unsignedPayload = "UNSIGNED-PAYLOAD"

// amzTime is how S3 writes times.
const amzTime = "20060102T150405Z"

// NewS3Store validates cfg.
func NewS3Store(cfg S3Config) (*S3Store, error) {
	if strings.TrimSpace(cfg.Endpoint) == "" || strings.TrimSpace(cfg.Bucket) == "" {
		return nil, errors.New("media s3: endpoint and bucket are required")
	}
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("media s3: invalid endpoint %q", cfg.Endpoint)
	}
	if cfg.Direct && (cfg.AccessKey == "" || cfg.SecretKey == "") {
		return nil, errors.New("media s3: direct uploads and downloads need an access key and a secret key")
	}
	prefix := strings.Trim(strings.TrimSpace(cfg.Prefix), "/")
	if prefix != "" {
		prefix += "/"
	}
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = "us-east-1"
	}
	client := cfg.HTTPClient
	if client == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if p := strings.TrimSpace(cfg.CACertPath); p != "" {
			pemBytes, err := os.ReadFile(p)
			if err != nil {
				return nil, fmt.Errorf("media s3: read ca cert %q: %w", p, err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pemBytes) {
				return nil, fmt.Errorf("media s3: ca cert %q has no certificates", p)
			}
			tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
		}
		// No overall timeout: media streams for as long as the player reads.
		client = &http.Client{Transport: tr}
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &S3Store{
		endpoint: u, bucket: strings.Trim(strings.TrimSpace(cfg.Bucket), "/"), prefix: prefix, region: region,
		accessKey: cfg.AccessKey, secretKey: cfg.SecretKey, direct: cfg.Direct, client: client, now: now,
	}, nil
}

func (s *S3Store) objectURL(key string) string {
	u := *s.endpoint
	segs := []string{}
	for _, seg := range strings.Split(s.prefix+key, "/") {
		if seg != "" {
			segs = append(segs, url.PathEscape(seg))
		}
	}
	u.RawPath = strings.TrimRight(s.endpoint.EscapedPath(), "/") + "/" + url.PathEscape(s.bucket) + "/" + strings.Join(segs, "/")
	u.Path, _ = url.PathUnescape(u.RawPath)
	return u.String()
}

func (s *S3Store) request(ctx context.Context, method, key string, body io.Reader) (*http.Request, error) {
	if strings.Contains(key, "..") || key == "" {
		return nil, fmt.Errorf("bad media key %q", key)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.objectURL(key), body)
	if err != nil {
		return nil, fmt.Errorf("media s3: build request: %w", err)
	}
	return req, nil
}

func (s *S3Store) do(req *http.Request) (*http.Response, error) {
	now := s.now().UTC()
	req.Header.Set("x-amz-date", now.Format(amzTime))
	req.Header.Set("x-amz-content-sha256", unsignedPayload)
	if s.accessKey != "" && s.secretKey != "" {
		signV4(req, now, s.region, s.accessKey, s.secretKey)
	}
	return s.client.Do(req)
}

// Put uploads the object. One of unknown size (-1) goes up in parts, each of which is
// kept in memory meanwhile.
func (s *S3Store) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	if size < 0 {
		return s.putUnsized(ctx, key, r, contentType)
	}
	req, err := s.request(ctx, http.MethodPut, key, r)
	if err != nil {
		return err
	}
	req.ContentLength = size
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := s.do(req)
	if err != nil {
		return fmt.Errorf("media s3: put %s: %w", key, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("media s3: put %s: HTTP %d: %s", key, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

// Open downloads the object.
func (s *S3Store) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	req, err := s.request(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.do(req)
	if err != nil {
		return nil, fmt.Errorf("media s3: get %s: %w", key, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("media s3: get %s: HTTP %d", key, resp.StatusCode)
	}
	return resp.Body, nil
}

// Delete removes the object.
func (s *S3Store) Delete(ctx context.Context, key string) error {
	req, err := s.request(ctx, http.MethodDelete, key, nil)
	if err != nil {
		return err
	}
	resp, err := s.do(req)
	if err != nil {
		return fmt.Errorf("media s3: delete %s: %w", key, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound && (resp.StatusCode < 200 || resp.StatusCode > 299) {
		return fmt.Errorf("media s3: delete %s: HTTP %d", key, resp.StatusCode)
	}
	return nil
}

// Serve streams the object, passing Range on to the bucket. Conditional
// requests are answered here against the attachment's own ETag.
func (s *S3Store) Serve(w http.ResponseWriter, r *http.Request, o Object) {
	if s.direct {
		s.redirect(w, r, o)
		return
	}
	etag := o.ETag()
	if inm := r.Header.Get("If-None-Match"); inm != "" && etagMatches(inm, etag) {
		setHeaders(w, o)
		w.Header().Del("Content-Type")
		w.WriteHeader(http.StatusNotModified)
		return
	}
	method := http.MethodGet
	if r.Method == http.MethodHead {
		method = http.MethodHead
	}
	req, err := s.request(r.Context(), method, o.Key, nil)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if rng := r.Header.Get("Range"); rng != "" {
		// If-Range with another validator asks for the whole file.
		if ir := r.Header.Get("If-Range"); ir == "" || etagMatches(ir, etag) {
			req.Header.Set("Range", rng)
		}
	}
	resp, err := s.do(req)
	if err != nil {
		http.Error(w, "media unavailable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable:
	case http.StatusNotFound:
		http.Error(w, "not found", http.StatusNotFound)
		return
	default:
		http.Error(w, "media unavailable", http.StatusBadGateway)
		return
	}
	setHeaders(w, o)
	for _, h := range []string{"Content-Length", "Content-Range", "Last-Modified"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if method == http.MethodGet {
		_, _ = io.Copy(w, resp.Body)
	}
}

// signV4 signs req with AWS Signature Version 4 over its host and all its x-amz-*
// headers, as S3 demands.
func signV4(req *http.Request, now time.Time, region, accessKey, secretKey string) {
	headers := map[string]string{"host": req.URL.Host}
	for k, v := range req.Header {
		if k = strings.ToLower(k); strings.HasPrefix(k, "x-amz-") {
			headers[k] = strings.Join(v, ",")
		}
	}
	signed, sig, scope := signature(req.Method, req.URL, headers, headers["x-amz-content-sha256"], now, region, secretKey)
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", accessKey, scope, signed, sig))
}

// signature is the AWS Signature Version 4 of a request with headers, whose names
// are lowercase. It also returns the names of the signed headers and the scope.
func signature(method string, u *url.URL, headers map[string]string, payload string, now time.Time, region, secretKey string) (signed, sig, scope string) {
	dateStamp := now.Format("20060102")
	keys := slices.Sorted(maps.Keys(headers))
	var canon strings.Builder
	for _, k := range keys {
		canon.WriteString(k + ":" + strings.TrimSpace(headers[k]) + "\n")
	}
	signed = strings.Join(keys, ";")
	uri := u.EscapedPath()
	if uri == "" {
		uri = "/"
	}
	canonicalReq := strings.Join([]string{method, uri, u.RawQuery, canon.String(), signed, payload}, "\n")
	sum := sha256.Sum256([]byte(canonicalReq))
	scope = dateStamp + "/" + region + "/s3/aws4_request"
	toSign := strings.Join([]string{"AWS4-HMAC-SHA256", now.Format(amzTime), scope, hex.EncodeToString(sum[:])}, "\n")
	k := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, "s3")
	k = hmacSHA256(k, "aws4_request")
	return signed, hex.EncodeToString(hmacSHA256(k, toSign)), scope
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}
