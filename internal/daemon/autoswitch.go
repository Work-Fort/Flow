// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/autoswitch"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// AutoSwitchConfig configures the auto switch (#hive#859).
type AutoSwitchConfig struct {
	Pools      autoswitch.PoolReader
	Switcher   autoswitch.Switcher
	Channel    string
	Interval   time.Duration
	MinPercent float64
}

// newAutoSwitch builds the auto switch, switched off, or says what is missing.
func newAutoSwitch(cfg ServerConfig, wakes *schedules.Service, chat domain.ChatProvider, svc *workflow.Service) (sw *autoswitch.Service, missing string) {
	a := cfg.AutoSwitch
	switch {
	case a.Pools == nil:
		return nil, "no usage source (Allot) is configured"
	case a.Switcher == nil:
		return nil, "no agent directory (Hive) is configured"
	}
	var poster autoswitch.Poster
	if chat != nil {
		poster = chatPoster{chat}
	}
	return autoswitch.New(autoswitch.Config{
		Mode: autoswitch.ModeOff, Pools: a.Pools, Switcher: a.Switcher, Waker: wakeQueue{wakes}, Poster: poster,
		Channel: a.Channel, Interval: a.Interval, MinPercent: a.MinPercent,
		Held: func(ctx context.Context, agentID string) bool {
			_, held := svc.AgentHeld(ctx, agentID)
			return held
		},
		WakeWaits: func(ctx context.Context, agentID string) (bool, error) {
			list, err := wakes.PendingWakes(ctx, agentID, 0, time.Now())
			return len(list) > 0, err
		},
		HasWork: svc.AgentHasWork,
		OnPools: func(ctx context.Context, pools []autoswitch.Pool) {
			svc.FirePoolResets(ctx, poolResets(pools, time.Now()))
		},
	}), ""
}

// poolResets returns the pools whose primary window has reset by now. Allot
// keeps the old reset time until the account is used again, so the time itself
// tells, not a change of it (#workfort#2968).
func poolResets(pools []autoswitch.Pool, now time.Time) []domain.PoolReset {
	var out []domain.PoolReset
	for _, p := range pools {
		if p.ResetsAt != nil && !p.ResetsAt.After(now) {
			out = append(out, domain.PoolReset{Provider: p.Provider, Account: p.Account, ResetAt: *p.ResetsAt})
		}
	}
	return out
}

// wakeQueue queues the wake like a manual one, so the agent's runner gets it
// when it next connects, also after its VM is replaced.
type wakeQueue struct{ s *schedules.Service }

func (w wakeQueue) Wake(ctx context.Context, agentID, name, prompt string) error {
	_, err := w.s.EnqueueWake(ctx, &flowv1.AgentWake{AgentId: agentID, Name: name, Reason: "auto_switch", Prompt: prompt})
	return err
}

type chatPoster struct{ c domain.ChatProvider }

func (p chatPoster) Post(ctx context.Context, channel, content string) error {
	_, err := p.c.PostMessage(ctx, channel, content, nil)
	return err
}
