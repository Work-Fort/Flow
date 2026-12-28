// SPDX-License-Identifier: Apache-2.0
package domain_test

import (
	"errors"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Without its ports, every expression is refused; empty ones still pass.
func TestEvaluatorsWithoutPorts(t *testing.T) {
	var ev domain.Evaluators
	if ev.Check() == nil {
		t.Error("Check passes")
	}
	if err := ev.EvaluateGuard("true", domain.GuardContext{}); !errors.Is(err, domain.ErrInvalidGuard) {
		t.Errorf("guard: %v", err)
	}
	if err := ev.ValidateGuard("true"); !errors.Is(err, domain.ErrInvalidGuard) {
		t.Errorf("validate guard: %v", err)
	}
	r := &domain.InstanceRule{When: "true"}
	if ok, err := ev.EvaluateRuleFilter(r, nil); ok || !errors.Is(err, domain.ErrValidation) {
		t.Errorf("filter: %v, %v", ok, err)
	}
	if err := ev.ValidateRuleFilter(r); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("validate filter: %v", err)
	}
	if _, err := ev.ParseCron("* * * * *"); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("cron: %v", err)
	}
	if err := ev.EvaluateGuard("", domain.GuardContext{}); err != nil {
		t.Errorf("empty guard: %v", err)
	}
}
