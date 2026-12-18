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

// newWakeController builds the Wake Controller, or returns nil when it is
// disabled or Sharkfin or a waker is missing. Without cfg.AgentWaker, and with
// cfg.WakeHiveFallback, it wakes through the Hive that Pylon discovered.
func newWakeController(cfg ServerConfig, chat *sharkfininfra.Adapter, pylonHiveURL string) (*wakecontroller.Controller, error) {
	if !cfg.WakeController || chat == nil {
		return nil, nil
	}
	waker := cfg.AgentWaker
	backend := "configured"
	if waker == nil && cfg.WakeHiveFallback && pylonHiveURL != "" {
		wc, err := hiveinfra.NewWakeClient(svcclient.Config{Name: "hive", BaseURL: pylonHiveURL, Token: cfg.ServiceToken})
		if err != nil {
			return nil, fmt.Errorf("hive wake client: %w", err)
		}
		waker, backend = wc, "hive (pylon)"
	}
	if waker == nil {
		return nil, nil
	}
	ctrl, err := wakecontroller.New(wakecontroller.Config{
		Stream:   chat,
		Waker:    waker,
		Chat:     chat,
		Cooldown: cfg.WakeCooldown,
	})
	if err != nil {
		return nil, err
	}
	log.Info("wake controller enabled", "backend", backend, "waker", fmt.Sprintf("%T", waker), "cooldown", cfg.WakeCooldown)
	return ctrl, nil
}

// Compile-time check: the controller gets its stream and chat from Sharkfin.
var (
	_ wakecontroller.EventStream = (*sharkfininfra.Adapter)(nil)
	_ wakecontroller.Chat        = (*sharkfininfra.Adapter)(nil)
	_ domain.AgentWaker          = (*hiveinfra.WakeClient)(nil)
)
