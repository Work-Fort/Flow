// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"time"

	log "github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// deviceRetryBackoff is the delay schedule of a Nexus job whose remote
// device is leased: First, doubled after each busy answer, at most Max.
type deviceRetryBackoff struct {
	First, Max time.Duration
}

// DefaultNexusDeviceRetryDelay is the first wait before a Nexus job whose
// remote device is leased is submitted again.
const DefaultNexusDeviceRetryDelay = 15 * time.Second

var defaultDeviceRetryBackoff = deviceRetryBackoff{First: DefaultNexusDeviceRetryDelay, Max: 5 * time.Minute}

// WithNexusDeviceRetryDelay sets the first device retry wait; 0 keeps the
// default. The wait doubles after each busy answer, up to 5 minutes.
func (s *Service) WithNexusDeviceRetryDelay(d time.Duration) *Service {
	if s.nexus != nil && d > 0 {
		s.nexus.deviceRetry.First = d
		s.nexus.deviceRetry.Max = max(d, defaultDeviceRetryBackoff.Max)
	}
	return s
}

// waitNexusDeviceRetries waits for the device retry loops (tests).
func (s *Service) waitNexusDeviceRetries() {
	if s.nexus != nil {
		s.nexus.deviceWG.Wait()
	}
}

func (b deviceRetryBackoff) delay(attempt int) time.Duration {
	d := b.First
	for range attempt {
		if d >= b.Max {
			break
		}
		d *= 2
	}
	return min(d, b.Max)
}

// nexusJobUnsubmitted reports whether a job is recorded but Nexus has not
// accepted it yet, so a sync or a device retry submits it again.
func nexusJobUnsubmitted(state string) bool {
	return state == domain.NexusJobSubmitting || state == domain.NexusJobSubmitFailed || state == domain.NexusJobWaitingDevice
}

// nexusDeviceBusy handles a job submit that Nexus refused because its
// remote device is leased (409). The wait is temporary: the job keeps
// waiting, the item gets one notice (not one per retry) and no hook error,
// and Flow submits the job again by itself while the item stays in the
// job's WaitStepID.
func (s *Service) nexusDeviceBusy(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, job *domain.NexusJob, err error) {
	msg := truncate(err.Error(), 600)
	first := false
	updated, uerr := s.updateNexusJob(ctx, job.JobID, func(j *domain.NexusJob) {
		first = j.State != domain.NexusJobWaitingDevice
		j.State, j.Error = domain.NexusJobWaitingDevice, msg
	})
	if uerr != nil {
		log.Warn("nexus job waiting for its device not recorded", "job", job.JobID, "err", uerr)
		return
	}
	if first {
		log.Info("nexus job waits for its remote device", "work_item", item.ID, "job", job.JobID, "err", msg)
		s.recordNexusOnItem(ctx, item, updated)
		s.postNexusDeviceWaitNotice(ctx, inst, item, msg)
	}
	s.retryNexusDeviceJob(job.JobID)
}

// postNexusDeviceWaitNotice posts the item's device-wait notice once: its
// idempotency key names the item, not the job or the attempt.
func (s *Service) postNexusDeviceWaitNotice(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, reason string) {
	channel := s.nexusChannel(ctx, inst, item)
	if s.chat == nil || channel == "" {
		log.Info("nexus device-wait notice not posted (no chat provider or channel)", "work_item", item.ID)
		return
	}
	text := fmt.Sprintf(
		"⏳ Nexus job for %s is waiting: its remote device is leased to someone else (%s). Flow tries again automatically; this notice is not repeated.\nStatus: `flow items show %s`",
		itemLabel(item), truncate(reason, 300), item.ID)
	if _, err := s.postNotice(context.WithoutCancel(ctx), inst, domain.ChatNotice{
		Channel: channel, Content: text, Mentions: notifyMentions(inst, item),
		IdempotencyKey: noticeKey("nexus:"+item.ID+":device-wait", channel),
	}, map[string]any{"work_item_id": item.ID}); err != nil {
		log.Warn("nexus device-wait notice not posted", "work_item", item.ID, "err", err)
	}
}

// retryNexusDeviceJob starts the job's retry loop unless it runs.
func (s *Service) retryNexusDeviceJob(jobID string) {
	n := s.nexus
	n.mu.Lock()
	if n.deviceWaiting[jobID] {
		n.mu.Unlock()
		return
	}
	n.deviceWaiting[jobID] = true
	base := n.baseCtx
	n.mu.Unlock()
	if base == nil {
		base = context.Background()
	}
	n.deviceWG.Add(1)
	go func() {
		defer n.deviceWG.Done()
		defer func() {
			n.mu.Lock()
			delete(n.deviceWaiting, jobID)
			n.mu.Unlock()
		}()
		s.nexusDeviceRetryLoop(base, jobID)
	}()
}

// nexusDeviceRetryLoop submits the job again after each backoff delay until
// Nexus takes it, refuses it for good, or the item leaves WaitStepID.
func (s *Service) nexusDeviceRetryLoop(ctx context.Context, jobID string) {
	for attempt := 0; ; attempt++ {
		t := time.NewTimer(s.nexus.deviceRetry.delay(attempt))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		j, err := s.store.GetNexusJob(ctx, jobID)
		if err != nil {
			log.Warn("nexus device retry: job not read", "job", jobID, "err", err)
			if errors.Is(err, domain.ErrNotFound) {
				return
			}
			continue
		}
		if j.Settled || j.State != domain.NexusJobWaitingDevice {
			return
		}
		item, err := s.store.GetWorkItem(ctx, j.WorkItemID)
		if errors.Is(err, domain.ErrNotFound) {
			_, _ = s.updateNexusJob(ctx, jobID, func(j *domain.NexusJob) { j.Settled = true })
			return
		}
		if err != nil {
			log.Warn("nexus device retry: item not read", "job", jobID, "err", err)
			continue
		}
		if item.CurrentStepID != j.WaitStepID {
			// The item moved on: the job is not submitted again.
			if err := s.runSettle(ctx, jobID, false); err != nil {
				log.Warn("nexus device retry: job not settled", "job", jobID, "err", err)
			}
			return
		}
		inst, err := s.store.GetInstance(ctx, item.InstanceID)
		if err != nil {
			log.Warn("nexus device retry: instance not read", "job", jobID, "err", err)
			continue
		}
		// A busy answer leaves the job waiting (this loop runs, so no new
		// one starts) and the next pass waits longer; any other answer
		// changes its state and ends the loop.
		s.sendNexusJob(ctx, inst, item, j)
	}
}
