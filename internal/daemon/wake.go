// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	hiveinfra "github.com/Work-Fort/Flow/internal/infra/hive"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	"github.com/Work-Fort/Flow/internal/wakecontroller"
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
