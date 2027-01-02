// SPDX-License-Identifier: Apache-2.0
package jcs

import "testing"

func TestTransform(t *testing.T) {
	for in, want := range map[string]string{
		` { "b" : [1, true, null], "a" : "x" } `: `{"a":"x","b":[1,true,null]}`,
		"{\"\U0001F600\":1,\"\uFB33\":2}":        "{\"\U0001F600\":1,\"\uFB33\":2}", // UTF-16 order, not UTF-8
		`"\u0041\u000a\u001f\/<>&\u2028"`:        "\"A\\n\\u001f/<>&\u2028\"",
		`-0`:                                     `0`,
		`9007199254740991`:                       `9007199254740991`,
	} {
		got, err := Transform([]byte(in))
		if err != nil || string(got) != want {
			t.Errorf("Transform(%s) = %s, %v; want %s", in, got, err, want)
		}
	}
	for _, in := range []string{``, `{`, `1 2`, `1.5`, `1e3`, `9007199254740992`, `{}x`} {
		if got, err := Transform([]byte(in)); err == nil {
			t.Errorf("Transform(%s) = %s, want an error", in, got)
		}
	}
}
