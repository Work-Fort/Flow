// SPDX-License-Identifier: Apache-2.0
package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestApplyRunnerStatus(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name, state, status string
		want                string
		changed             bool
		wantErr             error
	}{
		{"latched", domain.HoldAccepted, domain.RunnerStatusHolding, domain.HoldHolding, true, nil},
		{"confirmed", domain.HoldHolding, domain.RunnerStatusQuiesced, domain.HoldQuiesced, true, nil},
		{"confirmed from accepted", domain.HoldAccepted, domain.RunnerStatusQuiesced, domain.HoldQuiesced, true, nil},
		{"partial", domain.HoldHolding, domain.RunnerStatusPartial, domain.HoldPartial, true, nil},
		{"late confirm after partial", domain.HoldPartial, domain.RunnerStatusQuiesced, domain.HoldQuiesced, true, nil},
		{"never backwards", domain.HoldQuiesced, domain.RunnerStatusHolding, domain.HoldQuiesced, false, nil},
		{"partial never shortens quiesced", domain.HoldQuiesced, domain.RunnerStatusPartial, domain.HoldQuiesced, false, nil},
		{"paused stays", domain.HoldPausedUnconfirmed, domain.RunnerStatusQuiesced, domain.HoldPausedUnconfirmed, false, nil},
		{"refused keeps the hold", domain.HoldHolding, domain.RunnerStatusRefused, domain.HoldHolding, true, nil},
		{"accepted noted", domain.HoldAccepted, domain.RunnerStatusAccepted, domain.HoldAccepted, true, nil},
		{"runner never releases", domain.HoldHolding, domain.RunnerStatusReleased, domain.HoldHolding, false, domain.ErrValidation},
		{"unknown status", domain.HoldHolding, "frozen", domain.HoldHolding, false, domain.ErrValidation},
		{"released hold", domain.HoldReleased, domain.RunnerStatusHolding, domain.HoldReleased, false, domain.ErrHoldConflict},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := &domain.Hold{State: c.state}
			changed, err := domain.ApplyRunnerStatus(h, c.status, "", "", now)
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("err = %v, want %v", err, c.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if changed != c.changed || h.State != c.want {
				t.Fatalf("changed=%v state=%s, want %v %s", changed, h.State, c.changed, c.want)
			}
			if changed && h.Runner.Status != c.status {
				t.Fatalf("runner status = %q, want %q", h.Runner.Status, c.status)
			}
		})
	}
}

func TestHoldAttemptKey(t *testing.T) {
	w := &domain.HoldAttempt{TargetKind: domain.HoldTargetWorker, SpawnAttemptID: "spa_1", VMID: "vm1"}
	if w.Key() != "worker:spa_1/vm1" {
		t.Fatal(w.Key())
	}
	a := &domain.HoldAttempt{TargetKind: domain.HoldTargetAgent, IncarnationID: "inc"}
	if a.Key() != "agent:inc" {
		t.Fatal(a.Key())
	}
	if (&domain.HoldAttempt{TargetKind: domain.HoldTargetAgent}).Key() != "" {
		t.Fatal("empty incarnation must have no key")
	}
}
