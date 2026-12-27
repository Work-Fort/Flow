// SPDX-License-Identifier: Apache-2.0
package provisioning

import (
	"context"
	"errors"
	"slices"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

const leadsUnsupported = "This Hive can't assign project Leads."

// errLeadsUnsupported: Hive answered, and doesn't assign project Leads.
var errLeadsUnsupported = errors.New("hive doesn't assign project leads")

// assignsLead reports whether a step creates an agent that the person chose as a
// Lead of the project.
func (rec *record) assignsLead(step string) bool {
	return slices.ContainsFunc(rec.Choices.m.GetAgents(), func(a *flowv1.AgentChoice) bool {
		return a.GetIsProjectLead() && prefixAgent+a.GetAgentId() == step
	})
}

// checkLeadSupport asks Hive whether it assigns project Leads now. An older one,
// also one that was rolled back since the plan, ignores the flag and would make an
// ordinary agent.
func (e *Engine) checkLeadSupport(ctx context.Context, r *domain.ProvisioningRun, rec *record) error {
	var resp hivev1.PreviewProjectProvisioningResponse
	who := Person{Issuer: r.ActorIssuer, Subject: r.ActorSubject}
	if err := e.services.Call(ctx, ServiceHive, "/v1/provisioning/preview", hivePreview(who, rec.Choices.m), &resp); err != nil {
		return err
	}
	if !resp.GetProjectLeadAssignmentSupported() {
		return errLeadsUnsupported
	}
	return nil
}

// holdLeadStep records that a step wasn't sent because of checkLeadSupport.
func (e *Engine) holdLeadStep(ctx context.Context, r *domain.ProvisioningRun, id string, cause error) error {
	_, err := e.update(ctx, r.ID, func(_ *domain.ProvisioningRun, rec *record) error {
		s, priv := rec.step(id)
		if rec.Run.m.GetState() == runCancelRequested {
			return errNoChange
		}
		now := e.now()
		var refused *Error
		switch {
		case s.GetState() == stepRunning, s.GetState() == stepUnknown:
			// It was sent before, and may have worked.
			e.failStep(s, priv, Errorf(codeUnknown, "Hive can't say yet whether it worked."))
		case s.GetState() != stepPending:
			return errNoChange
		case errors.Is(cause, errLeadsUnsupported), errors.Is(cause, ErrUnsupported):
			setStep(s, stepPermanent, Errorf(codeUnavailable, leadsUnsupported), now)
		case errors.As(cause, &refused) && refused.Code != codeUnavailable:
			setStep(s, stepRetryable, refused, now)
		case priv.Tries < maxTries:
			priv.Tries++
			priv.NextAt = now.Add(e.backoff(priv.Tries))
		default:
			priv.Tries, priv.NextAt = 0, time.Time{}
			setStep(s, stepRetryable, Errorf(codeUnavailable, "Hive can't be reached."), now)
		}
		rec.settleRun()
		return nil
	})
	return err
}
