// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"encoding/json"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

// timedWakeText encodes a step's timed_wake for the timed_wake_json column.
func timedWakeText(tw *domain.StepTimedWake) string {
	if tw == nil {
		return ""
	}
	b, _ := json.Marshal(tw)
	return string(b)
}

// timedWakeFromText is the inverse of timedWakeText.
func timedWakeFromText(s string) (*domain.StepTimedWake, error) {
	if s == "" {
		return nil, nil
	}
	var tw domain.StepTimedWake
	if err := json.Unmarshal([]byte(s), &tw); err != nil {
		return nil, fmt.Errorf("decode timed_wake: %w", err)
	}
	return &tw, nil
}
