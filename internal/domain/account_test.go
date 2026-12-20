// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSignInShares_JSON(t *testing.T) {
	at := time.Date(2026, 12, 20, 1, 2, 3, 4, time.UTC)
	for _, tc := range []struct {
		in   SignInShares
		want string
	}{
		{nil, `[]`},
		{SignInShares{"auth/b": {}, "auth/a": {}}, `["auth/a","auth/b"]`}, // as stored before entries had times
		{SignInShares{"a": at}, `{"a":"2026-12-20T01:02:03.000000004Z"}`},
	} {
		raw, err := json.Marshal(tc.in)
		if err != nil || string(raw) != tc.want {
			t.Errorf("%v = %s, %v; want %s", tc.in, raw, err, tc.want)
		}
		var got SignInShares
		if err := json.Unmarshal(raw, &got); err != nil || len(got) != len(tc.in) {
			t.Fatalf("%s = %v, %v", raw, got, err)
		}
		for folder, at := range tc.in {
			if !got.Has(folder) || !got[folder].Equal(at) {
				t.Errorf("%s = %v", raw, got)
			}
		}
	}
	old := SignInShares{"a": at}
	if n := old.With("b", at); len(n) != 2 || len(old) != 1 {
		t.Errorf("With changed its receiver: %v, %v", old, n)
	}
}
