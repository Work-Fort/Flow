// SPDX-License-Identifier: Apache-2.0
package allot_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/infra/allot"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// TestBothForms reads Allot's answers as it writes them today (lowerCamelCase,
// numbers, nulls) and as Proto's wire package does (snake_case, int64 as
// strings, default values left out), and expects the same result.
func TestBothForms(t *testing.T) {
	const at = 1797642123000
	for name, pair := range map[string][2]string{
		"allowed": {
			`{"allow":true,"selected":{"id":"a:m","provider":"claude","account":"a","group":"","tier":"subscription"},"verdict":"ok","fresh":true,"stale":false,"resetsAt":1797642123000,"reason":"r","ranked":[{"id":"a:m","allow":true,"headroom":0,"resetsAt":null,"windows":[{"window":"weekly","percent":12.5,"resetsAt":1797642123000,"active":true}]}]}`,
			`{"allow":true,"selected":{"id":"a:m","provider":"claude","account":"a","tier":"subscription"},"verdict":"ok","fresh":true,"resets_at":"1797642123000","reason":"r","ranked":[{"id":"a:m","allow":true,"headroom":0,"windows":[{"window":"weekly","percent":12.5,"resets_at":"1797642123000","active":true}]}]}`,
		},
		"denied": {
			`{"allow":false,"selected":null,"verdict":"over","fresh":false,"stale":true,"resetsAt":null,"reason":"empty","ranked":[]}`,
			`{"verdict":"over","stale":true,"reason":"empty"}`,
		},
	} {
		today, err := allot.DecodeSelection([]byte(pair[0]))
		if err != nil {
			t.Fatalf("%s today: %v", name, err)
		}
		wire, err := allot.DecodeSelection([]byte(pair[1]))
		if err != nil {
			t.Fatalf("%s wire: %v", name, err)
		}
		if !reflect.DeepEqual(today, wire) {
			t.Errorf("%s differs:\ntoday %+v\nwire  %+v", name, today, wire)
		}
		if name == "allowed" && (wire.Selected != "a:m" || !wire.ResetsAt.Equal(time.UnixMilli(at))) {
			t.Errorf("selection = %+v", wire)
		}
	}

	const wirePools = `{"at":"1797809994014","fresh_for_seconds":"21600","pools":[
{"id":"c","provider":"claude","account":"claude-work","headroom":0,"updated_at":"1797809626000","age_seconds":"90000","stale":true,"windows":[{"window":"5h"},{"primary":true,"resets_at":"1797998400000","remaining":0}]},
{"provider":"claude","account":"claude-personal","headroom":30,"fresh":true,"updated_at":"1797809626000","windows":[{"primary":true}]},
{"provider":"openai-chatgpt","account":"chatgpt-work","fresh":true,"updated_at":"1797809626000","windows":[{"primary":true}]},
{"provider":"openai-chatgpt","account":"chatgpt-dead","fresh":true,"headroom":0,"limited":true,"retry_at":"1797998400000","updated_at":"1797809626000"},
{"fresh":true}]}`
	var got [2]any
	for i, body := range []string{pools, wirePools} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
		defer srv.Close()
		c, err := allot.New(svcclient.Config{BaseURL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		if got[i], err = c.Pools(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(got[0], got[1]) {
		t.Errorf("pools differ:\ntoday %+v\nwire  %+v", got[0], got[1])
	}
}
