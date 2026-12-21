// SPDX-License-Identifier: Apache-2.0
package feedlog

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"github.com/Work-Fort/Proto/wire"
)

func TestRedact(t *testing.T) {
	for _, body := range []string{
		`{"seq":"SECRET"}`,
		`{"summary":{"x":"SECRET"}}`,
		`{"summary": SECRET}`,
		`{"choices":"SECRET"}`,
		`{"responded_at":"SECRET"}`,
	} {
		var m sharkfinv1.A2UIResponded
		err := wire.Unmarshal([]byte(body), &m)
		if err == nil {
			t.Fatalf("%s: no error", body)
		}
		if got := Redact(err); strings.Contains(got, "SECRET") || got == "" {
			t.Fatalf("%s: %q (from %q)", body, got, err)
		}
	}
	var v struct{ A int }
	err := json.Unmarshal([]byte(`{"A":"SECRET"}`), &v)
	if got := Redact(err); strings.Contains(got, "SECRET") {
		t.Fatalf("json: %q", got)
	}
	if got := Redact(errors.New("message_id is not a number")); got != "message_id is not a number" {
		t.Fatalf("plain: %q", got)
	}
}
