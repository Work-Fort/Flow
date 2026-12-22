// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"strings"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/types/known/timestamppb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/webhookout"
)

// holdEventPublisher turns hold state changes into workfort.flow.v1.HoldEvent
// Standard Webhooks ("hold.<state>") in the outbox, one per subscriber that
// wants the type and whose principal may read the hold's target.
type holdEventPublisher struct {
	sender *webhookout.Sender
	authz  *AuthzService
}

// HoldStateChanged implements workflow.HoldEventSink.
func (p *holdEventPublisher) HoldStateChanged(ctx context.Context, previous string, h *domain.Hold) {
	now := time.Now()
	body, err := holdEventBody(previous, h, now)
	if err != nil {
		log.Warn("hold webhook: encode", "hold", h.ID, "err", err)
		return
	}
	target := policy.ProjectRef{}
	if h.TargetKind == domain.HoldTargetWorker && p.authz != nil {
		target = p.authz.ResolveWorkItemProject(ctx, strings.TrimPrefix(h.TargetID, "wkr_"))
	}
	ev := webhookout.Event{
		Type: "hold." + h.State, OrderKey: "hold:" + h.ID, Body: body,
		Allowed: func(sub domain.WebhookSubscriber) bool {
			if p.authz == nil || !p.authz.PolicyActive() {
				return true
			}
			who := flowauth.Identity{Username: sub.Principal, Subject: sub.Principal}
			return p.authz.Authorize(flowauth.ContextWithIdentity(ctx, who), policy.CapAgentControlRead, target) == nil
		},
	}
	// The change is stored already: the event must not be lost because the
	// caller's request ended.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := p.sender.Enqueue(ctx, ev); err != nil {
		log.Error("hold webhook: enqueue", "hold", h.ID, "state", h.State, "err", err)
	}
}

// holdEventBody is the Standard Webhooks body of a hold's change. Holds carry
// no prompts and no secrets.
func holdEventBody(previous string, h *domain.Hold, at time.Time) ([]byte, error) {
	return wire.MarshalStandardWebhook("hold."+h.State, at, &flowv1.HoldEvent{
		Meta:          &commonv1.EventMeta{Source: "flow", Subject: h.ID},
		Hold:          holdProto(h),
		PreviousState: previous,
		Timestamp:     timestamppb.New(at),
	})
}
