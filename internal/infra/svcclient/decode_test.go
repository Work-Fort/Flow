// SPDX-License-Identifier: Apache-2.0
package svcclient

import (
	"testing"
	"time"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestDecodeList(t *testing.T) {
	for name, body := range map[string]string{
		"today, bare array":   `[{"ID":"a1","TeamID":"t1"},{"ID":"a2"}]`,
		"wire form, bare":     `[{"id":"a1","team_id":"t1"},{"id":"a2"}]`,
		"wire form, wrapped":  ` {"agents":[{"id":"a1","team_id":"t1"},{"id":"a2"}]}`,
		"wrapped, more keys":  `{"next":"x","agents":[{"ID":"a1","TeamID":"t1"},{"ID":"a2"}]}`,
		"Go names, lead null": `[{"ID":"a1","TeamID":"t1","LeadID":null},{"ID":"a2"}]`,
	} {
		got, err := DecodeList([]byte(body), (*hivev1.ListAgentsResponse).GetAgents)
		if err != nil || len(got) != 2 || got[0].GetId() != "a1" || got[0].GetTeamId() != "t1" || got[1].GetId() != "a2" {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
	for _, body := range []string{`[]`, `null`, `{}`} {
		if got, err := DecodeList([]byte(body), (*hivev1.ListAgentsResponse).GetAgents); err != nil || len(got) != 0 {
			t.Errorf("%s: %v, %v", body, got, err)
		}
	}
	for _, body := range []string{``, `<html>`, `[1]`, `"x"`, `[{"id":1}]`} {
		if got, err := DecodeList([]byte(body), (*hivev1.ListAgentsResponse).GetAgents); err == nil {
			t.Errorf("%s: accepted as %v", body, got)
		}
	}
}

func TestTime(t *testing.T) {
	if !Time(nil).IsZero() || !Time(timestamppb.New(time.Time{})).IsZero() {
		t.Error("an absent time or year 1 is not zero")
	}
	if at := time.Unix(5, 0); !Time(timestamppb.New(at)).Equal(at) {
		t.Error("time changed")
	}
}
