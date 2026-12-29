// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"

	flowDaemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/push"
)

// pushConfig wires the senders of mobile wakes. Without a relay URL only
// UnifiedPush works.
func pushConfig(store domain.PushStore, relayURL string) (*flowDaemon.PushConfig, error) {
	up := push.NewUnifiedPush()
	cfg := &flowDaemon.PushConfig{UnifiedPush: up, Endpoints: up}
	if relayURL == "" {
		return cfg, nil
	}
	relay, err := push.NewRelay(relayURL, store.PushSenderKey)
	if err != nil {
		return nil, fmt.Errorf("--push-relay-url: %w", err)
	}
	cfg.Relay, cfg.RelayOrigin = relay, relay.Origin()
	return cfg, nil
}
