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
		name string
		cfg  ServerConfig
		chat Sharkfin
		want bool
	}{
		{"disabled", ServerConfig{AgentWaker: stubWaker{}}, chat, false},
		{"no sharkfin", ServerConfig{WakeController: true, AgentWaker: stubWaker{}}, nil, false},
		{"no waker", ServerConfig{WakeController: true}, chat, false},
		{"configured waker", ServerConfig{WakeController: true, AgentWaker: stubWaker{}}, chat, true},
	}
	for _, tc := range cases {
		ctrl, err := newWakeController(tc.cfg, tc.chat)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if (ctrl != nil) != tc.want {
			t.Errorf("%s: controller = %v, want %v", tc.name, ctrl != nil, tc.want)
		}
	}
}
