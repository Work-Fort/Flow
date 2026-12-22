// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"time"

	"github.com/charmbracelet/log"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/autoswitch"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/schedules"
)

// AutoSwitchConfig configures the auto switch (#hive#859).
type AutoSwitchConfig struct {
	// Mode is autoswitch.ModeOff, ModeDryRun or ModeOn; empty is off.
	Mode       string
	Pools      autoswitch.PoolReader
	Switcher   autoswitch.Switcher
	Channel    string
	Interval   time.Duration
	MinPercent float64
}

// startAutoSwitch runs the auto switch in the background when it is on.
func startAutoSwitch(cfg ServerConfig, wakes *schedules.Service, chat *sharkfininfra.Adapter, held func(context.Context, string) bool) {
	a := cfg.AutoSwitch
	if a.Mode == "" || a.Mode == autoswitch.ModeOff || cfg.BackgroundCtx == nil || cfg.Store == nil {
		return
	}
	if a.Pools == nil || a.Switcher == nil {
		log.Warn("auto switch is on, but Allot or Hive isn't configured; it stays off", "allot", a.Pools != nil, "hive", a.Switcher != nil)
		return
	}
	var poster autoswitch.Poster
	if chat != nil {
		poster = chatPoster{chat}
	}
	svc := autoswitch.New(autoswitch.Config{
		Mode: a.Mode, Pools: a.Pools, Switcher: a.Switcher, Waker: wakeQueue{wakes}, Poster: poster,
		Channel: a.Channel, Interval: a.Interval, MinPercent: a.MinPercent, Held: held,
	})
	go svc.Run(cfg.BackgroundCtx)
}

// wakeQueue queues the wake like a manual one, so the agent's runner gets it
// when it next connects, also after its VM is replaced.
type wakeQueue struct{ s *schedules.Service }

func (w wakeQueue) Wake(ctx context.Context, agentID, name, prompt string) error {
	_, err := w.s.EnqueueWake(ctx, &flowv1.AgentWake{AgentId: agentID, Name: name, Reason: "auto_switch", Prompt: prompt})
	return err
}

type chatPoster struct{ c *sharkfininfra.Adapter }

func (p chatPoster) Post(ctx context.Context, channel, content string) error {
	_, err := p.c.PostMessage(ctx, channel, content, nil)
	return err
}
