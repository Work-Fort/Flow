// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/pendingwakes"
	"github.com/Work-Fort/Flow/internal/wakecontroller"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// resolveAgentWaker returns cfg.AgentWaker or, without one and with
// cfg.WakeHiveFallback, a client of the Hive that Pylon discovered. It is nil
// when there is neither.
func resolveAgentWaker(cfg ServerConfig, pylonHiveURL string) (domain.AgentWaker, error) {
	if cfg.AgentWaker != nil || !cfg.WakeHiveFallback || pylonHiveURL == "" {
		return cfg.AgentWaker, nil
	}
	wc, err := hiveinfra.NewWakeClient(svcclient.Config{Name: "hive", BaseURL: pylonHiveURL, Token: cfg.ServiceToken})
	if err != nil {
		return nil, fmt.Errorf("hive wake client: %w", err)
	}
	return wc, nil
}

// newPendingWakes builds the queue of refused wakes around cfg.AgentWaker, or
// returns nil when nothing wakes agents or Flow runs no background work.
func newPendingWakes(cfg ServerConfig, svc *workflow.Service, chat *sharkfininfra.Adapter) (*pendingwakes.Queue, error) {
	if cfg.AgentWaker == nil || cfg.BackgroundCtx == nil || cfg.Store == nil {
		return nil, nil
	}
	pc := pendingwakes.Config{
		Store: cfg.Store, Waker: cfg.AgentWaker, DefaultChannel: cfg.DefaultNotifyChannel,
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

// newWakeController builds the Wake Controller, or returns nil when it is
// disabled or Sharkfin or cfg.AgentWaker is missing.
func newWakeController(cfg ServerConfig, chat *sharkfininfra.Adapter) (*wakecontroller.Controller, error) {
	if !cfg.WakeController || chat == nil || cfg.AgentWaker == nil {
		return nil, nil
	}
	waker := cfg.AgentWaker
	ctrl, err := wakecontroller.New(wakecontroller.Config{
		Stream:   chat,
		Waker:    waker,
		Chat:     chat,
		Cooldown: cfg.WakeCooldown,
	})
	if err != nil {
		return nil, err
	}
	log.Info("wake controller enabled", "waker", fmt.Sprintf("%T", waker), "cooldown", cfg.WakeCooldown)
	return ctrl, nil
}

// Compile-time check: the controller gets its stream and chat from Sharkfin.
var (
	_ wakecontroller.EventStream = (*sharkfininfra.Adapter)(nil)
	_ wakecontroller.Chat        = (*sharkfininfra.Adapter)(nil)
	_ domain.AgentWaker          = (*hiveinfra.WakeClient)(nil)
)
