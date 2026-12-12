// SPDX-License-Identifier: GPL-2.0-only
package audit_test

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/audit"
	"github.com/Work-Fort/Flow/internal/domain"
)

func TestS3ObjectLockTarget_UploadsImmutableObjectWithSigV4(t *testing.T) {
	type capturedReq struct {
		Method     string
		Path       string
		Auth       string
		Mode       string
		RetainDate string
		ContentMD5 string
		SHA256     string
		AMZDate    string
		Body       []byte
	}
	var got capturedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = capturedReq{
			Method:     r.Method,
			Path:       r.URL.Path,
			Auth:       r.Header.Get("Authorization"),
			Mode:       r.Header.Get("x-amz-object-lock-mode"),
			RetainDate: r.Header.Get("x-amz-object-lock-retain-until-date"),
			ContentMD5: r.Header.Get("Content-MD5"),
			SHA256:     r.Header.Get("x-amz-content-sha256"),
			AMZDate:    r.Header.Get("x-amz-date"),
			Body:       body,
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	fixedNow := time.Date(2026, 12, 12, 15, 30, 0, 0, time.UTC)
	target, err := audit.NewS3ObjectLockTarget(audit.S3Config{
		Endpoint:   srv.URL,
		Bucket:     "workfort-audit",
		Prefix:     "flow-prod",
		Region:     "us-east-1",
		AccessKey:  "minioadmin",
		SecretKey:  "miniosecret",
		LockMode:   audit.LockModeCompliance,
		RetainDays: 90,
		Now:        func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewS3ObjectLockTarget: %v", err)
	}

	sink := audit.NewChainSink(0, audit.GenesisHash, target)
	ev := &domain.AuditEvent{
		ID:         "ae_s3_01",
		OccurredAt: fixedNow,
		Type:       domain.AuditEventAgentClaimed,
		AgentID:    "a_1",
		WorkflowID: "wf_1",
		Project:    "flow",
	}
	if err := sink.Append(context.Background(), ev); err != nil {
		t.Fatalf("sink.Append: %v", err)
	}

	if got.Method != http.MethodPut {
		t.Fatalf("method = %q, want PUT", got.Method)
	}
	if !strings.HasPrefix(got.Path, "/workfort-audit/flow-prod/2026/12/12/00000000000000000001-ae_s3_01-") || !strings.HasSuffix(got.Path, ".json") {
		t.Fatalf("unexpected object path: %q", got.Path)
	}
	if got.Mode != "COMPLIANCE" {
		t.Errorf("lock mode = %q, want COMPLIANCE", got.Mode)
	}
	wantRetain := fixedNow.Add(90 * 24 * time.Hour).Format(time.RFC3339)
	if got.RetainDate != wantRetain {
		t.Errorf("retain-until = %q, want %q", got.RetainDate, wantRetain)
	}
	md5Sum := md5.Sum(got.Body)
	if wantMD5 := base64.StdEncoding.EncodeToString(md5Sum[:]); got.ContentMD5 != wantMD5 {
		t.Errorf("Content-MD5 = %q, want %q", got.ContentMD5, wantMD5)
	}
	if !strings.HasPrefix(got.Auth, "AWS4-HMAC-SHA256 Credential=minioadmin/20261212/us-east-1/s3/aws4_request, SignedHeaders=") {
		t.Errorf("unexpected Authorization header: %q", got.Auth)
	}
	if !strings.Contains(got.Auth, "x-amz-object-lock-mode;x-amz-object-lock-retain-until-date") {
		t.Errorf("Authorization missing signed object lock headers: %q", got.Auth)
	}

	var rec audit.Record
	if err := json.Unmarshal(got.Body, &rec); err != nil {
		t.Fatalf("decode uploaded body: %v", err)
	}
	res, err := audit.VerifyReader(strings.NewReader(string(got.Body)+"\n"), audit.VerifyOptions{})
	if err != nil {
		t.Fatalf("VerifyReader uploaded record: %v", err)
	}
	if res.Records != 1 || res.HeadHash != rec.Hash {
		t.Fatalf("unexpected VerifyResult: %+v", res)
	}
}

func TestS3ObjectLockTarget_Non2xxReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "AccessDenied", http.StatusForbidden)
	}))
	defer srv.Close()

	target, err := audit.NewS3ObjectLockTarget(audit.S3Config{
		Endpoint: srv.URL,
		Bucket:   "audit",
	})
	if err != nil {
		t.Fatalf("NewS3ObjectLockTarget: %v", err)
	}
	sink := audit.NewChainSink(0, audit.GenesisHash, target)
	err = sink.Append(context.Background(), &domain.AuditEvent{
		ID:         "ae_fail",
		OccurredAt: time.Now().UTC(),
		Type:       domain.AuditEventAgentClaimed,
		AgentID:    "a_1",
		WorkflowID: "wf_1",
	})
	if err == nil || !strings.Contains(err.Error(), "status 403") {
		t.Fatalf("expected 403 error, got %v", err)
	}
}

func TestLoadS3CredentialsFile_JSONAndYAML(t *testing.T) {
	dir := t.TempDir()

	yamlPath := filepath.Join(dir, "creds.yaml")
	_ = os.WriteFile(yamlPath, []byte("access_key: ak_yaml\nsecret_key: sk_yaml\n"), 0600)
	creds, err := audit.LoadS3CredentialsFile(yamlPath)
	if err != nil {
		t.Fatalf("LoadS3CredentialsFile(yaml): %v", err)
	}
	if creds.AccessKey != "ak_yaml" || creds.SecretKey != "sk_yaml" {
		t.Fatalf("unexpected yaml creds: %+v", creds)
	}

	jsonPath := filepath.Join(dir, "creds.json")
	_ = os.WriteFile(jsonPath, []byte(`{"access_key":"ak_json","secret_key":"sk_json"}`), 0600)
	creds2, err := audit.LoadS3CredentialsFile(jsonPath)
	if err != nil {
		t.Fatalf("LoadS3CredentialsFile(json): %v", err)
	}
	if creds2.AccessKey != "ak_json" || creds2.SecretKey != "sk_json" {
		t.Fatalf("unexpected json creds: %+v", creds2)
	}
}
