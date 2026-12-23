// SPDX-License-Identifier: Apache-2.0
package svcclient

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Decode reads a service's JSON answer into out. A Proto message is read with
// Proto's wire package, which accepts both today's bodies and the wire form
// (int64 as strings, default values left out); anything else is plain JSON.
func Decode(data []byte, out any) error {
	if m, ok := out.(proto.Message); ok {
		return wire.Unmarshal(data, m)
	}
	return json.Unmarshal(data, out)
}

// DecodeList reads a list that a service sends as a bare JSON array today and
// as a message later (Proto's docs/service-calls.md, "Bare arrays"). list
// returns the elements of that message.
func DecodeList[E any, W any, PE interface {
	*E
	proto.Message
}, PW interface {
	*W
	proto.Message
}](data []byte, list func(PW) []PE) ([]PE, error) {
	if data = bytes.TrimSpace(data); len(data) > 0 && data[0] != '[' {
		if bytes.Equal(data, []byte("null")) { // a nil slice of an older service
			return nil, nil
		}
		w := PW(new(W))
		if err := wire.Unmarshal(data, w); err != nil {
			return nil, err
		}
		return list(w), nil
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	out := make([]PE, 0, len(raw))
	for i, r := range raw {
		e := PE(new(E))
		if err := wire.Unmarshal(r, e); err != nil {
			return nil, fmt.Errorf("element %d: %w", i, err)
		}
		out = append(out, e)
	}
	return out, nil
}

// Time is ts in UTC, or the zero time when it is absent.
func Time(ts *timestamppb.Timestamp) time.Time {
	if ts == nil {
		return time.Time{}
	}
	return ts.AsTime()
}
