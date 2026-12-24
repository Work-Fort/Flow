// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"strings"
	"testing"
)

func TestCLI_ItemsGetReviewFlags(t *testing.T) {
	srv, tok := newBlockedTestServer(t, `{"id":"wi_1","fields":{"review_flags":{"summary":"changes tests/CI: 3 files","checked":true}}}`)
	out, _, err := runCLI(t, srv.URL, tok, "items", "get", "wi_1")
	if err != nil || !strings.Contains(out, "REVIEW_FLAGS") || !strings.Contains(out, "changes tests/CI: 3 files") {
		t.Fatalf("output %q err=%v", out, err)
	}
	srv, tok = newBlockedTestServer(t, `{"id":"wi_1","fields":{"review_flags":"x"}}`)
	if out, _, err = runCLI(t, srv.URL, tok, "items", "get", "wi_1"); err != nil || strings.Contains(out, "REVIEW_FLAGS") {
		t.Fatalf("output %q err=%v", out, err)
	}
}
