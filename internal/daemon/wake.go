// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/pendingwakes"
	"github.com/Work-Fort/Flow/internal/wakecontroller"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// newPendingWakes builds the queue of refused wakes around cfg.AgentWaker, or
// returns nil when nothing wakes agents or Flow runs no background work.
func newPendingWakes(cfg ServerConfig, svc *workflow.Service, chat Sharkfin) (*pendingwakes.Queue, error) {
	if cfg.AgentWaker == nil || cfg.BackgroundCtx == nil || cfg.Store == nil {
		return nil, nil
	}
	pc := pendingwakes.Config{
		Store: cfg.Store, Waker: cfg.AgentWaker, DefaultChannel: cfg.DefaultNotifyChannel,
		Paused: true,
		MaxAge: cfg.WakeMaxAge, MaxHold: cfg.WakeMaxHold, Loops: cfg.Loops, OnRelease: svc.RetryWorkerStarts,
	}
	if chat != nil {
		pc.Chat = chat
	}
	return pendingwakes.New(pc)
}

// pendingWakeCount counts the refused wakes that are tried again; nil without
// a store.
func pendingWakeCount(store domain.Store) func(context.Context) (int, error) {
	if store == nil {
		return nil
	}
	return func(ctx context.Context) (int, error) {
		list, err := store.ListPendingWakes(ctx)
		return len(list), err
	}
}

// newWakeController builds the part of the Wake Controller that follows
// Sharkfin's wake events, or returns nil when Sharkfin or cfg.AgentWaker is
// missing. It doesn't run yet.
func newWakeController(cfg ServerConfig, svc *workflow.Service, chat Sharkfin) (*wakecontroller.Controller, error) {
	if chat == nil || cfg.AgentWaker == nil {
		return nil, nil
	}
	waker := cfg.AgentWaker
	ctrl, err := wakecontroller.New(wakecontroller.Config{
		Stream:   chat,
		Waker:    waker,
		Chat:     chat,
		Cooldown: cfg.WakeCooldown,
		// A channel message must not start an identity that workers run as.
		RunsWorkers: svc.RunsWorkers,
	})
	if err != nil {
		return nil, err
	}
	log.Info("wake controller configured", "waker", fmt.Sprintf("%T", waker), "cooldown", cfg.WakeCooldown)
	return ctrl, nil
}
