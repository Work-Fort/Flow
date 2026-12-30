// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"github.com/Work-Fort/Proto/wire"
)

// TestCanReadAttachment_Contract runs Proto's shared vectors: how the person is
// named, and which answers are a yes.
func TestCanReadAttachment_Contract(t *testing.T) {
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "sharkfin_attachment_check_access.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Requests []struct {
			ID   string `json:"id"`
			Body struct {
				Issuer  string `json:"issuer"`
				Subject string `json:"subject"`
			} `json:"body"`
			BinaryHex string `json:"binary_hex"`
		} `json:"requests"`
		CallerReads []struct {
			ID      string `json:"id"`
			Status  *int   `json:"status"`
			Body    string `json:"body"`
			Allowed bool   `json:"allowed"`
		} `json:"caller_reads"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || len(v.Requests) == 0 || len(v.CallerReads) == 0 {
		t.Fatalf("vectors: %v, %+v", err, v)
	}
	person := domain.TokenPerson{Issuer: "https://id.example.com", Subject: "1001"}

	for _, r := range v.Requests {
		t.Run("request "+r.ID, func(t *testing.T) {
			var got sharkfinv1.CheckAttachmentAccessRequest
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPost || req.URL.Path != "/api/v1/attachments/att_1/check-access" || req.Header.Get("Authorization") == "" {
					t.Errorf("request = %s %s", req.Method, req.URL.Path)
				}
				body, _ := io.ReadAll(req.Body)
				if err := wire.Unmarshal(body, &got); err != nil {
					t.Errorf("body %s: %v", body, err)
				}
				_, _ = io.WriteString(w, `{"allowed":true}`)
			}))
			defer srv.Close()
			ok, err := newTestAdapter(t, srv).CanReadAttachment(t.Context(), domain.TokenPerson{Issuer: r.Body.Issuer, Subject: r.Body.Subject}, "att_1")
			if err != nil || !ok {
				t.Fatalf("answer = %v, %v", ok, err)
			}
			bin, err := proto.MarshalOptions{Deterministic: true}.Marshal(&got)
			if err != nil || hex.EncodeToString(bin) != r.BinaryHex {
				t.Fatalf("sent %x (%v), want %s", bin, err, r.BinaryHex)
			}
		})
	}
	for _, c := range v.CallerReads {
		t.Run("answer "+c.ID, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if c.Status == nil {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(*c.Status)
				_, _ = io.WriteString(w, c.Body)
			}))
			defer srv.Close()
			ok, err := newTestAdapter(t, srv).CanReadAttachment(t.Context(), person, "att_1")
			if ok != c.Allowed || ok && err != nil {
				t.Fatalf("answer = %v, %v, want %v", ok, err, c.Allowed)
			}
			if (c.Status == nil || *c.Status != http.StatusOK) && err == nil {
				t.Fatal("no answer was taken for a no")
			}
		})
	}
}

func TestCanReadAttachment_FollowsNoRedirect(t *testing.T) {
	yes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"allowed":true}`)
	}))
	defer yes.Close()
	srv := httptest.NewServer(http.RedirectHandler(yes.URL, http.StatusTemporaryRedirect))
	defer srv.Close()
	a := newTestAdapter(t, srv)
	if ok, err := a.CanReadAttachment(context.Background(), domain.TokenPerson{Issuer: "i", Subject: "s"}, "att_1"); ok || err == nil {
		t.Fatalf("answer = %v, %v", ok, err)
	}
	if a.client.http.CheckRedirect != nil {
		t.Fatal("the check changed the client of the other calls")
	}
}
