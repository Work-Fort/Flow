// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"

	"github.com/Work-Fort/Flow/internal/domain"
)

// agentHoldChecker reports whether a persistent agent has an open hold.
type agentHoldChecker interface {
	AgentHeld(ctx context.Context, agentID string) (string, bool)
}

// heldWaker starts nothing for an agent with an open hold: every wake (the
// wake controller's, local or through Hive) answers WakeStatusHeld instead.
type heldWaker struct {
	next domain.AgentWaker
	svc  agentHoldChecker
}

func (w heldWaker) WakeAgent(ctx context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	if reason, held := w.svc.AgentHeld(ctx, req.AgentID); held {
		return domain.WakeAgentResult{Status: domain.WakeStatusHeld, AgentID: req.AgentID, Error: reason}, nil
	}
	return w.next.WakeAgent(ctx, req)
}
