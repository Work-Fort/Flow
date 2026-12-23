// SPDX-License-Identifier: Apache-2.0
package allot_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/infra/allot"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// A trimmed answer of a live hub (2026-12-20).
const pools = `{"at":1797809994014,"freshForSeconds":21600,"pools":[
{"account":"claude-work","ageSeconds":90000,"fresh":false,"headroom":0,"id":"claude-claude-work","provider":"claude","stale":true,"tightest":"weekly","updatedAt":1797809626000,
 "windows":[{"primary":false,"resetsAt":null},{"primary":true,"resetsAt":1797998400000,"remaining":0}]},
{"account":"claude-personal","fresh":true,"headroom":30,"provider":"claude","updatedAt":1797809626000,"windows":[{"primary":true,"resetsAt":null}]},
{"account":"chatgpt-work","fresh":true,"headroom":null,"limited":false,"provider":"openai-chatgpt","updatedAt":1797809626000,"windows":[{"primary":true,"remaining":null,"resetsAt":null}]},
{"account":"chatgpt-dead","fresh":true,"headroom":0,"limited":true,"retryAt":1797998400000,"provider":"openai-chatgpt","updatedAt":1797809626000,"windows":[]},
{"account":"","fresh":true}]}`

func TestPools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != allot.PoolsPath {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, pools)
	}))
	defer srv.Close()
	c, err := allot.New(svcclient.Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Pools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("pools = %+v", got)
	}
	w := got[0]
	if w.Account != "claude-work" || w.Fresh || w.Remaining != 0 || w.ResetsAt == nil ||
		!w.ResetsAt.Equal(time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)) || !w.ReadAt.Equal(time.UnixMilli(1797809626000)) {
		t.Errorf("claude-work = %+v", w)
	}
	if p := got[1]; p.Account != "claude-personal" || !p.Fresh || p.Remaining != 30 || p.ResetsAt != nil {
		t.Errorf("claude-personal = %+v", p)
	}
	if !w.Known || w.Refused || w.BackAt == nil || !w.BackAt.Equal(*w.ResetsAt) {
		t.Errorf("claude-work = %+v, want exhausted until its reset", w)
	}
	if p := got[2]; p.Known || p.Refused || p.BackAt != nil {
		t.Errorf("chatgpt-work = %+v, want unknown, not exhausted", p)
	}
	if p := got[3]; !p.Refused || p.BackAt == nil || !p.BackAt.Equal(time.UnixMilli(1797998400000)) {
		t.Errorf("chatgpt-dead = %+v, want refused until retryAt", p)
	}
}

func TestPools_Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusForbidden)
	}))
	defer srv.Close()
	c, _ := allot.New(svcclient.Config{BaseURL: srv.URL})
	if _, err := c.Pools(context.Background()); err == nil {
		t.Fatal("403 accepted")
	}
}
