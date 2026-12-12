// SPDX-License-Identifier: GPL-2.0-only
package audit

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	LockModeGovernance = "GOVERNANCE"
	LockModeCompliance = "COMPLIANCE"
)

// S3Config configures a generic S3-compatible Object Lock WORM target
// (e.g. MinIO, Ceph RGW, Garage, SeaweedFS, VersityGW) using pure Go stdlib HTTP
// and AWS Signature Version 4.
type S3Config struct {
	Endpoint   string
	Bucket     string
	Prefix     string
	Region     string
	AccessKey  string
	SecretKey  string
	LockMode   string // GOVERNANCE or COMPLIANCE (default GOVERNANCE)
	RetainDays int    // object lock retention duration in days (default 30)
	CACertPath string
	HTTPClient *http.Client // optional, primarily for tests
	Now        func() time.Time
}

// S3Credentials holds static S3 access credentials loaded from file/env.
type S3Credentials struct {
	AccessKey string `yaml:"access_key" json:"access_key"`
	SecretKey string `yaml:"secret_key" json:"secret_key"`
}

// LoadS3CredentialsFile reads YAML or JSON access_key/secret_key from path.
func LoadS3CredentialsFile(path string) (S3Credentials, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return S3Credentials{}, fmt.Errorf("read s3 credentials file %q: %w", path, err)
	}
	var creds S3Credentials
	if err := yaml.Unmarshal(b, &creds); err != nil {
		return S3Credentials{}, fmt.Errorf("parse s3 credentials file %q: %w", path, err)
	}
	creds.AccessKey = strings.TrimSpace(creds.AccessKey)
	creds.SecretKey = strings.TrimSpace(creds.SecretKey)
	if creds.AccessKey == "" || creds.SecretKey == "" {
		return S3Credentials{}, fmt.Errorf("s3 credentials file %q missing access_key or secret_key", path)
	}
	return creds, nil
}

// S3ObjectLockTarget uploads immutable chained audit records to any generic
// S3-compatible bucket with Object Lock retention headers.
type S3ObjectLockTarget struct {
	endpoint   *url.URL
	bucket     string
	prefix     string
	region     string
	accessKey  string
	secretKey  string
	lockMode   string
	retainDays int
	client     *http.Client
	now        func() time.Time
}

