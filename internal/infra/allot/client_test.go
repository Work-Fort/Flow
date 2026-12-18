// SPDX-License-Identifier: Apache-2.0
package allot_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/allot"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

const candidates = `{"candidates":[{"id":"a:m","tier":"subscription","credential_source":"auth_share","allot":{"provider":"anthropic","account":"a","group":"max"},"profile":{"runtime":"claude-acp","x":1},"extra":true},
{"id":"b:m","tier":"overflow","credential_source":"secret","allot":{"provider":"openrouter","account":"b","group":"payg"},"profile":{"runtime":"openai"}}]}`

func TestSelect_ForwardsCandidatesVerbatim(t *testing.T) {
	var set domain.CandidateSet
	if err := json.Unmarshal([]byte(candidates), &set); err != nil {
		t.Fatal(err)
	}
	var body, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != allot.SelectPath {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		body, auth = string(b), r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"allow":true,"selected":"b:m","verdict":"overflow","fresh":["a"],"stale":[],"resetsAt":"2026-12-19T00:00:00Z","reason":"subscription exhausted","ranked":[{"id":"b:m"}]}`)
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("alk_secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := allot.New(svcclient.Config{BaseURL: srv.URL, TokenFile: tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	sel, err := c.Select(context.Background(), domain.QuotaSelectRequest{Project: "flow", Priority: "high", Strategy: "drain_soonest_reset", Candidates: set.Candidates})
	if err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer alk_secret" {
		t.Errorf("auth = %q", auth)
	}
	want := `{"project":"flow","priority":"high","strategy":"drain_soonest_reset","candidates":[{"id":"a:m","tier":"subscription","credential_source":"auth_share","allot":{"provider":"anthropic","account":"a","group":"max"},"profile":{"runtime":"claude-acp","x":1},"extra":true},{"id":"b:m","tier":"overflow","credential_source":"secret","allot":{"provider":"openrouter","account":"b","group":"payg"},"profile":{"runtime":"openai"}}]}`
	if body != want {
		t.Errorf("body =\n%s\nwant\n%s", body, want)
	}
	if !sel.Allow || sel.Selected != "b:m" || sel.Verdict != "overflow" || sel.Reason != "subscription exhausted" ||
		!sel.ResetsAt.Equal(time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)) || string(sel.Fresh) != `["a"]` || string(sel.Ranked) != `[{"id":"b:m"}]` {
		t.Errorf("selection = %+v", sel)
	}

	f := false
	if _, err := c.Select(context.Background(), domain.QuotaSelectRequest{AvoidColdStart: &f}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"avoid_cold_start":false`) || !strings.Contains(body, `"candidates":[]`) {
		t.Errorf("body = %s", body)
	}
}

func TestSelect_Errors(t *testing.T) {
	status := http.StatusBadGateway
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":"x"}`)
	}))
	defer srv.Close()
	c, err := allot.New(svcclient.Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	for code, want := range map[int]error{http.StatusBadGateway: domain.ErrRuntimeUnavailable, http.StatusUnauthorized: domain.ErrPermissionDenied, http.StatusBadRequest: domain.ErrValidation} {
		status = code
		if _, err := c.Select(context.Background(), domain.QuotaSelectRequest{}); !errors.Is(err, want) {
			t.Errorf("HTTP %d: err = %v, want %v", code, err, want)
		}
	}
	srv.Close()
	if _, err := c.Select(context.Background(), domain.QuotaSelectRequest{}); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("closed server: err = %v", err)
	}
	if _, err := allot.New(svcclient.Config{}); err == nil {
		t.Error("no base URL accepted")
	}
	if _, err := allot.New(svcclient.Config{BaseURL: "http://x", ClientCert: "c"}); err == nil {
		t.Error("cert without key accepted")
	}
}
