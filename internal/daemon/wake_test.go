// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
)

type stubWaker struct{}

func (stubWaker) WakeAgent(context.Context, domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	return domain.WakeAgentResult{Status: domain.WakeStatusWaking}, nil
}

func TestNewWakeController(t *testing.T) {
	chat := sharkfininfra.New("http://sharkfin.invalid", "k")
	cases := []struct {
		name  string
		cfg   ServerConfig
		chat  *sharkfininfra.Adapter
		pylon string
		want  bool
	}{
		{"disabled", ServerConfig{AgentWaker: stubWaker{}}, chat, "", false},
		{"no sharkfin", ServerConfig{WakeController: true, AgentWaker: stubWaker{}}, nil, "", false},
		{"no waker", ServerConfig{WakeController: true}, chat, "http://hive", false},
		{"no pylon hive", ServerConfig{WakeController: true, WakeHiveFallback: true}, chat, "", false},
		{"configured waker", ServerConfig{WakeController: true, AgentWaker: stubWaker{}}, chat, "", true},
		{"pylon hive", ServerConfig{WakeController: true, WakeHiveFallback: true, ServiceToken: "svc"}, chat, "http://hive", true},
	}
	for _, tc := range cases {
		var err error
		if tc.cfg.AgentWaker, err = resolveAgentWaker(tc.cfg, tc.pylon); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		ctrl, err := newWakeController(tc.cfg, tc.chat)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if (ctrl != nil) != tc.want {
			t.Errorf("%s: controller = %v, want %v", tc.name, ctrl != nil, tc.want)
		}
	}
}