// NewS3ObjectLockTarget validates cfg and initializes an S3ObjectLockTarget.
func NewS3ObjectLockTarget(cfg S3Config) (*S3ObjectLockTarget, error) {
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return nil, errors.New("s3 target: endpoint is required")
	}
	if strings.TrimSpace(cfg.Bucket) == "" {
		return nil, errors.New("s3 target: bucket is required")
	}
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("s3 target: invalid endpoint %q", cfg.Endpoint)
	}

	prefix := strings.TrimLeft(strings.TrimSpace(cfg.Prefix), "/")
	if prefix == "" {
		prefix = "flow-audit/"
	} else if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}

	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = "us-east-1"
	}

	lockMode := strings.ToUpper(strings.TrimSpace(cfg.LockMode))
	if lockMode == "" {
		lockMode = LockModeGovernance
	}
	if lockMode != LockModeGovernance && lockMode != LockModeCompliance {
		return nil, fmt.Errorf("s3 target: invalid lock_mode %q (want GOVERNANCE or COMPLIANCE)", cfg.LockMode)
	}

	retainDays := cfg.RetainDays
	if retainDays <= 0 {
		retainDays = 30
	}

	client := cfg.HTTPClient
	if client == nil {
		tr := &http.Transport{}
		if strings.TrimSpace(cfg.CACertPath) != "" {
			pemBytes, err := os.ReadFile(cfg.CACertPath)
			if err != nil {
				return nil, fmt.Errorf("read s3 ca cert %q: %w", cfg.CACertPath, err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pemBytes) {
				return nil, fmt.Errorf("s3 ca cert %q contains no valid certificates", cfg.CACertPath)
			}
			tr.TLSClientConfig = &tls.Config{
				MinVersion: tls.VersionTLS12,
				RootCAs:    pool,
			}
		}
		client = &http.Client{Transport: tr, Timeout: 15 * time.Second}
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &S3ObjectLockTarget{
		endpoint:   u,
		bucket:     strings.Trim(strings.TrimSpace(cfg.Bucket), "/"),
		prefix:     prefix,
		region:     region,
		accessKey:  cfg.AccessKey,
		secretKey:  cfg.SecretKey,
		lockMode:   lockMode,
		retainDays: retainDays,
		client:     client,
		now:        nowFn,
	}, nil
}

// WriteRecord PUTs rawJSON as an immutable object with Object Lock headers.
func (t *S3ObjectLockTarget) WriteRecord(ctx context.Context, rec Record, rawJSON []byte) error {
	now := t.now().UTC()
	ts := rec.Event.OccurredAt.UTC()
	if ts.IsZero() {
		ts = now
	}
	hashShort := rec.Hash
	if len(hashShort) > 12 {
		hashShort = hashShort[:12]
	}
	objKey := fmt.Sprintf("%s%s/%020d-%s-%s.json",
		t.prefix, ts.Format("2006/01/02"), rec.Seq, sanitizeKeyPart(rec.Event.ID), hashShort)

	basePath := strings.TrimRight(t.endpoint.Path, "/")
	fullPath := fmt.Sprintf("%s/%s/%s", basePath, t.bucket, objKey)
	targetURL := *t.endpoint
	targetURL.Path = fullPath

	md5Sum := md5.Sum(rawJSON) //nolint:gosec // Content-MD5 is required by the S3 Object Lock protocol
	contentMD5 := base64.StdEncoding.EncodeToString(md5Sum[:])

	shaSum := sha256.Sum256(rawJSON)
	payloadHash := hex.EncodeToString(shaSum[:])

	retainUntil := now.Add(time.Duration(t.retainDays) * 24 * time.Hour).Format(time.RFC3339)

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, targetURL.String(), bytes.NewReader(rawJSON))
	if err != nil {
		return fmt.Errorf("build s3 request: %w", err)
	}
	req.ContentLength = int64(len(rawJSON))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-MD5", contentMD5)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("x-amz-date", now.Format("20060102T150405Z"))
	req.Header.Set("x-amz-object-lock-mode", t.lockMode)
	req.Header.Set("x-amz-object-lock-retain-until-date", retainUntil)

	if t.accessKey != "" && t.secretKey != "" {
		signS3V4(req, now, t.region, t.accessKey, t.secretKey, payloadHash)
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return fmt.Errorf("s3 put %s: %w", objKey, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("s3 put %s: status %d: %s", objKey, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// Close implements Target.
func (t *S3ObjectLockTarget) Close() error {
	return nil
}

func sanitizeKeyPart(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "event"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '_'
		}
	}, s)
}

func signS3V4(req *http.Request, now time.Time, region, accessKey, secretKey, payloadHash string) {
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	req.Header.Set("Host", host)

	headersToSign := map[string]string{
		"content-md5":                         req.Header.Get("Content-MD5"),
		"content-type":                        req.Header.Get("Content-Type"),
		"host":                                host,
		"x-amz-content-sha256":                payloadHash,
		"x-amz-date":                          amzDate,
		"x-amz-object-lock-mode":              req.Header.Get("x-amz-object-lock-mode"),
		"x-amz-object-lock-retain-until-date": req.Header.Get("x-amz-object-lock-retain-until-date"),
	}
	keys := make([]string, 0, len(headersToSign))
	for k := range headersToSign {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var canonHeaders strings.Builder
	for _, k := range keys {
		canonHeaders.WriteString(k)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(strings.TrimSpace(headersToSign[k]))
		canonHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(keys, ";")

	canonURI := req.URL.EscapedPath()
	if canonURI == "" {
		canonURI = "/"
	}
	canonicalReq := strings.Join([]string{
		req.Method,
		canonURI,
		req.URL.RawQuery,
		canonHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	canonSum := sha256.Sum256([]byte(canonicalReq))
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(canonSum[:]),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	authHeader := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, scope, signedHeaders, sig)
	req.Header.Set("Authorization", authHeader)
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}
