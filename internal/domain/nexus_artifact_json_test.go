// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"testing"
)

func TestNexusArtifact_UnmarshalBytes(t *testing.T) {
	for _, c := range []struct {
		name, bytes string
		want        int64
		wantErr     bool
	}{
		{name: "number", bytes: `,"bytes":1048576`, want: 1048576},
		{name: "string, as ProtoJSON writes int64", bytes: `,"bytes":"1048576"`, want: 1048576},
		{name: "above 2^53", bytes: `,"bytes":"9007199254740993"`, want: 9007199254740993},
		{name: "missing", bytes: ``, want: 0},
		{name: "null", bytes: `,"bytes":null`, want: 0},
		{name: "not a number", bytes: `,"bytes":"big"`, wantErr: true},
		{name: "fraction", bytes: `,"bytes":1.5`, wantErr: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := NexusArtifact{Bytes: 7}
			err := json.Unmarshal([]byte(`{"name":"bin/tool","sha256":"ab","url":"u"`+c.bytes+`}`), &a)
			if c.wantErr {
				if err == nil {
					t.Fatalf("no error, got %+v", a)
				}
				return
			}
			if want := (NexusArtifact{Name: "bin/tool", Bytes: c.want, SHA256: "ab"}); err != nil || a != want {
				t.Fatalf("got %+v, %v; want %+v", a, err, want)
			}
		})
	}
	// Flow stores and sends the size as a number, as before.
	out, err := json.Marshal(NexusArtifact{Name: "n", Bytes: 42, SHA256: "ab"})
	if err != nil || string(out) != `{"name":"n","bytes":42,"sha256":"ab"}` {
		t.Fatalf("marshal = %s, %v", out, err)
	}
}
